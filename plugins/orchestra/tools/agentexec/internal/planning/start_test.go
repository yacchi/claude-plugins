package planning

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/isolate"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/plan"
)

// startEnv is a repository with src.txt and a plan whose check c copies src.txt
// and the names of the code files it saw to a log.
type startEnv struct {
	t                   *testing.T
	repo, planPath, log string
}

func newStartEnv(t *testing.T) startEnv {
	t.Helper()
	vrunReset(t)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	e := startEnv{t: t, repo: vcodeRepo(t), log: filepath.Join(t.TempDir(), "seen.log")}
	t.Setenv(isolate.RequestRootEnv, filepath.Join(t.TempDir(), "requests"))
	run := "echo $(cat src.txt) $(ls *.new 2>/dev/null) >> " + vrunQ(e.log) + "; " + vrunRunCmd(os.DevNull)
	e.planPath = vrunPlan(t, []any{vrunProp("pbt", "c")}, []any{vrunCmdCheck("c", run, "spec/a.txt")})
	return e
}

func (e startEnv) write(rel, text string) { vrunWrite(e.t, filepath.Join(e.repo, rel), text) }

func (e startEnv) plan() *plan.Plan {
	e.t.Helper()
	p, err := plan.LoadSkeleton(e.planPath)
	if err != nil {
		e.t.Fatal(err)
	}
	return p
}

// verify is what plan next asks for: a pass on the current start, then the freeze.
func (e startEnv) verify(saw string) {
	e.t.Helper()
	if rep := vrunVerify(e.t, e.planPath, e.repo); rep.Status != verifyPass {
		e.t.Fatalf("%+v", rep)
	}
	if got := vcodeSeen(e.t, e.log); got != saw {
		e.t.Fatalf("the command saw %q, want %q", got, saw)
	}
	st, err := Load(e.planPath)
	if err != nil {
		e.t.Fatal(err)
	}
	at, err := codeStart(e.repo, st.Into)
	if err != nil {
		e.t.Fatal(err)
	}
	p := e.plan()
	if _, err := plan.WriteFreeze(e.planPath, e.repo, at, p, freezeTools(at, p)); err != nil {
		e.t.Fatal(err)
	}
}

// wave checks what a wave start with the choice answers: every want in the
// reason, or no reason when there is none.
func (e startEnv) wave(name, uncommitted string, want ...string) {
	e.t.Helper()
	why, err := WaveProblem(e.planPath, e.repo, "feat", uncommitted, e.plan())
	if err != nil {
		e.t.Fatalf("%s: %v", name, err)
	}
	if (why == "") != (len(want) == 0) {
		e.t.Fatalf("%s: reason %q, want %q", name, why, want)
	}
	for _, w := range want {
		if !strings.Contains(why, w) {
			e.t.Errorf("%s: reason %q lacks %q", name, why, w)
		}
	}
}

func (e startEnv) assembly(uncommitted string) isolate.EnsureResult {
	e.t.Helper()
	res, err := isolate.EnsureAssembly(e.repo, uncommitted)
	if err != nil || res.Status != "ready" {
		e.t.Fatalf("%+v %v", res, err)
	}
	return res
}

func TestStartNoteCostsNothing(t *testing.T) {
	e := newStartEnv(t)
	e.verify("one ")
	e.write("メモ.md", "a note\n")
	e.verify("one ")
	e.wave("no choice yet", "")
	e.wave("ignore", isolate.UncommittedIgnore)
	e.wave("include", isolate.UncommittedInclude, "メモ.md", "--uncommitted include, then agent-exec plan next", ".git/info/exclude")
	e.write(".git/info/exclude", "メモ.md\n")
	e.wave("include, excluded", isolate.UncommittedInclude)
}

func TestStartIgnoreIsVerifiedOnHead(t *testing.T) {
	e := newStartEnv(t)
	e.write("src.txt", "two\n")
	e.verify("two ")
	e.wave("include", isolate.UncommittedInclude)
	e.wave("ignore", isolate.UncommittedIgnore, "starts the wave from HEAD", "isolate request start --repo "+e.repo+" --uncommitted ignore, then agent-exec plan next")
	e.assembly(isolate.UncommittedIgnore)
	e.wave("the assembly", "", "the code that spec check c runs changed")
	e.verify("two one ")
	e.wave("verified on HEAD", "")
	// The checkout is not what the wave starts from any more.
	e.write("src.txt", "three\n")
	e.verify("two one ")
	e.wave("edited checkout", isolate.UncommittedInclude)
}

