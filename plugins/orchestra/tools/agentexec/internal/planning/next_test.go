package planning

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/config"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/plan"
)

var nextNow = time.Unix(1_800_000_000, 0)

func nextTestConfig(concurrent int) *config.Resolved {
	tier := func(model, effort string) map[string]any { return map[string]any{"model": model, "effort": effort} }
	return &config.Resolved{Values: map[string]any{
		"tiers": map[string]any{"planner": tier("opus", "xhigh")},
		"planning": map[string]any{
			"redo":               tier("opus", "max"),
			"writer":             tier("sonnet", "medium"),
			"writers_concurrent": int64(concurrent),
			"review":             true,
			"redo_when": map[string]any{
				"structural_findings": int64(1),
				"deep_packages":       int64(3),
				"interface_users":     int64(5),
			},
		},
	}}
}

// nextPkg is one skeleton package the tests build. A nil interfaces list is
// ["i"], a nil files list is [id+".go"]. A bare package has neither properties
// nor existing_checks.
type nextPkg struct {
	id, cls    string
	interfaces []string
	files      []string
	dependsOn  []string
	properties []string
	bare       bool
}

// nextGroup is n packages of one class named prefix1..prefixn.
func nextGroup(prefix, cls string, n int, interfaces []string) []nextPkg {
	pkgs := make([]nextPkg, 0, n)
	for i := 1; i <= n; i++ {
		pkgs = append(pkgs, nextPkg{id: fmt.Sprintf("%s%d", prefix, i), cls: cls, interfaces: interfaces})
	}
	return pkgs
}

// nextPlanOf writes interface i (i.txt) and a skeleton of pkgs, and returns
// the plan path.
func nextPlanOf(t *testing.T, pkgs ...nextPkg) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "specs"), 0o755); err != nil {
		t.Fatal(err)
	}
	nextWrite(t, filepath.Join(dir, "i.txt"), "func I() int")
	entries := make([]map[string]any, 0, len(pkgs))
	for _, p := range pkgs {
		ifaces, files, deps := p.interfaces, p.files, p.dependsOn
		if ifaces == nil {
			ifaces = []string{"i"}
		}
		if files == nil {
			files = []string{p.id + ".go"}
		}
		if deps == nil {
			deps = []string{}
		}
		entry := map[string]any{
			"id": p.id, "spec": "specs/" + p.id + ".md", "cls": p.cls, "brief": "b", "risks": []string{},
			"depends_on": deps, "est_seconds": 60, "files_owned": files,
			"verification": "go test ./" + p.id + "/...", "interfaces": ifaces,
		}
		switch {
		case p.properties != nil:
			entry["properties"] = p.properties
		case !p.bare:
			entry["existing_checks"] = "the repo's tests are enough"
		}
		entries = append(entries, entry)
	}
	data, err := json.Marshal(map[string]any{
		"interfaces": []map[string]string{{"id": "i", "path": "i.txt"}},
		"packages":   entries,
	})
	if err != nil {
		t.Fatal(err)
	}
	planPath := filepath.Join(dir, "plan.json")
	nextWrite(t, planPath, string(data))
	return planPath
}

// nextTestPlan is nextPlanOf with one light package per id, all using interface i.
func nextTestPlan(t *testing.T, ids ...string) string {
	t.Helper()
	pkgs := make([]nextPkg, 0, len(ids))
	for _, id := range ids {
		pkgs = append(pkgs, nextPkg{id: id, cls: "light"})
	}
	return nextPlanOf(t, pkgs...)
}

// nextReviewed saves a state whose round-1 skeleton was reviewed with decision.
func nextReviewed(t *testing.T, planPath string, round int, decision string) {
	t.Helper()
	st, err := Load(planPath)
	if err != nil {
		t.Fatal(err)
	}
	st.Round, st.Model, st.Effort, st.SkeletonSteps = round, "opus", "xhigh", 1
	st.Review = &Review{Round: round, Status: "done", Decision: decision, Reasons: []string{"too many deep packages"}, Resolved: true}
	if err := Save(planPath, st); err != nil {
		t.Fatal(err)
	}
}

