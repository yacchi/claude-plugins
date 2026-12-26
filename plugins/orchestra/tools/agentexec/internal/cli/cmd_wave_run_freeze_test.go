package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/isolate"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/plan"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/runner"
)

const waveRunFreezeNotFrozen = "the plan's spec checks are not frozen: run agent-exec plan next until it answers done"

// waveRunFreezePlanBody is a plan whose only spec check covers spec/.
const waveRunFreezePlanBody = `{"packages":[{"id":"a","spec":"a.md","cls":"light","depends_on":[],"files_owned":["a.txt"],"verification":"true"}],
 "spec_checks":[{"id":"c","run":"true","files":["spec/"]}]}`

// waveRunFreezeRepo is a repository with spec/a.txt committed. It returns the
// repository and the request root.
func waveRunFreezeRepo(t *testing.T) (string, string) {
	t.Helper()
	repo := waveRunReqRepo(t, false)
	root := os.Getenv(isolate.RequestRootEnv)
	if err := os.MkdirAll(filepath.Join(repo, "spec"), 0o755); err != nil {
		t.Fatal(err)
	}
	landWrite(t, filepath.Join(repo, "spec", "a.txt"), "x\n")
	landGit(t, repo, "add", "-A")
	landGit(t, repo, "commit", "-q", "-m", "spec")
	return repo, root
}

// waveRunFreezePlan writes a plan with body beside its spec a.md, in a
// directory of its own, and returns the plan path.
func waveRunFreezePlan(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	landWrite(t, filepath.Join(dir, "a.md"), "# a\n")
	file := filepath.Join(dir, "p.json")
	landWrite(t, file, body)
	return file
}

// waveRunFreezeArgs is a `wave run` of planPath with its state in a directory
// of its own. It returns the arguments and the state path.
func waveRunFreezeArgs(t *testing.T, planPath string, extra ...string) ([]string, string) {
	t.Helper()
	state := filepath.Join(t.TempDir(), "s", "state.json")
	args := []string{"--plan", planPath, "--state", state, "--into", "x"}
	return append(args, extra...), state
}

// waveRunFreezeAssertNoStateDir fails when the state directory was created.
func waveRunFreezeAssertNoStateDir(t *testing.T, state string) {
	t.Helper()
	if _, err := os.Stat(filepath.Dir(state)); !os.IsNotExist(err) {
		t.Errorf("state directory %s exists, want none", filepath.Dir(state))
	}
}

// waveRunFreezeAssertRefusal checks the freeze refusal in a run's output.
func waveRunFreezeAssertRefusal(t *testing.T, out string, code int, reason string) {
	t.Helper()
	if code != 3 {
		t.Fatalf("exit %d, want 3: %s", code, out)
	}
	rep := waveRunRepoReport(t, out)
	if rep["status"] != "error" || rep["kind"] != "freeze" {
		t.Fatalf("report: %v, want the freeze refusal", rep)
	}
	if rep["reason"] != reason {
		t.Errorf("reason %q, want %q", rep["reason"], reason)
	}
}

func TestWaveRunFreezeRefusesUnfrozenSpec(t *testing.T) {
	repo, root := waveRunFreezeRepo(t)
	planPath := waveRunFreezePlan(t, waveRunFreezePlanBody)
	args, state := waveRunFreezeArgs(t, planPath, "--repo", repo)
	out, code := runWaveRunReq(t, args...)
	waveRunFreezeAssertRefusal(t, out, code, waveRunFreezeNotFrozen)
	waveRunReqAssertNoTree(t, repo, root)
	waveRunFreezeAssertNoStateDir(t, state)
}

func TestWaveRunFreezeRefusesUnfrozenSpecDetached(t *testing.T) {
	repo, root := waveRunFreezeRepo(t)
	planPath := waveRunFreezePlan(t, waveRunFreezePlanBody)
	args, state := waveRunFreezeArgs(t, planPath, "--repo", repo, "--detach")
	out, code := runWaveRunReq(t, args...)
	waveRunFreezeAssertRefusal(t, out, code, waveRunFreezeNotFrozen)
	waveRunReqAssertNoTree(t, repo, root)
	waveRunFreezeAssertNoStateDir(t, state)
}

func TestWaveRunFreezeRefusesUnfrozenSpecFromRepoDirectory(t *testing.T) {
	repo, root := waveRunFreezeRepo(t)
	planPath := waveRunFreezePlan(t, waveRunFreezePlanBody)
	t.Chdir(repo)
	args, state := waveRunFreezeArgs(t, planPath)
	out, code := runWaveRunReq(t, args...)
	waveRunFreezeAssertRefusal(t, out, code, waveRunFreezeNotFrozen)
	waveRunReqAssertNoTree(t, repo, root)
	waveRunFreezeAssertNoStateDir(t, state)
}

