package cli

import (
	"errors"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/fsutil"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/watch"
)

const longJobTestKey = "c0ffee"

// longJobTestSetup gives the test its own state directory and replaces
// startJob. The returned counter counts the starts.
func longJobTestSetup(t *testing.T, fake func(args []string, logPath string) (int, error)) *atomic.Int32 {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	if err := os.MkdirAll(longJobsDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	orig := startJob
	startJob = func(args []string, logPath string) (int, error) {
		calls.Add(1)
		return fake(args, logPath)
	}
	t.Cleanup(func() { startJob = orig })
	return &calls
}

// sleepChild starts a process that runs for a while, so its pid is alive
// and started now. It is killed when the test ends.
func sleepChild(t *testing.T) (int, error) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs sleep(1)")
	}
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return cmd.Process.Pid, nil
}

// exitedChild runs a process to its end and returns its pid: a pid that is
// no longer alive.
func exitedChild(t *testing.T) int {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs true(1)")
	}
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	return cmd.Process.Pid
}

// TestLongJobOneChildForConcurrentCalls: two calls at once start one child.
func TestLongJobOneChildForConcurrentCalls(t *testing.T) {
	calls := longJobTestSetup(t, func([]string, string) (int, error) {
		return sleepChild(t)
	})
	job := longJob{Key: longJobTestKey, Args: []string{"plan", "verify"}}
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, running, err := job.wait(0); err != nil || !running {
				t.Errorf("wait(0) = running %v, err %v; want running, no error", running, err)
			}
		}()
	}
	wg.Wait()
	if n := calls.Load(); n != 1 {
		t.Errorf("starts = %d, want 1", n)
	}
}

// TestLongJobReusedPidIsNotTheChild: a live pid that started an hour before
// the record says is another process; the job is started again.
func TestLongJobReusedPidIsNotTheChild(t *testing.T) {
	calls := longJobTestSetup(t, func([]string, string) (int, error) {
		return sleepChild(t)
	})
	other, err := sleepChild(t)
	if err != nil {
		t.Fatal(err)
	}
	stale := time.Now().Unix() - 3600
	if watch.StartedAt(other, stale) {
		// Without ps the start time is unknown and the pid alone decides.
		t.Skip("ps cannot read process start times here, so a reused pid cannot be told apart")
	}
	dir := longJobsDir()
	rec := jobRecord{PID: other, StartedAt: stale, Tries: 1}
	if err := fsutil.AtomicWriteJSON(longJobRecordPath(dir, longJobTestKey), rec, 0o600); err != nil {
		t.Fatal(err)
	}
	job := longJob{Key: longJobTestKey, Args: []string{"plan", "verify"}}
	if _, running, err := job.wait(0); err != nil || !running {
		t.Fatalf("wait(0) = running %v, err %v; want running, no error", running, err)
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("starts = %d, want 1 (the reused pid must not count as the child)", n)
	}
	rec, ok := readLongJobRecord(dir, longJobTestKey)
	if !ok || rec.PID == other {
		t.Errorf("record = %+v, ok %v; want a new child's pid", rec, ok)
	}
}

// TestLongJobResultIsUsedUp: a result is returned once; the next call starts
// the work anew rather than returning it again.
func TestLongJobResultIsUsedUp(t *testing.T) {
	calls := longJobTestSetup(t, func([]string, string) (int, error) {
		return sleepChild(t)
	})
	job := longJob{Key: longJobTestKey, Args: []string{"gate"}}
	if _, running, err := job.wait(0); err != nil || !running {
		t.Fatalf("first wait(0) = running %v, err %v; want running, no error", running, err)
	}
	if err := finishJob(longJobTestKey, []byte("{\"a\":1}\n")); err != nil {
		t.Fatal(err)
	}
	got, running, err := job.wait(0)
	if err != nil || running || string(got) != "{\"a\":1}\n" {
		t.Fatalf("wait(0) after finishJob = %q, running %v, err %v; want the result", got, running, err)
	}
	if _, running, err := job.wait(0); err != nil || !running {
		t.Errorf("wait(0) after the result = running %v, err %v; want a new run started", running, err)
	}
	if n := calls.Load(); n != 2 {
		t.Errorf("starts = %d, want 2", n)
	}
}

// TestLongJobDeadChildStartedOnceMore: a child that dies at once is started
// one more time, then the call reports why it died.
func TestLongJobDeadChildStartedOnceMore(t *testing.T) {
	calls := longJobTestSetup(t, func(_ []string, logPath string) (int, error) {
		if err := os.WriteFile(logPath, []byte("starting\npanic: boom\n"), 0o600); err != nil {
			return 0, err
		}
		return exitedChild(t), nil
	})
	job := longJob{Key: longJobTestKey, Args: []string{"plan", "verify"}}
	for i := 1; i <= 2; i++ {
		if _, running, err := job.wait(0); err != nil || !running {
			t.Fatalf("call %d: running %v, err %v; want running, no error", i, running, err)
		}
	}
	_, running, err := job.wait(0)
	if err == nil || err.Error() != "the process died: panic: boom" || running {
		t.Fatalf("third call: running %v, err %v; want the died error", running, err)
	}
	if n := calls.Load(); n != 2 {
		t.Errorf("starts = %d, want 2", n)
	}
	if _, running, err := job.wait(0); err != nil || !running {
		t.Errorf("call after the error: running %v, err %v; want a fresh start", running, err)
	}
	if n := calls.Load(); n != 3 {
		t.Errorf("starts after the error = %d, want 3", n)
	}
}

// TestLongJobResultOfExitedChild: a child that wrote its result and exited is
// returned, not reported as died.
func TestLongJobResultOfExitedChild(t *testing.T) {
	calls := longJobTestSetup(t, func(args []string, _ string) (int, error) {
		pid := exitedChild(t)
		if err := finishJob(args[len(args)-1], []byte("{\"ok\":true}\n")); err != nil {
			return 0, err
		}
		return pid, nil
	})
	job := longJob{Key: longJobTestKey, Args: []string{"gate"}}
	if _, running, err := job.wait(0); err != nil || !running {
		t.Fatalf("first wait(0) = running %v, err %v; want running, no error", running, err)
	}
	got, running, err := job.wait(0)
	if err != nil || running || string(got) != "{\"ok\":true}\n" {
		t.Fatalf("second wait(0) = %q, running %v, err %v; want the result", got, running, err)
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("starts = %d, want 1", n)
	}
}

// TestLongJobMaxWaitRange: 0 to 170 seconds are allowed; the rest are refused
// with exit code 2.
func TestLongJobMaxWaitRange(t *testing.T) {
	for _, s := range []int{0, 170} {
		if err := checkMaxWait("plan verify", s); err != nil {
			t.Errorf("checkMaxWait(%d) = %v, want nil", s, err)
		}
	}
	for _, s := range []int{-1, 171} {
		var ee *ExitError
		err := checkMaxWait("plan verify", s)
		if !errors.As(err, &ee) || ee.Code != 2 {
			t.Errorf("checkMaxWait(%d) = %v, want an exit-2 error", s, err)
		}
	}
}