func nextWrite(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func nextSpec(t *testing.T, planPath, id string) {
	t.Helper()
	nextWrite(t, filepath.Join(filepath.Dir(planPath), "specs", id+".md"), "# "+id+"\n\nfunc I() int\n")
}

func nextRun(t *testing.T, cfg *config.Resolved, planPath string, in NextInput, now time.Time) (Step, State) {
	t.Helper()
	step, st, err := Next(cfg, planPath, in, now)
	if err != nil {
		t.Fatalf("Next: %v", err)
	}
	return step, st
}

func nextWriterIDs(step Step) []string {
	ids := []string{}
	for _, w := range step.Writers {
		ids = append(ids, w.ID)
	}
	return ids
}

// nextWriterPackages is each writer's package ids, in writer order.
func nextWriterPackages(step Step) [][]string {
	var out [][]string
	for _, w := range step.Writers {
		out = append(out, w.Packages)
	}
	return out
}

// nextRecordEqual reports whether two records agree on every field, Writer included.
func nextRecordEqual(a, b SpecRecord) bool {
	return a.Hash == b.Hash && a.Attempts == b.Attempts && a.InFlight == b.InFlight && a.IssuedAt == b.IssuedAt &&
		reflect.DeepEqual(a.Writer, b.Writer)
}

// nextReachIntegration issues the spec writers, writes every spec clean and
// returns the first step after the writers came back, which is the integrator
// for a plan with several writers.
func nextReachIntegration(t *testing.T, cfg *config.Resolved, planPath string) Step {
	t.Helper()
	first, _ := nextRun(t, cfg, planPath, NextInput{}, nextNow)
	if first.Step != "specs" {
		t.Fatalf("first call = %s, want specs", first.Step)
	}
	for _, w := range first.Writers {
		for _, id := range w.Packages {
			nextSpec(t, planPath, id)
		}
	}
	step, _ := nextRun(t, cfg, planPath, NextInput{Returned: nextWriterIDs(first)}, nextNow.Add(time.Minute))
	return step
}

func TestNextBareCallReissuesInFlightWriters(t *testing.T) {
	cfg := nextTestConfig(8)
	planPath := nextTestPlan(t, "a", "b")
	nextReviewed(t, planPath, 1, "accept")

	first, st := nextRun(t, cfg, planPath, NextInput{}, nextNow)
	if first.Step != "specs" || len(first.Writers) != 1 || !slices.Equal(first.Writers[0].Packages, []string{"a", "b"}) {
		t.Fatalf("first call = %s %v, want one specs writer [a b]", first.Step, nextWriterPackages(first))
	}
	if w := first.Writers[0]; w.Model != "sonnet" || w.Effort != "medium" {
		t.Errorf("writer at %s/%s, want sonnet/medium", w.Model, w.Effort)
	}
	before := st.Specs

	step, st := nextRun(t, cfg, planPath, NextInput{}, nextNow.Add(time.Minute))
	if step.Step != "specs" || !reflect.DeepEqual(step.Writers, first.Writers) {
		t.Fatalf("second call = %s %+v, want specs identical to the first", step.Step, step.Writers)
	}
	for _, id := range []string{"a", "b"} {
		if !nextRecordEqual(before[id], st.Specs[id]) {
			t.Errorf("record %s changed by a re-issue: %+v -> %+v", id, before[id], st.Specs[id])
		}
	}

	step, st = nextRun(t, cfg, planPath, NextInput{}, nextNow.Add(WriterTimeout+time.Second))
	if step.Step != "specs" || !slices.Equal(nextWriterIDs(step), []string{"a"}) {
		t.Fatalf("after WriterTimeout = %s %v, want specs [a]", step.Step, nextWriterIDs(step))
	}
	if st.Specs["a"].Attempts != 2 || st.Specs["b"].Attempts != 2 {
		t.Errorf("attempts after timeout = %d and %d, want 2 for both", st.Specs["a"].Attempts, st.Specs["b"].Attempts)
	}
}

func TestNextReissuedWriterKeepsFixLines(t *testing.T) {
	cfg := nextTestConfig(8)
	planPath := nextTestPlan(t, "a", "b")
	nextReviewed(t, planPath, 1, "accept")
	nextRun(t, cfg, planPath, NextInput{}, nextNow)
	nextSpec(t, planPath, "a")
	nextSpec(t, planPath, "b")
	if step, _ := nextRun(t, cfg, planPath, NextInput{Returned: []string{"a"}}, nextNow.Add(time.Minute)); step.Step != "done" {
		t.Fatalf("all specs written = %s %v, want done", step.Step, step.Reasons)
	}

	nextWrite(t, filepath.Join(filepath.Dir(planPath), "i.txt"), "func J() int")
	for _, id := range []string{"a", "b"} {
		nextWrite(t, filepath.Join(filepath.Dir(planPath), "specs", id+".md"), "func J() int\n")
	}
	first, _ := nextRun(t, cfg, planPath, NextInput{}, nextNow.Add(2*time.Minute))
	if first.Step != "specs" || !slices.Equal(nextWriterIDs(first), []string{"a"}) {
		t.Fatalf("after interface change = %s %v, want specs [a]", first.Step, nextWriterIDs(first))
	}

	again, st := nextRun(t, cfg, planPath, NextInput{}, nextNow.Add(3*time.Minute))
	if !reflect.DeepEqual(again.Writers, first.Writers) {
		t.Fatalf("re-issued writers = %+v, want the first issue %+v", again.Writers, first.Writers)
	}
	for _, w := range again.Writers {
		if n := strings.Count(w.Prompt, "\nFix: "); n != 2 {
			t.Errorf("re-issued %s prompt has %d Fix lines, want 1 per package (2)", w.ID, n)
		}
	}
	if st.Specs["a"].Attempts != 1 {
		t.Errorf("attempts after re-issue = %d, want 1", st.Specs["a"].Attempts)
	}
}

func TestNextBundlesSplitByCapacity(t *testing.T) {
	cases := map[string]struct {
		pkgs []nextPkg
		want [][]string
	}{
		"ten standard packages": {
			pkgs: []nextPkg{{id: "a", cls: "standard"}, {id: "b", cls: "standard"}, {id: "c", cls: "standard"},
				{id: "d", cls: "standard"}, {id: "e", cls: "standard"}, {id: "f", cls: "standard"}, {id: "g", cls: "standard"},
				{id: "h", cls: "standard"}, {id: "i", cls: "standard"}, {id: "j", cls: "standard"}},
			want: [][]string{{"a", "b", "c", "d"}, {"e", "f", "g", "h"}, {"i", "j"}},
		},
		"two deep and one standard": {
			pkgs: []nextPkg{{id: "d1", cls: "deep"}, {id: "d2", cls: "deep"}, {id: "s", cls: "standard"}},
			want: [][]string{{"d1", "d2"}, {"s"}},
		},
		"one deep and three standard": {
			pkgs: []nextPkg{{id: "d", cls: "deep"}, {id: "s1", cls: "standard"}, {id: "s2", cls: "standard"}, {id: "s3", cls: "standard"}},
			want: [][]string{{"d", "s1", "s2"}, {"s3"}},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			planPath := nextPlanOf(t, tc.pkgs...)
			nextReviewed(t, planPath, 1, "accept")
			step, _ := nextRun(t, nextTestConfig(8), planPath, NextInput{}, nextNow)
			if !reflect.DeepEqual(nextWriterPackages(step), tc.want) {
				t.Fatalf("writers = %v, want %v", nextWriterPackages(step), tc.want)
			}
		})
	}
}

