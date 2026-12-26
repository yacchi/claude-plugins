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

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/formal"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/plan"
)

var vstageRegisterOnce sync.Once

// vstageMissing makes the fake tool absent.
var vstageMissing bool

// vstageTool is a formal tool that is only ever located: this stage runs nothing.
type vstageTool struct{}

func (vstageTool) Info() plan.ToolInfo {
	return plan.ToolInfo{ID: "vstage-fake", Means: []string{"model-check"}, Runs: true}
}

func (vstageTool) Version() string { return "0.1.0" }

func (vstageTool) Parts(goos, goarch string) []formal.Part { return nil }

func (vstageTool) Locate(dir string) (formal.Located, error) {
	if vstageMissing {
		return formal.Located{}, &formal.Missing{Tool: "vstage-fake", Version: "0.1.0", Why: "not installed", Install: vstageInstall}
	}
	return formal.Located{Version: "0.1.0"}, nil
}

func (vstageTool) Check(ctx context.Context, l formal.Located, j formal.Job) []formal.Result {
	return nil
}

const vstageInstall = "agent-exec tools install vstage-fake"

// vstageEnv is a plan in stage 5 with its state between calls.
type vstageEnv struct {
	t        *testing.T
	planPath string
	repo     string
	st       State
	limit    int
	now      time.Time
}

// vstageNew writes a plan with model (makes runs, on P1), replay (reads them,
// on P1), judge (alone, on P2) and unit (owes nothing, on P3).
func vstageNew(t *testing.T) *vstageEnv {
	t.Helper()
	vstageRegisterOnce.Do(func() { formal.Register(vstageTool{}) })
	vstageMissing = false
	t.Cleanup(func() { vstageMissing = false })
	repo := vrunRepo(t)
	by := func(pairs ...string) []any {
		var out []any
		for i := 0; i < len(pairs); i += 2 {
			out = append(out, map[string]any{"means": pairs[i], "check": pairs[i+1]})
		}
		return out
	}
	prop := func(id string, by []any) any {
		return map[string]any{"id": id, "requirement": "R1", "text": "property " + id, "by": by}
	}
	model := map[string]any{"id": "model", "tool": "vstage-fake", "files": []string{"spec/a.txt"},
		"claims": []any{map[string]any{"property": "P1", "name": "neverTwo"}},
		"runs":   map[string]any{"file": "spec/runs.jsonl", "count": 1, "steps": 1, "seed": 1}}
	planPath := vrunPlan(t,
		[]any{prop("P1", by("model-check", "model", "pbt", "replay")), prop("P2", by("pbt", "judge")), prop("P3", by("tests", "unit"))},
		[]any{model, vrunCmdCheck("replay", "true", "spec/runs.jsonl"), vrunCmdCheck("judge", "true", "spec/b.txt"),
			vrunCmdCheck("unit", "true", "spec/a.txt")})
	e := &vstageEnv{t: t, planPath: planPath, repo: repo, now: nextNow,
		st: State{Version: 1, Plan: planPath, Repo: repo, Round: 1, Specs: map[string]SpecRecord{}}}
	e.overlay("spec/b.txt", "b\n")
	return e
}

func (e *vstageEnv) overlay(rel, text string) {
	e.t.Helper()
	vrunWrite(e.t, filepath.Join(plan.FrozenDir(e.planPath), rel), text)
}

func (e *vstageEnv) plan() *plan.Plan {
	e.t.Helper()
	p, err := plan.LoadSkeleton(e.planPath)
	if err != nil {
		e.t.Fatal(err)
	}
	return p
}

// next is one plan next call of the stage; ok false means nothing is left to do.
func (e *vstageEnv) next(returned ...string) (Step, bool) {
	e.t.Helper()
	verifyReturned(&e.st, returned)
	step, ok, err := nextVerify(e.planPath, e.planPath, e.plan(), &e.st, NextInput{Returned: returned}, e.limit, e.now)
	if err != nil {
		e.t.Fatal(err)
	}
	if ok && (step.Reasons == nil || step.Plan != e.planPath) {
		e.t.Errorf("step without reasons or plan: %+v", step)
	}
	return step, ok
}

// want is next, failing the test unless it answers the named step.
func (e *vstageEnv) want(name string, returned ...string) Step {
	e.t.Helper()
	step, ok := e.next(returned...)
	if !ok || step.Step != name {
		e.t.Fatalf("returned %v: got ok=%v %+v, want step %s", returned, ok, step, name)
	}
	return step
}

