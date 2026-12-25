package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/plan"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/state"
)

// tweak is a round that writes files into the task tree and removes others,
// which edit cannot do.
func tweak(o editOpt, write map[string]string, remove ...string) round {
	if o.answer == "" {
		o.answer = "done"
	}
	return func(t *testing.T, s spec, _ []string) map[string]any {
		path := createTree(t, s)
		for rel, text := range write {
			writeFile(t, filepath.Join(path, rel), text)
		}
		for _, rel := range remove {
			if err := os.Remove(filepath.Join(path, rel)); err != nil {
				t.Fatal(err)
			}
		}
		return map[string]any{"status": "ok", "answer": o.answer, "session_id": nullable(o.session),
			"executor": "pi", "isolation": map[string]any{"isolate": true, "path": path, "workdir": path}}
	}
}

func TestFrozenCorrectionRestoresTheSpec(t *testing.T) {
	w := newWaveRepo(t)
	w.plan(pkgDef{id: "A"})
	writeSpecFreeze(t, w)
	ex := newFake(t, map[string][]round{"A": {
		edit(map[string]string{"spec/lock.txt": "changed", "a.txt": "a\n"}),
		edit(map[string]string{"spec/lock.txt": "frozen\n"}),
	}})
	_, code := w.run(ex)
	eq(t, "exit", code, 0)
	eq(t, "dispatches", len(ex.calls), 2)
	eq(t, "status", w.status("A"), "integrated")
	if got, _ := w.intFile("a.txt"); got != "a\n" {
		t.Errorf("a.txt %q", got)
	}
	ev := w.details("frozen", "A")
	if len(ev) != 1 || ev[0]["action"] != "correction" {
		t.Fatalf("frozen events %v", ev)
	}
	eqJSON(t, "files", ev[0]["files"], []any{"spec/lock.txt"})
	corr := ex.calls[1].PromptFiles
	if len(corr) == 0 || !strings.HasSuffix(corr[len(corr)-1], filepath.Join("corrections", "A.md")) {
		t.Fatalf("correction prompt %v", corr)
	}
	text, _ := readFile(corr[len(corr)-1])
	if !strings.Contains(text, "spec/lock.txt") || !strings.Contains(text, "ESCALATE") {
		t.Errorf("correction %q", text)
	}
}

func TestFrozenChangeThatStaysIsANeed(t *testing.T) {
	w := newWaveRepo(t)
	w.plan(pkgDef{id: "A"})
	writeSpecFreeze(t, w)
	ex := newFake(t, map[string][]round{"A": {
		edit(map[string]string{"spec/lock.txt": "changed", "a.txt": "a\n"}),
		edit(map[string]string{"spec/lock.txt": "changed"}),
	}})
	_, code := w.run(ex)
	if code == 0 {
		t.Fatalf("exit 0, want a stop")
	}
	if w.status("A") == "integrated" {
		t.Errorf("A was integrated")
	}
	if _, ok := w.intFile("a.txt"); ok {
		t.Errorf("A was integrated")
	}
	eqJSON(t, "needs", w.needKinds(), []kindOf{{"A", "frozen"}})
	if got := w.state().Needs[0].Detail; got != `{"files":["spec/lock.txt"]}` {
		t.Errorf("need detail %q", got)
	}
	need := w.details("frozen", "A")
	if len(need) != 2 || need[1]["action"] != "need" {
		t.Fatalf("frozen events %v", need)
	}
}

func TestFrozenNewFileUnderSpecIsNoticed(t *testing.T) {
	w := newWaveRepo(t)
	w.plan(pkgDef{id: "A"})
	writeSpecFreeze(t, w)
	ex := newFake(t, map[string][]round{"A": {
		edit(map[string]string{"spec/extra.txt": "x\n", "a.txt": "a\n"}),
		tweak(editOpt{}, nil, "spec/extra.txt"),
	}})
	_, code := w.run(ex)
	eq(t, "exit", code, 0)
	ev := w.details("frozen", "A")
	if len(ev) != 1 {
		t.Fatalf("frozen events %v", ev)
	}
	eqJSON(t, "files", ev[0]["files"], []any{"spec/extra.txt"})
}