func TestNextBundleAffinityBeatsPlanOrder(t *testing.T) {
	// a and c share the directory x/, so c joins a's bundle ahead of b and d.
	planPath := nextPlanOf(t,
		nextPkg{id: "a", cls: "standard", interfaces: []string{}, files: []string{"x/a.go"}},
		nextPkg{id: "b", cls: "standard", interfaces: []string{}, files: []string{"y/b.go"}},
		nextPkg{id: "c", cls: "standard", interfaces: []string{}, files: []string{"x/c.go"}},
		nextPkg{id: "d", cls: "standard", interfaces: []string{}, files: []string{"z/d.go"}},
	)
	nextReviewed(t, planPath, 1, "accept")
	step, _ := nextRun(t, nextTestConfig(8), planPath, NextInput{}, nextNow)
	if want := [][]string{{"a", "c", "b", "d"}}; !reflect.DeepEqual(nextWriterPackages(step), want) {
		t.Fatalf("writers = %v, want %v", nextWriterPackages(step), want)
	}
}

// Returned and the writer cap both work on bundles: a bundle returns as a
// whole, and a writer that is live takes one slot whatever its size.
func TestNextWritersConcurrentCountsBundles(t *testing.T) {
	planPath := nextTestPlan(t, "a", "b", "c", "d", "e", "f", "g", "h", "i", "j")
	nextReviewed(t, planPath, 1, "accept")
	cfg := nextTestConfig(2)

	first, _ := nextRun(t, cfg, planPath, NextInput{}, nextNow)
	if want := [][]string{{"a", "b", "c", "d"}, {"e", "f", "g", "h"}}; !reflect.DeepEqual(nextWriterPackages(first), want) {
		t.Fatalf("first call writers = %v, want %v under a cap of 2", nextWriterPackages(first), want)
	}
	bare, _ := nextRun(t, cfg, planPath, NextInput{}, nextNow.Add(time.Minute))
	if !reflect.DeepEqual(bare.Writers, first.Writers) {
		t.Fatalf("bare call = %v, want the two writers as first issued", nextWriterPackages(bare))
	}

	// a returns: its bundle is released as a whole, e stays live, so one slot
	// takes the first bundle that needs writing, [a b c d] again.
	step, st := nextRun(t, cfg, planPath, NextInput{Returned: []string{"a"}}, nextNow.Add(2*time.Minute))
	if want := [][]string{{"a", "b", "c", "d"}}; !reflect.DeepEqual(nextWriterPackages(step), want) {
		t.Fatalf("after a returned = %s %v, want specs %v", step.Step, nextWriterPackages(step), want)
	}
	for _, id := range []string{"b", "c", "d"} {
		if st.Specs[id].Attempts != 2 {
			t.Errorf("released package %s attempts = %d, want 2", id, st.Specs[id].Attempts)
		}
	}
	if _, ok := st.Specs["i"]; ok {
		t.Errorf("package i got a record although its bundle is past the cap")
	}
}

