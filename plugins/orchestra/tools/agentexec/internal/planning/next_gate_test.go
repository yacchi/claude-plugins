package planning

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/config"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/formal"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/fsutil"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/gitx"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/plan"
)

// A live integrator owns the specs, so answers must not restart the planner
// under it.
func TestNextAnswersWaitWhileIntegrating(t *testing.T) {
	cfg := nextTestConfig(0)
	planPath := nextPlanOf(t, nextGroup("s", "standard", 5, nil)...)
	nextReviewed(t, planPath, 1, "accept")
	nextReachIntegration(t, cfg, planPath)

	step, _ := nextRun(t, cfg, planPath, NextInput{Answers: "answers.md"}, nextNow.Add(2*time.Minute))
	if step.Step != "wait" {
		t.Fatalf("answers during integration = %s %v, want wait", step.Step, step.Reasons)
	}
}

// A writer stored by an older version has no packages or specs; its re-issue
// still has the current writer shape.
func TestNextOldStoredWriterReissuedWithPackages(t *testing.T) {
	cfg := nextTestConfig(8)
	planPath := nextTestPlan(t, "a")
	nextReviewed(t, planPath, 1, "accept")
	p, err := plan.LoadSkeleton(planPath)
	if err != nil {
		t.Fatal(err)
	}
	st, err := Load(planPath)
	if err != nil {
		t.Fatal(err)
	}
	st.Specs["a"] = SpecRecord{Hash: EntryHash(p, p.Packages[0]), Attempts: 1, InFlight: true, IssuedAt: nextNow.Unix(),
		Writer: &Writer{ID: "a", Model: "sonnet", Effort: "medium", Description: "spec a", Prompt: "old"}}
	if err := Save(planPath, st); err != nil {
		t.Fatal(err)
	}

	step, _ := nextRun(t, cfg, planPath, NextInput{}, nextNow.Add(time.Minute))
	if len(step.Writers) != 1 || len(step.Writers[0].Packages) != 1 || len(step.Writers[0].Specs) != 1 || step.Writers[0].Prompt != "old" {
		t.Fatalf("re-issued old writer = %+v, want one package, one spec, the stored prompt", step.Writers)
	}
}

// The integrator's return is recorded even when the call answers something
// else first, and a done plan that is integrated again is not done meanwhile.
func TestNextIntegratorReturnSurvivesAnEarlyAnswer(t *testing.T) {
	cfg := nextTestConfig(0)
	planPath := nextPlanOf(t, nextGroup("s", "standard", 5, nil)...)
	nextReviewed(t, planPath, 1, "accept")
	nextReachIntegration(t, cfg, planPath)

	step, st := nextRun(t, cfg, planPath, NextInput{Returned: []string{"@integrate"}, Answers: "answers.md"}, nextNow.Add(2*time.Minute))
	if step.Step != "skeleton" || st.Integration.InFlight || st.Done {
		t.Fatalf("step %s, integrator in flight %v, done %v", step.Step, st.Integration.InFlight, st.Done)
	}
}

// nextMerge sets top-level keys of the plan file, replacing the ones given.
func nextMerge(t *testing.T, planPath string, keys map[string]any) {
	t.Helper()
	raw, err := os.ReadFile(planPath)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	for k, v := range keys {
		doc[k] = v
	}
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	nextWrite(t, planPath, string(data))
}

// nextVerifyKeys is the verification part of a plan: one requirement, one
// property that the pbt check c establishes, and that check. No command of a
// check is ever run by plan next.
func nextVerifyKeys() map[string]any {
	return map[string]any{
		"requirements": []map[string]string{{"id": "R1", "text": "one thing holds"}},
		"properties": []map[string]any{{"id": "P1", "requirement": "R1", "text": "a does what it says",
			"by": []map[string]string{{"means": "pbt", "check": "c"}}}},
		"spec_checks": []map[string]any{{"id": "c", "run": "true", "files": []string{"wire-fixture-spec/"},
			"broken": []string{"b"}, "reach": []string{"r"}}},
	}
}

// nextVerifyPlan is nextPlanOf with the verification part of nextVerifyKeys.
func nextVerifyPlan(t *testing.T, pkgs ...nextPkg) string {
	t.Helper()
	planPath := nextPlanOf(t, pkgs...)
	nextMerge(t, planPath, nextVerifyKeys())
	return planPath
}

