package runner

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/checks"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/host"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/plan"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/state"
)

// Which packages a run has in hand, as a mark sees it.

// A package that was handed back and waits does not run, so a running one may be
// widened onto its path: the two go one after the other by themselves.
func TestWideningOntoAPackageThatWaitsIsAllowed(t *testing.T) {
	w, a, c, done := ownerRuns(t, nil, handsOver(map[string]string{"b.txt": "b\n"}))
	mustMark(t, MarkOptions{State: w.statePath, Pkg: "B", Status: "ready"})
	res, code := Mark(MarkOptions{State: w.statePath, Pkg: "C", Widen: []string{"b.txt"}})
	if code != 0 {
		t.Errorf("widen C, which runs, onto a path of B, which waits: %v", res["error"])
	}
	c.release()
	a.release()
	ended(t, done)
}

// closeHook runs hook when the runner closes a session, which it does while it
// moves a chosen package's tree.
type closeHook struct {
	*refreshCloseHost
	hook func(pkg string)
}

func (h *closeHook) Close(s *host.Session, remove bool) error {
	if !remove {
		h.hook(s.Pkg)
	}
	return h.refreshCloseHost.Close(s, remove)
}

// From the moment a package is chosen it runs, also while its tree is moved.
func TestAChosenPackageRunsBeforeItsWorkerDoes(t *testing.T) {
	w := newWaveRepo(t)
	w.plan(pkgDef{id: "A"}, pkgDef{id: "B", dependsOn: []string{"A"}}, pkgDef{id: "C"})
	tree := refreshCloseStaleB(w, map[string]string{"b.txt": "b from before\n"})
	c := newGate(t)
	then, code := "", 0
	h := &closeHook{refreshCloseHost: refreshCloseLive("herdr", "B", tree), hook: func(pkg string) {
		if pkg == "B" {
			then = w.status("B")
			_, code = Mark(MarkOptions{State: w.statePath, Pkg: "C", Widen: []string{"b.txt"}})
			c.release()
		}
	}}
	e := ended(t, startRun(t, w, newFake(t, map[string][]round{
		"A": {edit(map[string]string{"a.txt": "a\n"})},
		"B": {edit(map[string]string{"b2.txt": "b2\n"})},
		"C": {c.holding(edit(map[string]string{"c.txt": "c\n"}))},
	}), h))
	eq(t, "exit", e.code, 0)
	eq(t, "B while its tree is moved", then, "implementing")
	eq(t, "exit of the mark that widens C onto B's path", code, 1)
}

// The state says so in one field, which is gone when the work is integrated.
func TestAJobEndsWithTheIntegration(t *testing.T) {
	w := newWaveRepo(t)
	w.plan(pkgDef{id: "A"}, pkgDef{id: "B"})
	a := newGate(t)
	done := startRun(t, w, newFake(t, map[string][]round{
		"A": {a.holding(edit(map[string]string{"a.txt": "a\n"}))}, "B": {escalates(nil)},
	}), nil)
	a.wait(t)
	waitUntil(t, func() bool { return w.status("B") == "needs" })
	st := w.state()
	if p := st.Packages["A"]; p.Job == nil || *p.Job != os.Getpid() || !p.Runs() {
		t.Errorf("A runs with job %v", p.Job)
	}
	if p := st.Packages["B"]; p.Job != nil {
		t.Errorf("B needs the instructor and has job %d", *p.Job)
	}
	mustMark(t, MarkOptions{State: w.statePath, Pkg: "A", Status: "pending"})
	if p := w.state().Packages["A"]; !p.Runs() || p.ChosenBy() != "implementing" {
		t.Errorf("a mark ended A's job: %+v", p)
	}
	mustMark(t, MarkOptions{State: w.statePath, Pkg: "A", Status: "failed"})
	a.release()
	ended(t, done)
	for id, p := range w.state().Packages {
		if p.Job != nil {
			t.Errorf("%s (%s) still has job %d", id, p.Status, *p.Job)
		}
	}
}

// Nothing of a run that crashed still runs, also when no runner.pid says so.
func TestAPackageOfADeadRunDoesNotRun(t *testing.T) {
	w := markRepo(t, map[string]string{"A": "implementing", "B": "implementing"}, pkgDef{id: "A"}, pkgDef{id: "B"})
	store := &state.Store{Path: w.statePath, Clock: wallClock}
	gone := 1 << 30 // no system gives out such a pid
	for _, id := range []string{"A", "B"} {
		if err := store.UpdatePackage(id, func(p *state.Package) { p.Job = &gone }); err != nil {
			t.Fatal(err)
		}
	}
	mustMark(t, MarkOptions{State: w.statePath, Pkg: "B", Widen: []string{"a.txt"}})
}

