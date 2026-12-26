package runner

import (
	"path/filepath"
	"strings"
	"testing"
)

// What was built on work that a red --full reverts.

// waitFor ends rd only when package id has reached status to.
func waitFor(t *testing.T, w *waveRepo, id, to string, rd round) round {
	return func(_ *testing.T, s spec, x []string) map[string]any {
		out := rd(t, s, x)
		waitUntil(t, func() bool { return w.reachedAt(id, to) >= 0 })
		return out
	}
}

// statusAfter is pid's statuses since the first event that moved from to to.
func (w *waveRepo) statusAfter(pid, from, to string) []string {
	var out []string
	at := w.reachedAt(from, to)
	for i, e := range w.events("status") {
		if i > at && e.Pkg == pid {
			out = append(out, e.To)
		}
	}
	return out
}

// B is integrated, C starts from it, D is integrated, and the --full that
// follows blames B while C still runs. C's worker read code that is gone: C
// starts again, on top of the work B is redone with.
func TestADependentThatRunsStartsAgainAfterItsDependencyIsReverted(t *testing.T) {
	w := newWaveRepo(t)
	w.plan(pkgDef{id: "B"}, pkgDef{id: "C", dependsOn: []string{"B"}}, pkgDef{id: "D"})
	second := func(t *testing.T, s spec, x []string) map[string]any {
		if got, _ := readFile(filepath.Join(createTree(t, s), "b.txt")); got != "fixed\n" {
			t.Errorf("C starts again with b.txt %q", got)
		}
		return edit(map[string]string{"c.txt": "c again\n"})(t, s, x)
	}
	ex := newFake(t, map[string][]round{
		"B": {edit(map[string]string{"b.txt": "POISON\n"}), edit(map[string]string{"b.txt": "fixed\n"})},
		"D": {waitFor(t, w, "C", "implementing", edit(map[string]string{"d.txt": "d\n"}))},
		"C": {waitFor(t, w, "B", "pending", edit(map[string]string{"c.txt": "c\n"})), second},
	})
	e := ended(t, startRun(t, w, ex, nil, func(o *Options) { o.Gate, o.Full, o.FullEvery = "true", poisonFull, 2 }))
	eq(t, "exit", e.code, 0)
	eqJSON(t, "integrated", e.rep.Integrated, []string{"B", "C", "D"})
	eq(t, "starts of C", len(ex.callsOf("C")), 2)
	if got, _ := w.intFile("c.txt"); got != "c again\n" {
		t.Errorf("c.txt %q", got)
	}
	w.assertIntClean()
}

// The same when C is integrated already: its commit goes with B's, and its work
// is verified again on top of the redone B, without another dispatch.
func TestAnIntegratedDependentIsVerifiedAgainAfterARevert(t *testing.T) {
	w := newWaveRepo(t)
	w.plan(pkgDef{id: "B"}, pkgDef{id: "C", dependsOn: []string{"B"}}, pkgDef{id: "E", dependsOn: []string{"C"}})
	ex := newFake(t, map[string][]round{
		"B": {edit(map[string]string{"b.txt": "POISON\n"}), func(t *testing.T, s spec, x []string) map[string]any {
			for _, f := range []string{"c.txt", "e.txt"} {
				if text, ok := w.intFile(f); ok {
					t.Errorf("%s stays integrated without the work it was built on: %q", f, text)
				}
			}
			return edit(map[string]string{"b.txt": "fixed\n"})(t, s, x)
		}},
		"C": {edit(map[string]string{"c.txt": "c\n"})},
		"E": {edit(map[string]string{"e.txt": "e\n"})},
	})
	rep, code := w.run(ex, func(o *Options) { o.Gate, o.Full, o.FullEvery = "true", poisonFull, 3 })
	eq(t, "exit", code, 0)
	eqJSON(t, "integrated", rep.Integrated, []string{"B", "C", "E"})
	eqJSON(t, "dispatched", ex.dispatched(), []string{"B", "C", "E", "B"})
	eqJSON(t, "C after the revert", w.statusAfter("C", "B", "pending"), []string{"verifying", "ready", "integrated"})
	for _, f := range []string{"b.txt", "c.txt", "e.txt"} {
		if _, ok := w.intFile(f); !ok {
			t.Errorf("%s is missing", f)
		}
	}
	eq(t, "green = head", w.lastGreenSHA(), w.git(w.intPath(), "rev-parse", "HEAD"))
	w.assertIntClean()
}

// A package that only ran at the same time keeps its work.
func TestARevertLeavesOthersAlone(t *testing.T) {
	w := newWaveRepo(t)
	w.plan(pkgDef{id: "B"}, pkgDef{id: "D"})
	ex := newFake(t, map[string][]round{
		"B": {edit(map[string]string{"b.txt": "POISON\n"}), edit(map[string]string{"b.txt": "fixed\n"})},
		"D": {waitFor(t, w, "B", "integrated", edit(map[string]string{"d.txt": "d\n"}))},
	})
	e := ended(t, startRun(t, w, ex, nil, func(o *Options) { o.Gate, o.Full, o.FullEvery = "true", poisonFull, 2 }))
	eq(t, "exit", e.code, 0)
	eq(t, "reverts", len(w.events("revert")), 1)
	eqJSON(t, "D after the revert", w.statusAfter("D", "B", "pending"), []string(nil))
}

// When git cannot take the dependent's commit out, only the instructor can go on
// with it; it does not pass for integrated.
func TestADependentThatCannotBeRevertedIsANeed(t *testing.T) {
	w := newWaveRepo(t)
	w.plan(pkgDef{id: "B"}, pkgDef{id: "C", dependsOn: []string{"B"}}, pkgDef{id: "W"},
		pkgDef{id: "D", dependsOn: []string{"W"}, owned: []string{"c.txt"}})
	ex := newFake(t, map[string][]round{
		"B": {edit(map[string]string{"b.txt": "POISON\n"}), edit(map[string]string{"b.txt": "fixed\n"})},
		"C": {edit(map[string]string{"c.txt": "c\n"})},
		"W": {waitFor(t, w, "C", "integrated", edit(map[string]string{"w.txt": "w\n"}))},
		"D": {edit(map[string]string{"c.txt": "d on top of c\n"})},
	})
	e := ended(t, startRun(t, w, ex, nil, func(o *Options) { o.Gate, o.Full, o.FullEvery = "true", poisonFull, 4 }))
	eq(t, "exit", e.code, 1)
	eqJSON(t, "integrated", e.rep.Integrated, []string{"B", "W", "D"})
	eqJSON(t, "needs", w.needKinds(), []kindOf{{"C", "post-integration"}})
	if needs := w.state().Needs; len(needs) == 1 && !strings.Contains(needs[0].Detail, "cannot be reverted") {
		t.Errorf("detail %q", needs[0].Detail)
	}
	w.assertIntClean()
}
