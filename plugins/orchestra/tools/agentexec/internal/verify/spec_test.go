package verify

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/formal"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/plan"
)

// fakeState is what the fake tool records and how it answers. Tests reset it
// with resetFake before they run.
var fake struct {
	locateErr   error
	env         []string
	locates     int
	checks      []string
	generate    []byte
	generateErr error
	generates   int
	short       bool
}

// fakeTool is a formal tool that answers every obligation as proved, generates
// the runs in fake.generate, and records each call.
type fakeTool struct{}

func (fakeTool) Info() plan.ToolInfo {
	return plan.ToolInfo{ID: "fake", Means: []string{"model-check", "proof"}, Runs: true}
}

func (fakeTool) Version() string { return "0.1.0" }

func (fakeTool) Parts(goos, goarch string) []formal.Part { return nil }

func (fakeTool) Locate(dir string) (formal.Located, error) {
	fake.locates++
	if fake.locateErr != nil {
		return formal.Located{}, fake.locateErr
	}
	return formal.Located{Version: "0.1.0", Env: fake.env}, nil
}

func (fakeTool) Check(ctx context.Context, l formal.Located, j formal.Job) []formal.Result {
	var names []string
	var out []formal.Result
	for _, w := range j.Want {
		names = append(names, w.Obligation)
		out = append(out, formal.Result{Outcome: formal.Proved, Extent: formal.Extent{Domain: "proved"}})
	}
	fake.checks = append(fake.checks, strings.Join(names, ","))
	if fake.short && len(out) > 0 {
		out = out[:1]
	}
	return out
}

func (fakeTool) Generate(ctx context.Context, l formal.Located, j formal.Job) ([]byte, error) {
	fake.generates++
	return fake.generate, fake.generateErr
}

var registerFakeOnce sync.Once

// resetFake registers the fake tool once per test binary and sets its state back
// to answering normally.
func resetFake(t *testing.T) {
	t.Helper()
	registerFakeOnce.Do(func() { formal.Register(fakeTool{}) })
	fake.locateErr = nil
	fake.env = nil
	fake.locates = 0
	fake.checks = nil
	fake.generate = nil
	fake.generateErr = nil
	fake.generates = 0
	fake.short = false
}

