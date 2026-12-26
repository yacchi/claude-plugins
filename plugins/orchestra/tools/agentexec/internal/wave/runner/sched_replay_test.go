package runner

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/verify"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/state"
)

// seenAs maps a package's stored status to the model's. Any other status means
// that the runner is still busy with it. A package that was handed back with
// its work waits as verifying.
var seenAs = map[string]string{"integrated": "integrated", "needs": "failed", "pending": "pending", "verifying": "pending"}

// replayDiff is the first step the real runner did not take as the model did.
type replayDiff struct {
	Run      string            `json:"run"`
	Step     int               `json:"step"`
	Action   string            `json:"action"`
	Picks    map[string]string `json:"picks"`
	Expected string            `json:"expected"`
	Actual   string            `json:"actual"`
}

// replayModelRun makes the environment's steps of r happen to the real runner
// and compares, after each, what the runner did with what the model says. wait
// is how long the runner may take for one step. nil: the same all the way.
func replayModelRun(t *testing.T, r modelRun, wait time.Duration) *replayDiff {
	p := r.Steps[0].State.plan()
	w, x := schedRepo(t, p)
	// Only the gated mode lets the test decide how long a verification takes, and
	// only that one reverts.
	if slices.ContainsFunc(r.Steps, func(s modelStep) bool { return s.Action == "replayHandBack" || s.Action == "replayRevert" }) {
		w.verifyMode = "gated"
	}
	full := func(o *Options) {
		if every := fullBefore(r.Steps); every > 0 {
			o.Full, o.FullEvery = fmt.Sprintf(`p=$(cat '%s' 2>/dev/null) || exit 0; ! test -f "$p/mark.txt"`, x.blamed), every
		}
	}
	done := startRunner(t, w, x, p.Width, full)
	var over *schedEnd

	observe := func() map[string]string {
		got := map[string]string{}
		st, err := (&state.Store{Path: w.statePath}).Load()
		if err != nil {
			return got // not written yet
		}
		x.mu.Lock()
		defer x.mu.Unlock()
		for _, id := range p.IDs {
			if _, ok := x.running[id]; ok {
				got[id] = "running"
			} else if ps := st.Packages[id]; ps != nil {
				got[id] = seenAs[ps.Status]
			}
		}
		return got
	}
	describe := func(status map[string]string, ended bool) string {
		return fmt.Sprintf("packages %v, run ended: %v", status, ended)
	}
	settle := func(want modelState) (expected, actual string) {
		for deadline := time.Now().Add(wait); ; time.Sleep(5 * time.Millisecond) {
			select {
			case e := <-done:
				over = &e
			default:
			}
			got := observe()
			same := (over != nil) == want.Ended
			for _, id := range p.IDs {
				same = same && got[id] == want.Status[id]
			}
			// What a package's status says is there before the scheduler looked at
			// it; the next step must not get into that look.
			if same && (want.Ended || x.atRest()) {
				x.mu.Lock()
				defer x.mu.Unlock()
				for _, id := range p.IDs {
					// One that goes back when it ends was compared when it started.
					if want.Status[id] == "running" && !slices.Contains(want.Late, id) && !slices.Equal(x.sees[id], want.Sees[id]) {
						return fmt.Sprintf("%s starts from a tree with the work of %v", id, want.Sees[id]),
							fmt.Sprintf("%s started from a tree with the work of %v", id, x.sees[id])
					}
				}
				return "", ""
			}
			if time.Now().After(deadline) {
				return describe(want.Status, want.Ended), describe(got, over != nil)
			}
		}
	}
	// finish lets whatever still runs end, so that no goroutine outlives the case.
	finish := func() {
		_ = state.RequestStop(w.statePath, "replay over")
		for limit := time.Now().Add(20 * time.Second); over == nil && time.Now().Before(limit); {
			for _, id := range p.IDs {
				x.end(id, endFailed)
			}
			select {
			case e := <-done:
				over = &e
			case <-time.After(20 * time.Millisecond):
			}
		}
	}
	for i, s := range r.Steps {
		diff := &replayDiff{Run: r.ID, Step: i, Action: s.Action, Picks: s.Picks}
		switch s.Action {
		case "init":
		case "replayFinish":
			if !x.end(s.Picks["p"], s.Picks["how"]) {
				diff.Expected, diff.Actual = s.Picks["p"]+" runs", s.Picks["p"]+" does not run"
				finish()
				return diff
			}
		case "replayStop":
			if err := state.RequestStop(w.statePath, "test"); err != nil {
				t.Fatal(err)
			}
		case "replayWiden":
			x.widen(s.Picks["p"], s.Picks["q"])
		case "replayRefuseWiden":
			if !x.refusesWidening(s.Picks["p"], s.Picks["q"]) {
				diff.Expected, diff.Actual = "the mark is refused, because both packages run", "it is stored"
				finish()
				return diff
			}
		case "replayRevert":
			before, after := r.Steps[i-1].State, s.State
			var gone, again []string
			for _, id := range p.IDs {
				if before.Status[id] == "integrated" && after.Status[id] != "integrated" {
					gone = append(gone, id)
					if id != s.Picks["p"] {
						again = append(again, id)
					}
				}
			}
			x.fullTurnsRed(s.Picks["p"], gone, again, after.Late)
			if !x.end(s.Picks["q"], endOK) {
				t.Fatalf("%s: %s does not run", r.ID, s.Picks["q"])
			}
		case "replayHandBack":
			x.handBack(s.Picks["p"])
		case "replayResume":
			over = nil
			done = startRunner(t, w, x, p.Width, full)
		default:
			t.Fatalf("%s: unknown action %q", r.ID, s.Action)
		}
		if diff.Expected, diff.Actual = settle(s.State); diff.Expected != "" {
			finish()
			return diff
		}
		_ = os.Remove(x.blamed) // the work that is done again is good
	}
	finish()
	return nil
}