func TestNextReturnedCallWaitsForOthersInFlight(t *testing.T) {
	cfg := nextTestConfig(8)
	planPath := nextPlanOf(t, nextGroup("d", "deep", 3, nil)...)
	nextReviewed(t, planPath, 1, "accept")
	nextRun(t, cfg, planPath, NextInput{}, nextNow)
	// d1 and d2 share a writer; d3 has its own.
	nextSpec(t, planPath, "d1")
	nextSpec(t, planPath, "d2")

	step, _ := nextRun(t, cfg, planPath, NextInput{Returned: []string{"d1"}}, nextNow.Add(time.Minute))
	if step.Step != "wait" || len(step.Writers) != 0 ||
		!slices.Equal(step.Reasons, []string{"1 spec writers still running: d3"}) {
		t.Fatalf("returned d1 = %s %v %v, want wait on d3", step.Step, nextWriterIDs(step), step.Reasons)
	}
}

func TestNextBareCallWithEscalationReissuesWriters(t *testing.T) {
	cfg := nextTestConfig(8)
	planPath := nextPlanOf(t, nextGroup("d", "deep", 3, nil)...)
	nextReviewed(t, planPath, 1, "accept")
	first, _ := nextRun(t, cfg, planPath, NextInput{}, nextNow)
	esc := filepath.Join(filepath.Dir(planPath), "specs", "d1.escalate.md")
	nextWrite(t, esc, "split it")

	step, st := nextRun(t, cfg, planPath, NextInput{}, nextNow.Add(time.Minute))
	if step.Step != "specs" || !reflect.DeepEqual(step.Writers, first.Writers) {
		t.Fatalf("bare call with escalation = %s %v, want specs identical to the first", step.Step, nextWriterIDs(step))
	}
	if _, err := os.Stat(esc); err != nil || st.Revisions != 0 {
		t.Fatalf("escalation file present %v, revisions %d; want it kept and no revision", err == nil, st.Revisions)
	}

	step, _ = nextRun(t, cfg, planPath, NextInput{Returned: []string{"d1"}}, nextNow.Add(2*time.Minute))
	if step.Step != "wait" || !slices.Equal(step.Reasons, []string{"waiting for 1 spec writers before revising for escalations"}) {
		t.Fatalf("returned d1 = %s %v, want wait for escalations", step.Step, step.Reasons)
	}

	stem := strings.TrimSuffix(filepath.Join(filepath.Dir(planPath), "specs", "d1.md"), ".md")
	step, _ = nextRun(t, cfg, planPath, NextInput{Returned: []string{"d3"}}, nextNow.Add(3*time.Minute))
	renamed := stem + ".escalated-1.md"
	if step.Step != "skeleton" || !slices.Equal(step.Reasons, []string{"d1: " + renamed}) {
		t.Fatalf("returned d3 = %s %v, want skeleton [d1: %s]", step.Step, step.Reasons, renamed)
	}
}