// nextVerifyPkgs is n standard packages s1..sn; s1 is the one that names P1.
func nextVerifyPkgs(n int) []nextPkg {
	pkgs := nextGroup("s", "standard", n, nil)
	pkgs[0].properties = []string{"P1"}
	return pkgs
}

// nextRecordPass writes a passing verdict for check c of the plan's current overlay.
func nextRecordPass(t *testing.T, planPath string, p *plan.Plan, c plan.SpecCheck) {
	t.Helper()
	h, err := plan.CheckHash(planPath, t.TempDir(), p, c)
	if err != nil {
		t.Fatal(err)
	}
	// The plans of these tests name no repository: it is the working directory's.
	root, ok := gitx.RepoRoot("")
	if !ok {
		t.Fatal("the test does not run in a git repository")
	}
	code, err := plan.CodeHash(planPath, root, plan.Start{}, p, c)
	if err != nil {
		t.Fatal(err)
	}
	recs := map[string]VerifyRecord{c.ID: {Hash: h, Code: code, Status: verifyPass, Results: []formal.Result{}, Install: []string{}}}
	if err := fsutil.AtomicWriteJSON(VerifyPath(planPath), verifyFile{Version: 1, Checks: recs}, 0o644); err != nil {
		t.Fatal(err)
	}
}

// nextAtVerify runs a five-package plan through its writers and its integrator
// and returns the first verify step.
func nextAtVerify(t *testing.T, cfg *config.Resolved, planPath string) Step {
	t.Helper()
	nextReviewed(t, planPath, 1, "accept")
	if step := nextReachIntegration(t, cfg, planPath); step.Step != "integrate" {
		t.Fatalf("after the writers = %s %v, want integrate", step.Step, step.Reasons)
	}
	nextWrite(t, IntegrationPath(planPath), "integration report\n")
	step, _ := nextRun(t, cfg, planPath, NextInput{Returned: []string{"@integrate"}}, nextNow.Add(2*time.Minute))
	if step.Step != "verify" || len(step.Writers) != 1 || step.Writers[0].ID != verifierPrefix+"c" {
		t.Fatalf("after the integrator = %s %v, want verify @verify:c", step.Step, nextWriterIDs(step))
	}
	return step
}

// nextFreezeCheck passes check c on the overlay and returns the freeze review step.
func nextFreezeCheck(t *testing.T, cfg *config.Resolved, planPath string, now time.Time) {
	t.Helper()
	plan.PutOverlay(planPath, "wire-fixture-spec/a.txt", []byte("x\n"))
	p, err := plan.LoadSkeleton(planPath)
	if err != nil {
		t.Fatal(err)
	}
	nextRecordPass(t, planPath, p, p.SpecChecks[0])
	if step, _ := nextRun(t, cfg, planPath, NextInput{Returned: []string{verifierPrefix + "c"}}, now); step.Step != "review" {
		t.Fatalf("after the verifier = %s %v, want review", step.Step, step.Reasons)
	}
	nextWrite(t, FreezeReviewPath(planPath), `{"pass":true,"summary":"ok","feedback":[],"missing_properties":[],"optional_hardening":[],"new_family":false}`)
}

// The whole of stage 5: verify, review, then done with a freeze manifest.
func TestNextVerifyStageFlow(t *testing.T) {
	cfg := nextTestConfig(0)
	planPath := nextVerifyPlan(t, nextVerifyPkgs(5)...)
	nextAtVerify(t, cfg, planPath)
	nextFreezeCheck(t, cfg, planPath, nextNow.Add(3*time.Minute))

	step, st := nextRun(t, cfg, planPath, NextInput{Returned: []string{freezeReviewID}}, nextNow.Add(4*time.Minute))
	if step.Step != "done" || !st.Done {
		t.Fatalf("after the freeze review = %s done %v, want done", step.Step, st.Done)
	}
	if _, err := os.Stat(plan.FreezePath(planPath)); err != nil {
		t.Fatalf("freeze manifest not written: %v", err)
	}
}

