package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/isolate"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/paths"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/planning"
)

// waveRunRepoPlan records repo as the plan's repository (what plan next --repo
// stores) and returns the plan path, which is never created.
func waveRunRepoPlan(t *testing.T, repo string) string {
	t.Helper()
	plan := filepath.Join(t.TempDir(), "p.json")
	if err := planning.Save(plan, planning.State{Plan: plan, Repo: repo}); err != nil {
		t.Fatal(err)
	}
	return plan
}

// waveRunRepoArgs is a `wave run` for plan without --repo.
func waveRunRepoArgs(t *testing.T, plan string, extra ...string) []string {
	t.Helper()
	state := filepath.Join(t.TempDir(), "s", "state.json")
	return append([]string{"--plan", plan, "--state", state, "--into", "x"}, extra...)
}

// waveRunRepoReport decodes the one JSON report that a refusal writes.
func waveRunRepoReport(t *testing.T, out string) map[string]any {
	t.Helper()
	var rep map[string]any
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("output %q: %v", out, err)
	}
	return rep
}

func TestWaveRunRefusesWorkingDirectoryOutsidePlanRepo(t *testing.T) {
	repoA := waveRunReqRepo(t, false)
	repoB := waveRunReqRepo(t, true)
	root := os.Getenv(isolate.RequestRootEnv)
	plan := waveRunRepoPlan(t, repoA)
	t.Chdir(repoB)
	out, code := runWaveRunReq(t, waveRunRepoArgs(t, plan)...)
	if code != 3 {
		t.Fatalf("exit %d, want 3: %s", code, out)
	}
	rep := waveRunRepoReport(t, out)
	if rep["status"] != "error" || rep["kind"] != "repo" {
		t.Fatalf("report: %v, want the repo refusal", rep)
	}
	want := "the plan was made for " + repoA + " (plan next --repo), but the working directory is in " + repoB + "; run wave run again with --repo " + repoA
	if rep["reason"] != want {
		t.Errorf("reason %q, want %q", rep["reason"], want)
	}
	waveRunReqAssertNoTree(t, repoB, root)
	waveRunReqAssertNoTree(t, repoA, root)
}

func TestWaveRunRepoRefusalTextOutput(t *testing.T) {
	repoA := waveRunReqRepo(t, false)
	repoB := waveRunReqRepo(t, false)
	root := os.Getenv(isolate.RequestRootEnv)
	plan := waveRunRepoPlan(t, repoA)
	t.Chdir(repoB)
	out, code := runWaveRunReq(t, waveRunRepoArgs(t, plan, "--text")...)
	if code != 3 {
		t.Fatalf("exit %d, want 3: %s", code, out)
	}
	line := strings.TrimSuffix(out, "\n")
	if !strings.HasPrefix(line, "wave run error: the plan was made for "+repoA) || strings.Contains(line, "\n") {
		t.Errorf("text output %q, want one `wave run error:` line naming the plan repo", out)
	}
	waveRunReqAssertNoTree(t, repoB, root)
	waveRunReqAssertNoTree(t, repoA, root)
}

func TestWaveRunRepoRefusalOutsideAnyRepository(t *testing.T) {
	repoA := waveRunReqRepo(t, false)
	root := os.Getenv(isolate.RequestRootEnv)
	plan := waveRunRepoPlan(t, repoA)
	dir := paths.RealPath(t.TempDir())
	t.Chdir(dir)
	out, code := runWaveRunReq(t, waveRunRepoArgs(t, plan)...)
	if code != 3 {
		t.Fatalf("exit %d, want 3: %s", code, out)
	}
	rep := waveRunRepoReport(t, out)
	if rep["kind"] != "repo" {
		t.Fatalf("report: %v, want the repo refusal", rep)
	}
	want := "the plan was made for " + repoA + " (plan next --repo), but the working directory is not in a git repository; run wave run again with --repo " + repoA
	if rep["reason"] != want {
		t.Errorf("reason %q, want %q", rep["reason"], want)
	}
	waveRunReqAssertNoTree(t, repoA, root)
}

func TestWaveRunExplicitRepoWinsOverPlanRepo(t *testing.T) {
	repoA := waveRunReqRepo(t, false)
	repoB := waveRunReqRepo(t, false)
	root := os.Getenv(isolate.RequestRootEnv)
	plan := waveRunRepoPlan(t, repoA)
	t.Chdir(repoB)
	out, code := runWaveRunReq(t, waveRunRepoArgs(t, plan, "--repo", repoB)...)
	if code != 2 {
		t.Fatalf("exit %d, want 2: %s", code, out)
	}
	if rep := waveRunRepoReport(t, out); rep["kind"] != "plan" {
		t.Errorf("report: %v, want the plan error", rep)
	}
	waveRunReqAssertNoTree(t, repoB, root)
	waveRunReqAssertNoTree(t, repoA, root)
}

func TestWaveRunWithoutPlanningStateIsNotChecked(t *testing.T) {
	repoB := waveRunReqRepo(t, false)
	root := os.Getenv(isolate.RequestRootEnv)
	plan := filepath.Join(t.TempDir(), "p.json")
	t.Chdir(repoB)
	out, code := runWaveRunReq(t, waveRunRepoArgs(t, plan)...)
	if code != 2 {
		t.Fatalf("exit %d, want 2: %s", code, out)
	}
	if rep := waveRunRepoReport(t, out); rep["kind"] != "plan" {
		t.Errorf("report: %v, want the plan error", rep)
	}
	waveRunReqAssertNoTree(t, repoB, root)
}

func TestWaveRunCorruptPlanningStateIsNotChecked(t *testing.T) {
	repoA := waveRunReqRepo(t, false)
	repoB := waveRunReqRepo(t, false)
	root := os.Getenv(isolate.RequestRootEnv)
	plan := waveRunRepoPlan(t, repoA)
	if err := os.WriteFile(planning.StatePath(plan), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(repoB)
	out, code := runWaveRunReq(t, waveRunRepoArgs(t, plan)...)
	if code != 2 {
		t.Fatalf("exit %d, want 2: %s", code, out)
	}
	if rep := waveRunRepoReport(t, out); rep["kind"] != "plan" {
		t.Errorf("report: %v, want the plan error", rep)
	}
	waveRunReqAssertNoTree(t, repoB, root)
	waveRunReqAssertNoTree(t, repoA, root)
}

func TestWaveRunLinkedWorktreeOfPlanRepoPasses(t *testing.T) {
	repoA := waveRunReqRepo(t, false)
	root := os.Getenv(isolate.RequestRootEnv)
	plan := waveRunRepoPlan(t, repoA)
	wt := filepath.Join(t.TempDir(), "wt")
	landGit(t, repoA, "worktree", "add", "-q", wt, "-b", "side")
	t.Chdir(wt)
	out, code := runWaveRunReq(t, waveRunRepoArgs(t, plan)...)
	if code != 2 {
		t.Fatalf("exit %d, want 2: %s", code, out)
	}
	if rep := waveRunRepoReport(t, out); rep["kind"] != "plan" {
		t.Errorf("report: %v, want the plan error (the repo check passes a linked worktree)", rep)
	}
	entries, err := os.ReadDir(root)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != ".lock" {
			t.Errorf("request root holds %q, want no request workspace", e.Name())
		}
	}
}
