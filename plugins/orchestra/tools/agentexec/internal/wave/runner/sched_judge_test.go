package runner

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/formal"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/fsutil"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/verify"
)

// judge is the proved referee of verify/wave-scheduler/lean, a process that
// answers one line per case.
type judge struct {
	in  io.WriteCloser
	out *bufio.Reader
}

// judgeCase is a plan and what happened, as the judge reads it.
type judgeCase struct {
	ID       string       `json:"id"`
	Width    int          `json:"width"`
	Packages []judgePkg   `json:"packages"`
	Events   []judgeEvent `json:"events"`
}

type judgePkg struct {
	ID    string     `json:"id"`
	Deps  []string   `json:"deps"`
	Files []judgePat `json:"files"`
}

// judgePat is one files_owned entry: exactly Path, or all below it.
type judgePat struct {
	Path []string `json:"path"`
	Tree bool     `json:"tree"`
}

type judgeEvent struct {
	Ev   string    `json:"ev"`
	Pkg  string    `json:"pkg,omitempty"`
	Sees *[]string `json:"sees,omitempty"`
	OK   *bool     `json:"ok,omitempty"`
}

type judgeVerdict struct {
	OK   bool   `json:"ok"`
	Rule string `json:"rule"`
	At   *int   `json:"at"`
}

// openJudge builds the lake project and starts the judge. Call it before
// newWaveRepo moves HOME, where the toolchain is found.
func openJudge(t *testing.T, full bool) *judge {
	t.Helper()
	dir := filepath.Join(moduleDir, "verify", "wave-scheduler", "lean")
	tool, _ := formal.Lookup("lean")
	at, err := tool.Locate(dir)
	if err != nil {
		if full {
			t.Fatal(err)
		}
		t.Skip(err)
	}
	// By full path: a bare "lake" is looked up on this process's PATH and may be elan's proxy, which downloads.
	build := exec.Command(filepath.Join(at.Bin[0], "lake"), "build")
	build.Dir, build.Env = dir, at.Environ(os.Environ())
	// Other test binaries build the same lake project; one build at a time.
	if err := os.MkdirAll(filepath.Join(dir, ".lake"), 0o755); err != nil {
		t.Fatal(err)
	}
	unlock, err := fsutil.Lock(filepath.Join(dir, ".lake", "judge.lock"), fsutil.Exclusive, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	lakeOut, err := build.CombinedOutput()
	_ = unlock()
	if err != nil {
		t.Fatalf("lake build: %v\n%s", err, lakeOut)
	}
	cmd := exec.Command(filepath.Join(dir, ".lake", "build", "bin", "sched-judge"))
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		in.Close()
		_ = cmd.Wait()
	})
	return &judge{in, bufio.NewReaderSize(out, 1<<20)}
}

// check asks the judge. A judge that died closes its stdout, so the read ends
// with an error instead of waiting for ever.
func (j *judge) check(t *testing.T, c judgeCase) judgeVerdict {
	t.Helper()
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := j.in.Write(append(b, '\n')); err != nil {
		t.Fatalf("judge: %v", err)
	}
	line, err := j.out.ReadBytes('\n')
	if err != nil {
		t.Fatalf("judge: %v", err)
	}
	var v judgeVerdict
	if err := json.Unmarshal(line, &v); err != nil {
		t.Fatalf("judge: %v: %s", err, line)
	}
	if v.Rule == "parse" || v.Rule == "malformed" {
		t.Fatalf("the harness recorded something that cannot happen: %s\n%s", line, b)
	}
	return v
}

// judgeInput writes p's files_owned entries as schedRepo gives them out.
func judgeInput(id string, p schedPlan, events []schedEvent) judgeCase {
	c := judgeCase{ID: id, Width: p.Width, Events: make([]judgeEvent, len(events))}
	for _, pid := range p.IDs {
		k := judgePkg{ID: pid, Deps: append([]string{}, p.Deps[pid]...), Files: []judgePat{{[]string{pid}, true}}}
		for _, pair := range p.Overlaps {
			dir := []string{"shared", pair[0] + pair[1]}
			switch pid {
			case pair[0]:
				k.Files = append(k.Files, judgePat{dir, true})
			case pair[1]:
				k.Files = append(k.Files, judgePat{append(slices.Clone(dir), "file.txt"), false})
			}
		}
		c.Packages = append(c.Packages, k)
	}
	for i, e := range events {
		c.Events[i] = judgeEvent{Ev: e.Ev, Pkg: e.Pkg}
		switch e.Ev {
		case "start":
			sees := append([]string{}, e.Sees...)
			c.Events[i].Sees = &sees
		case "finish":
			c.Events[i].OK = &e.OK
		}
	}
	return c
}

