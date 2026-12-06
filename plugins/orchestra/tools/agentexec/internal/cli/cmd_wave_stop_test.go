package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/hostref"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/isolate"
)

// TestWaveStopClosesAGoneRunnersSessions covers the two halves of stop's
// session release: a gone runner's herdr workspace is closed by the CLI,
// and a live runner's is left for the runner itself to close.
func TestWaveStopClosesAGoneRunnersSessions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake herdr is a #!/bin/sh script")
	}

	// stateDirWithTree makes a state dir whose herdr registry points at a
	// tree holding a recorded herdr session, and returns the state path and
	// the fake herdr's call log.
	stateDirWithTree := func(t *testing.T) (stateDir, statePath, logPath string) {
		t.Helper()
		stateDir = t.TempDir()
		statePath = filepath.Join(stateDir, "state.json")
		if err := os.WriteFile(statePath, []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}

		tree := t.TempDir()
		if out, err := exec.Command("git", "-C", tree, "init", "-q").CombinedOutput(); err != nil {
			t.Fatalf("git init: %v: %s", err, out)
		}
		binDir := t.TempDir()
		bin := filepath.Join(binDir, "herdr")
		logPath = filepath.Join(binDir, "calls.log")
		script := fmt.Sprintf("#!/bin/sh\necho \"$*\" >> %q\n", logPath)
		if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		ref := hostref.Ref{
			Host:      hostref.Herdr,
			Binary:    bin,
			Session:   "orchestra-abcdef12",
			Home:      t.TempDir(),
			Workspace: "w1",
			Agent:     "p-a",
		}
		if err := isolate.WriteHostSession(tree, ref); err != nil {
			t.Fatal(err)
		}

		registry := fmt.Sprintf(`{"a": {"worktree": %q}}`, tree)
		if err := os.WriteFile(filepath.Join(stateDir, "herdr-sessions.json"), []byte(registry), 0o644); err != nil {
			t.Fatal(err)
		}
		return stateDir, statePath, logPath
	}

	t.Run("gone runner", func(t *testing.T) {
		_, statePath, logPath := stateDirWithTree(t)

		stdout, stderr, code := planDirRun(t, "wave", "stop", "--state", statePath)
		if code != 0 {
			t.Fatalf("exit %d, stderr %q", code, stderr)
		}
		var got struct {
			StopRequested bool     `json:"stop_requested"`
			Closed        []string `json:"closed"`
		}
		if err := json.Unmarshal([]byte(stdout), &got); err != nil {
			t.Fatalf("stdout %q is not JSON: %v", stdout, err)
		}
		if !got.StopRequested || len(got.Closed) != 1 || got.Closed[0] != "a" {
			t.Fatalf("stdout = %q, want stop_requested and closed [a]", stdout)
		}
		log, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(log), "workspace close w1") {
			t.Fatalf("herdr log %q lacks workspace close", log)
		}
	})

	t.Run("live runner", func(t *testing.T) {
		stateDir, statePath, logPath := stateDirWithTree(t)
		record := fmt.Sprintf(`{"pid": %d, "started_at": %d, "argv": ["agent-exec", "wave", "run", "--state", %q]}`,
			os.Getpid(), testStart, statePath)
		if err := os.WriteFile(filepath.Join(stateDir, "runner.pid"), []byte(record), 0o644); err != nil {
			t.Fatal(err)
		}

		stdout, stderr, code := planDirRun(t, "wave", "stop", "--state", statePath)
		if code != 0 {
			t.Fatalf("exit %d, stderr %q", code, stderr)
		}
		if stdout != "{\"stop_requested\": true}\n" {
			t.Fatalf("stdout = %q, want the bare stop line", stdout)
		}
		if _, err := os.Stat(logPath); err == nil {
			t.Fatal("the CLI closed a live runner's session")
		}
	})
}