func TestStartIncludeKeepsThePass(t *testing.T) {
	e := newStartEnv(t)
	e.write("src.txt", "two\n")
	e.write("a.new", "code\n")
	e.verify("two ")
	e.wave("a file no check saw", isolate.UncommittedInclude, "a.new")
	vrunGit(t, e.repo, "add", "a.new")
	e.wave("added", isolate.UncommittedInclude, "the code that spec check c runs changed since it was verified: run agent-exec plan next")
	e.verify("two two a.new ")
	e.wave("verified", isolate.UncommittedInclude)
	e.assembly(isolate.UncommittedInclude)
	e.verify("two two a.new ")
	e.wave("the assembly holds the same", "")
}

// A wave that goes on, or whose integration tree was made early, starts from that
// tree's base, whatever landed in the assembly since.
func TestStartFollowsTheIntegrationTree(t *testing.T) {
	e := newStartEnv(t)
	asm := e.assembly("")
	in, err := isolate.EnsureIntegration(e.repo, "feat", "")
	if err != nil || in.Status != "ready" {
		t.Fatalf("%+v %v", in, err)
	}
	vrunWrite(t, filepath.Join(asm.Assembly, "src.txt"), "landed\n")
	vrunGit(t, asm.Assembly, "commit", "-q", "-am", "landed")
	e.verify("landed ")
	e.wave("verified on the assembly", "", "the code that spec check c runs changed since it was verified: run agent-exec plan next")
	e.verify("landed one ")
	e.wave("verified on the base", "")
	vrunWrite(t, filepath.Join(in.Integration, "src.txt"), "package work\n")
	vrunGit(t, in.Integration, "commit", "-q", "-am", "work")
	e.wave("the wave went on", "")
}

// A file that only the assembly has below a frozen entry is deleted by the wave's
// freeze, so the checks must not see it either.
func TestStartDropsStaleFrozenFiles(t *testing.T) {
	e := newStartEnv(t)
	run := "ls spec other >> " + vrunQ(e.log) + "; " + vrunRunCmd(os.DevNull)
	e.planPath = vrunPlan(t, []any{map[string]any{"id": "P1", "requirement": "R1", "text": "t", "by": []any{
		map[string]any{"means": "pbt", "check": "c"}, map[string]any{"means": "tests", "check": "o"}}}},
		[]any{vrunCmdCheck("c", run, "spec/"), vrunCmdCheck("o", "true", "other/")})
	e.write("other/keep", "k\n")
	vrunGit(t, e.repo, "add", "-A")
	vrunGit(t, e.repo, "commit", "-q", "-m", "other")
	asm := e.assembly("").Assembly
	vrunWrite(t, filepath.Join(asm, "spec", "stale"), "s\n")
	vrunWrite(t, filepath.Join(asm, "other", "stale"), "s\n")
	vrunGit(t, asm, "add", "-A")
	vrunGit(t, asm, "commit", "-q", "-m", "stale")
	e.verify("other: keep  spec: a.txt ")
}

func TestStartFailureNamesUntrackedFiles(t *testing.T) {
	e := newStartEnv(t)
	run := vrunRunCmd(os.DevNull) + "; test -e helper.new"
	e.planPath = vrunPlan(t, []any{vrunProp("pbt", "c")}, []any{vrunCmdCheck("c", run, "spec/a.txt")})
	e.write("helper.new", "code\n")
	rep := vrunVerify(t, e.planPath, e.repo)
	if rep.Status != verifyFail || len(rep.Problems) != 1 || !strings.Contains(rep.Problems[0], "git does not track (helper.new): git add") {
		t.Fatalf("%+v", rep)
	}
	vrunGit(t, e.repo, "add", "helper.new")
	if rep := vrunVerify(t, e.planPath, e.repo); rep.Status != verifyPass {
		t.Errorf("after git add: %+v", rep)
	}
}

// An upgrade of the tool verifies again, also after the freeze, and the record
// names what ran.
func TestStartToolUpgrade(t *testing.T) {
	e := newStartEnv(t)
	tool := map[string]any{"id": "c", "tool": "vrun-fake", "claims": vrunClaim, "files": []string{"spec/a.txt"}}
	e.planPath = vrunPlan(t, []any{vrunProp("proof", "c")}, []any{tool})
	e.verify("")
	e.wave("verified", "")
	calls := vrunFake.checks
	vrunFake.version = "0.2.0"
	e.wave("upgraded", "", "spec check c was verified with vrun-fake 0.1.0 and its tool is now vrun-fake 0.2.0: run agent-exec plan next")
	e.verify("")
	if vrunFake.checks == calls {
		t.Error("the tool did not run again")
	}
	e.wave("verified again", "")
	recs, err := LoadVerify(e.planPath)
	if err != nil || recs["c"].Tool != "vrun-fake 0.2.0" {
		t.Errorf("record %+v, %v", recs["c"], err)
	}
	vrunFake.missing = true
	e.wave("uninstalled", "")
}
