package watch

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/state"
)

func TestWaitNamesNotesOnNeedsAndEndsUntilTheyAreHandled(t *testing.T) {
	store := newStore(t, "a", "b")
	runner := liveRunner(t, store.Path)
	path := filepath.Join(filepath.Dir(store.Path), "carry", "a.carry.md")
	write := func(p, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(path, "x.go: rename y\n")
	write(filepath.Join(filepath.Dir(path), "b.carry.md"), "\n")
	check := func(status string, want bool) {
		t.Helper()
		a := Wait(WaitOptions{State: store.Path, MaxWait: 100 * time.Millisecond, Poll: 10 * time.Millisecond})
		if a.Status != status {
			t.Fatalf("status %s, want %s", a.Status, status)
		}
		b, _ := json.Marshal(a)
		var o struct{ Carry []state.CarryNote }
		_ = json.Unmarshal(b, &o)
		if want && (len(o.Carry) != 1 || o.Carry[0] != (state.CarryNote{Pkg: "a", Path: path})) {
			t.Errorf("%s: carry %v, want a at %s", status, o.Carry, path)
		}
		if strings.Contains(a.Line, "notes to triage: a") != want || (!want && o.Carry != nil) {
			t.Errorf("%s: carry %v, line %q, want named: %v", status, o.Carry, a.Line, want)
		}
	}
	check("running", false)
	if err := store.AddNeed("a", "escalate", "help"); err != nil {
		t.Fatal(err)
	}
	check("needs", true)
	if err := store.Update(func(st *state.State) error { st.DropNeeds("a"); return nil }); err != nil {
		t.Fatal(err)
	}
	_ = runner.Process.Kill()
	_ = runner.Wait()
	check("crashed", true)
	for _, status := range []string{"stopped", "done"} {
		write(LogPath(store.Path), `{"status":"`+status+"\"}\n")
		check(status, true)
	}
	write(path, "x.go: rename y\nTRIAGED\n")
	check("done", false)
}
