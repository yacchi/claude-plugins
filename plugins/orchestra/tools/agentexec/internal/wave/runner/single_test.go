package runner

import (
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/state"
)

func TestASecondRunOfAStateLeavesTheFirstAlone(t *testing.T) {
	w := newWaveRepo(t)
	w.plan(pkgDef{id: "A"})
	round1 := func() map[string][]round {
		return map[string][]round{"A": {edit(map[string]string{"a.txt": "a\n"})}}
	}
	second := newFake(t, round1())
	started := false
	second.onStart = func(string, spec) { started = true }
	first := newFake(t, round1())
	first.onStart = func(string, spec) {
		if err := state.RequestStop(w.statePath, "test"); err != nil {
			t.Error(err)
		}
		rep, code := w.run(second)
		eq(t, "second: exit", code, 3)
		eq(t, "second: status", rep.Status, "error")
		eq(t, "second: kind", rep.Kind, "running")
		if rep.Reason == nil || !strings.Contains(*rep.Reason, "pid "+strconv.Itoa(os.Getpid())) {
			t.Errorf("second: reason %v", rep.Reason)
		}
		p := w.state().Packages["A"]
		if p.Job == nil || *p.Job != os.Getpid() {
			t.Errorf("the second run took A from the first: job %v", p.Job)
		}
		if !state.StopRequested(w.statePath) {
			t.Error("the second run cleared the first one's stop")
		}
		_ = state.ClearStop(w.statePath)
	}
	_, code := w.run(first)
	eq(t, "first: exit", code, 0)
	if started {
		t.Error("the second run started A again")
	}
	// It ended, so the next one may have the state.
	_, code = w.run(newFake(t, nil))
	eq(t, "a later run: exit", code, 0)
}