func TestFrozenRenameOutOfSpecIsNoticed(t *testing.T) {
	w := newWaveRepo(t)
	w.plan(pkgDef{id: "A"})
	writeSpecFreeze(t, w)
	ex := newFake(t, map[string][]round{"A": {
		tweak(editOpt{}, map[string]string{"moved.txt": "frozen\n", "a.txt": "a\n"}, "spec/lock.txt"),
		tweak(editOpt{}, map[string]string{"spec/lock.txt": "frozen\n"}, "moved.txt"),
	}})
	_, code := w.run(ex)
	eq(t, "exit", code, 0)
	ev := w.details("frozen", "A")
	if len(ev) != 1 {
		t.Fatalf("frozen events %v", ev)
	}
	eqJSON(t, "files", ev[0]["files"], []any{"spec/lock.txt"})
}

func TestFrozenGuardRunsInFinalMode(t *testing.T) {
	w := newWaveRepo(t)
	w.verifyMode = "final"
	w.plan(pkgDef{id: "A"})
	writeSpecFreeze(t, w)
	ex := newFake(t, map[string][]round{"A": {
		edit(map[string]string{"spec/lock.txt": "changed", "a.txt": "a\n"}),
		edit(map[string]string{"spec/lock.txt": "changed"}),
	}})
	w.run(ex)
	eq(t, "dispatches", len(ex.calls), 2)
	eqJSON(t, "needs", w.needKinds(), []kindOf{{"A", "frozen"}})
}

func TestFrozenSelfVerifyCorrectionIsChecked(t *testing.T) {
	w := newWaveRepo(t)
	w.checks(noBadCheck)
	w.plan(pkgDef{id: "A"})
	writeSpecFreeze(t, w)
	ex := newFake(t, map[string][]round{"A": {
		edit(map[string]string{"a.txt": "BAD\n"}, editOpt{session: "s-1"}),
		edit(map[string]string{"a.txt": "good\n", "spec/lock.txt": "changed"}, editOpt{session: "s-1"}),
		edit(map[string]string{"spec/lock.txt": "frozen\n"}, editOpt{session: "s-1"}),
	}})
	_, code := w.run(ex)
	eq(t, "exit", code, 0)
	eq(t, "dispatches", len(ex.calls), 3)
	eq(t, "status", w.status("A"), "integrated")
}

func TestFrozenEscalateAnswerIsNotFrozen(t *testing.T) {
	w := newWaveRepo(t)
	w.plan(pkgDef{id: "A"})
	writeSpecFreeze(t, w)
	ex := newFake(t, map[string][]round{"A": {
		edit(map[string]string{"spec/lock.txt": "changed", "a.txt": "a\n"}),
		edit(nil, editOpt{answer: "ESCALATE: the spec is wrong"}),
	}})
	w.run(ex)
	eqJSON(t, "needs", w.needKinds(), []kindOf{{"A", "escalate"}})
}

func TestFrozenUnreadableTreeIsAStatusError(t *testing.T) {
	w := newWaveRepo(t)
	w.plan(pkgDef{id: "A"})
	writeSpecFreeze(t, w)
	r := &runner{root: w.repo, store: &state.Store{Path: w.statePath, Clock: wallClock}, clock: wallClock,
		frozen: &plan.Freeze{Entries: []string{"spec/"}}}
	if _, err := r.store.Init(w.planPath, []string{"A"}, "wave-int"); err != nil {
		t.Fatal(err)
	}
	if !r.refuseFrozen("A") {
		t.Fatalf("refuseFrozen returned false for a package with no tree")
	}
	eqJSON(t, "needs", w.needKinds(), []kindOf{{"A", "self-verify"}})
}

func TestFrozenNothingFrozenSpendsNoCorrection(t *testing.T) {
	w := newWaveRepo(t)
	w.plan(pkgDef{id: "A", owned: []string{"spec/x.txt"}})
	ex := newFake(t, map[string][]round{"A": {edit(map[string]string{"spec/x.txt": "x\n"})}})
	_, code := w.run(ex)
	eq(t, "exit", code, 0)
	eq(t, "dispatches", len(ex.calls), 1)
	if ev := w.details("frozen", "A"); len(ev) != 0 {
		t.Errorf("frozen events %v", ev)
	}
}
