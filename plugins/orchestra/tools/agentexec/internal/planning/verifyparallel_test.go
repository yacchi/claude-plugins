package planning

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// parallelNew is a plan with the command checks a and b on files of their own.
// Each command reads every file under spec, as a compiler reads a package, and
// fails while one of them says "half".
func parallelNew(t *testing.T, filesA, filesB []string) *vstageEnv {
	t.Helper()
	vrunReset(t)
	repo := vrunRepo(t)
	by := func(id, check string) any {
		return map[string]any{"id": id, "requirement": "R1", "text": "t", "by": []any{map[string]any{"means": "pbt", "check": check}}}
	}
	run := func(id string) string {
		return "if grep -rq half spec; then exit 1; fi; printf '%s\\n' " +
			vrunQ(`{"property":"`+id+`","outcome":"no-counterexample","cases":3}`) + ` >> "$ORCHESTRA_VERIFY_OUT"`
	}
	planPath := vrunPlan(t, []any{by("P1", "a"), by("P2", "b")},
		[]any{vrunCmdCheck("a", run("P1"), filesA...), vrunCmdCheck("b", run("P2"), filesB...)})
	e := &vstageEnv{t: t, planPath: planPath, repo: repo, now: nextNow,
		st: State{Version: 1, Plan: planPath, Repo: repo, Round: 1, Specs: map[string]SpecRecord{}}}
	e.overlay("spec/a.txt", "whole\n")
	return e
}

// verify is a verifier running plan verify for its check while the stage's state
// is on disk, as plan next left it.
func (e *vstageEnv) verify(id, want string) {
	e.t.Helper()
	if err := Save(e.planPath, e.st); err != nil {
		e.t.Fatal(err)
	}
	if rep := vrunVerify(e.t, e.planPath, e.repo, id); rep.Status != want {
		e.t.Fatalf("plan verify --check %s: %+v, want %s", id, rep, want)
	}
}

// A file that b's verifier has half written must not cost a its attempts.
func TestParallelHalfWrittenFileCostsNoAttempt(t *testing.T) {
	e := parallelNew(t, []string{"spec/a.txt"}, []string{"spec/b.txt"})
	if got := vstageIDs(e.want("verify")); got != "@verify:a @verify:b" {
		t.Fatalf("writers %q", got)
	}
	e.overlay("spec/b.txt", "half\n")
	e.verify("a", verifyPass)
	e.want("wait", "@verify:a") // the pass is without b's file
	e.overlay("spec/b.txt", "whole\n")
	e.verify("b", verifyPass)
	if got := vstageIDs(e.want("verify", "@verify:b")); got != "@verify:a" {
		t.Fatalf("after both: writers %q, want a once more, with b's file", got)
	}
	e.verify("a", verifyPass)
	e.want("review", "@verify:a")
}

// a needs b's file, so it can only fail until b is through; that is no reason to
// give up on a.
func TestParallelFailureWithoutTheOtherFileWaits(t *testing.T) {
	e := parallelNew(t, []string{"spec/a.txt"}, []string{"spec/b.txt"})
	e.editPlan("if grep -rq half spec;", "if grep -rq half spec || ! test -e spec/b.txt;")
	e.want("verify")
	for i := 0; i < MaxVerifyAttempts; i++ {
		e.verify("a", verifyFail)
		step, _ := e.next("@verify:a")
		if want := []string{"verify", "wait"}[i]; step.Step != want {
			t.Fatalf("failure %d: %+v, want %s", i+1, step, want)
		}
	}
	recs, _ := LoadVerify(e.planPath)
	if note := recs["a"].Results[0].Note; !strings.Contains(note, "ran without the frozen files of b") {
		t.Errorf("note %q", note)
	}
	e.overlay("spec/b.txt", "whole\n")
	e.verify("b", verifyPass)
	if got := vstageIDs(e.want("verify", "@verify:b")); got != "@verify:a" || e.st.Verifiers["a"].Attempts != 1 {
		t.Fatalf("writers %q, %+v", got, e.st.Verifiers["a"])
	}
	// With b's file there, a's own failures end it.
	e.overlay("spec/a.txt", "half\n")
	e.verify("a", verifyFail)
	e.want("verify", "@verify:a")
	e.verify("a", verifyFail)
	if step := e.want("stuck", "@verify:a"); !strings.HasPrefix(step.Reasons[0], "a: ") {
		t.Errorf("%q", step.Reasons)
	}
}

// When b gives up, a does not wait for it.
func TestParallelBothFailingEnds(t *testing.T) {
	e := parallelNew(t, []string{"spec/a.txt"}, []string{"spec/b.txt"})
	e.overlay("spec/a.txt", "half\n")
	e.overlay("spec/b.txt", "half\n")
	e.want("verify")
	for i := 0; ; i++ {
		e.verify("a", verifyFail)
		e.verify("b", verifyFail)
		step, _ := e.next("@verify:a", "@verify:b")
		if step.Step == "stuck" && len(step.Reasons) == 2 && i == MaxVerifyAttempts-1 {
			return
		}
		if step.Step != "verify" || i == MaxVerifyAttempts {
			t.Fatalf("round %d: %+v", i, step)
		}
	}
}

// Two checks with a file in common are written one after the other.
func TestParallelSharedFileSerialises(t *testing.T) {
	e := parallelNew(t, []string{"spec/a.txt", "spec/shared/"}, []string{"spec/b.txt", "spec/shared/x"})
	e.overlay("spec/shared/x", "x\n")
	if got := vstageIDs(e.want("verify")); got != "@verify:a" {
		t.Fatalf("writers %q", got)
	}
	e.verify("a", verifyPass)
	if got := vstageIDs(e.want("verify", "@verify:a")); got != "@verify:b" {
		t.Fatalf("writers %q", got)
	}
	if _, err := os.Stat(filepath.Join(e.repo, "spec", "shared")); !os.IsNotExist(err) {
		t.Error(err)
	}
}
