package runner

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/isolate"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/verify"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/state"
)

// Support for the checks of verify/wave-scheduler: the real runner on a real
// git repository, in an environment the test controls. What the scheduler did
// is recorded here, from what it asks of its Executor; nothing reads
// events.jsonl, so a scheduler that reports itself wrongly is caught too.

// schedPlan is one plan as the model and the judge see it.
type schedPlan struct {
	IDs      []string
	Deps     map[string][]string
	Overlaps [][2]string // pairs of packages that own a common path
	Width    int         // 0 = unbounded
}

// schedEvent is one thing the environment saw.
type schedEvent struct {
	Ev   string   // start | finish | stop
	Pkg  string   // start, finish
	Sees []string // start: the packages whose work is in the tree it starts from
	OK   bool     // finish: its work will be integrated
}

// How a package ends.
const (
	endOK     = "ok"     // it changed its files
	endEmpty  = "empty"  // it changed nothing
	endFailed = "failed" // it answered ESCALATE: nothing of it is integrated
)

// schedExec is the scheduler's Executor: it records every start and finish and
// ends a package when the test says so.
type schedExec struct {
	t               *testing.T
	statePath, repo string
	// auto decides how long a package runs and how it ends; nil: end does.
	auto func(pid string) (time.Duration, string)
	// stopAt requests a stop right after that many events; 0: never.
	stopAt int
	// stopAtTwo requests a stop as soon as two packages run.
	stopAtTwo bool
	// blamed names the package that --full is red about, while there is such a file.
	blamed string

	lock    sync.Locker
	mu      sync.Mutex
	tokens  map[string]spec
	running map[string]chan string
	sees    map[string][]string
	touches map[string][]string // the shared files a package's work changes
	byHand  map[string]bool     // handed back with its work, not verified yet
	rest    *rest               // the scheduler waits; nil: it works
	events  []schedEvent
}

func (x *schedExec) setRest(r *rest) {
	x.mu.Lock()
	x.rest = r
	x.mu.Unlock()
}

func (x *schedExec) SetStartLock(l sync.Locker) { x.lock = l }

func (x *schedExec) Prepare(files []string, cls, workdir, isolate, task, run string) (string, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	tok := fmt.Sprintf("tok-%d", len(x.tokens))
	x.tokens[tok] = spec{files, cls, workdir, isolate, task, run}
	return tok, nil
}

// add records an event; the caller holds mu, so the stop it may trigger comes
// right after it, before anything else is seen.
func (x *schedExec) add(e schedEvent) {
	x.events = append(x.events, e)
	now := x.stopAt > 0 && len(x.events) == x.stopAt || x.stopAtTwo && len(x.running) == 2
	if now && state.RequestStop(x.statePath, "test") == nil {
		x.stopAtTwo = false
		x.events = append(x.events, schedEvent{Ev: "stop"})
	}
}

// Dispatch implements Executor. The runner's start lock keeps the integration
// tree still while the package's tree is cut from it: what that tree holds and
// the record of the start belong inside the lock.
func (x *schedExec) Dispatch(token, cls string, exhausted []string, noResume bool) map[string]any {
	x.mu.Lock()
	s := x.tokens[token]
	x.mu.Unlock()
	pid := strings.TrimPrefix(s.Task, "pkg-")

	x.lock.Lock()
	// The package's own tree, not the integration tree: a package that is
	// handed back starts in the tree it already has.
	path := createTree(x.t, s)
	sees := workIn(path)
	end := make(chan string, 1)
	x.mu.Lock()
	delete(x.byHand, pid)
	x.running[pid], x.sees[pid] = end, sees
	x.add(schedEvent{Ev: "start", Pkg: pid, Sees: sees})
	x.mu.Unlock()
	x.lock.Unlock()

	var how string
	if x.auto != nil {
		var d time.Duration
		d, how = x.auto(pid)
		time.Sleep(d)
	} else {
		how = <-end
	}
	res := map[string]any{"status": "ok", "answer": "done", "executor": "pi", "session_id": nil,
		"isolation": map[string]any{"isolate": true, "path": path, "workdir": path}}
	switch how {
	case endOK:
		x.write(pid, path)
	case endFailed:
		res["answer"] = "ESCALATE: cannot do it"
	}
	x.mu.Lock()
	delete(x.running, pid)
	x.add(schedEvent{Ev: "finish", Pkg: pid, OK: how != endFailed})
	x.mu.Unlock()
	return res
}