// A package whose spec fails lint after its bundle returned is written again
// alone, with its own Fix line.
func TestNextFailingPackageReissuedAloneWithItsFix(t *testing.T) {
	cfg := nextTestConfig(8)
	planPath := nextTestPlan(t, "a", "b")
	nextReviewed(t, planPath, 1, "accept")
	nextRun(t, cfg, planPath, NextInput{}, nextNow)
	nextSpec(t, planPath, "a")
	nextWrite(t, filepath.Join(filepath.Dir(planPath), "specs", "b.md"), "nothing here\n")

	step, st := nextRun(t, cfg, planPath, NextInput{Returned: []string{"a"}}, nextNow.Add(time.Minute))
	if step.Step != "specs" || !reflect.DeepEqual(nextWriterPackages(step), [][]string{{"b"}}) {
		t.Fatalf("after the bundle returned = %s %v, want specs [b] alone", step.Step, nextWriterPackages(step))
	}
	if n := strings.Count(step.Writers[0].Prompt, "\nFix: "); n != 1 {
		t.Errorf("writer prompt has %d Fix lines, want 1", n)
	}
	if st.Specs["b"].Attempts != 2 {
		t.Errorf("attempts of b = %d, want 2", st.Specs["b"].Attempts)
	}
}

func TestNextLegacyInFlightWriterRebuiltWithoutFix(t *testing.T) {
	cfg := nextTestConfig(8)
	planPath := nextTestPlan(t, "a", "b")
	nextReviewed(t, planPath, 1, "accept")
	st, err := Load(planPath)
	if err != nil {
		t.Fatal(err)
	}
	issued := nextNow.Unix()
	st.Specs["b"] = SpecRecord{Hash: "x", Attempts: 1, InFlight: true, IssuedAt: issued}
	if err := Save(planPath, st); err != nil {
		t.Fatal(err)
	}

	step, st := nextRun(t, cfg, planPath, NextInput{}, nextNow.Add(time.Minute))
	if step.Step != "specs" || !slices.Equal(nextWriterIDs(step), []string{"b", "a"}) {
		t.Fatalf("bare call = %s %v, want specs [b a]", step.Step, nextWriterIDs(step))
	}
	specB := filepath.Join(filepath.Dir(planPath), "specs", "b.md")
	want := Writer{
		ID: "b", Packages: []string{"b"}, Model: "sonnet", Effort: "medium", Specs: []string{specB}, Description: "spec b",
		Prompt: "Plan: " + planPath + "\nPackage: b\nSpec: " + specB,
	}
	if !reflect.DeepEqual(step.Writers[0], want) {
		t.Errorf("rebuilt writer = %+v, want %+v", step.Writers[0], want)
	}
	rec := st.Specs["b"]
	if rec.Writer == nil || !reflect.DeepEqual(*rec.Writer, want) || rec.Attempts != 1 || rec.IssuedAt != issued || !rec.InFlight {
		t.Errorf("legacy record after re-issue = %+v, want unchanged with the rebuilt writer stored", rec)
	}
}

func TestNextStaleHashInvalidatesSpec(t *testing.T) {
	cfg := nextTestConfig(8)
	planPath := nextTestPlan(t, "a", "b")
	nextReviewed(t, planPath, 1, "accept")
	nextRun(t, cfg, planPath, NextInput{}, nextNow)
	nextSpec(t, planPath, "a")
	nextSpec(t, planPath, "b")

	step, _ := nextRun(t, cfg, planPath, NextInput{Returned: []string{"a"}}, nextNow.Add(time.Minute))
	if step.Step != "done" {
		t.Fatalf("all specs written = %s %v, want done", step.Step, step.Reasons)
	}

	// A changed interface file invalidates its users even though each spec
	// already pastes the new text verbatim.
	nextWrite(t, filepath.Join(filepath.Dir(planPath), "i.txt"), "func J() int")
	for _, id := range []string{"a", "b"} {
		nextWrite(t, filepath.Join(filepath.Dir(planPath), "specs", id+".md"), "func J() int\n")
	}
	step, st := nextRun(t, cfg, planPath, NextInput{}, nextNow.Add(2*time.Minute))
	if step.Step != "specs" || !slices.Equal(nextWriterIDs(step), []string{"a"}) {
		t.Fatalf("after interface change = %s %v, want specs [a]", step.Step, nextWriterIDs(step))
	}
	if !strings.Contains(step.Writers[0].Prompt, "\nFix: the package changed since its spec was written") {
		t.Errorf("prompt %q lacks the changed-package reason", step.Writers[0].Prompt)
	}
	if st.Specs["a"].Attempts != 1 {
		t.Errorf("attempts after hash change = %d, want restart at 1", st.Specs["a"].Attempts)
	}
}