// modelEvents is a run of the model as the environment would have recorded it,
// and the plan it is judged by. The record ends where the judge can no longer
// follow: it knows one run, one start per package and one ownership, and it
// takes a package that changed nothing for one that left a mark. A package that
// was widened before its first start obeys the wider ownership all along, so
// that ownership is what the whole run is judged by.
func modelEvents(r modelRun) (plan schedPlan, events []schedEvent) {
	plan = r.Steps[0].State.plan()
	before := map[string]string{}
	for _, s := range r.Steps {
		switch s.Action {
		case "replayFinish":
			if s.Picks["how"] == endEmpty {
				return plan, events
			}
			events = append(events, schedEvent{Ev: "finish", Pkg: s.Picks["p"], OK: s.Picks["how"] == endOK})
		case "replayStop":
			events = append(events, schedEvent{Ev: "stop"})
		case "replayWiden":
			if before[s.Picks["p"]] != "pending" {
				return plan, events
			}
			plan = s.State.plan()
		case "replayHandBack", "replayResume", "replayRevert":
			return plan, events
		}
		for _, id := range plan.IDs {
			if s.State.Status[id] == "running" && before[id] != "running" {
				events = append(events, schedEvent{Ev: "start", Pkg: id, Sees: s.State.Sees[id]})
			}
			before[id] = s.State.Status[id]
		}
	}
	return plan, events
}

// judgeSpoil are deliberately wrong records: what the runner would have caused
// with one rule broken. Each returns the rule the judge must name, "" when the
// record gives no occasion for it.
var judgeSpoil = map[string]func(p schedPlan, ev []schedEvent) ([]schedEvent, string){
	// The tree a package starts from lacks the work of a dependency.
	"missingDependency": func(p schedPlan, ev []schedEvent) ([]schedEvent, string) {
		for i, e := range ev {
			if e.Ev == "start" && len(p.Deps[e.Pkg]) > 0 {
				ev[i].Sees = slices.DeleteFunc(slices.Clone(e.Sees), func(s string) bool { return s == p.Deps[e.Pkg][0] })
				return ev, "dependency"
			}
		}
		return nil, ""
	},
	// A package that waited for shared files starts together with their owner.
	"sharedFile": func(p schedPlan, ev []schedEvent) ([]schedEvent, string) {
		for i, e := range ev {
			for _, pair := range p.Overlaps {
				other := pair[0]
				if other == e.Pkg {
					other = pair[1]
				} else if e.Pkg != pair[1] {
					continue
				}
				if e.Ev != "start" || len(p.Deps[e.Pkg]) > 0 || !slices.Contains(e.Sees, other) || p.Width != 0 {
					continue
				}
				at := slices.IndexFunc(ev, func(o schedEvent) bool { return o.Ev == "start" && o.Pkg == other })
				moved := schedEvent{Ev: "start", Pkg: e.Pkg, Sees: ev[at].Sees}
				return slices.Insert(slices.Delete(slices.Clone(ev), i, i+1), at+1, moved), "overlap"
			}
		}
		return nil, ""
	},
	// The stop came before a finish that made the last start possible.
	"startAfterStop": func(p schedPlan, ev []schedEvent) ([]schedEvent, string) {
		for i := len(ev) - 1; i > 0; i-- {
			if e := ev[i]; e.Ev == "start" && len(p.Deps[e.Pkg]) > 0 && !slices.ContainsFunc(ev, func(o schedEvent) bool { return o.Ev == "stop" }) {
				return slices.Insert(slices.Clone(ev), 1, schedEvent{Ev: "stop"}), "stop"
			}
		}
		return nil, ""
	},
	// The plan allows one package at a time, but two ran.
	"oneTooMany": func(p schedPlan, ev []schedEvent) ([]schedEvent, string) {
		if len(ev) > 1 && ev[0].Ev == "start" && ev[1].Ev == "start" {
			return ev, "width"
		}
		return nil, ""
	},
}

