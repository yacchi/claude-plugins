package runner

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// specPkg is a package of a plan written by specPlan: the files it owns and
// the properties it must establish.
type specPkg struct {
	id    string
	owned []string
	props []string
}

// specPlan writes plan.json with one requirement R1, the property P1 that the
// spec check "ok" establishes by tests, the given check object as the only
// spec check, and the packages. Each package gets a spec file of its own.
func (w *waveRepo) specPlan(check string, pkgs ...specPkg) {
	w.t.Helper()
	entries := []map[string]any{}
	for _, p := range pkgs {
		specPath := filepath.Join(w.waveDir, "specs", p.id+".md")
		writeFile(w.t, specPath, "spec for "+p.id+"\n")
		owned := p.owned
		if owned == nil {
			owned = []string{strings.ToLower(p.id) + ".txt"}
		}
		props := p.props
		if props == nil {
			props = []string{}
		}
		entries = append(entries, map[string]any{"id": p.id, "spec": specPath, "cls": "light",
			"depends_on": []string{}, "files_owned": owned, "verification": "true", "properties": props})
	}
	body := map[string]any{
		"preamble":     []string{filepath.Join(w.waveDir, "preamble.md")},
		"packages":     entries,
		"requirements": []map[string]string{{"id": "R1", "text": "the file exists"}},
		"properties": []json.RawMessage{json.RawMessage(`{"id":"P1","requirement":"R1",` +
			`"text":"the file exists","by":[{"means":"tests","check":"ok"}]}`)},
		"spec_checks": []json.RawMessage{json.RawMessage(check)},
	}
	b, err := json.Marshal(body)
	if err != nil {
		w.t.Fatal(err)
	}
	writeFile(w.t, w.planPath, string(b))
}

// okCheck is the spec check "ok" over spec/a.txt, with the given command.
func okCheck(run string) string {
	return fmt.Sprintf(`{"id":"ok","run":%q,"files":["spec/a.txt"]}`, run)
}

func TestSpecCheckRunsInFinalModeWithoutItemsOrFull(t *testing.T) {
	w := newWaveRepo(t)
	w.verifyMode = "final"
	w.specPlan(okCheck("test -f made.txt"), specPkg{id: "A", owned: []string{"made.txt"}, props: []string{"P1"}})
	ex := newFake(t, map[string][]round{
		"A": {edit(map[string]string{"made.txt": "x\n"})},
	})
	rep, code := runBounded(t, w, ex, func(o *Options) {})
	eq(t, "exit", code, 0)
	if rep.Reason != nil {
		t.Errorf("stopped: %s", *rep.Reason)
	}
	vs := w.events("verify")
	if len(vs) != 1 || !strings.Contains(vs[0].Detail, `"outcome":"holds"`) {
		t.Errorf("verify events %+v, want one holds result", vs)
	}
	eq(t, "fixups", len(w.events("fixup")), 0)
}

func TestSpecCheckWaitsForUsersToBeIntegratedInFinalMode(t *testing.T) {
	w := newWaveRepo(t)
	w.verifyMode = "final"
	// The check is red on purpose: if it ran while A is in needs, it would make a fix-up.
	w.specPlan(okCheck("false"), specPkg{id: "A", props: []string{"P1"}})
	ex := newFake(t, map[string][]round{
		"A": {edit(map[string]string{"a.txt": "a\n"}, editOpt{answer: "ESCALATE: need a decision"})},
	})
	runBounded(t, w, ex, func(o *Options) { o.ConvergeRounds = ptr(0) })
	skips := w.events("verify-skip")
	if len(skips) == 0 || skips[0].Detail != "spec check ok not run: not integrated: A" {
		t.Errorf("verify-skip events %+v", skips)
	}
	eq(t, "verify events", len(w.events("verify")), 0)
	eq(t, "fixups", len(w.events("fixup")), 0)
}