// A mark on a package that no run would ever take up says so.
func TestAPackageThatLeftThePlanIsNotMarked(t *testing.T) {
	w := markRepo(t, map[string]string{"A": "needs", "B": "needs"}, pkgDef{id: "A"}, pkgDef{id: "B"})
	w.plan(pkgDef{id: "A"})
	for _, o := range []MarkOptions{
		{Pkg: "B", Status: "pending"}, {Pkg: "B", Widen: []string{"x"}}, {Recheck: []string{"A", "B"}}, {Await: "B"},
	} {
		w.refused(o, "B is no longer in the plan", w.planPath)
	}
	writeFile(t, filepath.Join(w.waveDir, "fixups.json"), `{"packages": [{"id": "B", "files_owned": ["b.txt"]}]}`)
	mustMark(t, MarkOptions{State: w.statePath, Pkg: "B", Status: "pending"})
}

// A directory entry covers what is below it, also where a path is mapped back to
// its owner.
func TestADirectoryEntryCoversWhatIsBelowIt(t *testing.T) {
	for _, entry := range []string{"src/", "src", "src/**"} {
		t.Run(strings.ReplaceAll(entry, "/", "_"), func(t *testing.T) {
			w := newWaveRepo(t)
			w.plan(pkgDef{id: "A", owned: []string{entry}})
			w.run(newFake(t, map[string][]round{"A": {edit(nil, editOpt{answer: "ESCALATE: src/deep/x.go cannot be changed"})}}))
			eqJSON(t, "needs", w.needKinds(), []kindOf{{"A", "escalate"}})
		})
	}
}

func TestAFailureBelowADirectoryEntryFindsItsOwner(t *testing.T) {
	w := newWaveRepo(t)
	w.verifyMode = "final"
	w.checks("checks:\n  items:\n    - name: red\n      run: \"echo ' FAIL  src/deep/x.test.ts'; test -f src/fixed.txt\"\n")
	w.plan(pkgDef{id: "A", owned: []string{"src/"}}, pkgDef{id: "B"})
	w.run(newFake(t, map[string][]round{
		"A": {edit(map[string]string{"src/a.txt": "a\n"})}, "B": {edit(map[string]string{"b.txt": "b\n"})},
		"fix-1": {edit(map[string]string{"src/fixed.txt": "x\n"})},
	}))
	d := w.details("fixup", "*")
	if len(d) != 1 || d[0]["for"] != "A" {
		t.Errorf("the failure below src/ went to %v", d)
	}
}

