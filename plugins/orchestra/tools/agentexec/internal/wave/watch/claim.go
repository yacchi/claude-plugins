package watch

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/fsutil"
)

// BusyError is a state that another `wave run` already runs. PID is 0 when it
// is not known.
type BusyError struct{ PID int }

func (e *BusyError) Error() string {
	who := "another wave run"
	if e.PID > 0 {
		who += fmt.Sprintf(" (pid %d)", e.PID)
	}
	return who + " already runs this state: wait for it (agent-exec wave wait) or stop it " +
		"(agent-exec wave stop) and start again once it has ended"
}

// runLock is held by a runner for as long as it runs its state. The system
// frees it when the process dies, however that happens.
func runLock(statePath string) string { return abs(statePath) + ".run.lock" }

func recordLock(statePath string) (func() error, error) {
	return fsutil.Lock(PIDPath(statePath)+".lock", fsutil.Exclusive, 30*time.Second)
}

// takeRunLock is the run lock of statePath, or a BusyError. The caller holds
// the record lock.
func takeRunLock(statePath string) (func() error, error) {
	unlock, err := fsutil.Lock(runLock(statePath), fsutil.Exclusive, 0)
	if errors.Is(err, fsutil.ErrLockTimeout) {
		data, _ := os.ReadFile(runLock(statePath))
		pid, _ := strconv.Atoi(strings.TrimSpace(string(data)))
		return nil, &BusyError{PID: pid}
	}
	return unlock, err
}

// Claim makes the calling process the only runner of statePath until release:
// a second one would take the first one's packages for what a crashed run left
// and start them again. It answers a BusyError while another one runs, and
// drops the runner.pid of a runner that is gone.
func Claim(statePath string) (release func() error, err error) {
	if err := os.MkdirAll(filepath.Dir(abs(statePath)), 0o755); err != nil {
		return nil, err
	}
	// Detach holds the record lock until its child is on record.
	unlock, err := recordLock(statePath)
	if err != nil {
		return nil, err
	}
	defer unlock()
	rec, recorded := ReadRecord(statePath)
	mine := recorded && rec.PID == os.Getpid()
	// A runner of a version without the run lock is known by its record only.
	if recorded && !mine && rec.Alive(statePath) {
		return nil, &BusyError{PID: rec.PID}
	}
	release, err = takeRunLock(statePath)
	if err != nil {
		return nil, err
	}
	if recorded && !mine {
		_ = os.Remove(PIDPath(statePath))
	}
	_ = os.WriteFile(runLock(statePath), []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600)
	return release, nil
}