// record writes a verify record with the check's current hash.
func (e *vstageEnv) record(id, status string, rec VerifyRecord) {
	e.t.Helper()
	p := e.plan()
	c, _ := p.SpecCheck(id)
	var err error
	if rec.Hash, err = plan.CheckHash(e.planPath, e.repo, p, c); err != nil {
		e.t.Fatal(err)
	}
	if rec.Code, err = plan.CodeHash(e.planPath, e.repo, plan.Start{}, p, c); err != nil {
		e.t.Fatal(err)
	}
	if rec.Runs, err = runsDigest(e.planPath, e.repo, c); err != nil {
		e.t.Fatal(err)
	}
	rec.StartTool = toolVersion(e.repo, c)
	rec.Status = status
	if err := updateVerify(e.planPath, func(recs map[string]VerifyRecord) { recs[id] = rec }); err != nil {
		e.t.Fatal(err)
	}
}

// pass records a pass of each check as its files are now.
func (e *vstageEnv) pass(ids ...string) {
	e.t.Helper()
	for _, id := range ids {
		e.record(id, verifyPass, VerifyRecord{})
	}
}

// fail records a run of the check that left one broken variant alive.
func (e *vstageEnv) fail(id string) {
	e.t.Helper()
	e.record(id, verifyFail, VerifyRecord{Results: []formal.Result{{Obligation: "broken:x", Outcome: formal.Survived, Note: "line one\nline two"}}})
}

// passAll makes the runs and records a pass of every check.
func (e *vstageEnv) passAll() {
	e.t.Helper()
	e.overlay("spec/runs.jsonl", "{}\n")
	e.pass("model", "replay", "judge")
}

func (e *vstageEnv) verdict(text string) {
	e.t.Helper()
	vrunWrite(e.t, FreezeReviewPath(e.planPath), text)
}

func (e *vstageEnv) frozen() bool {
	_, err := os.Stat(plan.FreezePath(e.planPath))
	return err == nil
}

// editPlan replaces text in the plan file.
func (e *vstageEnv) editPlan(old, new string) {
	e.t.Helper()
	data, err := os.ReadFile(e.planPath)
	if err != nil {
		e.t.Fatal(err)
	}
	if !strings.Contains(string(data), old) {
		e.t.Fatalf("plan has no %q", old)
	}
	vrunWrite(e.t, e.planPath, strings.ReplaceAll(string(data), old, new))
}

func vstageIDs(step Step) string {
	return strings.Join(nextWriterIDs(step), " ")
}

func vstageJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

const (
	vstageFormal  = `{"family":"formalization","case":"c","expected":"e","actual":"a","cites":"neverTwo","property":"P1"}`
	vstageFormal2 = `{"family":"formalization","case":"c2","expected":"e","actual":"a","cites":"x","property":"P2"}`
)

func TestVstageRunsToTheFreeze(t *testing.T) {
	e := vstageNew(t)
	step := e.want("verify")
	// unit owes nothing, and replay waits for the runs of model.
	if got := vstageIDs(step); got != "@verify:model @verify:judge" {
		t.Fatalf("writers %q", got)
	}
	frozen := plan.FrozenDir(e.planPath)
	root := strings.TrimPrefix(strings.Split(step.Writers[0].Prompt, "\n")[4], "Repo: ")
	if !filepath.IsAbs(root) || filepath.Base(root) != filepath.Base(e.repo) {
		t.Errorf("repo line names %q", root)
	}
	want := Writer{ID: "@verify:model", Packages: []string{}, Model: "opus", Effort: "high", Specs: []string{frozen},
		Description: "verify model",
		Prompt:      "Plan: " + e.planPath + "\nCheck: model\nTool: vstage-fake\nFrozen: " + frozen + "\nRepo: " + root}
	if got := vstageJSON(t, step.Writers[0]); got != vstageJSON(t, want) {
		t.Errorf("writer %s\nwant %s", got, vstageJSON(t, want))
	}
	if step.Agent != VerifierAgent || step.Packages != 1 || step.EstTotal == 0 || !strings.Contains(step.Writers[1].Prompt, "\nTool: none\n") {
		t.Errorf("step %+v", step)
	}

	e.overlay("spec/runs.jsonl", "{}\n")
	e.pass("model")
	if got := vstageIDs(e.want("verify", "@verify:model")); got != "@verify:replay" {
		t.Fatalf("after the runs exist: writers %q", got)
	}
	e.pass("replay", "judge")
	e.want("wait", "@verify:replay")
	review := e.want("review", "@verify:judge")
	wantPrompt := "Mode: freeze\nPlan: " + e.planPath + "\nResults: " + VerifyPath(e.planPath) + "\nFrozen: " + frozen +
		"\nRepo: " + root + "\nVerdict: " + FreezeReviewPath(e.planPath)
	if review.Agent != ReviewAgent || review.Model != "opus" || review.Effort != "high" || review.Prompt != wantPrompt {
		t.Errorf("review step %+v", review)
	}
	e.verdict(`{"pass":true,"feedback":[],"missing_properties":[]}`)
	if step, ok := e.next("@review"); ok || !e.frozen() {
		t.Fatalf("after a pass: ok=%v frozen=%v %+v", ok, e.frozen(), step)
	}
	if step, ok := e.next(); ok {
		t.Errorf("a frozen plan is verified again: %+v", step)
	}

	// The frozen file changed: its old pass and the old verdict count no more.
	e.st.Done = true
	e.overlay("spec/b.txt", "changed\n")
	if got := vstageIDs(e.want("verify")); got != "@verify:judge" || e.st.Done {
		t.Errorf("after an edit: writers %q, done %v", got, e.st.Done)
	}
	e.pass("judge")
	// replay runs on a repository that holds the new spec/b.txt too.
	if got := vstageIDs(e.want("verify", "@verify:judge")); got != "@verify:replay" {
		t.Errorf("after the edited check passed: writers %q", got)
	}
	e.pass("replay")
	e.want("review", "@verify:replay")
	if _, err := os.Stat(FreezeReviewPath(e.planPath)); !os.IsNotExist(err) {
		t.Errorf("the verdict of the earlier review is still there: %v", err)
	}
}