// workIn is the packages whose work is in the commit a tree starts from.
func workIn(tree string) []string {
	out, _ := gitRun(tree, "ls-tree", "-r", "--name-only", "HEAD")
	sees := []string{}
	for _, l := range splitLines(out) {
		if id, ok := strings.CutSuffix(l, "/mark.txt"); ok {
			sees = append(sees, id)
		}
	}
	slices.Sort(sees)
	return sees
}

// write is pid's work: its own file and every shared one.
func (x *schedExec) write(pid, tree string) {
	x.mu.Lock()
	touches := slices.Clone(x.touches[pid])
	x.mu.Unlock()
	mark := filepath.Join(tree, pid, "mark.txt")
	old, _ := os.ReadFile(mark)
	_ = os.MkdirAll(filepath.Dir(mark), 0o755)
	_ = os.WriteFile(mark, append(old, []byte(pid+"\n")...), 0o644)
	for _, f := range touches {
		full := filepath.Join(tree, f)
		lines, _ := readFile(full)
		_ = os.WriteFile(full, []byte(strings.Replace(lines, pid+":", pid+":x", 1)), 0o644)
	}
}

// sharedText is a file that every package has a line of its own in, far enough
// from the others that git can apply and revert each one's work alone.
var sharedText = strings.Join([]string{"A:", "B:", "C:", "D:", "E:", ""}, "\n"+strings.Repeat("-\n", 10))

// check is the runner's self-verify (gated mode). A package that was handed
// back runs only here, so its start and its end are the test's; any other
// passes at once.
func (x *schedExec) check(args []string) (string, int) {
	pid := ""
	for i, a := range args {
		if a == "--task" {
			pid = strings.TrimPrefix(args[i+1], "pkg-")
		}
	}
	x.mu.Lock()
	byHand := x.byHand[pid]
	delete(x.byHand, pid)
	x.mu.Unlock()
	if !byHand {
		return `{"status":"pass","files":1,"checks":[]}`, 0
	}
	tree, _, _ := isolate.ResolveWorktree(x.repo, "pkg-"+pid, "")
	end := make(chan string, 1)
	x.mu.Lock()
	x.running[pid], x.sees[pid] = end, workIn(tree)
	x.mu.Unlock()
	switch <-end {
	case endOK:
		x.write(pid, tree)
	case endEmpty:
		_, _ = gitRun(tree, "reset", "-q", "--hard", "HEAD")
		_, _ = gitRun(tree, "clean", "-fdq")
	case endFailed:
		return `{"status":"error"}`, 3
	}
	return `{"status":"pass","files":1,"checks":[]}`, 0
}

// handBack is an instructor who does pid's work in its tree and marks it ready.
func (x *schedExec) handBack(pid string) {
	x.t.Helper()
	st, err := (&state.Store{Path: x.statePath}).Load()
	if err != nil {
		x.t.Fatal(err)
	}
	tree := createTree(x.t, spec{Workdir: *st.Integration.Path, Task: "pkg-" + pid})
	writeFile(x.t, filepath.Join(tree, pid, "byhand.txt"), "by hand\n")
	x.mu.Lock()
	x.byHand[pid] = true
	x.mu.Unlock()
	if out, code := Mark(MarkOptions{State: x.statePath, Pkg: pid, Status: "ready"}); code != 0 {
		x.t.Fatalf("wave mark --status ready: exit %d: %v", code, out["error"])
	}
}