func TestWaveRunFreezeRefusesChangedSpec(t *testing.T) {
	repo, root := waveRunFreezeRepo(t)
	planPath := waveRunFreezePlan(t, waveRunFreezePlanBody)
	p, err := plan.Load(planPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plan.WriteFreeze(planPath, repo, plan.Start{}, p, nil); err != nil {
		t.Fatal(err)
	}
	landWrite(t, filepath.Join(repo, "spec", "a.txt"), "y\n")
	args, state := waveRunFreezeArgs(t, planPath, "--repo", repo)
	out, code := runWaveRunReq(t, args...)
	want := "the frozen spec changed since it was verified (spec/a.txt): run agent-exec plan next until it answers done"
	waveRunFreezeAssertRefusal(t, out, code, want)
	waveRunReqAssertNoTree(t, repo, root)
	waveRunFreezeAssertNoStateDir(t, state)
}

func TestWaveRunFreezeAllowsFrozenSpec(t *testing.T) {
	repo, _ := waveRunFreezeRepo(t)
	planPath := waveRunFreezePlan(t, waveRunFreezePlanBody)
	p, err := plan.Load(planPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plan.WriteFreeze(planPath, repo, plan.Start{}, p, nil); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := waveRunFreezeCheck(&buf, runner.Options{Plan: planPath, Repo: repo, Into: "x"}, false); err != nil {
		t.Fatalf("frozen spec refused: %v", err)
	}
	if buf.Len() != 0 {
		t.Errorf("output %q, want none", buf.String())
	}
}

func TestWaveRunFreezeIgnoresPlanWithoutSpecChecks(t *testing.T) {
	repo, _ := waveRunFreezeRepo(t)
	planPath := waveRunFreezePlan(t, `{"packages":[{"id":"a","spec":"a.md","cls":"light","depends_on":[],"files_owned":["a.txt"],"verification":"true"}]}`)
	var buf bytes.Buffer
	if err := waveRunFreezeCheck(&buf, runner.Options{Plan: planPath, Repo: repo, Into: "x"}, false); err != nil {
		t.Fatalf("plan without spec checks refused: %v", err)
	}
	if buf.Len() != 0 {
		t.Errorf("output %q, want none", buf.String())
	}
}

func TestWaveRunFreezeIgnoresChecksWithoutFiles(t *testing.T) {
	repo, _ := waveRunFreezeRepo(t)
	planPath := waveRunFreezePlan(t, `{"packages":[{"id":"a","spec":"a.md","cls":"light","depends_on":[],"files_owned":["a.txt"],"verification":"true"}],
 "spec_checks":[{"id":"c","run":"true"}]}`)
	var buf bytes.Buffer
	if err := waveRunFreezeCheck(&buf, runner.Options{Plan: planPath, Repo: repo, Into: "x"}, false); err != nil {
		t.Fatalf("check without files refused: %v", err)
	}
	if buf.Len() != 0 {
		t.Errorf("output %q, want none", buf.String())
	}
}

// The checks ran on the checkout with its uncommitted edit, so a start from HEAD
// is refused before anything is created.
func TestWaveRunFreezeRefusesAStartThatWasNotVerified(t *testing.T) {
	repo, root := waveRunFreezeRepo(t)
	planPath := waveRunFreezePlan(t, `{"requirements":[{"id":"R1","text":"r"}],
 "properties":[{"id":"P1","requirement":"R1","text":"p","by":[{"means":"pbt","check":"c"}]}],
 "packages":[{"id":"a","spec":"a.md","cls":"light","depends_on":[],"files_owned":["a.txt"],"verification":"true","properties":["P1"]}],
 "spec_checks":[{"id":"c","run":"true","files":["spec/"]}]}`)
	landWrite(t, filepath.Join(repo, "README.md"), "edited\n")
	p, err := plan.Load(planPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plan.WriteFreeze(planPath, repo, plan.Start{}, p, nil); err != nil {
		t.Fatal(err)
	}
	args, state := waveRunFreezeArgs(t, planPath, "--repo", repo, "--uncommitted", "ignore")
	out, code := runWaveRunReq(t, args...)
	waveRunFreezeAssertRefusal(t, out, code, "--uncommitted ignore starts the wave from HEAD, but the spec checks ran on the checkout with your uncommitted changes: "+
		"run agent-exec isolate request start --repo "+repo+" --uncommitted ignore, then agent-exec plan next until it answers done, then this command again")
	waveRunReqAssertNoTree(t, repo, root)
	waveRunFreezeAssertNoStateDir(t, state)

	var buf bytes.Buffer
	if err := waveRunFreezeCheck(&buf, runner.Options{Plan: planPath, Repo: repo, Into: "x", Uncommitted: "include"}, false); err != nil || buf.Len() != 0 {
		t.Errorf("the verified start: %v %s", err, buf.String())
	}
}