// fullBefore is the --full-every with which --full runs for the first time at
// the step that reverts: every integration with changes counts. 0: none does.
func fullBefore(steps []modelStep) int {
	every := 1
	for i, s := range steps {
		if s.Action == "replayRevert" {
			return every
		}
		if i > 0 && slices.ContainsFunc(slices.Sorted(maps.Keys(s.State.Status)), func(id string) bool {
			return s.State.Status[id] == "integrated" && steps[i-1].State.Status[id] != "integrated" && !slices.Contains(s.State.Empty, id)
		}) {
			every++
		}
	}
	return 0
}

// TestSchedulerReplay ties the checked model to the code: every run in
// model/runs.jsonl happens to the real runner, which must do what the model
// did. The runs of a broken model are the other way round: the runner must not
// follow them, or this test compares nothing.
func TestSchedulerReplay(t *testing.T) {
	variant, full := schedVariant()
	runs := loadModelRuns(t, variant)
	// A slow machine must not look like a wrong step. For a broken variant the
	// difference is expected, and the first one ends the test.
	wait := 30 * time.Second
	if variant != "reference" {
		wait = 10 * time.Second
	}
	if !full {
		// A few runs of the design, and some that a wrong scheduler would make.
		byClass := map[string]bool{}
		runs = slices.DeleteFunc(runs, func(r modelRun) bool {
			seen := byClass[r.Reach]
			byClass[r.Reach] = true
			return seen
		})
		for id, wrong := range map[string]string{
			"ignoreDependency": "starts a package before its dependency",
			"widenLate":        "starts a widened package beside the owner of its new path",
			"handBackAtOnce":   "verifies a package that was handed back beside the owner of its paths",
			"handBackStale":    "verifies a package that was handed back in its old tree",
			"forgetRunning":    "integrates a package that was widened while it ran as if nothing had been asked",
			"sleepOnMark":      "leaves a package that was handed back waiting for a job to end",
			"keepDependents":   "keeps what was built on work that a red --full reverted",
		} {
			t.Run(id, func(t *testing.T) {
				if replayModelRun(t, loadModelRuns(t, id)[0], 5*time.Second) == nil {
					t.Errorf("the runner followed a run that %s", wrong)
				}
			})
		}
	}
	classes, n := map[string]int{}, 0
	var diff *replayDiff
	for _, r := range runs {
		t.Run(r.ID, func(t *testing.T) { diff = replayModelRun(t, r, wait) })
		n++
		if r.Reach != "" {
			classes[r.Reach]++
		}
		if diff != nil {
			break
		}
	}
	rec := verify.Record{Outcome: "no-counterexample", Cases: n, Classes: classes}
	if diff != nil {
		rec.Outcome, rec.Counterexample = "refuted", diff
		t.Errorf("%s step %d (%s %v): the model says %s; the runner: %s", diff.Run, diff.Step, diff.Action, diff.Picks, diff.Expected, diff.Actual)
	}
	for _, p := range []string{"P1", "P2", "P4", "P5", "P6", "P7"} {
		rec.Property = p
		schedRecord(t, rec)
	}
}
