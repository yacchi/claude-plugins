package runner

import (
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/state"
)

// widenRun is a run of A, B and C, which own nothing in common, and a check
// that exactly the given packages run while the scheduler rests.
func widenRun(t *testing.T) (w *waveRepo, x *schedExec, runs func(...string) func() bool, wait func() schedEnd) {
	w, x = schedRepo(t, schedPlan{IDs: []string{"A", "B", "C"}})
	done := startRunner(t, w, x, 0)
	ended := false
	wait = func() schedEnd {
		e := <-done
		ended = true
		return e
	}
	// Whatever fails in the test, no goroutine of the run outlives it.
	t.Cleanup(func() {
		_ = state.RequestStop(w.statePath, "test over")
		for limit := time.Now().Add(20 * time.Second); !ended && time.Now().Before(limit); {
			for _, id := range []string{"A", "B", "C"} {
				x.end(id, endFailed)
			}
			select {
			case <-done:
				ended = true
			case <-time.After(20 * time.Millisecond):
			}
		}
	})
	runs = func(want ...string) func() bool {
		return func() bool {
			if !x.atRest() {
				return false
			}
			x.mu.Lock()
			defer x.mu.Unlock()
			return slices.Equal(slices.Sorted(maps.Keys(x.running)), want)
		}
	}
	waitUntil(t, runs("A", "B", "C"))
	return w, x, runs, wait
}

// A widened package that is handed back while the owner of the path is in
// flight waits for it: the choice of what starts sees the new ownership.
func TestWidenedPackageWaitsForTheOwnerInFlight(t *testing.T) {
	w, x, runs, wait := widenRun(t)
	x.end("B", endFailed)
	waitUntil(t, runs("A", "C"))
	eq(t, "B", w.status("B"), "needs")
	x.widen("B", "A")
	// The mark makes the scheduler choose again, with A still running.
	x.end("C", endOK)
	waitUntil(t, func() bool { return x.atRest() && w.status("C") == "integrated" })
	if !runs("A")() {
		t.Fatalf("B started while A, which owns the path B was widened to, is %s", w.status("A"))
	}
	x.end("A", endOK)
	waitUntil(t, runs("B"))
	x.mu.Lock()
	sees := x.sees["B"]
	x.mu.Unlock()
	eqJSON(t, "work in B's tree", sees, []string{"A", "C"})
	// The path was merged into the plan before B was chosen; B is still told.
	if text, _ := readFile(filepath.Join(w.waveDir, "context", "B.md")); !strings.Contains(text, "you now also own: A/widened.txt") {
		t.Errorf("B is not told what it owns now:\n%s", text)
	}
	x.end("B", endOK)
	eq(t, "exit", wait().code, 0)
	eq(t, "B", w.status("B"), "integrated")
}