// shq quotes s for /bin/sh.
func shq(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// rec is a shell statement that appends one record line to the record file.
func rec(line string) string {
	return `printf '%s\n' ` + shq(line) + ` >> "$ORCHESTRA_VERIFY_OUT"`
}

// judgePlan has the properties of the given names, each established by the
// means through check c.
func judgePlan(means string, props ...string) *plan.Plan {
	p := &plan.Plan{}
	for _, id := range props {
		p.Properties = append(p.Properties, plan.Property{ID: id, Requirement: "R1", By: []plan.Evidence{{Means: means, Check: "c"}}})
	}
	return p
}

// fullCheck is a check of the fake tool and command: the claim neverTwo on P1,
// with broken variants skipOwner and dupOwner and reach class two.
func fullCheck(run string) plan.SpecCheck {
	return plan.SpecCheck{
		ID: "c", Run: run, Tool: "fake", TimeoutSeconds: 10,
		Claims: []plan.Claim{{Property: "P1", Name: "neverTwo"}},
		Broken: []string{"skipOwner", "dupOwner"},
		Reach:  []string{"two"},
	}
}

// byObligation returns the result of the obligation, failing the test when none has it.
func byObligation(t *testing.T, rs []formal.Result, obligation string) formal.Result {
	t.Helper()
	for _, r := range rs {
		if r.Obligation == obligation {
			return r
		}
	}
	t.Fatalf("no result for %s in %d results", obligation, len(rs))
	return formal.Result{}
}

// countLines counts the lines of the log that equal s.
func countLines(t *testing.T, path, s string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	n := 0
	for _, line := range strings.Split(string(data), "\n") {
		if line == s {
			n++
		}
	}
	return n
}

// passing is a passing result of the obligation and property, as an earlier run left it.
func passing(obligation, property string) formal.Result {
	return formal.Result{Obligation: obligation, Property: property, Outcome: formal.NoCounterexample, Seconds: 7.5, Extent: formal.Extent{Domain: "generated cases", Classes: map[string]int{}}}
}

func TestSpecFullyPassedRunsNothing(t *testing.T) {
	resetFake(t)
	dir := t.TempDir()
	marker := filepath.Join(dir, "marker")
	p := judgePlan("judge", "P1")
	c := fullCheck("touch " + shq(marker))
	fake.locateErr = &formal.Missing{Tool: "fake", Version: "0.1.0", Why: "not installed"}
	var passed []formal.Result
	for _, w := range plan.Wants(p, c) {
		r := passing(w.Obligation, w.Property)
		r.Means = w.Means
		passed = append(passed, r)
	}
	got, err := Spec(dir, p, c, passed)
	if err != nil {
		t.Fatalf("Spec error %v; a fully passed check must not need its tool", err)
	}
	if len(got) != len(passed) {
		t.Fatalf("got %d results, want %d", len(got), len(passed))
	}
	for i := range got {
		if got[i].Outcome != passed[i].Outcome || got[i].Seconds != passed[i].Seconds {
			t.Errorf("result %d changed: %+v", i, got[i])
		}
	}
	if fake.locates != 0 || len(fake.checks) != 0 {
		t.Errorf("located %d times and called Check %d times", fake.locates, len(fake.checks))
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("the command ran for a fully passed check")
	}
}

func TestSpecMissingToolRunsNothing(t *testing.T) {
	resetFake(t)
	dir := t.TempDir()
	marker := filepath.Join(dir, "marker")
	p := judgePlan("judge", "P1")
	c := fullCheck("touch " + shq(marker))
	fake.locateErr = &formal.Missing{Tool: "fake", Version: "0.1.0", Why: "not installed", Install: "agent-exec tools install fake", Bytes: 274e6}
	got, err := Spec(dir, p, c, nil)
	var m *formal.Missing
	if !errors.As(err, &m) {
		t.Fatalf("error %v; want a *formal.Missing", err)
	}
	if got != nil {
		t.Errorf("got results %+v; want none", got)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("the command ran although the tool is missing")
	}
	if len(fake.checks) != 0 || fake.generates != 0 {
		t.Errorf("tool was asked to check or generate: %v, %d", fake.checks, fake.generates)
	}
}

func TestSpecPassedMatchesObligationAndProperty(t *testing.T) {
	resetFake(t)
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	p := judgePlan("judge", "P1", "P2")
	run := `echo "$ORCHESTRA_VERIFY_VARIANT" >> ` + shq(log) + `; ` +
		rec(`{"property":"P1","outcome":"no-counterexample","cases":3}`) + `; ` +
		rec(`{"property":"P2","outcome":"no-counterexample","cases":3}`)
	c := plan.SpecCheck{ID: "c", Run: run, Tool: "fake", TimeoutSeconds: 10}
	passed := []formal.Result{passing("reference", "P1")}
	got, err := Spec(dir, p, c, passed)
	if err != nil {
		t.Fatal(err)
	}
	if n := countLines(t, log, "reference"); n != 1 {
		t.Errorf("reference ran %d times, want 1", n)
	}
	if r := byObligation(t, got, "reference"); r.Property == "P1" {
		if r.Seconds != 7.5 || r.Outcome != formal.NoCounterexample {
			t.Errorf("passed P1 reference changed: %+v", r)
		}
	}
	for _, r := range got {
		if r.Obligation == "reference" && r.Property == "P2" && r.Outcome != formal.NoCounterexample {
			t.Errorf("P2 reference judged %q; want its own run's record", r.Outcome)
		}
	}
	if len(fake.checks) != 1 || fake.checks[0] != "sound" {
		t.Errorf("tool checks %v; want one call for sound", fake.checks)
	}
}

func TestSpecReachCountedFromReferenceRunOnce(t *testing.T) {
	resetFake(t)
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	p := judgePlan("judge", "P1")
	run := `echo "$ORCHESTRA_VERIFY_VARIANT" >> ` + shq(log) + `; ` +
		`case "$ORCHESTRA_VERIFY_VARIANT" in ` +
		`reference) ` + rec(`{"property":"P1","outcome":"no-counterexample","cases":4,"classes":{"two":3}}`) + `; exit 0 ;; ` +
		`skipOwner) ` + rec(`{"property":"P1","outcome":"refuted","cases":1,"classes":{"two":9},"counterexample":"x"}`) + `; exit 1 ;; ` +
		`esac`
	c := plan.SpecCheck{ID: "c", Run: run, Tool: "fake", TimeoutSeconds: 10, Broken: []string{"skipOwner"}, Reach: []string{"two"}}
	// The reference is passed, but the reach class is not, so the reference runs again, once.
	passed := []formal.Result{passing("sound", ""), passing("reference", "P1")}
	got, err := Spec(dir, p, c, passed)
	if err != nil {
		t.Fatal(err)
	}
	if n := countLines(t, log, "reference"); n != 1 {
		t.Errorf("reference ran %d times, want 1", n)
	}
	reach := byObligation(t, got, "reach:two")
	if reach.Outcome != formal.Unreached || reach.Extent.Size != 3 {
		t.Errorf("reach %q size %d; the broken variant's nine must not count", reach.Outcome, reach.Extent.Size)
	}
	if killed := byObligation(t, got, "broken:skipOwner"); killed.Outcome != formal.Killed {
		t.Errorf("broken variant %q; want killed", killed.Outcome)
	}
}

func TestSpecRedReferenceDoesNotStopBroken(t *testing.T) {
	resetFake(t)
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	// P9 is not a property of the reference, so its records are dropped from the broken runs.
	p := judgePlan("judge", "P1")
	run := `echo "$ORCHESTRA_VERIFY_VARIANT" >> ` + shq(log) + `; ` +
		`case "$ORCHESTRA_VERIFY_VARIANT" in ` +
		`reference) ` + rec(`{"property":"P1","outcome":"refuted","cases":2,"note":"red"}`) + `; exit 1 ;; ` +
		`skipOwner) ` + rec(`{"property":"P9","outcome":"refuted","cases":1,"counterexample":"other"}`) + `; exit 1 ;; ` +
		`dupOwner) ` + rec(`{"property":"P1","outcome":"refuted","cases":1,"counterexample":"two owners"}`) + `; exit 1 ;; ` +
		`esac`
	c := plan.SpecCheck{ID: "c", Run: run, Tool: "fake", TimeoutSeconds: 10, Broken: []string{"skipOwner", "dupOwner"}}
	got, err := Spec(dir, p, c, nil)
	if err != nil {
		t.Fatal(err)
	}
	if r := byObligation(t, got, "reference"); r.Property != "P1" || r.Outcome != formal.Refuted {
		t.Errorf("reference %+v; want refuted", r)
	}
	if n := countLines(t, log, "dupOwner"); n != 1 {
		t.Errorf("broken variant dupOwner ran %d times after a red reference, want 1", n)
	}
	// The failure of P9 is not a counterexample for P1's properties: nothing kills skipOwner.
	if r := byObligation(t, got, "broken:skipOwner"); r.Outcome != formal.Survived {
		t.Errorf("skipOwner %q; a record of another property must be dropped, so it survives", r.Outcome)
	}
	if r := byObligation(t, got, "broken:dupOwner"); r.Outcome != formal.Killed || r.Counterexample != "two owners" {
		t.Errorf("dupOwner %q with %v; want killed by its counterexample", r.Outcome, r.Counterexample)
	}
}

func TestSpecCheckWithToolAndRunEnvAndOneToolCall(t *testing.T) {
	resetFake(t)
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	fake.env = []string{"FAKE_TOOL=on"}
	p := judgePlan("judge", "P1")
	run := `echo "$FAKE_TOOL:$ORCHESTRA_VERIFY_VARIANT" >> ` + shq(log) + `; ` +
		rec(`{"property":"P1","outcome":"no-counterexample","cases":2}`)
	c := plan.SpecCheck{ID: "c", Run: run, Tool: "fake", TimeoutSeconds: 10, Claims: []plan.Claim{{Property: "P1", Name: "neverTwo"}}}
	got, err := Spec(dir, p, c, nil)
	if err != nil {
		t.Fatal(err)
	}
	if n := countLines(t, log, "on:reference"); n != 1 {
		t.Errorf("command did not see the tool's environment: log has %d on:reference lines", n)
	}
	if len(fake.checks) != 1 || fake.checks[0] != "claim:neverTwo,sound" {
		t.Errorf("tool checks %v; want one call with the claim and sound", fake.checks)
	}
	if r := byObligation(t, got, "reference"); r.Outcome != formal.NoCounterexample {
		t.Errorf("reference %q; want no-counterexample", r.Outcome)
	}
}

func TestSpecRunsFileReplacedAndJudged(t *testing.T) {
	cases := []struct {
		name    string
		data    string
		outcome string
		size    int
		note    string
	}{
		{"holds with a reference line", "{\"variant\":\"reference\",\"a\":1}\n\n{\"variant\":\"other\"}\n", formal.Holds, 2, ""},
		{"refuted without a reference line", "{\"variant\":\"other\"}\n", formal.Refuted, 1, "the generated runs hold no run of the design"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resetFake(t)
			dir := t.TempDir()
			runs := filepath.Join(dir, "runs", "c.jsonl")
			if err := os.MkdirAll(filepath.Dir(runs), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(runs, []byte("old\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			fake.generate = []byte(tc.data)
			p := &plan.Plan{Properties: []plan.Property{{ID: "P1", Requirement: "R1", By: []plan.Evidence{{Means: "model-check", Check: "c"}}}}}
			c := plan.SpecCheck{ID: "c", Tool: "fake", TimeoutSeconds: 10, Runs: &plan.Runs{File: "runs/c.jsonl", Count: 1, Steps: 1}}
			got, err := Spec(dir, p, c, nil)
			if err != nil {
				t.Fatal(err)
			}
			data, _ := os.ReadFile(runs)
			if string(data) != tc.data {
				t.Errorf("runs file holds %q; the generated runs must replace it", data)
			}
			r := byObligation(t, got, "runs")
			if r.Outcome != tc.outcome || r.Extent.Size != tc.size || r.Note != tc.note || r.Extent.Classes == nil {
				t.Errorf("runs %+v; want %s size %d note %q", r, tc.outcome, tc.size, tc.note)
			}
		})
	}
}

func TestMissingToolsOneCommandPerInstall(t *testing.T) {
	resetFake(t)
	fake.locateErr = &formal.Missing{Tool: "fake", Version: "0.1.0", Why: "not installed", Install: "agent-exec tools install fake", Bytes: 274e6}
	p := &plan.Plan{SpecChecks: []plan.SpecCheck{
		{ID: "a", Tool: "fake"},
		{ID: "b", Tool: "fake"},
		{ID: "x", Tool: "nope"},
		{ID: "y"},
	}}
	install, reasons := MissingTools(t.TempDir(), p, nil)
	if len(install) != 1 || len(reasons) != len(install) {
		t.Fatalf("install %v, reasons %v; want one command with one reason", install, reasons)
	}
	if install[0] != "agent-exec tools install fake" {
		t.Errorf("install %q", install[0])
	}
	want := "spec check a needs fake 0.1.0, which is not ready: not installed (274 MB to download)"
	if reasons[0] != want {
		t.Errorf("reason %q; want %q", reasons[0], want)
	}
}

func TestImplementationNotRunWithoutToolRunsNothing(t *testing.T) {
	resetFake(t)
	dir := t.TempDir()
	marker := filepath.Join(dir, "marker")
	p := judgePlan("replay", "P1")
	c := plan.SpecCheck{ID: "c", Run: "touch " + shq(marker), Tool: "nope"}
	got := Implementation(dir, p, c)
	if len(got) != 1 || got[0].Outcome != formal.NotRun {
		t.Fatalf("got %+v; want one not-run result", got)
	}
	if want := "nope  is not ready: agent-exec does not know this tool"; got[0].Note != want {
		t.Errorf("note %q; want %q", got[0].Note, want)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("the command ran although the tool is unknown")
	}
}

func TestImplementationRunsCommandWithoutToolCalls(t *testing.T) {
	resetFake(t)
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	p := judgePlan("replay", "P1")
	run := `echo "$ORCHESTRA_VERIFY:$ORCHESTRA_VERIFY_VARIANT" >> ` + shq(log) + `; ` +
		rec(`{"property":"P1","outcome":"no-counterexample","cases":2}`)
	c := plan.SpecCheck{ID: "c", Run: run, Tool: "fake", TimeoutSeconds: 10}
	got := Implementation(dir, p, c)
	if len(got) != 1 || got[0].Outcome != formal.NoCounterexample {
		t.Fatalf("got %+v; want no-counterexample", got)
	}
	if n := countLines(t, log, "impl:implementation"); n != 1 {
		t.Errorf("implementation run not logged: %d lines", n)
	}
	if len(fake.checks) != 0 || fake.generates != 0 {
		t.Errorf("tool was called: checks %v, generates %d", fake.checks, fake.generates)
	}
}
