package runner

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// carryOf is the packages a report names for their notes, as its JSON has them.
func carryOf(t *testing.T, rep Report) []string {
	t.Helper()
	b, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	var o struct {
		Carry []struct{ Pkg, Path string }
	}
	if err := json.Unmarshal(b, &o); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, n := range o.Carry {
		if _, ok := readFile(n.Path); !ok {
			t.Errorf("%s: no file at %q", n.Pkg, n.Path)
		}
		out = append(out, n.Pkg)
	}
	return out
}

const suspicion = "src/lock.go:12 | two runs take it at once | start two runs | open"

func TestDoneRunLandsAndNamesThePackagesThatLeftNotes(t *testing.T) {
	w := newMergeRepo(t)
	setLandMode(t, w, "auto")
	w.plan(pkgDef{id: "A"}, pkgDef{id: "B"}, pkgDef{id: "C"})
	withCommitMessage(t, w, "feat: abc")
	carry := func(id string) string { return filepath.Join(w.waveDir, "carry", id+".carry.md") }
	ex := newFake(t, map[string][]round{
		"A": {edit(map[string]string{"a.txt": "a\n"})},
		"B": {edit(map[string]string{"b.txt": "b\n"})},
		// It cannot write the file, or follows its own report format.
		"C": {edit(map[string]string{"c.txt": "c\n"}, editOpt{answer: "IMPLEMENTED\n\n**Suspicions:**\n- " + suspicion + "\nnot_verified: the e2e test"})},
	})
	ex.onStart = func(pid string, _ spec) {
		switch pid {
		case "A":
			writeFile(t, carry("A"), "src/shared.py: rename x to y\n")
		case "B":
			writeFile(t, carry("B"), "")
		}
	}
	rep, code := w.run(ex, func(o *Options) { o.Merge = true })
	eq(t, "exit", code, 0)
	eq(t, "status", rep.Status, "done")
	if rep.Merge == nil || rep.Merge.Land == nil || rep.Merge.Land.Status != "landed" {
		t.Errorf("the run did not land: %+v", rep.Merge)
	}
	eqJSON(t, "carry", carryOf(t, rep), []string{"A", "C"})
	if text := FormatText(rep); !strings.Contains(text, "notes to triage: A, C") {
		t.Errorf("text report: %s", text)
	}
	got, _ := readFile(carry("C"))
	eq(t, "C's carry file", got, "- "+suspicion+"\n")

	// Handled notes are named no more; notes written after that are.
	writeFile(t, carry("A"), "src/shared.py: rename x to y\nTRIAGED\n")
	writeFile(t, carry("C"), got+"TRIAGED\nsrc/b.py: one more\n")
	rep, _ = w.run(newFake(t, nil))
	eqJSON(t, "carry after triage", carryOf(t, rep), []string{"C"})
}

func TestSuspicionsOfAnEscalateAreNotItsScope(t *testing.T) {
	w := newWaveRepo(t)
	w.plan(pkgDef{id: "A"})
	ex := newFake(t, map[string][]round{"A": {edit(nil, editOpt{
		answer: "ESCALATE: which of the two names is right\n\nSuspicions:\n- " + suspicion})}})
	ex.onStart = func(pid string, _ spec) {
		writeFile(t, filepath.Join(w.waveDir, "carry", "A.carry.md"),
			"src/handled.py: long done\nTRIAGED\nsrc/b.go | leaks | run it twice | confirmed, not mine\n")
	}
	rep, code := w.run(ex)
	eq(t, "exit", code, 1)
	eqJSON(t, "needs", w.needKinds(), []kindOf{{"A", "escalate"}})
	eqJSON(t, "carry", carryOf(t, rep), []string{"A"})
	d := w.state().Needs[0].Detail
	eq(t, "times the reply's suspicion is in the need", strings.Count(d, suspicion), 1)
	if strings.Contains(d, "handled.py") {
		t.Errorf("the need repeats a handled note: %s", d)
	}
}

func TestSplitNotes(t *testing.T) {
	for _, c := range []struct {
		answer, rest string
		found        []string
	}{
		{"IMPLEMENTED\n- a choice", "IMPLEMENTED\n- a choice", nil},
		{"IMPLEMENTED\nSuspicions:\n```\n" + suspicion + "\n```\nnot_verified: e2e", "IMPLEMENTED\nnot_verified: e2e", []string{suspicion}},
		{"IMPLEMENTED\nSuspicions: none", "IMPLEMENTED", nil},
		{"IMPLEMENTED\n## Suspicions\n* no form, but said", "IMPLEMENTED", []string{"* no form, but said"}},
		{"IMPLEMENTED\nCarry-over:\n- src/x.go: rename a to b\nMakefile: add the target lint\n\nSuspicions:\n- " + suspicion + "\nnot_verified: e2e",
			"IMPLEMENTED\nnot_verified: e2e", []string{"- src/x.go: rename a to b", "Makefile: add the target lint", "- " + suspicion}},
		{"I have suspicions: many", "I have suspicions: many", nil},
	} {
		rest, found := splitNotes(c.answer)
		eq(t, "rest", rest, c.rest)
		eqJSON(t, "found in "+c.answer, orEmpty(found), orEmpty(c.found))
	}
}
