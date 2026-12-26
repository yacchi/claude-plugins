package planning

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/isolate"
)

// vcodeCmd is vrunRunCmd that also copies src.txt, a file the plan does not
// list, to log: each run shows the code it saw.
func vcodeCmd(log string) string {
	return "cat src.txt >> " + vrunQ(log) + "; printf '%s\\n' " +
		vrunQ(`{"property":"P1","outcome":"no-counterexample","cases":3}`) + ` >> "$ORCHESTRA_VERIFY_OUT"`
}

func vcodeSeen(t *testing.T, log string) string {
	t.Helper()
	data, err := os.ReadFile(log)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(data), "\n", " ")
}

// vcodeRepo is vrunRepo with src.txt committed as "one".
func vcodeRepo(t *testing.T) string {
	t.Helper()
	repo := vrunRepo(t)
	vrunWrite(t, filepath.Join(repo, "src.txt"), "one\n")
	vrunGit(t, repo, "add", "-A")
	vrunGit(t, repo, "commit", "-q", "-m", "src")
	return repo
}

func TestVcodePassStandsOnlyForTheCodeItRan(t *testing.T) {
	vrunReset(t)
	repo := vcodeRepo(t)
	log := filepath.Join(t.TempDir(), "seen.log")
	planPath := vrunPlan(t, []any{vrunProp("pbt", "c")}, []any{vrunCmdCheck("c", vcodeCmd(log), "spec/a.txt")})
	step := func(name, want string) {
		t.Helper()
		if rep := vrunVerify(t, planPath, repo); rep.Status != verifyPass {
			t.Fatalf("%s: %+v", name, rep)
		}
		if got := vcodeSeen(t, log); got != want {
			t.Fatalf("%s: the command saw %q, want %q", name, got, want)
		}
		vrunNoScratch(t, repo)
	}
	step("first run", "one ")
	step("unchanged", "one ")

	vrunWrite(t, filepath.Join(repo, "src.txt"), "two\n")
	step("uncommitted edit", "one two ")
	vrunGit(t, repo, "commit", "-q", "-am", "two")
	step("the same content committed", "one two ")

	vrunWrite(t, filepath.Join(repo, "notes.md"), "n\n")
	step("a file git does not track", "one two ")
	vrunWrite(t, filepath.Join(repo, "new.txt"), "n\n")
	vrunGit(t, repo, "add", "new.txt")
	step("a new file, added", "one two two ")
	vrunWrite(t, filepath.Join(repo, ".git", "info", "exclude"), "out/\n")
	vrunWrite(t, filepath.Join(repo, "out", "x"), "build\n")
	step("ignored file", "one two two ")
}

// After a fail, neither the tree nor a result of that attempt serves the
// changed code.
func TestVcodeFailLeavesNothingForChangedCode(t *testing.T) {
	vrunReset(t)
	repo := vcodeRepo(t)
	log := filepath.Join(t.TempDir(), "seen.log")
	// The reference always passes; the broken variant is rejected on "two" only.
	run := "echo $ORCHESTRA_VERIFY_VARIANT-$(cat src.txt) >> " + vrunQ(log) + `
if [ "$ORCHESTRA_VERIFY_VARIANT" = bad ] && [ "$(cat src.txt)" = two ]; then
  printf '%s\n' '{"property":"P1","outcome":"refuted","counterexample":{"x":1}}' >> "$ORCHESTRA_VERIFY_OUT"; exit 1
fi
printf '%s\n' '{"property":"P1","outcome":"no-counterexample","cases":3}' >> "$ORCHESTRA_VERIFY_OUT"`
	check := vrunCmdCheck("c", run, "spec/a.txt")
	check["broken"] = []string{"bad"}
	planPath := vrunPlan(t, []any{vrunProp("pbt", "c")}, []any{check})

	if rep := vrunVerify(t, planPath, repo); rep.Status != verifyFail {
		t.Fatalf("first run: %+v", rep)
	}
	if got := vcodeSeen(t, log); got != "reference-one bad-one " {
		t.Fatalf("first run: %q", got)
	}
	vrunNoScratch(t, repo)

	vrunWrite(t, filepath.Join(repo, "src.txt"), "two\n")
	if rep := vrunVerify(t, planPath, repo); rep.Status != verifyPass {
		t.Errorf("after the code was repaired: %+v", rep)
	}
	if got := vcodeSeen(t, log); got != "reference-one bad-one reference-two bad-two " {
		t.Errorf("runs %q: both must run on the new code", got)
	}
}

