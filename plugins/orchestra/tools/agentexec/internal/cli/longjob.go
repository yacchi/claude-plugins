package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/fsutil"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/paths"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/procx"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/watch"
)

// A long job is work that may outlast one Bash call: Claude Code moves a
// foreground call to the background after 180 s. The work runs in a detached
// child (`agent-exec <args> --child KEY`), and each call only waits a while
// for the child's result, so a caller that repeats the call collects it.

// longJobKeyRe is the shape of a job key. A key names files in the jobs
// directory, so anything else is refused.
var longJobKeyRe = regexp.MustCompile(`^[0-9a-f]{1,64}$`)

// longJobRecordAge is how long a job's files are kept before a call sweeps
// them away.
const longJobRecordAge = 24 * time.Hour

// startJob starts the detached child. Tests replace it: a test binary must
// not start itself.
var startJob = startJobChild

// longJob names one piece of work. Key identifies it across calls; Args are
// this binary's arguments that do the work in the child.
type longJob struct {
	Key  string
	Args []string
}

// jobRecord is <key>.json: the child's pid, when it was started (epoch
// seconds) and how many times this job has been started.
type jobRecord struct {
	PID       int   `json:"pid"`
	StartedAt int64 `json:"started_at"`
	Tries     int   `json:"tries"`
}

// jobOutcome is what one round of wait decided. end means the call returns
// now with result, running or err; otherwise the call waits on.
type jobOutcome struct {
	result  []byte
	running bool
	err     error
	end     bool
}

// wait returns the job's result when the child has left one, and otherwise
// reports the job as running once maxWait has passed. The first call starts
// the child. A child that dies without a result is started once more; a
// second death is an error.
func (j longJob) wait(maxWait time.Duration) (result []byte, running bool, err error) {
	if err := checkLongJobKey(j.Key); err != nil {
		return nil, false, err
	}
	dir := longJobsDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, false, err
	}
	cleanLongJobs(dir)
	begun := time.Now()
	for first := true; ; first = false {
		out := j.round(dir, first)
		if out.end {
			return out.result, out.running, out.err
		}
		left := maxWait - time.Since(begun)
		if left <= 0 {
			return nil, true, nil
		}
		time.Sleep(min(200*time.Millisecond, left))
	}
}

// round makes one check of the job under its lock. The record is read before
// the result: a child that wrote its result and exited is returned, never
// taken for dead.
func (j longJob) round(dir string, first bool) jobOutcome {
	unlock, err := fsutil.Lock(filepath.Join(dir, j.Key+".lock"), fsutil.Exclusive, 30*time.Second)
	if err != nil {
		return jobOutcome{err: err, end: true}
	}
	defer func() { _ = unlock() }()

	rec, hasRec := readLongJobRecord(dir, j.Key)
	alive := hasRec && watch.StartedAt(rec.PID, rec.StartedAt)

	resPath := filepath.Join(dir, j.Key+".result")
	data, err := os.ReadFile(resPath)
	switch {
	case err == nil:
		_ = os.Remove(resPath)
		_ = os.Remove(longJobRecordPath(dir, j.Key))
		return jobOutcome{result: data, end: true}
	case !errors.Is(err, fs.ErrNotExist):
		return jobOutcome{err: err, end: true}
	}

	if !hasRec {
		// Without a record, a later call finds the result already used up by
		// an earlier one: the work is not started again.
		if !first {
			return jobOutcome{running: true, end: true}
		}
		return j.start(dir, 1)
	}
	if alive {
		return jobOutcome{}
	}
	if rec.Tries < 2 {
		return j.start(dir, rec.Tries+1)
	}
	_ = os.Remove(longJobRecordPath(dir, j.Key))
	return jobOutcome{err: fmt.Errorf("the process died: %s", lastLongJobLogLine(filepath.Join(dir, j.Key+".log"))), end: true}
}

// start starts the child and records it as the given try.
func (j longJob) start(dir string, tries int) jobOutcome {
	at := time.Now().Unix()
	args := append(append([]string(nil), j.Args...), "--child", j.Key)
	pid, err := startJob(args, filepath.Join(dir, j.Key+".log"))
	if err != nil {
		_ = os.Remove(longJobRecordPath(dir, j.Key))
		return jobOutcome{err: err, end: true}
	}
	rec := jobRecord{PID: pid, StartedAt: at, Tries: tries}
	if err := fsutil.AtomicWriteJSON(longJobRecordPath(dir, j.Key), rec, 0o600); err != nil {
		return jobOutcome{err: fmt.Errorf("the job started (pid %d) but its record was not written: %w", pid, err), end: true}
	}
	return jobOutcome{}
}

