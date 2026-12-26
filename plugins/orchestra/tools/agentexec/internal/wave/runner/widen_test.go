package runner

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/plan"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/state"
)

// A mark --widen lands while the run is live: the next context file must list
// the widened paths and carry the mark's detail, or a reused session keeps
// escalating on the old files_owned.
func TestWidenReachesTheNextContextFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "context"), 0o755); err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(dir, "state.json")
	store, err := state.Open(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Init("plan.md", []string{"A"}, ""); err != nil {
		t.Fatal(err)
	}
	r := &runner{
		store: store, stateDir: dir, notes: map[string]string{}, widened: map[string][]string{}, widenNotes: map[string]string{},
		plan: &plan.Plan{Packages: []plan.Package{{ID: "A", FilesOwned: []string{"a.txt"}}}},
	}
	if _, code := Mark(MarkOptions{State: statePath, Pkg: "A", Widen: []string{"src/*.py"}, Status: "pending", Detail: "also fix src"}); code != 0 {
		t.Fatalf("mark exit %d", code)
	}
	// More than one look of the scheduler may merge it before A starts again.
	r.applyOverrides()
	r.applyOverrides()
	r.noteWidening("A")
	path, err := r.writeContext("A", "")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	for _, want := range []string{"- src/*.py", "you now also own: src/*.py", "also fix src"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("context lacks %q:\n%s", want, raw)
		}
	}
	r.applyOverrides()
	r.noteWidening("A")
	path, _ = r.writeContext("A", "")
	raw, _ = os.ReadFile(path)
	if strings.Contains(string(raw), "you now also own") || !strings.Contains(string(raw), "- src/*.py") {
		t.Errorf("a later dispatch must keep the path but drop the note:\n%s", raw)
	}
}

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
	// C's end makes the scheduler choose again, with A still running.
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

// A mark on a package that already runs: it goes on and is integrated. A path
// of another package in flight is refused, whatever was marked before.
func TestWideningARunningPackageDoesNotHoldItBack(t *testing.T) {
	w, x, runs, wait := widenRun(t)
	mark := func(glob string) (map[string]any, int) {
		return Mark(MarkOptions{State: w.statePath, Pkg: "B", Widen: []string{glob}})
	}
	if res, code := mark("free/**"); code != 0 {
		t.Fatalf("widen by a free path: %v", res["error"])
	}
	if _, code := mark("A/widened.txt"); code == 0 {
		t.Error("B, which runs, was widened to a path of A, which runs")
	}
	x.end("C", endOK)
	waitUntil(t, runs("A", "B")) // the scheduler looked, with the mark in place
	x.end("B", endEmpty)
	waitUntil(t, runs("A"))
	eq(t, "B", w.status("B"), "integrated")
	x.end("A", endOK)
	eq(t, "exit", wait().code, 0)
	starts := 0
	for _, e := range x.recorded() {
		if e.Ev == "start" {
			starts++
		}
	}
	eq(t, "starts", starts, 3)
}