// A plan with one writer has nothing to integrate, but its spec is still verified.
func TestNextOneWriterStillVerified(t *testing.T) {
	cfg := nextTestConfig(0)
	planPath := nextVerifyPlan(t, nextVerifyPkgs(1)...)
	nextReviewed(t, planPath, 1, "accept")
	first, _ := nextRun(t, cfg, planPath, NextInput{}, nextNow)
	if first.Step != "specs" || len(first.Writers) != 1 {
		t.Fatalf("first call = %s, want one specs writer", first.Step)
	}
	nextSpec(t, planPath, "s1")
	step, _ := nextRun(t, cfg, planPath, NextInput{Returned: nextWriterIDs(first)}, nextNow.Add(time.Minute))
	if step.Step != "verify" {
		t.Fatalf("after the only writer = %s %v, want verify", step.Step, step.Reasons)
	}
}

// A frozen plan whose spec changed is verified again, not answered done.
func TestNextFrozenPlanVerifiedAgainAfterChange(t *testing.T) {
	cfg := nextTestConfig(0)
	planPath := nextVerifyPlan(t, nextVerifyPkgs(1)...)
	nextReviewed(t, planPath, 1, "accept")
	first, _ := nextRun(t, cfg, planPath, NextInput{}, nextNow)
	nextSpec(t, planPath, "s1")
	nextRun(t, cfg, planPath, NextInput{Returned: nextWriterIDs(first)}, nextNow.Add(time.Minute))
	nextFreezeCheck(t, cfg, planPath, nextNow.Add(3*time.Minute))
	if step, _ := nextRun(t, cfg, planPath, NextInput{Returned: []string{freezeReviewID}}, nextNow.Add(4*time.Minute)); step.Step != "done" {
		t.Fatalf("frozen plan = %s, want done", step.Step)
	}

	plan.PutOverlay(planPath, "wire-fixture-spec/a.txt", []byte("y\n"))
	step, _ := nextRun(t, cfg, planPath, NextInput{}, nextNow.Add(5*time.Minute))
	if step.Step != "verify" {
		t.Fatalf("changed frozen plan = %s %v, want verify", step.Step, step.Reasons)
	}
}

// An escalation waits for a running verifier and is handled once it returned.
func TestNextEscalationWaitsForVerifier(t *testing.T) {
	cfg := nextTestConfig(0)
	planPath := nextVerifyPlan(t, nextVerifyPkgs(5)...)
	nextAtVerify(t, cfg, planPath)
	nextWrite(t, filepath.Join(filepath.Dir(planPath), "specs", "s2.escalate.md"), "the property is too wide\n")

	step, _ := nextRun(t, cfg, planPath, NextInput{}, nextNow.Add(3*time.Minute))
	if step.Step != "wait" {
		t.Fatalf("escalation while verifying = %s, want wait", step.Step)
	}
	step, _ = nextRun(t, cfg, planPath, NextInput{Returned: []string{verifierPrefix + "c"}}, nextNow.Add(4*time.Minute))
	if step.Step != "skeleton" || !strings.HasPrefix(step.Note, "Spec writers, the integrator or a verifier escalated") {
		t.Fatalf("after the verifier = %s note %q, want the revision", step.Step, step.Note)
	}
}

// A plan an older version marked done stays done when its packages carry no
// verification keys.
func TestNextOldDoneBarePlanStaysDone(t *testing.T) {
	cfg := nextTestConfig(8)
	planPath := nextPlanOf(t, nextPkg{id: "a", cls: "light", bare: true}, nextPkg{id: "b", cls: "light", bare: true})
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

	step, _ := nextRun(t, cfg, planPath, NextInput{}, nextNow)
	if step.Step != "done" {
		t.Fatalf("old done plan = %s %v, want done", step.Step, step.Reasons)
	}
}

// A package with neither properties nor existing_checks sends the planner back.
func TestNextSkeletonGapGoesBack(t *testing.T) {
	cfg := nextTestConfig(8)
	planPath := nextPlanOf(t, nextPkg{id: "a", cls: "light", bare: true})
	nextReviewed(t, planPath, 1, "accept")
	step, _ := nextRun(t, cfg, planPath, NextInput{}, nextNow)
	if step.Step != "skeleton" || len(step.Reasons) == 0 ||
		!strings.Contains(step.Reasons[0], "package a lists no property and gives no existing_checks reason") {
		t.Fatalf("gap = %s %v, want skeleton with the gap reason", step.Step, step.Reasons)
	}
}