// end lets a running package end; false when it does not run.
func (x *schedExec) end(pid, how string) bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	ch, ok := x.running[pid]
	if ok {
		delete(x.running, pid)
		ch <- how
	}
	return ok
}

// recorded is what was seen so far, in order.
func (x *schedExec) recorded() []schedEvent {
	x.mu.Lock()
	defer x.mu.Unlock()
	return slices.Clone(x.events)
}

// widen is `wave mark --widen` as a user runs it: pid now also owns a path
// that other owns, both write it, and pid is handed back as pending.
func (x *schedExec) widen(pid, other string) {
	x.t.Helper()
	path := other + "/widened.txt"
	x.mu.Lock()
	x.touches[pid] = append(x.touches[pid], path)
	x.touches[other] = append(x.touches[other], path)
	x.mu.Unlock()
	if out, code := Mark(MarkOptions{State: x.statePath, Pkg: pid, Widen: []string{path}}); code != 0 {
		x.t.Fatalf("wave mark --widen: exit %d: %v", code, out["error"])
	}
}

// refusesWidening is whether the same mark is refused.
func (x *schedExec) refusesWidening(pid, other string) bool {
	x.t.Helper()
	_, code := Mark(MarkOptions{State: x.statePath, Pkg: pid, Widen: []string{other + "/widened.txt"}})
	return code == 1
}

// fullTurnsRed makes --full blame a package's work once it runs next, and
// prepares for what that takes back: the work of gone leaves every tree, and
// again will be verified, which is the test's to end. late are the running ones
// that go back themselves, so what they started from is judged no more.
func (x *schedExec) fullTurnsRed(blamed string, gone, again, late []string) {
	writeFile(x.t, x.blamed, blamed)
	x.mu.Lock()
	defer x.mu.Unlock()
	for pid := range x.running {
		if !slices.Contains(late, pid) {
			x.sees[pid] = slices.DeleteFunc(slices.Clone(x.sees[pid]), func(id string) bool { return slices.Contains(gone, id) })
		}
	}
	for _, pid := range again {
		x.byHand[pid] = true
	}
}

// atRest says whether the scheduler has looked at everything that happened so
// far and now waits for a running package to end. The stored status of a
// package says less: it changes before the scheduler looks.
func (x *schedExec) atRest() bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.rest != nil && x.rest.jobs == len(x.running) && x.rest.quiet()
}

// schedRepo writes p as a plan into a fresh repository. An overlapping pair
// shares a directory: the first owns all of it, the second one file in it, so
// that comparing entries for equality is not enough to see it.
func schedRepo(t *testing.T, p schedPlan) (*waveRepo, *schedExec) {
	t.Helper()
	w := newWaveRepo(t)
	w.verifyMode = "final"
	x := &schedExec{t: t, statePath: w.statePath, repo: w.repo, blamed: filepath.Join(w.tmp, "blamed"), byHand: map[string]bool{}, tokens: map[string]spec{}, running: map[string]chan string{},
		sees: map[string][]string{}, touches: map[string][]string{}}
	owned := map[string][]string{}
	for _, id := range p.IDs {
		owned[id] = []string{id + "/**"}
	}
	for _, pair := range p.Overlaps {
		dir := "shared/" + pair[0] + pair[1]
		owned[pair[0]] = append(owned[pair[0]], dir+"/**")
		owned[pair[1]] = append(owned[pair[1]], dir+"/file.txt")
		writeFile(t, filepath.Join(w.repo, dir, "file.txt"), sharedText)
		for _, id := range pair {
			x.touches[id] = append(x.touches[id], dir+"/file.txt")
		}
	}
	for _, id := range p.IDs {
		writeFile(t, filepath.Join(w.repo, id, "widened.txt"), sharedText)
	}
	w.git(w.repo, "add", "-A")
	w.git(w.repo, "commit", "-q", "-m", "shared files")
	defs := make([]pkgDef, len(p.IDs))
	for i, id := range p.IDs {
		defs[i] = pkgDef{id: id, dependsOn: p.Deps[id], owned: owned[id]}
	}
	w.plan(defs...)
	return w, x
}