// Both spellings of one file on disk belong to one owner.
func TestAPathThroughALinkBelongsToWhatItLeadsTo(t *testing.T) {
	w := newWaveRepo(t)
	w.verifyMode = "final"
	writeFile(t, filepath.Join(w.repo, "packages", "lib", "x.txt"), "x\n")
	if err := os.Symlink("packages/lib", filepath.Join(w.repo, "lib")); err != nil {
		t.Skip(err)
	}
	w.git(w.repo, "add", "-A")
	w.git(w.repo, "commit", "-q", "-m", "link")
	w.plan(pkgDef{id: "A", owned: []string{"lib/x.txt"}}, pkgDef{id: "B", owned: []string{"packages/lib/**"}})
	conc := newConcurrency()
	ex := newFake(t, map[string][]round{"A": {edit(map[string]string{"packages/lib/x.txt": "a\n"})}, "B": {edit(map[string]string{"packages/lib/y.txt": "b\n"})}})
	ex.onStart, ex.onReturn = conc.enter, conc.leave
	_, code := w.run(ex)
	eq(t, "exit", code, 0)
	if conc.together[[2]string{"A", "B"}] {
		t.Error("A and B write the same directory at the same time")
	}

	w = markRepo(t, map[string]string{"A": "needs"}, pkgDef{id: "A"})
	writeFile(t, filepath.Join(w.repo, "AGENTS.md"), "x\n")
	if err := os.Symlink("AGENTS.md", filepath.Join(w.repo, "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	mustMark(t, MarkOptions{State: w.statePath, Pkg: "A", Widen: []string{"CLAUDE.md"}})
	eqJSON(t, "stored", w.widenedBy("A"), []string{"CLAUDE.md", "AGENTS.md"})
}

// A tree whose git data is damaged is not started from as if it were new.
func TestADamagedTreeIsANeed(t *testing.T) {
	w := newWaveRepo(t)
	w.plan(pkgDef{id: "A"}, pkgDef{id: "B", dependsOn: []string{"A"}})
	tree := refreshCloseStaleB(w, map[string]string{"b.txt": "b from before\n"})
	gitdir := w.git(tree, "rev-parse", "--absolute-git-dir")
	if err := os.Remove(filepath.Join(gitdir, "orchestra-baseline")); err != nil {
		t.Fatal(err)
	}
	w.git(tree, "update-ref", "-d", w.git(tree, "symbolic-ref", "HEAD"))
	ex := newFake(t, map[string][]round{"A": {edit(map[string]string{"a.txt": "a\n"})}, "B": {edit(nil)}})
	w.run(ex)
	eqJSON(t, "dispatched", ex.dispatched(), []string{"A"})
	eqJSON(t, "needs", w.needKinds(), []kindOf{{"B", "dispatch-error"}})
}

// What an earlier crash left under the temporary name is not in the way.
func TestALeftoverTemporaryFileDoesNotStopTheWrite(t *testing.T) {
	w := newWaveRepo(t)
	w.plan(pkgDef{id: "A"})
	writeFile(t, filepath.Join(w.waveDir, "green.json.tmp", "x"), "")
	_, code := w.run(newFake(t, map[string][]round{"A": {edit(map[string]string{"a.txt": "a\n"})}}), func(o *Options) { o.Full = "true" })
	eq(t, "exit", code, 0)
	eq(t, "green", w.lastGreenSHA(), w.git(w.intPath(), "rev-parse", "HEAD"))
}

// The choice is one change of the state: a mark that came after the look, and
// before it, is seen.
func TestAChoiceThatAMarkOutdatedDoesNotHappen(t *testing.T) {
	setup := func(t *testing.T) (*waveRepo, *runner, look) {
		w := markRepo(t, map[string]string{"A": "pending", "B": "pending"}, pkgDef{id: "A"}, pkgDef{id: "B"})
		r := newRunner(nil, w.opts(), Deps{Stderr: w})
		p, err := planOf(ptr(w.state()))
		if err != nil {
			t.Fatal(err)
		}
		r.plan = p
		l, ok := r.lookAt(nil)
		if !ok {
			t.Fatal("no look")
		}
		return w, r, l
	}
	t.Run("status", func(t *testing.T) {
		w, r, l := setup(t)
		mustMark(t, MarkOptions{State: w.statePath, Pkg: "A", Status: "failed"})
		got, ok := r.choose([]string{"A", "B"}, l)
		eq(t, "ok", ok, true)
		eqJSON(t, "chosen", got, []string{"B"})
		eq(t, "A", w.status("A"), "failed")
	})
	t.Run("widening", func(t *testing.T) {
		w, r, l := setup(t)
		mustMark(t, MarkOptions{State: w.statePath, Pkg: "A", Widen: []string{"b.txt"}})
		before, _ := json.Marshal(w.events(""))
		got, ok := r.choose([]string{"A", "B"}, l)
		eq(t, "ok", ok, true)
		eq(t, "chosen", len(got), 0)
		after, _ := json.Marshal(w.events(""))
		eq(t, "events", string(after), string(before))
	})
}

// plan.Owns is one matcher for the whole wave: the glob of the checks, and what
// is below a directory that an entry names.
func TestOwnsIsTheGlobOfTheChecksAndWhatIsBelow(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		entry := strings.TrimPrefix(drawEntry(rt, drawPath(rt, "path"), "entry"), "./")
		path := strings.Join(drawPath(rt, "other"), "/")
		name := strings.TrimSuffix(entry, "/")
		want := checks.GlobMatch(entry, path) || strings.HasPrefix(path, name+"/") ||
			strings.HasSuffix(entry, "/") && checks.GlobMatch(name+"/**", path)
		if got := plan.Owns(entry, path); got != want && path != name {
			rt.Fatalf("Owns(%q, %q) = %v", entry, path, got)
		}
	})
}
