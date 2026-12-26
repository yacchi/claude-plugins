package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/gate"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/gitx"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/isolate"
)

const gateTestRunningLine = `{"status":"running","findings":[],"seconds":0,"reason":""}` + "\n"

// gateTestRepo is a throwaway checkout on main with README.md committed and
// the task t1 in session s1 as a worktree. The returned counter counts the
// children the command starts; a started child stays alive until the test
// ends.
func gateTestRepo(t *testing.T) (repo, tree string, starts *atomic.Int32) {
	t.Helper()
	starts = longJobTestSetup(t, func([]string, string) (int, error) {
		return sleepChild(t)
	})
	t.Setenv("HOME", t.TempDir())
	t.Setenv("ORCHESTRA_CONFIG_ROOT", t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	t.Setenv("GIT_AUTHOR_NAME", "Gate User")
	t.Setenv("GIT_AUTHOR_EMAIL", "gate@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "Gate User")
	t.Setenv("GIT_COMMITTER_EMAIL", "gate@example.com")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ORCHESTRA_REQUEST_ROOT", filepath.Join(tmp, "requests"))
	alive := filepath.Join(tmp, "alive")
	t.Setenv("ORCHESTRA_ALIVE_DIR", alive)
	isolate.SetAliveDir(alive)
	t.Cleanup(func() { isolate.SetAliveDir("") })

	repo = filepath.Join(tmp, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	landGit(t, repo, "init", "-q", "-b", "main")
	landWrite(t, filepath.Join(repo, "README.md"), "hello\n")
	landGit(t, repo, "add", "-A")
	landGit(t, repo, "commit", "-q", "-m", "init")
	res, err := isolate.Create(repo, "t1", isolate.CreateOptions{Backend: isolate.BackendGit, Session: "s1"})
	if err != nil || res.Status != "created" {
		t.Fatalf("create: %+v, %v", res, err)
	}
	return repo, res.Path, starts
}

// gateTestOpts is the gate.Options the command builds for the same flags:
// the resolved root, session s1, no frozen paths and the default timeout.
func gateTestOpts(t *testing.T, repo, task string, owned []string, run string) gate.Options {
	t.Helper()
	root, ok := gitx.RepoRoot(repo)
	if !ok {
		t.Fatalf("%s is not a repository", repo)
	}
	return gate.Options{Root: root, Task: task, Session: "s1", Owned: owned, Run: run, Timeout: 900 * time.Second}
}

// gateTestRun runs the gate command with args as the binary would and
// returns its stdout, its stderr and its exit code.
func gateTestRun(t *testing.T, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	cmd := newGateCmd()
	cmd.SilenceErrors = true
	cmd.SilenceUsage = true
	var out, errb bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errb)
	cmd.SetArgs(args)
	err := cmd.Execute()
	code = report(cmd, err, &errb)
	return out.String(), errb.String(), code
}

// gateTestOneLine checks that out is exactly one line of JSON and decodes it.
func gateTestOneLine(t *testing.T, out string) gate.Result {
	t.Helper()
	if strings.Count(out, "\n") != 1 || !strings.HasSuffix(out, "\n") {
		t.Fatalf("stdout %q is not exactly one line", out)
	}
	var res gate.Result
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("stdout %q does not parse: %v", out, err)
	}
	return res
}

// TestGateFindingTextStaysOneLine: a finding that holds newlines, quotes and
// backticks still comes out as one line of JSON.
func TestGateFindingTextStaysOneLine(t *testing.T) {
	repo, tree, starts := gateTestRepo(t)
	landWrite(t, filepath.Join(tree, "A"), "a\n")
	run := "printf 'one\\ntwo \"three\" `four`\\n'; exit 1"
	opts := gateTestOpts(t, repo, "t1", []string{"A"}, run)
	if err := gateChild(opts, gateKey(opts)); err != nil {
		t.Fatal(err)
	}
	out, _, code := gateTestRun(t, "--task", "t1", "--session", "s1", "--repo", repo,
		"--owned", "A", "--run", run, "--max-wait", "0")
	if code != 1 {
		t.Fatalf("exit %d, want 1 for a failing gate", code)
	}
	res := gateTestOneLine(t, out)
	if res.Status != "fail" || len(res.Findings) != 1 || res.Findings[0].Family != "verification" {
		t.Errorf("result = %+v, want one verification finding", res)
	}
	if n := starts.Load(); n != 0 {
		t.Errorf("starts = %d, want 0: the result was already there", n)
	}
}

// TestGateExitCodes: a passing gate exits 0, a failing gate exits 1 and a gate
// that cannot run exits 3, each with the status the caller reads.
func TestGateExitCodes(t *testing.T) {
	cases := []struct {
		name, task, write, status, reason string
		code                              int
		family                            string
	}{
		{name: "pass", task: "t1", write: "A", status: "pass", code: 0},
		{name: "fail", task: "t1", write: "B", status: "fail", code: 1, family: "ownership"},
		{name: "error", task: "t9", status: "error", code: 3, reason: "no tree for task t9"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			repo, tree, starts := gateTestRepo(t)
			if c.write != "" {
				landWrite(t, filepath.Join(tree, c.write), "x\n")
			}
			opts := gateTestOpts(t, repo, c.task, []string{"A"}, "")
			if err := gateChild(opts, gateKey(opts)); err != nil {
				t.Fatal(err)
			}
			out, _, code := gateTestRun(t, "--task", c.task, "--session", "s1", "--repo", repo,
				"--owned", "A", "--max-wait", "0")
			if code != c.code {
				t.Errorf("exit %d, want %d", code, c.code)
			}
			res := gateTestOneLine(t, out)
			if res.Status != c.status {
				t.Errorf("status %q, want %q", res.Status, c.status)
			}
			if c.reason != "" && res.Reason != c.reason {
				t.Errorf("reason %q, want %q", res.Reason, c.reason)
			}
			if c.family != "" && (len(res.Findings) != 1 || res.Findings[0].Family != c.family) {
				t.Errorf("findings = %+v, want one %s finding", res.Findings, c.family)
			}
			if n := starts.Load(); n != 0 {
				t.Errorf("starts = %d, want 0", n)
			}
		})
	}
}