func TestVstageNothingToDo(t *testing.T) {
	e := vstageNew(t)
	e.st.Done = true
	if step, ok := e.next(); ok || !e.st.Done {
		t.Errorf("a plan done before this stage: %+v", step)
	}
	repo := vrunRepo(t)
	check := vrunCmdCheck("c", "true")
	delete(check, "files")
	bare := &vstageEnv{t: t, planPath: vrunPlan(t, []any{vrunProp("tests", "c")}, []any{check}), repo: repo, now: nextNow, st: State{Repo: repo}}
	if step, ok := bare.next(); ok {
		t.Errorf("no check has files: %+v", step)
	}
}

func TestVstageBareCallReissuesExactly(t *testing.T) {
	e := vstageNew(t)
	first := e.want("verify")
	before := vstageJSON(t, e.st)
	e.now = e.now.Add(time.Minute)
	if again := e.want("verify"); vstageJSON(t, again) != vstageJSON(t, first) || vstageJSON(t, e.st) != before {
		t.Errorf("bare call changed what is in flight")
	}
	if n := verifyLive(&e.st, e.now); n != 2 {
		t.Errorf("live %d, want 2", n)
	}
	e.want("wait", "@verify:unknown")

	e.passAll()
	review := e.want("review", "@verify:model", "@verify:judge")
	before = vstageJSON(t, e.st)
	if again := e.want("review"); vstageJSON(t, again) != vstageJSON(t, review) || vstageJSON(t, e.st) != before {
		t.Errorf("bare call changed the review in flight")
	}
	if step := e.want("wait", "@verify:model"); step.Reasons[0] != "the freeze review is still running" {
		t.Errorf("reasons %q", step.Reasons)
	}
	if n := verifyLive(&e.st, e.now); n != 1 {
		t.Errorf("live %d, want 1", n)
	}
	e.now = e.now.Add(WriterTimeout)
	if n := verifyLive(&e.st, e.now); n != 0 {
		t.Errorf("live after the timeout %d, want 0", n)
	}
	e.want("review")
	if e.st.FreezeReview.Attempts != 2 {
		t.Errorf("a timed out review does not count: %+v", e.st.FreezeReview)
	}
}

func TestVstageFailingCheckStopsThoughFilesChange(t *testing.T) {
	e := vstageNew(t)
	e.limit = 1
	e.want("verify")
	e.overlay("spec/a.txt", "edit 1\n")
	e.fail("model")
	step := e.want("verify", "@verify:model")
	if got := vstageIDs(step); got != "@verify:model" {
		t.Fatalf("writers %q", got)
	}
	if got := writerFixes(&step.Writers[0]); !slices.Equal(got, []string{"model: broken:x survived: line one line two"}) {
		t.Errorf("fix lines %q", got)
	}
	e.overlay("spec/a.txt", "edit 2\n")
	e.fail("model")
	stuck := e.want("stuck", "@verify:model")
	if len(stuck.Reasons) != 1 || !strings.HasPrefix(stuck.Reasons[0], "model: broken:x survived: line one") || !strings.HasSuffix(stuck.Reasons[0], " after 2 attempts") {
		t.Errorf("reasons %q", stuck.Reasons)
	}

	// The planner changed the property, so the attempts start again without Fix lines.
	e.editPlan("property P1", "property P1, reworded")
	step = e.want("verify")
	if vstageIDs(step) != "@verify:model" || len(writerFixes(&step.Writers[0])) != 0 || e.st.Verifiers["model"].Attempts != 1 {
		t.Errorf("after a plan change: %+v", step)
	}
}