func TestNextRedoOnlyFromRoundOne(t *testing.T) {
	cfg := nextTestConfig(8)
	planPath := nextTestPlan(t, "a")
	nextReviewed(t, planPath, 1, "redo")

	step, _ := nextRun(t, cfg, planPath, NextInput{}, nextNow)
	if step.Step != "skeleton" || step.Round != 2 || step.Model != "opus" || step.Effort != "max" {
		t.Fatalf("round-1 redo = %+v, want skeleton round 2 at opus/max", step)
	}
	if !slices.Equal(step.Reasons, []string{"too many deep packages"}) {
		t.Errorf("redo reasons = %v, want the review's", step.Reasons)
	}

	nextReviewed(t, planPath, 2, "redo")
	step, _ = nextRun(t, cfg, planPath, NextInput{}, nextNow)
	if step.Step != "specs" {
		t.Fatalf("round-2 redo decision = %s round %d, want specs (no second redo)", step.Step, step.Round)
	}
}

func TestNextEscalationsRenamedAndCapped(t *testing.T) {
	cfg := nextTestConfig(8)
	planPath := nextTestPlan(t, "a")
	nextReviewed(t, planPath, 1, "accept")
	esc := filepath.Join(filepath.Dir(planPath), "specs", "a.escalate.md")

	for rev := 1; rev <= MaxRevisions; rev++ {
		nextWrite(t, esc, "split it")
		step, st := nextRun(t, cfg, planPath, NextInput{Returned: []string{"a"}}, nextNow)
		renamed := filepath.Join(filepath.Dir(planPath), "specs", fmt.Sprintf("a.escalated-%d.md", rev))
		if step.Step != "skeleton" || !slices.Equal(step.Reasons, []string{"a: " + renamed}) || st.Revisions != rev {
			t.Fatalf("revision %d = %s %v (revisions %d), want skeleton [a: %s]", rev, step.Step, step.Reasons, st.Revisions, renamed)
		}
		step, _ = nextRun(t, cfg, planPath, NextInput{}, nextNow)
		if step.Step != "specs" {
			t.Fatalf("after revision %d = %s %v, want specs (escalation not re-processed)", rev, step.Step, step.Reasons)
		}
	}

	nextWrite(t, esc, "split it")
	step, _ := nextRun(t, cfg, planPath, NextInput{Returned: []string{"a"}}, nextNow)
	if step.Step != "stuck" || !slices.Equal(step.Reasons, []string{"a: escalated again: " + esc}) {
		t.Fatalf("past MaxRevisions = %s %v, want stuck", step.Step, step.Reasons)
	}
}

func TestNextAnswersResetCurrentReview(t *testing.T) {
	cfg := nextTestConfig(8)
	planPath := nextTestPlan(t, "a")
	nextReviewed(t, planPath, 1, "accept")

	step, st := nextRun(t, cfg, planPath, NextInput{Answers: "answers.md"}, nextNow)
	if step.Step != "skeleton" || st.Review != nil {
		t.Fatalf("with answers = %s, review %+v; want skeleton and no review", step.Step, st.Review)
	}
	wantAbs, err := filepath.Abs("answers.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(step.Note, "The user answered your open questions in "+wantAbs+";") {
		t.Errorf("answers note = %q", step.Note)
	}

	step, _ = nextRun(t, cfg, planPath, NextInput{}, nextNow)
	if step.Step != "skeleton" || !slices.Equal(step.Reasons, []string{"the round-1 skeleton has not been reviewed"}) {
		t.Fatalf("after answers = %s %v, want skeleton awaiting review", step.Step, step.Reasons)
	}
}

func TestNextContinueSkeletonStopsAtMax(t *testing.T) {
	cfg := nextTestConfig(8)
	planPath := filepath.Join(t.TempDir(), "plan.json")

	for i := 1; i <= MaxSkeletonSteps; i++ {
		step, st := nextRun(t, cfg, planPath, NextInput{}, nextNow)
		if step.Step != "skeleton" || st.SkeletonSteps != i {
			t.Fatalf("call %d = %s (steps %d), want skeleton", i, step.Step, st.SkeletonSteps)
		}
	}
	step, _ := nextRun(t, cfg, planPath, NextInput{}, nextNow)
	if step.Step != "stuck" || len(step.Reasons) != 1 ||
		!strings.HasPrefix(step.Reasons[0], fmt.Sprintf("the round-1 skeleton is still unfinished after %d planner runs: ", MaxSkeletonSteps)) {
		t.Fatalf("past MaxSkeletonSteps = %s %v, want stuck", step.Step, step.Reasons)
	}
}

