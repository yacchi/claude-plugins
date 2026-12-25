package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/spf13/cobra"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/planning"
)

// planVerifyTestCheck is a spec check that answers for the reference variant
// and refutes every other variant. Its broken variant is named bad and its
// reach class is seen.
const planVerifyTestCheck = `case "$ORCHESTRA_VERIFY_VARIANT" in
reference) printf '%s\n' '{"property":"P1","outcome":"no-counterexample","cases":5,"classes":{"seen":5}}' >> "$ORCHESTRA_VERIFY_OUT"; exit 0 ;;
*) printf '%s\n' '{"property":"P1","outcome":"refuted","counterexample":"x"}' >> "$ORCHESTRA_VERIFY_OUT"; exit 1 ;;
esac
`

// planVerifyTestSurvivingCheck is planVerifyTestCheck with the broken variant
// bad answering like the reference: the check lets it through.
const planVerifyTestSurvivingCheck = `case "$ORCHESTRA_VERIFY_VARIANT" in
bad) printf '%s\n' '{"property":"P1","outcome":"no-counterexample","cases":5,"classes":{"seen":5}}' >> "$ORCHESTRA_VERIFY_OUT"; exit 0 ;;
reference) printf '%s\n' '{"property":"P1","outcome":"no-counterexample","cases":5,"classes":{"seen":5}}' >> "$ORCHESTRA_VERIFY_OUT"; exit 0 ;;
*) exit 1 ;;
esac
`

// planVerifyTestSetup isolates the state and config directories, and replaces
// the child starter. The returned counter counts the children started.
func planVerifyTestSetup(t *testing.T, fake func(args []string, logPath string) (int, error)) *atomic.Int32 {
	t.Helper()
	hookCmdIsolate(t)
	t.Setenv("ORCHESTRA_CONFIG_ROOT", t.TempDir())
	return longJobTestSetup(t, fake)
}

// planVerifyTestGit runs git in dir with neutral identity values.
func planVerifyTestGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	full := append([]string{"-C", dir, "-c", "user.name=tester", "-c", "user.email=tester@example.test", "-c", "commit.gpgsign=false"}, args...)
	if out, err := exec.Command("git", full...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// planVerifyTestRepo is a repository with the check script committed.
func planVerifyTestRepo(t *testing.T, script string) string {
	t.Helper()
	repo := t.TempDir()
	planVerifyTestGit(t, repo, "init", "-q")
	landWrite(t, filepath.Join(repo, "check.sh"), script)
	planVerifyTestGit(t, repo, "add", "-A")
	planVerifyTestGit(t, repo, "commit", "-q", "-m", "init")
	return repo
}

// planVerifyTestPlan writes a plan outside the repository whose one property
// P1 is established by one pbt check. The check's broken variant is bad.
func planVerifyTestPlan(t *testing.T, props string) string {
	t.Helper()
	dir := t.TempDir()
	if props == "" {
		props = `[{"id":"P1","requirement":"R1","text":"b","by":[{"means":"pbt","check":"c"}]}]`
	}
	body := `{"commit_message":"feat: x",
 "requirements":[{"id":"R1","text":"a"}],
 "properties":` + props + `,
 "spec_checks":[{"id":"c","run":"sh check.sh","files":["check.sh"],"broken":["bad"],"reach":["seen"]}],
 "interfaces":[],
 "packages":[{"id":"a","spec":"specs/a.md","cls":"light","brief":"b","risks":[],"est_seconds":60,"files_owned":["a.go"],"verification":"true","interfaces":[],"properties":["P1"]}]}`
	if err := os.MkdirAll(filepath.Join(dir, "specs"), 0o755); err != nil {
		t.Fatal(err)
	}
	landWrite(t, filepath.Join(dir, "specs", "a.md"), "# a\n")
	file := filepath.Join(dir, "plan.json")
	landWrite(t, file, body)
	return file
}

// planVerifyTestRun runs `plan verify` with args and returns its stdout,
// its stderr and its exit code.
func planVerifyTestRun(t *testing.T, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	// The command sits under the plan group of a root, so it names itself
	// "plan verify" as the binary does.
	grp := groupCommand("plan", "the planning stages")
	grp.AddCommand(newPlanVerifyCmd())
	cmd := &cobra.Command{Use: "agent-exec"}
	cmd.AddCommand(grp)
	cmd.SilenceErrors = true
	cmd.SilenceUsage = true
	var out, errb bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errb)
	cmd.SetArgs(append([]string{"plan", "verify"}, args...))
	err := cmd.Execute()
	code = report(cmd, err, &errb)
	return out.String(), errb.String(), code
}

// planVerifyTestCollect runs the child for the plan and repo, as the detached
// process would, and then calls the command, which must find the outcome
// already left and start nothing.
func planVerifyTestCollect(t *testing.T, planPath, repo string, checks ...string) (stdout, stderr string, code int) {
	t.Helper()
	abs, err := filepath.Abs(planPath)
	if err != nil {
		t.Fatal(err)
	}
	o := planning.VerifyOptions{Repo: repo, Checks: checks}
	if err := planVerifyChild("plan verify", planPath, o, planVerifyKey(abs, checks)); err != nil {
		t.Fatalf("child: %v", err)
	}
	args := []string{"--plan", planPath, "--repo", repo}
	for _, id := range checks {
		args = append(args, "--check", id)
	}
	return planVerifyTestRun(t, args...)
}

// planVerifyTestOneLine is the stdout of a command that printed one JSON line.
func planVerifyTestOneLine(t *testing.T, stdout string) map[string]any {
	t.Helper()
	if n := strings.Count(stdout, "\n"); n != 1 || !strings.HasSuffix(stdout, "\n") {
		t.Fatalf("stdout is %d lines, want exactly one: %q", n, stdout)
	}
	var v map[string]any
	if err := json.Unmarshal([]byte(stdout), &v); err != nil {
		t.Fatalf("stdout is not JSON: %v: %q", err, stdout)
	}
	return v
}