// A changed property text changes the hash, so the spec is written again.
func TestNextChangedPropertyChangesEntryHash(t *testing.T) {
	planPath := nextVerifyPlan(t, nextPkg{id: "a", cls: "light", properties: []string{"P1"}})
	p, err := plan.LoadSkeleton(planPath)
	if err != nil {
		t.Fatal(err)
	}
	before := EntryHash(p, p.Packages[0])
	nextMerge(t, planPath, map[string]any{"properties": []map[string]any{{"id": "P1", "requirement": "R1",
		"text": "a does something else", "by": []map[string]string{{"means": "pbt", "check": "c"}}}}})
	p, err = plan.LoadSkeleton(planPath)
	if err != nil {
		t.Fatal(err)
	}
	if after := EntryHash(p, p.Packages[0]); after == before {
		t.Fatalf("EntryHash unchanged after the property text changed: %s", after)
	}
}

// nextTool is a formal tool that is never installed here.
type nextTool struct{}

var registerNextTool = sync.OnceFunc(func() { formal.Register(nextTool{}) })

func (nextTool) Info() plan.ToolInfo {
	return plan.ToolInfo{ID: "nextwire-fake", Means: []string{"model-check"}}
}

func (nextTool) Version() string { return "1.0" }

func (nextTool) Parts(goos, goarch string) []formal.Part { return nil }

func (nextTool) Locate(dir string) (formal.Located, error) {
	return formal.Located{}, &formal.Missing{Tool: "nextwire-fake", Version: "1.0", Why: "not installed",
		Install: "agent-exec tools install nextwire-fake", Bytes: 1000000}
}

func (nextTool) Check(ctx context.Context, l formal.Located, j formal.Job) []formal.Result {
	return nil
}

// A missing tool is reported on the first spec step and kept on the integrate step.
func TestNextMissingToolReportedEarly(t *testing.T) {
	registerNextTool()
	cfg := nextTestConfig(0)
	planPath := nextPlanOf(t, nextVerifyPkgs(5)...)
	nextMerge(t, planPath, map[string]any{
		"requirements": []map[string]string{{"id": "R1", "text": "one thing holds"}},
		"properties": []map[string]any{{"id": "P1", "requirement": "R1", "text": "a does what it says",
			"by": []map[string]string{{"means": "pbt", "check": "c"}, {"means": "model-check", "check": "m"}}}},
		"spec_checks": []map[string]any{
			{"id": "c", "run": "true", "files": []string{"wire-fixture-spec/"}, "broken": []string{"b"}, "reach": []string{"r"}},
			{"id": "m", "tool": "nextwire-fake", "source": "wire-fixture-spec/m.txt", "files": []string{"wire-fixture-spec/"},
				"bound": "one", "claims": []map[string]string{{"property": "P1", "name": "x"}}, "broken": []string{"b"}, "reach": []string{"r"}},
		},
	})
	const line = "spec check m needs nextwire-fake 1.0, which is not ready: not installed"
	nextReviewed(t, planPath, 1, "accept")

	first, _ := nextRun(t, cfg, planPath, NextInput{}, nextNow)
	if first.Step != "specs" || !slices.Equal(first.Install, []string{"agent-exec tools install nextwire-fake"}) ||
		!slices.ContainsFunc(first.Reasons, func(r string) bool { return strings.HasPrefix(r, line) }) {
		t.Fatalf("first call = %s install %v reasons %v, want the missing tool", first.Step, first.Install, first.Reasons)
	}
	for _, w := range first.Writers {
		for _, id := range w.Packages {
			nextSpec(t, planPath, id)
		}
	}
	step, st := nextRun(t, cfg, planPath, NextInput{Returned: nextWriterIDs(first)}, nextNow.Add(time.Minute))
	if step.Step != "integrate" || st.Integration == nil || len(step.Reasons) < len(st.Integration.Reasons) ||
		!slices.Equal(step.Reasons[:len(st.Integration.Reasons)], st.Integration.Reasons) ||
		!slices.ContainsFunc(step.Reasons, func(r string) bool { return strings.HasPrefix(r, line) }) {
		t.Fatalf("integrate = %s reasons %v, want the integrator's reasons then the missing tool", step.Step, step.Reasons)
	}
}