// One writer that wrote every spec leaves nothing to reconcile.
func TestNextIntegrationSkippedForSingleWriter(t *testing.T) {
	cfg := nextTestConfig(8)
	planPath := nextTestPlan(t, "a", "b")
	nextReviewed(t, planPath, 1, "accept")
	nextRun(t, cfg, planPath, NextInput{}, nextNow)
	nextSpec(t, planPath, "a")
	nextSpec(t, planPath, "b")

	step, st := nextRun(t, cfg, planPath, NextInput{Returned: []string{"a"}}, nextNow.Add(time.Minute))
	if step.Step != "done" || st.Integration != nil {
		t.Fatalf("one writer for both = %s with integration %+v, want done and no integrator", step.Step, st.Integration)
	}
}

// The integrator's effort is one point per difficulty signal: 0 medium, 1 or 2
// high, 3 or more xhigh.
func TestNextIntegratorEffortByPoints(t *testing.T) {
	cases := map[string]struct {
		pkgs    []nextPkg
		effort  string
		reasons []string
	}{
		"no signal": {
			pkgs:    nextGroup("s", "standard", 10, []string{}),
			effort:  "medium",
			reasons: []string{"no difficulty signal"},
		},
		"one point": {
			pkgs:    append(nextGroup("d", "deep", 1, []string{}), nextGroup("s", "standard", 5, []string{})...),
			effort:  "high",
			reasons: []string{"deep packages: 1"},
		},
		"two points": {
			pkgs:    append(nextGroup("d", "deep", 1, nil), nextGroup("s", "standard", 5, nil)...),
			effort:  "high",
			reasons: []string{"deep packages: 1", "interface i used by 6 packages"},
		},
		"three points": {
			pkgs:    append(nextGroup("d", "deep", 3, []string{}), nextGroup("s", "standard", 17, []string{})...),
			effort:  "xhigh",
			reasons: []string{"deep packages: 3", "packages: 20"},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			planPath := nextPlanOf(t, tc.pkgs...)
			nextReviewed(t, planPath, 1, "accept")
			step := nextReachIntegration(t, nextTestConfig(0), planPath)
			if step.Step != "integrate" || step.Agent != IntegratorAgent || step.Model != "opus" {
				t.Fatalf("step = %s %s %s, want integrate by opus", step.Step, step.Agent, step.Model)
			}
			if step.Effort != tc.effort || !slices.Equal(step.Reasons, tc.reasons) {
				t.Fatalf("effort %s %v, want %s %v", step.Effort, step.Reasons, tc.effort, tc.reasons)
			}
		})
	}
}

func TestNextIntegrationMissingReportReissuedThenStuck(t *testing.T) {
	cfg := nextTestConfig(0)
	planPath := nextPlanOf(t, nextGroup("s", "standard", 5, nil)...)
	nextReviewed(t, planPath, 1, "accept")
	if step := nextReachIntegration(t, cfg, planPath); step.Step != "integrate" {
		t.Fatalf("all specs written = %s %v, want integrate", step.Step, step.Reasons)
	}

	step, st := nextRun(t, cfg, planPath, NextInput{Returned: []string{integrateID}}, nextNow.Add(2*time.Minute))
	if step.Step != "integrate" || st.Integration.Attempts != 2 || !strings.Contains(step.Prompt, "\nFix: integration report not written") {
		t.Fatalf("report missing = %s attempts %d prompt %q, want integrate re-issued with a Fix line", step.Step, st.Integration.Attempts, step.Prompt)
	}

	step, _ = nextRun(t, cfg, planPath, NextInput{Returned: []string{integrateID}}, nextNow.Add(3*time.Minute))
	if step.Step != "stuck" || !slices.Equal(step.Reasons, []string{"integration: integration report not written"}) {
		t.Fatalf("report still missing = %s %v, want stuck", step.Step, step.Reasons)
	}
}

// The integrator owns the specs it reconciles: a spec that breaks its lint is
// its own to fix, so the integrator is re-issued and no writer is.
func TestNextIntegratorBreakingSpecReissuesIntegrator(t *testing.T) {
	cfg := nextTestConfig(0)
	planPath := nextPlanOf(t, nextGroup("s", "standard", 5, nil)...)
	nextReviewed(t, planPath, 1, "accept")
	nextReachIntegration(t, cfg, planPath)
	dir := filepath.Dir(planPath)
	nextWrite(t, IntegrationPath(planPath), "report\n")
	nextWrite(t, filepath.Join(dir, "specs", "s1.md"), "# s1\n")

	step, _ := nextRun(t, cfg, planPath, NextInput{Returned: []string{integrateID}}, nextNow.Add(2*time.Minute))
	if step.Step != "integrate" || len(step.Writers) != 0 || !strings.Contains(step.Prompt, "\nFix: s1: ") {
		t.Fatalf("broken spec = %s writers %v prompt %q, want integrate re-issued with s1's Fix line", step.Step, nextWriterIDs(step), step.Prompt)
	}
}