// TestPlanVerifyPassingCheckExitsZero: the reference answers and the broken
// variant is refuted, so the report is pass, one line, exit 0.
func TestPlanVerifyPassingCheckExitsZero(t *testing.T) {
	starts := planVerifyTestSetup(t, func([]string, string) (int, error) {
		return 0, errors.New("no child expected")
	})
	repo := planVerifyTestRepo(t, planVerifyTestCheck)
	planPath := planVerifyTestPlan(t, "")

	stdout, stderr, code := planVerifyTestCollect(t, planPath, repo)
	if code != 0 {
		t.Fatalf("exit %d, want 0; stderr %q", code, stderr)
	}
	if v := planVerifyTestOneLine(t, stdout); v["status"] != "pass" {
		t.Fatalf("status = %v, want pass", v["status"])
	}
	if starts.Load() != 0 {
		t.Fatalf("%d children started, want 0: the outcome was already left", starts.Load())
	}
}

// TestPlanVerifySurvivingBrokenVariantExitsOne: a broken variant that the
// check lets through is a failing report, named in problems, exit 1.
func TestPlanVerifySurvivingBrokenVariantExitsOne(t *testing.T) {
	planVerifyTestSetup(t, func([]string, string) (int, error) {
		return 0, errors.New("no child expected")
	})
	repo := planVerifyTestRepo(t, planVerifyTestSurvivingCheck)
	planPath := planVerifyTestPlan(t, "")

	stdout, _, code := planVerifyTestCollect(t, planPath, repo)
	if code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	v := planVerifyTestOneLine(t, stdout)
	if v["status"] != "fail" {
		t.Fatalf("status = %v, want fail", v["status"])
	}
	problems, _ := v["problems"].([]any)
	if len(problems) == 0 || !strings.Contains(stdout, "bad") {
		t.Fatalf("problems do not name the surviving variant: %q", stdout)
	}
}

// TestPlanVerifyRunningLineExitsZero: a call that reaches --max-wait before
// the child leaves its outcome prints the running line and exits 0. The
// caller calls again, so a non-zero exit would read as a failure.
func TestPlanVerifyRunningLineExitsZero(t *testing.T) {
	starts := planVerifyTestSetup(t, func([]string, string) (int, error) {
		return sleepChild(t)
	})
	repo := planVerifyTestRepo(t, planVerifyTestCheck)
	planPath := planVerifyTestPlan(t, "")

	stdout, stderr, code := planVerifyTestRun(t, "--plan", planPath, "--repo", repo, "--max-wait", "0")
	if code != 0 {
		t.Fatalf("exit %d, want 0; stderr %q", code, stderr)
	}
	if stdout != planVerifyRunning+"\n" {
		t.Fatalf("stdout = %q, want the running line", stdout)
	}
	if starts.Load() != 1 {
		t.Fatalf("%d children started, want 1", starts.Load())
	}
}

// TestPlanVerifyUnknownCheckExitsTwo: an unknown --check id is a usage error,
// exit 2, and no child is started for it.
func TestPlanVerifyUnknownCheckExitsTwo(t *testing.T) {
	starts := planVerifyTestSetup(t, func([]string, string) (int, error) {
		return 0, errors.New("no child expected")
	})
	repo := planVerifyTestRepo(t, planVerifyTestCheck)
	planPath := planVerifyTestPlan(t, "")

	stdout, stderr, code := planVerifyTestRun(t, "--plan", planPath, "--repo", repo, "--check", "nosuch")
	if code != 2 {
		t.Fatalf("exit %d, want 2", code)
	}
	if want := "agent-exec: plan verify: unknown spec check nosuch\n"; stderr != want {
		t.Fatalf("stderr = %q, want %q", stderr, want)
	}
	if stdout != "" {
		t.Fatalf("stdout = %q, want nothing", stdout)
	}
	if starts.Load() != 0 {
		t.Fatalf("%d children started, want 0", starts.Load())
	}
}

// TestPlanVerifyInvalidPlanExitsThree: a property without means is an invalid
// plan, exit 3, and nothing is started.
func TestPlanVerifyInvalidPlanExitsThree(t *testing.T) {
	starts := planVerifyTestSetup(t, func([]string, string) (int, error) {
		return 0, errors.New("no child expected")
	})
	repo := planVerifyTestRepo(t, planVerifyTestCheck)
	planPath := planVerifyTestPlan(t, `[{"id":"P1","requirement":"R1","text":"b","by":[]}]`)

	_, _, code := planVerifyTestRun(t, "--plan", planPath, "--repo", repo)
	if code != 3 {
		t.Fatalf("exit %d, want 3", code)
	}
	if starts.Load() != 0 {
		t.Fatalf("%d children started, want 0", starts.Load())
	}
}

// TestPlanVerifyKeyIgnoresCheckOrder: the same checks in another order, with a
// repeat, name the same work; the caller's slice is left as it was.
func TestPlanVerifyKeyIgnoresCheckOrder(t *testing.T) {
	checks := []string{"b", "a", "b"}
	if planVerifyKey("/p/plan.json", checks) != planVerifyKey("/p/plan.json", []string{"a", "b"}) {
		t.Fatal("key depends on the order or repeats of the checks")
	}
	if !slices.Equal(checks, []string{"b", "a", "b"}) {
		t.Fatalf("caller's checks changed to %v", checks)
	}
	if planVerifyKey("/p/plan.json", nil) == planVerifyKey("/q/plan.json", nil) {
		t.Fatal("key does not depend on the plan path")
	}
}