// startJobChild starts agent-exec with args as a detached process in its own
// session, its stdout and stderr in logPath (truncated), and returns its pid.
func startJobChild(args []string, logPath string) (pid int, err error) {
	// The test binary is os.Executable(): starting it would re-run the suite.
	if testing.Testing() {
		return 0, errors.New("long job: no child processes in a test binary")
	}
	exe, err := os.Executable()
	if err != nil {
		return 0, fmt.Errorf("could not start the job: %w", err)
	}
	out, err := os.Create(logPath)
	if err != nil {
		return 0, fmt.Errorf("could not start the job: %w", err)
	}
	defer out.Close()
	cmd := exec.Command(exe, args...)
	cmd.Stdout, cmd.Stderr, cmd.Stdin = out, out, nil
	procx.Detach(cmd)
	if err := cmd.Start(); err != nil {
		return 0, fmt.Errorf("could not start the job: %w", err)
	}
	pid = cmd.Process.Pid
	_ = cmd.Process.Release()
	return pid, nil
}

// finishJob is the child's last act: it leaves result for the caller's next
// wait. The write is atomic, so a caller never reads half a result.
func finishJob(key string, result []byte) error {
	if err := checkLongJobKey(key); err != nil {
		return err
	}
	dir := longJobsDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return fsutil.AtomicWriteFile(filepath.Join(dir, key+".result"), result, 0o600)
}

// addChildFlag adds the hidden --child flag that marks a process as the child
// of a long job.
func addChildFlag(cmd *cobra.Command) *string {
	child := cmd.Flags().String("child", "", "internal: the key of the long job this process is the child of")
	_ = cmd.Flags().MarkHidden("child")
	return child
}

// maxWaitFlag adds --max-wait, the seconds a call waits for a long job before
// it reports the job as running.
func maxWaitFlag(cmd *cobra.Command) *int {
	return cmd.Flags().Int("max-wait", 150, "seconds to wait for the running work before reporting it running (at most 170)")
}

// checkMaxWait refuses a --max-wait outside 0 to 170 seconds. 170 keeps a
// call under the 180 s after which Claude Code backgrounds it.
func checkMaxWait(name string, seconds int) error {
	if seconds < 0 {
		return exitf(2, "%s: --max-wait must be 0 or more", name)
	}
	if seconds > 170 {
		return exitf(2, "%s: --max-wait must be at most 170 seconds (Claude Code moves a foreground Bash call to the background after 180 s); use 150, the default", name)
	}
	return nil
}

// longJobsDir is the directory of the jobs' records, results and logs.
func longJobsDir() string {
	return filepath.Join(paths.StateDir(), "jobs")
}

// checkLongJobKey refuses a key that does not name a job's files.
func checkLongJobKey(key string) error {
	if !longJobKeyRe.MatchString(key) {
		return fmt.Errorf("invalid job key %q", key)
	}
	return nil
}

// longJobRecordPath is <dir>/<key>.json.
func longJobRecordPath(dir, key string) string {
	return filepath.Join(dir, key+".json")
}

// readLongJobRecord reads a job's record; false when it is missing or
// unreadable.
func readLongJobRecord(dir, key string) (jobRecord, bool) {
	data, err := os.ReadFile(longJobRecordPath(dir, key))
	if err != nil {
		return jobRecord{}, false
	}
	var rec jobRecord
	if json.Unmarshal(data, &rec) != nil || rec.PID <= 0 {
		return jobRecord{}, false
	}
	return rec, true
}

// lastLongJobLogLine is the last non-empty line of a child's log, the reason
// a child gives when it dies. "no output" when there is none.
func lastLongJobLogLine(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return "no output"
	}
	lines := strings.Split(string(data), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if line := strings.TrimSpace(lines[i]); line != "" {
			return line
		}
	}
	return "no output"
}

// cleanLongJobs removes the results, records and logs older than a day. A
// record and log whose child is still alive are kept, whatever their age.
// Errors are ignored: a sweep that misses a file only leaves it for later.
func cleanLongJobs(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-longJobRecordAge)
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() {
			continue
		}
		ext := filepath.Ext(name)
		if ext != ".result" && ext != ".json" && ext != ".log" {
			continue
		}
		info, err := e.Info()
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		key := strings.TrimSuffix(name, ext)
		if ext != ".result" {
			if rec, ok := readLongJobRecord(dir, key); ok && watch.StartedAt(rec.PID, rec.StartedAt) {
				continue
			}
		}
		_ = os.Remove(filepath.Join(dir, name))
	}
}