// An escalation from the integrator revises the skeleton; once the revised
// specs are written the integrator runs again.
func TestNextIntegratorEscalationRevisesThenIntegratesAgain(t *testing.T) {
	cfg := nextTestConfig(0)
	planPath := nextPlanOf(t, nextGroup("s", "standard", 5, nil)...)
	nextReviewed(t, planPath, 1, "accept")
	if step := nextReachIntegration(t, cfg, planPath); step.Step != "integrate" {
		t.Fatalf("all specs written = %s, want integrate", step.Step)
	}
	dir := filepath.Dir(planPath)
	nextWrite(t, filepath.Join(dir, "specs", "s1.escalate.md"), "split it")

	step, st := nextRun(t, cfg, planPath, NextInput{Returned: []string{integrateID}}, nextNow.Add(2*time.Minute))
	renamed := filepath.Join(dir, "specs", "s1.escalated-1.md")
	if step.Step != "skeleton" || !slices.Equal(step.Reasons, []string{"s1: " + renamed}) || st.Integration != nil {
		t.Fatalf("integrator escalated = %s %v (integration %+v), want skeleton [s1: %s]", step.Step, step.Reasons, st.Integration, renamed)
	}

	// The planner revises the skeleton: the interface changes, so every entry
	// changes and every spec is written again.
	nextReviewed(t, planPath, 1, "accept")
	nextWrite(t, filepath.Join(dir, "i.txt"), "func J() int")
	step, _ = nextRun(t, cfg, planPath, NextInput{}, nextNow.Add(3*time.Minute))
	if step.Step != "specs" || len(step.Writers) == 0 {
		t.Fatalf("after revision = %s %v, want specs", step.Step, step.Reasons)
	}
	for _, w := range step.Writers {
		for _, id := range w.Packages {
			nextWrite(t, filepath.Join(dir, "specs", id+".md"), "func J() int\n")
		}
	}
	step, st = nextRun(t, cfg, planPath, NextInput{Returned: nextWriterIDs(step)}, nextNow.Add(4*time.Minute))
	if step.Step != "integrate" || st.Integration == nil || st.Integration.Attempts != 1 || st.Revisions != 1 {
		t.Fatalf("specs written = %s (integration %+v, revisions %d), want integrate again at attempt 1", step.Step, st.Integration, st.Revisions)
	}
}

// A plan an older version marked done, with no integration record and clean
// specs, stays done.
func TestNextOldDonePlanStaysDone(t *testing.T) {
	cfg := nextTestConfig(8)
	planPath := nextTestPlan(t, "a", "b")
	nextReviewed(t, planPath, 1, "accept")
	p, err := plan.LoadSkeleton(planPath)
	if err != nil {
		t.Fatal(err)
	}
	st, err := Load(planPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, pkg := range p.Packages {
		st.Specs[pkg.ID] = SpecRecord{Hash: EntryHash(p, pkg), Attempts: 1}
		nextSpec(t, planPath, pkg.ID)
	}
	st.Done = true
	if err := Save(planPath, st); err != nil {
		t.Fatal(err)
	}

	step, st := nextRun(t, cfg, planPath, NextInput{}, nextNow)
	if step.Step != "done" || st.Integration != nil {
		t.Fatalf("old done plan = %s with integration %+v, want done and no integrator", step.Step, st.Integration)
	}
}

// TestEntryHashOldPackageUnchanged pins the hash of a package that has no
// verification keys: a spec written before this version stays current.
func TestEntryHashOldPackageUnchanged(t *testing.T) {
	p, err := plan.LoadSkeleton(nextPlanOf(t, nextPkg{id: "a", cls: "light", bare: true}))
	if err != nil {
		t.Fatal(err)
	}
	const want = "ad3f115d6aa7456d69a28afcb170610cd1019377e0a33e69fed97a62ee8bf387"
	if got := EntryHash(p, p.Packages[0]); got != want {
		t.Fatalf("EntryHash = %s, want %s", got, want)
	}
}