// TestGateRunningExitsZero: a gate still running at --max-wait prints the
// running line and exits 0, and the child is started once.
func TestGateRunningExitsZero(t *testing.T) {
	repo, _, starts := gateTestRepo(t)
	out, _, code := gateTestRun(t, "--task", "t1", "--session", "s1", "--repo", repo,
		"--owned", "A", "--max-wait", "0")
	if code != 0 {
		t.Errorf("exit %d, want 0 for running", code)
	}
	if out != gateTestRunningLine {
		t.Errorf("stdout %q, want %q", out, gateTestRunningLine)
	}
	if n := starts.Load(); n != 1 {
		t.Errorf("starts = %d, want 1", n)
	}
}

// TestGateResultUsedOnce: a result is answered once. The next call with the
// same arguments starts the gate again instead of answering the old result.
func TestGateResultUsedOnce(t *testing.T) {
	repo, tree, starts := gateTestRepo(t)
	landWrite(t, filepath.Join(tree, "A"), "a\n")
	opts := gateTestOpts(t, repo, "t1", []string{"A"}, "")
	if err := gateChild(opts, gateKey(opts)); err != nil {
		t.Fatal(err)
	}
	args := []string{"--task", "t1", "--session", "s1", "--repo", repo, "--owned", "A", "--max-wait", "0"}

	out, _, code := gateTestRun(t, args...)
	if code != 0 || gateTestOneLine(t, out).Status != "pass" {
		t.Fatalf("first call: exit %d, stdout %q; want the pass result", code, out)
	}
	if n := starts.Load(); n != 0 {
		t.Fatalf("starts after the result = %d, want 0", n)
	}

	out, _, code = gateTestRun(t, args...)
	if code != 0 || out != gateTestRunningLine {
		t.Errorf("second call: exit %d, stdout %q; want running", code, out)
	}
	if n := starts.Load(); n != 1 {
		t.Errorf("starts = %d, want 1", n)
	}
}

// TestGateEmptyOwnedIsUsage: an --owned that names no path is a usage error,
// not "nothing is owned", and prints no result line.
func TestGateEmptyOwnedIsUsage(t *testing.T) {
	for _, owned := range []string{"", " , "} {
		t.Run("owned="+owned, func(t *testing.T) {
			repo, _, starts := gateTestRepo(t)
			out, stderr, code := gateTestRun(t, "--task", "t1", "--session", "s1", "--repo", repo,
				"--owned", owned, "--max-wait", "0")
			if code != 2 {
				t.Errorf("exit %d, want 2", code)
			}
			if out != "" {
				t.Errorf("stdout %q, want nothing", out)
			}
			if got := strings.TrimSpace(stderr); got != "agent-exec: gate: --owned must name at least one path" {
				t.Errorf("stderr %q", got)
			}
			if n := starts.Load(); n != 0 {
				t.Errorf("starts = %d, want 0", n)
			}
		})
	}
}