// A run that was killed leaves its tree, or parts of it. The next one runs on
// the current code, and removes a whole tree but not that of another check.
func TestVcodeLeftoverTreeIsReplaced(t *testing.T) {
	for _, left := range []string{"tree", "branch and metadata", "branch"} {
		t.Run(left, func(t *testing.T) {
			vrunReset(t)
			repo := vcodeRepo(t)
			log := filepath.Join(t.TempDir(), "seen.log")
			planPath := vrunPlan(t, []any{vrunProp("pbt", "c")}, []any{vrunCmdCheck("c", vcodeCmd(log), "spec/a.txt")})
			create := func(id string) string {
				t.Helper()
				res, err := isolate.Create(repo, verifyTask(planPath, id), isolate.CreateOptions{Backend: isolate.BackendGit, Session: "0ther5es"})
				if err != nil || res.Status != "created" {
					t.Fatalf("%+v %v", res, err)
				}
				return res.Path
			}
			tree, other := create("c"), create("other-c")
			switch left {
			case "branch and metadata":
				if err := os.RemoveAll(tree); err != nil {
					t.Fatal(err)
				}
			case "branch":
				vrunGit(t, repo, "worktree", "remove", "--force", tree)
			}
			vrunWrite(t, filepath.Join(repo, "src.txt"), "two\n")
			if rep := vrunVerify(t, planPath, repo); rep.Status != verifyPass {
				t.Fatalf("%+v", rep)
			}
			if got := vcodeSeen(t, log); got != "two " {
				t.Errorf("the command saw %q, want the current code", got)
			}
			if _, err := os.Stat(tree); !os.IsNotExist(err) {
				t.Errorf("the tree that was left is still there: %v", err)
			}
			if _, err := os.Stat(other); err != nil {
				t.Errorf("another check's tree: %v", err)
			}
		})
	}
}

// A tool reads the files its check lists, so other code leaves its pass alone.
func TestVcodeToolCheckKeepsItsPass(t *testing.T) {
	vrunReset(t)
	repo := vcodeRepo(t)
	tool := map[string]any{"id": "c", "tool": "vrun-fake", "claims": vrunClaim, "files": []string{"spec/a.txt"}}
	planPath := vrunPlan(t, []any{vrunProp("proof", "c")}, []any{tool})
	if rep := vrunVerify(t, planPath, repo); rep.Status != verifyPass {
		t.Fatalf("%+v", rep)
	}
	calls := vrunFake.checks
	vrunWrite(t, filepath.Join(repo, "src.txt"), "two\n")
	if rep := vrunVerify(t, planPath, repo); rep.Status != verifyPass || vrunFake.checks != calls {
		t.Errorf("%+v, tool calls %d -> %d", rep, calls, vrunFake.checks)
	}
	vrunWrite(t, filepath.Join(repo, "spec", "a.txt"), "changed\n")
	if rep := vrunVerify(t, planPath, repo); rep.Status != verifyPass || vrunFake.checks == calls {
		t.Errorf("a listed file changed: %+v, tool calls still %d", rep, calls)
	}
}

// The runs that one check makes are part of the repository another runs on, so
// one call must leave every pass standing whatever the plan order.
func TestVcodeOneCallVerifiesWithNewRuns(t *testing.T) {
	vrunReset(t)
	repo := vcodeRepo(t)
	log := filepath.Join(t.TempDir(), "seen.log")
	vrunFake.gen = []byte("{\"variant\":\"reference\"}\n")
	props := []any{map[string]any{"id": "P1", "requirement": "R1", "text": "one sentence", "by": []any{
		map[string]any{"means": "pbt", "check": "other"}, map[string]any{"means": "model-check", "check": "gen"}}}}
	gen := map[string]any{"id": "gen", "tool": "vrun-fake", "claims": vrunClaim, "files": []string{"spec/a.txt", "spec/runs.jsonl"},
		"runs": map[string]any{"file": "spec/runs.jsonl", "count": 1, "steps": 1, "seed": 1}}
	planPath := vrunPlan(t, props, []any{vrunCmdCheck("other", vcodeCmd(log), "spec/a.txt"), gen})
	for i := 0; i < 2; i++ {
		if rep := vrunVerify(t, planPath, repo); rep.Status != verifyPass || vcodeSeen(t, log) != "one " {
			t.Fatalf("call %d: %+v, saw %q", i, rep, vcodeSeen(t, log))
		}
	}
}