func TestSpecCheckNotRunBecomesEnvironmentNotFixup(t *testing.T) {
	w := newWaveRepo(t)
	w.verifyMode = "final"
	w.specPlan(okCheck("exit 127"), specPkg{id: "A", owned: []string{"made.txt"}, props: []string{"P1"}})
	ex := newFake(t, map[string][]round{
		"A": {edit(map[string]string{"made.txt": "x\n"})},
	})
	rep, code := runBounded(t, w, ex, func(o *Options) {})
	eq(t, "exit", code, 5)
	if rep.Reason == nil || *rep.Reason != "environment: spec checks could not run" {
		t.Errorf("reason %v", deref(rep.Reason))
	}
	eqJSON(t, "needs", w.needKinds(), []kindOf{{"", "environment"}})
	eq(t, "fixups", len(w.events("fixup")), 0)
}

func TestSpecCheckRedInFinalModeMakesFixupWithFrozenParagraph(t *testing.T) {
	w := newWaveRepo(t)
	w.verifyMode = "final"
	w.specPlan(okCheck("grep -qx final made.txt"), specPkg{id: "A", owned: []string{"made.txt"}, props: []string{"P1"}})
	ex := newFake(t, map[string][]round{
		"A":     {edit(map[string]string{"made.txt": "draft\n"})},
		"fix-1": {edit(map[string]string{"made.txt": "final\n"})},
	})
	rep, code := runBounded(t, w, ex, func(o *Options) {})
	eq(t, "exit", code, 0)
	if rep.Reason != nil {
		t.Errorf("stopped: %s", *rep.Reason)
	}
	eq(t, "fixups", len(w.events("fixup")), 1)
	spec, ok := readFile(filepath.Join(w.waveDir, "fixups", "fix-1.md"))
	if !ok {
		t.Fatal("fix-1 spec was not written")
	}
	for _, want := range []string{"## verify:ok",
		"Frozen files stay as they are: spec/a.txt. A wrong frozen spec is answered with ESCALATE, never by an edit."} {
		if !strings.Contains(spec, want) {
			t.Errorf("fix-1 spec lacks %q", want)
		}
	}
}

func TestSpecCheckRedInGatedModeRecordsNeedAndStops(t *testing.T) {
	w := newWaveRepo(t)
	w.specPlan(okCheck("test -f made.txt"), specPkg{id: "A", owned: []string{"a.txt"}, props: []string{"P1"}})
	ex := newFake(t, map[string][]round{
		"A": {edit(map[string]string{"a.txt": "a\n"})},
	})
	rep, code := runBounded(t, w, ex, func(o *Options) {})
	eq(t, "exit", code, 5)
	if rep.Reason == nil || *rep.Reason != "spec checks red" {
		t.Errorf("reason %v", deref(rep.Reason))
	}
	eqJSON(t, "needs", w.needKinds(), []kindOf{{"", "post-integration"}})
	eq(t, "fixups", len(w.events("fixup")), 0)
}

func TestSpecCheckGitIgnoredOutputSurvivesCleanup(t *testing.T) {
	w := newWaveRepo(t)
	// The check writes an ignored file into the integration tree; the runner's
	// clean must leave it, as it leaves a tool's build output.
	w.specPlan(okCheck("echo x > out.bin && test -f a.txt"),
		specPkg{id: "A", owned: []string{"a.txt", ".gitignore"}, props: []string{"P1"}})
	ex := newFake(t, map[string][]round{
		"A": {edit(map[string]string{"a.txt": "a\n", ".gitignore": "*.bin\n"})},
	})
	rep, code := runBounded(t, w, ex, func(o *Options) {})
	eq(t, "exit", code, 0)
	if rep.Reason != nil {
		t.Errorf("stopped: %s", *rep.Reason)
	}
	if _, ok := w.intFile("out.bin"); !ok {
		t.Error("the check's git-ignored output was removed from the integration tree")
	}
}