// schedEnd is how a run ended.
type schedEnd struct {
	rep  Report
	code int
}

// startRunner runs `wave run` in this process, with x as its environment.
func startRunner(t *testing.T, w *waveRepo, x *schedExec, width int, mod ...func(*Options)) chan schedEnd {
	done := make(chan schedEnd, 1)
	bin := agentExecBinOrSkip(t)
	go func() {
		d := Deps{Executor: x, AgentExec: []string{bin}, Stderr: w, Check: x.check, resting: x.setRest}
		mod = append([]func(*Options){func(o *Options) { o.MaxInFlight, o.Gate = width, "true" }}, mod...)
		rep, code := Run(context.Background(), w.opts(mod...), d)
		done <- schedEnd{rep, code}
	}()
	return done
}

// modelRun is one line of model/runs.jsonl: what the checked model did.
type modelRun struct {
	ID      string      `json:"id"`
	Variant string      `json:"variant"`
	Reach   string      `json:"reach"`
	Steps   []modelStep `json:"steps"`
}

type modelStep struct {
	Action string            `json:"action"`
	Picks  map[string]string `json:"-"`
	State  modelState        `json:"-"`
}

// modelState is the part of the model's record s that the real runner shows.
type modelState struct {
	Deps          map[string][]string `json:"deps"`
	Overlaps      [][2]string         `json:"overlaps"`
	Width         int                 `json:"width"`
	Status        map[string]string   `json:"status"`
	Sees          map[string][]string `json:"sees"`
	Late          []string            `json:"late"`
	Empty         []string            `json:"empty"`
	StopRequested bool                `json:"stopRequested"`
	Ended         bool                `json:"ended"`
}

// UnmarshalJSON keeps the picks that are plain strings (init's are sets) and
// the record s.
func (m *modelStep) UnmarshalJSON(b []byte) error {
	var raw struct {
		Action string         `json:"action"`
		Picks  map[string]any `json:"picks"`
		State  struct {
			S modelState `json:"s"`
		} `json:"state"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	m.Action, m.State, m.Picks = raw.Action, raw.State.S, map[string]string{}
	for k, v := range raw.Picks {
		if s, ok := v.(string); ok {
			m.Picks[k] = s
		}
	}
	return nil
}

// plan is the plan the model's run is about.
func (s modelState) plan() schedPlan {
	ids := make([]string, 0, len(s.Status))
	for id := range s.Status {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return schedPlan{IDs: ids, Deps: s.Deps, Overlaps: s.Overlaps, Width: s.Width}
}

// loadModelRuns reads the runs of one variant ("reference" for the design).
func loadModelRuns(t *testing.T, variant string) []modelRun {
	t.Helper()
	path := filepath.Join(moduleDir, "verify", "wave-scheduler", "model", "runs.jsonl")
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []modelRun
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<22)
	for sc.Scan() {
		var r modelRun
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if r.Variant == variant {
			out = append(out, r)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if len(out) == 0 {
		t.Fatalf("%s has no run of %q", path, variant)
	}
	return out
}

// schedVariant is what agent-exec asks this run to check (interface
// verify-result). The scheduler exists, so "implementation" and "reference"
// are the same thing here. full is false in a plain go test, which looks at a
// few cases only.
func schedVariant() (variant string, full bool) {
	variant = os.Getenv("ORCHESTRA_VERIFY_VARIANT")
	if variant == "" || variant == "implementation" {
		variant = "reference"
	}
	return variant, os.Getenv("ORCHESTRA_VERIFY") != ""
}

// schedRecord hands the results to agent-exec, when it asked for them.
func schedRecord(t *testing.T, rs ...verify.Record) {
	t.Helper()
	for _, r := range rs {
		if err := verify.AppendRecord(os.Getenv("ORCHESTRA_VERIFY_OUT"), r); err != nil {
			t.Fatal(err)
		}
	}
}
