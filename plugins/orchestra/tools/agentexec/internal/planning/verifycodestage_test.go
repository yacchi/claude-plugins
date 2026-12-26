package planning

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/plan"
)

const vcodeRerun = "passed, but the code, its tool or another check's frozen files changed since"

// vcodeStage is vstageNew on a repository that tracks src.txt.
func vcodeStage(t *testing.T) *vstageEnv {
	t.Helper()
	e := vstageNew(t)
	vrunWrite(t, filepath.Join(e.repo, "src.txt"), "")
	vrunGit(t, e.repo, "add", "src.txt")
	vrunGit(t, e.repo, "commit", "-q", "-m", "src")
	return e
}

// vcodeFrozen is a plan that went through the whole stage.
func vcodeFrozen(t *testing.T) *vstageEnv {
	t.Helper()
	e := vcodeStage(t)
	e.passAll()
	e.want("review")
	e.verdict(`{"pass":true,"feedback":[],"missing_properties":[]}`)
	if step, ok := e.next("@review"); ok || !e.frozen() {
		t.Fatalf("not frozen: %+v", step)
	}
	e.st.Done = true
	return e
}

func (e *vstageEnv) problem() string {
	e.t.Helper()
	return freezeProblem(e.planPath, e.repo, plan.Start{Dir: e.repo}, e.plan())
}

// Code changes between the freeze and the wave: the wave is refused, plan next
// asks for the checks with a command again, and once they pass the plan is done
// without another freeze review.
func TestVcodeStageVerifiesAgainAfterCodeChange(t *testing.T) {
	e := vcodeFrozen(t)
	vrunWrite(t, filepath.Join(e.repo, "src.txt"), "new\n")
	if got := e.problem(); got != "the code that spec check replay runs changed since it was verified: run agent-exec plan next until it answers done" {
		t.Fatalf("FreezeProblem = %q", got)
	}
	step := e.want("verify")
	if got := vstageIDs(step); got != "@verify:replay @verify:judge" {
		t.Fatalf("writers %q, want the two checks that run commands", got)
	}
	if !strings.Contains(step.Writers[0].Prompt, "\nFix: replay: "+vcodeRerun) {
		t.Errorf("prompt %q", step.Writers[0].Prompt)
	}
	e.pass("replay", "judge")
	if step, ok := e.next("@verify:replay", "@verify:judge"); ok {
		t.Fatalf("after the passes: %+v, want nothing left", step)
	}
	if got := e.problem(); got != "" {
		t.Errorf("FreezeProblem = %q", got)
	}
}

// Every change of the code allows new attempts, and a verifier that returns
// without a pass on unchanged code uses one up.
func TestVcodeStageAttemptsCountPerCode(t *testing.T) {
	e := vcodeFrozen(t)
	for i := 0; i < 2*MaxVerifyAttempts; i++ {
		vrunWrite(t, filepath.Join(e.repo, "src.txt"), strings.Repeat("x", i+1))
		if step, ok := e.next("@verify:replay", "@verify:judge"); !ok || step.Step != "verify" {
			t.Fatalf("change %d: ok=%v %+v", i, ok, step)
		}
	}
	e.want("verify", "@verify:replay", "@verify:judge")
	if step := e.want("stuck", "@verify:replay", "@verify:judge"); !strings.Contains(step.Reasons[0], vcodeRerun) {
		t.Errorf("reasons %q", step.Reasons)
	}

	// A failing check starts again when the code is repaired, not when it edits
	// its frozen file.
	e = vcodeStage(t)
	e.passAll()
	e.fail("judge")
	e.want("verify")
	e.overlay("spec/b.txt", "edited\n")
	e.fail("judge")
	e.want("verify", "@verify:judge")
	e.overlay("spec/b.txt", "edited again\n")
	e.fail("judge")
	e.want("stuck", "@verify:judge")
	vrunWrite(t, filepath.Join(e.repo, "src.txt"), "repaired\n")
	if got := vstageIDs(e.want("verify")); got != "@verify:judge" {
		t.Errorf("after the code changed: writers %q", got)
	}
}

// The wave commits the frozen files; once that commit is in the checkout, the
// records and the manifest must still stand.
func TestVcodeFreezeCommitKeepsThePass(t *testing.T) {
	e := vcodeFrozen(t)
	overlay := plan.FrozenDir(e.planPath)
	for _, rel := range []string{"spec/b.txt", "spec/runs.jsonl"} {
		data, err := os.ReadFile(filepath.Join(overlay, rel))
		if err != nil {
			t.Fatal(err)
		}
		vrunWrite(t, filepath.Join(e.repo, rel), string(data))
	}
	vrunGit(t, e.repo, "add", "-A")
	vrunGit(t, e.repo, "commit", "-q", "-m", "orchestra freeze")
	if got := e.problem(); got != "" {
		t.Errorf("with the overlay: %q", got)
	}
	if err := os.RemoveAll(overlay); err != nil {
		t.Fatal(err)
	}
	if got := e.problem(); got != "" {
		t.Errorf("without the overlay: %q", got)
	}
	if step, ok := e.next(); ok {
		t.Errorf("verified again: %+v", step)
	}
}

// A freeze that catches a state no check passed on is taken back.
func TestVcodeFreezeOfUnverifiedCodeIsTakenBack(t *testing.T) {
	e := vcodeFrozen(t)
	vrunWrite(t, filepath.Join(e.repo, "src.txt"), "late\n")
	p := e.plan()
	hash, err := plan.PlanHash(e.planPath, e.repo, p)
	if err != nil {
		t.Fatal(err)
	}
	s := &verifyStage{planPath: e.planPath, abs: e.planPath, root: e.repo, at: plan.Start{Dir: e.repo}, p: p, st: &e.st, now: e.now}
	if _, ok, again, err := s.freeze(hash); ok || !again || err != nil || e.frozen() {
		t.Errorf("ok=%v again=%v err=%v frozen=%v", ok, again, err, e.frozen())
	}
}