func TestVstageVerifierThatRecordedNothing(t *testing.T) {
	e := vstageNew(t)
	e.want("verify")
	step := e.want("verify", "@verify:judge")
	if got := writerFixes(&step.Writers[0]); !slices.Equal(got, []string{"judge: no passing plan verify record"}) {
		t.Errorf("fix lines %q", got)
	}
}

func TestVstageMissingToolCostsNoAttempt(t *testing.T) {
	e := vstageNew(t)
	vstageMissing = true
	step := e.want("install")
	want := []string{"spec check model needs vstage-fake 0.1.0, which is not ready: not installed"}
	if !slices.Equal(step.Install, []string{vstageInstall}) || !slices.Equal(step.Reasons, want) || len(step.Writers) != 0 || len(e.st.Verifiers) != 0 {
		t.Fatalf("install step %+v, verifiers %+v", step, e.st.Verifiers)
	}

	vstageMissing = false
	e.want("verify")
	// The verifier found the tool gone; it is back before the next call.
	e.record("model", verifyToolMissing, VerifyRecord{Install: []string{vstageInstall}})
	step = e.want("install", "@verify:model")
	if !slices.Equal(step.Install, []string{vstageInstall}) || step.Reasons[0] != "spec check model found its tool not ready: "+vstageInstall {
		t.Errorf("install step %+v", step)
	}
	if got := vstageIDs(e.want("verify", "@verify:none")); got != "@verify:model" || e.st.Verifiers["model"].Attempts != 1 {
		t.Errorf("after the install: writers %q, record %+v", got, e.st.Verifiers["model"])
	}
}

func TestVstageWithInstall(t *testing.T) {
	e := vstageNew(t)
	vstageMissing = true
	p := e.plan()
	step := withInstall(Step{Step: "specs", Reasons: []string{"r"}}, p, e.repo)
	if len(step.Reasons) != 2 || !slices.Equal(step.Install, []string{vstageInstall}) {
		t.Errorf("specs step %+v", step)
	}
	if again := withInstall(step, p, e.repo); vstageJSON(t, again) != vstageJSON(t, step) {
		t.Errorf("added twice: %+v", again)
	}
	for _, name := range []string{"skeleton", "done", "stuck"} {
		if step := withInstall(Step{Step: name}, p, e.repo); step.Install != nil || step.Reasons != nil {
			t.Errorf("%s changed: %+v", name, step)
		}
	}
}

func TestVstageUnreadableVerdict(t *testing.T) {
	for name, text := range map[string]string{"missing": "", "prose": "looks fine", "no pass": `{"feedback":[]}`,
		"rejection without a reason": `{"pass":false,"feedback":[],"missing_properties":[]}`} {
		t.Run(name, func(t *testing.T) {
			e := vstageNew(t)
			e.passAll()
			e.want("review")
			if text != "" {
				e.verdict(text)
			}
			e.want("review", "@review")
			if text != "" {
				e.verdict(text)
			}
			step := e.want("stuck", "@review")
			want := "freeze review: no readable verdict at " + FreezeReviewPath(e.planPath) + " after 2 attempts"
			if !slices.Equal(step.Reasons, []string{want}) || e.frozen() {
				t.Errorf("reasons %q, frozen %v", step.Reasons, e.frozen())
			}
		})
	}
}