// judgeOwn is a record that every spoil finds an occasion in, whatever runs the
// model generated: B needs A's work, C shares files with A, D runs beside them.
func judgeOwn() (schedPlan, []schedEvent) {
	p := schedPlan{IDs: []string{"A", "B", "C", "D"}, Deps: map[string][]string{"B": {"A"}}, Overlaps: [][2]string{{"C", "A"}}}
	return p, []schedEvent{
		{Ev: "start", Pkg: "A", Sees: []string{}},
		{Ev: "start", Pkg: "D", Sees: []string{}},
		{Ev: "finish", Pkg: "A", OK: true},
		{Ev: "start", Pkg: "B", Sees: []string{"A"}},
		{Ev: "start", Pkg: "C", Sees: []string{"A"}},
	}
}

// judgeSpoiled counts how many spoiled model runs the judge rejects by the
// right rule.
func judgeSpoiled(t *testing.T, j *judge, variant string) (tried, rejected int, example any) {
	spoil := judgeSpoil[variant]
	if spoil == nil {
		t.Fatalf("unknown variant %q", variant)
	}
	try := func(id string, p schedPlan, ev []schedEvent) {
		bad, rule := spoil(p, slices.Clone(ev))
		if rule == "" {
			return
		}
		if variant == "oneTooMany" {
			p.Width = 1
		}
		tried++
		c := judgeInput(id, p, bad)
		if v := j.check(t, c); !v.OK && v.Rule == rule {
			rejected++
			example = map[string]any{"case": c, "verdict": v}
		} else {
			t.Logf("%s spoiled by %s: the judge says %+v, want %s: %+v", id, variant, v, rule, bad)
		}
	}
	p, ev := judgeOwn()
	if try("own", p, ev); tried != 1 {
		t.Fatalf("%s finds no occasion in the record made for it", variant)
	}
	for _, r := range loadModelRuns(t, "reference") {
		p, ev := modelEvents(r)
		try(r.ID, p, ev)
	}
	return tried, rejected, example
}

// randomPlan draws 3 to 5 packages that depend only on earlier ones.
func randomPlan(rng *rand.Rand) schedPlan {
	p := schedPlan{Deps: map[string][]string{}, Width: rng.Intn(4)}
	for i := range 3 + rng.Intn(3) {
		id := string(rune('A' + i))
		for _, d := range p.IDs {
			if rng.Intn(100) < 30 {
				p.Deps[id] = append(p.Deps[id], d)
			}
			if rng.Intn(100) < 25 {
				p.Overlaps = append(p.Overlaps, [2]string{id, d})
			}
		}
		p.IDs = append(p.IDs, id)
	}
	return p
}

// shares says whether two packages own a common path.
func (p schedPlan) shares(a, b string) bool {
	return slices.Contains(p.Overlaps, [2]string{a, b}) || slices.Contains(p.Overlaps, [2]string{b, a})
}

// runClasses names the situations a recorded run went through.
func runClasses(p schedPlan, ev []schedEvent) []string {
	found := map[string]bool{}
	running, started, done := map[string]bool{}, map[string]bool{}, map[string]bool{}
	stopped := false
	// waits is a package that could start now, had nobody asked for a stop.
	waits := func() bool {
		return slices.ContainsFunc(p.IDs, func(id string) bool {
			return !started[id] && (p.Width == 0 || len(running) < p.Width) &&
				!slices.ContainsFunc(p.Deps[id], func(d string) bool { return !done[d] }) &&
				!slices.ContainsFunc(p.IDs, func(o string) bool { return running[o] && p.shares(id, o) })
		})
	}
	for i, e := range ev {
		switch e.Ev {
		case "start":
			running[e.Pkg], started[e.Pkg] = true, true
			found["dependency"] = found["dependency"] || len(p.Deps[e.Pkg]) > 0
			for _, pair := range p.Overlaps {
				found["overlap"] = found["overlap"] || e.Pkg == pair[0] && slices.Contains(e.Sees, pair[1]) || e.Pkg == pair[1] && slices.Contains(e.Sees, pair[0])
			}
			found["parallel"] = found["parallel"] || len(running) > 1
			found["width"] = found["width"] || p.Width > 0 && len(running) == p.Width
		case "finish":
			delete(running, e.Pkg)
			done[e.Pkg] = e.OK
			found["failure"] = found["failure"] || !e.OK
			found["held"] = found["held"] || stopped && len(running) > 0 && waits()
		case "stop":
			stopped = true
			found["stop"] = found["stop"] || len(running) > 0 && i > 0
		}
	}
	var out []string
	for _, c := range []string{"dependency", "overlap", "stop", "held", "width", "failure", "parallel"} {
		if found[c] {
			out = append(out, c)
		}
	}
	return out
}