func TestVstageRejectionGoesToThePlanner(t *testing.T) {
	missing := `{"requirement":"R1","statement":"s"}`
	noFiles := strings.Replace(vstageFormal, "P1", "P9", 1)
	owesNothing := strings.Replace(vstageFormal, "P1", "P3", 1)
	cases := map[string]struct{ verdict, reason string }{
		"pass with a missing property":          {`{"pass":true,"missing_properties":[` + missing + `]}`, "missing property for R1: s"},
		"formalization with a missing property": {`{"pass":false,"feedback":[` + vstageFormal + `],"missing_properties":[` + missing + `]}`, "P1: c: expected e, got a (neverTwo)"},
		"formalization no check can repair":     {`{"pass":false,"feedback":[` + vstageFormal + `,` + noFiles + `]}`, "P1: c: expected e, got a (neverTwo)"},
		"formalization on a check without debt": {`{"pass":false,"feedback":[` + owesNothing + `]}`, "P3: c: expected e, got a (neverTwo)"},
		"another family":                        {`{"pass":false,"feedback":[{"family":"intent","case":"c","expected":"e","actual":"a","cites":"R1"}]}`, "intent: c: expected e, got a (R1)"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			e := vstageNew(t)
			e.passAll()
			e.st.Integration = &IntegrationRecord{}
			e.want("review")
			e.verdict(c.verdict)
			step := e.want("skeleton", "@review")
			if step.Reasons[0] != c.reason || step.Agent != PlannerAgent || !strings.Contains(step.Note, "Do not run agent-exec plan review again.") {
				t.Errorf("step %+v", step)
			}
			if e.st.Revisions != 1 || e.st.Integration != nil || e.frozen() || len(e.st.Verifiers) != 0 {
				t.Errorf("state %+v, frozen %v", e.st, e.frozen())
			}
			// The planner changed nothing: the same plan is reviewed once more, then stuck.
			e.want("review")
			e.verdict(c.verdict)
			if step := e.want("stuck", "@review"); step.Reasons[0] != c.reason {
				t.Errorf("second rejection %+v", step)
			}
		})
	}
	t.Run("revisions used up", func(t *testing.T) {
		e := vstageNew(t)
		e.passAll()
		e.st.Revisions = MaxRevisions
		e.want("review")
		e.verdict(cases["another family"].verdict)
		e.want("stuck", "@review")
	})
}

func TestVstageFormalizationGoesBackToTheVerifiers(t *testing.T) {
	e := vstageNew(t)
	e.limit = 1
	e.passAll()
	e.want("review")
	e.verdict(`{"pass":false,"feedback":[` + vstageFormal + `,` + vstageFormal2 + `]}`)

	fix1, fix2 := []string{"P1: c: expected e, got a (neverTwo)"}, []string{"P2: c2: expected e, got a (x)"}
	step := e.want("verify", "@review")
	if vstageIDs(step) != "@verify:model" || !slices.Equal(writerFixes(&step.Writers[0]), fix1) {
		t.Fatalf("first verifier %+v", step)
	}
	e.overlay("spec/a.txt", "repaired\n")
	e.pass("model")
	step = e.want("verify", "@verify:model")
	if vstageIDs(step) != "@verify:replay" || !slices.Equal(writerFixes(&step.Writers[0]), fix1) {
		t.Fatalf("second verifier %+v", step)
	}
	e.pass("replay")
	step = e.want("verify", "@verify:replay")
	if vstageIDs(step) != "@verify:judge" || !slices.Equal(writerFixes(&step.Writers[0]), fix2) || e.st.Verifiers["judge"].Attempts != 1 {
		t.Fatalf("the findings held back by the limit: %+v", step)
	}
	e.pass("judge")
	e.want("review", "@verify:judge")
	if e.st.Revisions != 0 || e.st.FreezeReview.Attempts != 1 {
		t.Errorf("state %+v, review %+v", e.st, e.st.FreezeReview)
	}
}

func TestVstageVerificationKey(t *testing.T) {
	e := vstageNew(t)
	pkg := plan.Package{ID: "a", Properties: []string{"P1", "P9"}}
	key := func() string { return verificationKey(e.plan(), pkg) }
	if got := verificationKey(e.plan(), plan.Package{ID: "a"}); got != "" {
		t.Errorf("a package without properties has key %q", got)
	}
	if verificationKey(e.plan(), plan.Package{ExistingChecks: "go vet"}) == "" {
		t.Errorf("existing_checks are not covered")
	}
	last := key()
	for _, edit := range [][2]string{
		{"property P1", "property P1, reworded"},
		{"one sentence", "another sentence"},
		{`"means":"pbt"`, `"means":"stateful-pbt"`},
		{`"seed":1`, `"seed":2`},
	} {
		e.editPlan(edit[0], edit[1])
		if now := key(); now == last {
			t.Errorf("the key misses the change to %s", edit[1])
		} else {
			last = now
		}
	}
	e.editPlan("property P2", "property P2, reworded")
	if key() != last {
		t.Errorf("the key covers a property of another package")
	}
}