// TestSchedulerJudge lets the proved judge decide about real runs: random
// plans of up to five packages, real git trees and real timing, so it sees the
// races that TestSchedulerReplay waits out.
func TestSchedulerJudge(t *testing.T) {
	variant, full := schedVariant()
	j := openJudge(t, full)
	record := func(rec verify.Record) {
		for _, p := range []string{"P1", "P2", "P4", "P5"} {
			rec.Property = p
			schedRecord(t, rec)
		}
	}
	if variant != "reference" {
		tried, rejected, example := judgeSpoiled(t, j, variant)
		if tried == 0 || rejected != tried {
			t.Fatalf("the judge rejects %d of %d records spoiled by %s", rejected, tried, variant)
		}
		record(verify.Record{Outcome: "refuted", Cases: tried, Counterexample: example})
		t.Fatalf("the judge rejects all %d records spoiled by %s, as it must", tried, variant)
	}
	// Two statements of the same rules must agree: the judge accepts what the model does.
	for _, r := range loadModelRuns(t, "reference") {
		p, ev := modelEvents(r)
		if v := j.check(t, judgeInput(r.ID, p, ev)); !v.OK {
			t.Fatalf("the judge rejects the model's run %s: rule %s at %d", r.ID, v.Rule, *v.At)
		}
	}
	cases := 4
	if full {
		cases = 40
	}
	classes := map[string]int{}
	for i := range cases {
		rng := rand.New(rand.NewSource(int64(1000 + i)))
		p := randomPlan(rng)
		type fate struct {
			runs time.Duration
			how  string
		}
		fates := map[string]fate{}
		for _, id := range p.IDs {
			how := endOK
			if rng.Intn(10) == 0 {
				how = endFailed
			}
			fates[id] = fate{[]time.Duration{50, 150, 300, 450}[rng.Intn(4)] * time.Millisecond, how}
		}
		// A stop anywhere, or while two run: only then can it hold something back.
		stop := rng.Intn(4)
		stopAt := 1 + rng.Intn(5)
		if stop == 1 {
			p.Width = 2 // a third package waits for the slot the stop must keep empty
		}
		var ev []schedEvent
		// A subtest that failed did not run to the end: a harness failure, neither a counterexample nor a pass.
		if !t.Run(fmt.Sprintf("case-%02d", i), func(t *testing.T) {
			w, x := schedRepo(t, p)
			if x.stopAtTwo = stop == 1 || stop == 2; stop == 3 {
				x.stopAt = stopAt
			}
			x.auto = func(pid string) (time.Duration, string) { return fates[pid].runs, fates[pid].how }
			if e := <-startRunner(t, w, x, p.Width); e.rep.Status == "error" {
				t.Fatalf("the run did not start: %s", *e.rep.Reason)
			}
			ev = x.recorded()
		}) {
			t.FailNow()
		}
		for _, c := range runClasses(p, ev) {
			classes[c]++
		}
		c := judgeInput(fmt.Sprintf("case-%02d", i), p, ev)
		if v := j.check(t, c); !v.OK {
			record(verify.Record{Outcome: "refuted", Cases: i + 1, Classes: classes, Counterexample: map[string]any{"case": c, "verdict": v}})
			b, _ := json.Marshal(c)
			t.Fatalf("the scheduler broke the rule %q at event %d:\n%s", v.Rule, *v.At, b)
		}
	}
	record(verify.Record{Outcome: "no-counterexample", Cases: cases, Classes: classes})
}
