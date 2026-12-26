package runner

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/fsutil"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/host"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/state"
)

// What a `wave mark` made at any moment does to a run.

type markRun struct {
	rep  Report
	code int
}

// gate is a point a run waits at until the test lets it go on.
type gate struct {
	reached, open chan struct{}
	once          sync.Once
}

func newGate(t *testing.T) *gate {
	g := &gate{reached: make(chan struct{}), open: make(chan struct{})}
	t.Cleanup(g.release) // whatever fails, no run stays behind
	return g
}

func (g *gate) release() { g.once.Do(func() { close(g.open) }) }

func (g *gate) wait(t *testing.T) {
	t.Helper()
	select {
	case <-g.reached:
	case <-time.After(30 * time.Second):
		t.Fatal("the run did not get there")
	}
}

// holding is rd, ended only when g is released.
func (g *gate) holding(rd round) round {
	return func(t *testing.T, s spec, x []string) map[string]any {
		out := rd(t, s, x)
		close(g.reached)
		<-g.open
		return out
	}
}

// startRun runs the wave in the background. The fake executor holds the start
// lock while a round runs, which a round that waits must not do.
func startRun(t *testing.T, w *waveRepo, ex *fakeExecutor, h host.Host, mod ...func(*Options)) chan markRun {
	done := make(chan markRun, 1)
	go func() {
		rep, code := w.runWithHost(unlocked{ex}, Deps{Host: h}, mod...)
		done <- markRun{rep, code}
	}()
	return done
}

type unlocked struct{ *fakeExecutor }

func (unlocked) SetStartLock(sync.Locker) {}

func ended(t *testing.T, done chan markRun) markRun {
	t.Helper()
	select {
	case e := <-done:
		return e
	case <-time.After(45 * time.Second):
		t.Fatal("the run did not end")
	}
	return markRun{}
}

func mustMark(t *testing.T, o MarkOptions) {
	t.Helper()
	if out, code := Mark(o); code != 0 {
		t.Fatalf("wave mark: exit %d: %v", code, out["error"])
	}
}

// reachedAt is the index of the first status event that moved pid to status.
func (w *waveRepo) reachedAt(pid, status string) int {
	return slices.IndexFunc(w.events("status"), func(e event) bool { return e.Pkg == pid && e.To == status })
}

// handsOver ends in a delegate need that names its tree.
func handsOver(files map[string]string) round {
	return result(map[string]any{"status": "delegate", "executor": "claude"}, files)
}

func escalates(files map[string]string) round {
	return edit(files, editOpt{answer: "ESCALATE: need a decision"})
}

// waitingCommand touches a file, waits for another one the first time it runs,
// and succeeds. The gate stands for it.
func waitingCommand(t *testing.T, w *waveRepo) (string, *gate) {
	started, release := filepath.Join(w.tmp, "cmd-started"), filepath.Join(w.tmp, "cmd-release")
	g := newGate(t)
	go func() {
		for limit := time.Now().Add(60 * time.Second); time.Now().Before(limit); time.Sleep(10 * time.Millisecond) {
			if isFile(started) {
				close(g.reached)
				<-g.open
				break
			}
		}
		_ = os.WriteFile(release, nil, 0o644)
	}()
	return "touch '" + started + "'; i=0; while [ ! -f '" + release + "' ] && [ $i -lt 600 ]; do sleep 0.05; i=$((i+1)); done", g
}

// A package handed back during the last --full belongs to the run: it answers
// done, and merges, only with it.
func TestHandBackDuringTheLastFullIsPartOfTheRun(t *testing.T) {
	w := newMergeRepo(t)
	w.plan(pkgDef{id: "A"}, pkgDef{id: "B"})
	ex := newFake(t, map[string][]round{
		"A": {edit(map[string]string{"a.txt": "a\n"})}, "B": {escalates(map[string]string{"b.txt": "b\n"})},
	})
	full, g := waitingCommand(t, w)
	done := startRun(t, w, ex, nil, func(o *Options) { o.Full, o.FullEvery, o.Merge = full, 3, true })
	g.wait(t)
	mustMark(t, MarkOptions{State: w.statePath, Pkg: "B", Status: "ready"})
	g.release()
	e := ended(t, done)
	eq(t, "exit", e.code, 0)
	eqJSON(t, "integrated", e.rep.Integrated, []string{"A", "B"})
}

// Every package of the plan is in one of the report's lists.
func TestAFailedPackageKeepsTheRunFromMerging(t *testing.T) {
	w := newWaveRepo(t)
	w.plan(pkgDef{id: "A"}, pkgDef{id: "B"})
	ex := newFake(t, map[string][]round{
		"A": {edit(map[string]string{"a.txt": "a\n"})}, "B": {escalates(nil)},
	})
	w.run(ex)
	mustMark(t, MarkOptions{State: w.statePath, Pkg: "B", Status: "failed"})
	rep, code := w.run(newFake(t, nil), func(o *Options) { o.Merge = true })
	eq(t, "exit", code, 1)
	eqJSON(t, "needs", rep.Needs, []map[string]any{{"id": "B", "kind": "failed"}})
	if rep.Merge != nil {
		t.Errorf("merged without B: %+v", rep.Merge)
	}
}

// ownerRuns is a run in which B, done first, is in needs, A, which shares a
// path with B, runs, and C, which shares nothing, runs too.
func ownerRuns(t *testing.T, h host.Host, b round) (*waveRepo, *gate, *gate, chan markRun) {
	w := newWaveRepo(t)
	w.verifyMode = "final"
	w.plan(pkgDef{id: "B", owned: []string{"b.txt", "s/**"}}, pkgDef{id: "A", owned: []string{"a.txt", "s/x.txt"}}, pkgDef{id: "C"})
	a, c := newGate(t), newGate(t)
	ex := newFake(t, map[string][]round{
		"B": {b},
		"A": {a.holding(edit(map[string]string{"a.txt": "a\n", "s/x.txt": "a\n"}))},
		"C": {c.holding(edit(map[string]string{"c.txt": "c\n"}))},
	})
	done := startRun(t, w, ex, h)
	a.wait(t)
	c.wait(t)
	eq(t, "B", w.status("B"), "needs")
	return w, a, c, done
}

// staysBack fails when B goes on although A still runs. C's end makes any
// scheduler look.
func staysBack(t *testing.T, w *waveRepo, c *gate) {
	t.Helper()
	c.release()
	waitUntil(t, func() bool { return w.status("C") == "integrated" })
	for until := time.Now().Add(500 * time.Millisecond); time.Now().Before(until); time.Sleep(20 * time.Millisecond) {
		if s := w.status("B"); s == "ready" || s == "integrated" {
			t.Fatalf("B is %s while A, which owns one of its paths, is %s", s, w.status("A"))
		}
	}
}

func TestReadyPackageWaitsForTheOwnerInFlight(t *testing.T) {
	for name, o := range map[string]MarkOptions{
		"ready": {Pkg: "B", Status: "ready"}, "recheck": {Recheck: []string{"B"}},
	} {
		t.Run(name, func(t *testing.T) {
			w, a, c, done := ownerRuns(t, nil, handsOver(map[string]string{"b.txt": "b\n"}))
			o.State = w.statePath
			mustMark(t, o)
			staysBack(t, w, c)
			a.release()
			eq(t, "exit", ended(t, done).code, 0)
			// Verified on top of A's work, not beside it.
			if len(w.details("refresh", "B")) != 1 || w.reachedAt("B", "ready") < w.reachedAt("A", "integrated") {
				t.Errorf("B was verified in its old tree: %v", w.events("status"))
			}
		})
	}
}

func TestAwaitedPackageWaitsForTheOwnerInFlight(t *testing.T) {
	h := newFakeHost("herdr")
	h.work = func(_, tree string) { writeFile(t, filepath.Join(tree, "b.txt"), "b\n") }
	var mu sync.Mutex
	var w *waveRepo
	waits, ownerThen := 0, ""
	h.wait = func(string) (map[string]any, error) {
		mu.Lock()
		defer mu.Unlock()
		if waits++; waits == 1 {
			return nil, host.Need(host.KindStalled, "dialog:\nAllow write?\nterminal: t-B")
		}
		ownerThen = w.status("A")
		return map[string]any{"status": "done", "summary": "finished"}, nil
	}
	repo, a, c, done := ownerRuns(t, h, result(delegated, map[string]string{}))
	mu.Lock()
	w = repo
	mu.Unlock()
	w.awaitB(h)
	staysBack(t, w, c)
	a.release()
	eq(t, "exit", ended(t, done).code, 0)
	eq(t, "A when B's answer was taken", ownerThen, "integrated")
	eq(t, "refreshes of B", len(w.details("refresh", "B")), 1)
	eq(t, "prompts", len(h.prompts), 1)
}

// awaitB is `wave mark --await B` for B's session in h.
func (w *waveRepo) awaitB(h *fakeHost) {
	s, _ := h.Session("B", "")
	b, _ := json.Marshal(map[string]any{"B": map[string]any{"pkg": "B", "terminal": s.Terminal, "worktree": s.Worktree}})
	writeFile(w.t, filepath.Join(w.waveDir, "herdr-sessions.json"), string(b))
	mustMark(w.t, MarkOptions{State: w.statePath, Await: "B"})
}

// The next run waits for the answer the session still owes.
func TestAwaitedPackageIsAwaitedByANewRun(t *testing.T) {
	w := newWaveRepo(t)
	w.verifyMode = "final"
	w.plan(pkgDef{id: "B"})
	h := newFakeHost("herdr")
	h.work = func(_, tree string) { writeFile(t, filepath.Join(tree, "b.txt"), "half\n") }
	waits := 0
	h.wait = func(string) (map[string]any, error) {
		if waits++; waits == 1 {
			return nil, host.Need(host.KindStalled, "dialog:\nAllow write?\nterminal: t-B")
		}
		s, _ := h.Session("B", "")
		writeFile(t, filepath.Join(s.Worktree, "b.txt"), "all\n")
		return map[string]any{"status": "done", "summary": "finished"}, nil
	}
	w.runWithHost(newFake(t, map[string][]round{"B": {result(delegated, map[string]string{})}}), Deps{Host: h})
	w.awaitB(h)
	_, code := w.runWithHost(newFake(t, nil), Deps{Host: h})
	eq(t, "exit", code, 0)
	if got, _ := w.intFile("b.txt"); got != "all\n" {
		t.Errorf("integrated before the session had answered: %q", got)
	}
}

// Two owners of one path handed back between runs go one after the other.
func TestTwoHandedBackOwnersGoOneAfterTheOther(t *testing.T) {
	w := newWaveRepo(t)
	w.verifyMode = "final"
	w.plan(pkgDef{id: "A", owned: []string{"a.txt", "s/**"}}, pkgDef{id: "B", owned: []string{"b.txt", "s/x.txt"}})
	w.run(newFake(t, map[string][]round{
		"A": {handsOver(map[string]string{"a.txt": "a\n"})}, "B": {handsOver(map[string]string{"b.txt": "b\n"})},
	}))
	mustMark(t, MarkOptions{State: w.statePath, Recheck: []string{"A", "B"}})
	_, code := w.run(newFake(t, nil))
	eq(t, "exit", code, 0)
	if w.reachedAt("B", "ready") < w.reachedAt("A", "integrated") {
		t.Errorf("B was verified beside A: %v", w.events("status"))
	}
}

// A dependency that is no longer integrated holds its dependent back too.
func TestHandedBackPackageWaitsForItsDependency(t *testing.T) {
	w := newWaveRepo(t)
	w.verifyMode = "final"
	w.plan(pkgDef{id: "A"}, pkgDef{id: "B", dependsOn: []string{"A"}})
	w.run(newFake(t, map[string][]round{"A": {edit(map[string]string{"a.txt": "a\n"})}, "B": {escalates(map[string]string{"b.txt": "b\n"})}}))
	store := &state.Store{Path: w.statePath, Clock: wallClock}
	if err := store.SetStatus("A", "pending", "post-full revert", nil); err != nil {
		t.Fatal(err)
	}
	mustMark(t, MarkOptions{State: w.statePath, Pkg: "B", Status: "ready"})
	before := len(w.events("status"))
	_, code := w.run(newFake(t, map[string][]round{"A": {edit(map[string]string{"a.txt": "a again\n"})}}))
	eq(t, "exit", code, 0)
	var order []string
	for _, e := range w.events("status")[before:] {
		if e.To == "ready" || e.To == "integrated" {
			order = append(order, e.Pkg+" "+e.To)
		}
	}
	eqJSON(t, "order", order, []string{"A ready", "A integrated", "B ready", "B integrated"})
}

// A hand-back does not wait for a package it has nothing to do with.
func TestAMarkWakesTheScheduler(t *testing.T) {
	w := newWaveRepo(t)
	w.verifyMode = "final"
	w.plan(pkgDef{id: "A"}, pkgDef{id: "B"})
	a := newGate(t)
	done := startRun(t, w, newFake(t, map[string][]round{
		"A": {a.holding(edit(map[string]string{"a.txt": "a\n"}))}, "B": {escalates(map[string]string{"b.txt": "b\n"})},
	}), nil)
	a.wait(t)
	waitUntil(t, func() bool { return w.status("B") == "needs" })
	mustMark(t, MarkOptions{State: w.statePath, Pkg: "B", Status: "ready"})
	waitUntil(t, func() bool { return w.status("B") == "integrated" })
	eq(t, "A", w.status("A"), "implementing")
	a.release()
	eq(t, "exit", ended(t, done).code, 0)
}

// An unreadable state is not a wave without packages: nothing starts again.
func TestAnUnreadableStateEndsTheRun(t *testing.T) {
	w := newWaveRepo(t)
	w.verifyMode = "final"
	w.plan(pkgDef{id: "A"}, pkgDef{id: "B", dependsOn: []string{"A"}})
	ex := newFake(t, map[string][]round{
		"A": {edit(map[string]string{"a.txt": "a\n"})},
		"B": {func(t *testing.T, s spec, x []string) map[string]any {
			writeFile(t, w.statePath, "{ damaged")
			return edit(map[string]string{"b.txt": "b\n"})(t, s, x)
		}},
	})
	rep, code := w.run(ex, func(o *Options) { o.Merge = true })
	eq(t, "exit", code, 3)
	if rep.Status != "error" || !strings.Contains(derefOr(rep.Reason, ""), w.statePath) {
		t.Errorf("report %+v %s", rep.Status, derefOr(rep.Reason, ""))
	}
	eqJSON(t, "dispatched", ex.dispatched(), []string{"A", "B"})
	eq(t, "state", first(readFile(w.statePath)), "{ damaged")
}

func first[T any](v T, _ bool) T { return v }

// The same for the files beside it: without them packages lose their paths or
// drop out of the run.
func TestADamagedFileBesideTheStateIsAnError(t *testing.T) {
	for _, name := range []string{"plan-overrides.json", "fixups.json"} {
		t.Run(name, func(t *testing.T) {
			w := newWaveRepo(t)
			w.plan(pkgDef{id: "A"})
			writeFile(t, filepath.Join(w.waveDir, name), "{ damaged")
			rep, code := w.run(newFake(t, map[string][]round{"A": {edit(map[string]string{"a.txt": "a\n"})}}))
			eq(t, "exit", code, 3)
			if !strings.Contains(derefOr(rep.Reason, ""), name) {
				t.Errorf("reason %q", derefOr(rep.Reason, ""))
			}
		})
	}
}

// --- what a worker is told of a widening ------------------------------------------------------

const news = "you now also own: src/x.py"

func (w *waveRepo) context(pid string) string {
	return first(readFile(filepath.Join(w.waveDir, "context", pid+".md")))
}

func widenA(t *testing.T, w *waveRepo) {
	t.Helper()
	mustMark(t, MarkOptions{State: w.statePath, Pkg: "A", Widen: []string{"src/x.py"}, Detail: "also fix src"})
}

// A dispatch that never reached the worker does not use the news up, and the
// news come once, with the words of the mark that widened.
func TestAWideningIsToldOnceByTheDispatchThatArrives(t *testing.T) {
	w := newWaveRepo(t)
	w.verifyMode = "final"
	w.plan(pkgDef{id: "A"})
	w.run(newFake(t, map[string][]round{"A": {escalates(nil)}}))
	widenA(t, w)
	gone := result(map[string]any{"status": "unavailable", "executor": "pi"}, nil)
	_, code := w.run(newFake(t, map[string][]round{"A": {gone, gone}}))
	eq(t, "exit without an executor", code, 5)

	w.run(newFake(t, map[string][]round{"A": {escalates(nil)}}))
	text := w.context("A")
	for _, want := range []string{"- src/x.py", news, "Instructor note: also fix src"} {
		if !strings.Contains(text, want) {
			t.Errorf("the context lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "unavailable") {
		t.Errorf("the runner's own words are an instructor's note:\n%s", text)
	}

	mustMark(t, MarkOptions{State: w.statePath, Pkg: "A", Status: "pending", Detail: "second thoughts"})
	w.run(newFake(t, map[string][]round{"A": {escalates(nil)}}))
	if text := w.context("A"); strings.Contains(text, "you now also own") || !strings.Contains(text, "- src/x.py") {
		t.Errorf("a later dispatch keeps the path and drops the news:\n%s", text)
	}
}

// A package that is only verified in this run still hears of it when a
// correction goes out.
func TestAWideningReachesTheCorrectionOfAVerifiedPackage(t *testing.T) {
	w := newWaveRepo(t)
	w.checks(noBadCheck)
	w.plan(pkgDef{id: "A"})
	w.run(newFake(t, map[string][]round{"A": {edit(map[string]string{"a.txt": "BAD\n"}, editOpt{answer: "ESCALATE: need a decision", session: "s1"})}}))
	widenA(t, w)
	mustMark(t, MarkOptions{State: w.statePath, Pkg: "A", Status: "ready"})
	ex := newFake(t, map[string][]round{"A": {edit(map[string]string{"a.txt": "good\n"})}})
	_, code := w.run(ex)
	eq(t, "exit", code, 0)
	text := w.context("A")
	if !strings.Contains(text, "- src/x.py") || !strings.Contains(text, news) {
		t.Errorf("the correction's context does not say what A owns:\n%s", text)
	}
	if !slices.Contains(ex.calls[0].PromptFiles, filepath.Join(w.waveDir, "context", "A.md")) {
		t.Errorf("the correction does not carry the context: %v", ex.calls[0].PromptFiles)
	}
}

// A mark on a package that runs: its worker does not know the path, so the
// package starts again when its job has ended, whatever that job answered.
func TestAPackageWidenedWhileItRunsStartsAgain(t *testing.T) {
	for name, answer := range map[string]string{"done": "done", "escalates": "ESCALATE: src/x.py must change too"} {
		t.Run(name, func(t *testing.T) {
			w := newWaveRepo(t)
			w.verifyMode = "final"
			w.plan(pkgDef{id: "A"})
			a := newGate(t)
			ex := newFake(t, map[string][]round{"A": {
				a.holding(edit(map[string]string{"a.txt": "a\n"}, editOpt{answer: answer})), edit(map[string]string{"src/x.py": "x\n"}),
			}})
			done := startRun(t, w, ex, nil)
			a.wait(t)
			widenA(t, w)
			a.release()
			e := ended(t, done)
			eq(t, "exit", e.code, 0)
			eq(t, "dispatches", len(ex.calls), 2)
			if text := w.context("A"); !strings.Contains(text, news) {
				t.Errorf("A is not told:\n%s", text)
			}
		})
	}
}

// The same while its work is being integrated.
func TestAMarkDuringTheIntegrationIsKept(t *testing.T) {
	w := newWaveRepo(t)
	w.verifyMode = "final"
	w.plan(pkgDef{id: "A"})
	check, g := waitingCommand(t, w)
	ex := newFake(t, map[string][]round{"A": {edit(map[string]string{"a.txt": "a\n"}), edit(map[string]string{"src/x.py": "x\n"})}})
	done := startRun(t, w, ex, nil, func(o *Options) { o.Gate = check })
	g.wait(t)
	widenA(t, w)
	g.release()
	e := ended(t, done)
	eq(t, "exit", e.code, 0)
	eq(t, "dispatches", len(ex.calls), 2)
	if got, _ := w.intFile("src/x.py"); got != "x\n" {
		t.Errorf("src/x.py %q", got)
	}
}

// --recheck needs the tree of a package whose worker escalated.
func TestAnEscalatedPackageCanBeRechecked(t *testing.T) {
	w := newWaveRepo(t)
	w.plan(pkgDef{id: "A"})
	w.run(newFake(t, map[string][]round{"A": {escalates(map[string]string{"a.txt": "a\n"})}}))
	mustMark(t, MarkOptions{State: w.statePath, Recheck: []string{"A"}})
	_, code := w.run(newFake(t, nil))
	eq(t, "exit", code, 0)
}

// --- the rest ------------------------------------------------------------------------------

// Limits on new packages do not hold back work that is already done.
func TestMaxPackagesLetsAHandedBackPackageGoOn(t *testing.T) {
	w := newWaveRepo(t)
	w.verifyMode = "final"
	w.plan(pkgDef{id: "A"}, pkgDef{id: "B"}, pkgDef{id: "C"})
	w.run(newFake(t, map[string][]round{
		"A": {handsOver(map[string]string{"a.txt": "a\n"})}, "B": {handsOver(nil)}, "C": {handsOver(nil)},
	}))
	mustMark(t, MarkOptions{State: w.statePath, Pkg: "A", Status: "ready"})
	mustMark(t, MarkOptions{State: w.statePath, Pkg: "B", Status: "pending"})
	rep, code := w.run(newFake(t, nil), func(o *Options) { o.MaxPackages = ptr(0) })
	eq(t, "exit", code, 5)
	eqJSON(t, "integrated", rep.Integrated, []string{"A"})
	eqJSON(t, "pending", rep.Pending, []string{"B"})
}

// A package whose tree cannot be moved never starts, so it uses up nothing.
func TestAFailedRefreshIsNoStart(t *testing.T) {
	w := newWaveRepo(t)
	w.verifyMode = "final"
	w.plan(pkgDef{id: "A"}, pkgDef{id: "B", dependsOn: []string{"A"}}, pkgDef{id: "C", dependsOn: []string{"A"}})
	w.staleB(map[string]string{"a.txt": "b's idea\n"})
	ex := newFake(t, map[string][]round{"A": {edit(map[string]string{"a.txt": "a\n"})}, "C": {edit(map[string]string{"c.txt": "c\n"})}})
	rep, _ := w.run(ex, func(o *Options) { o.MaxPackages = ptr(2) })
	eqJSON(t, "integrated", rep.Integrated, []string{"A", "C"})
	eqJSON(t, "needs", w.needKinds(), []kindOf{{"B", "conflict"}})
}

// shutdownHost calls down when the runner closes its host: the loop is over
// and the report is not made yet.
type shutdownHost struct {
	*fakeHost
	down func()
}

func (h *shutdownHost) Shutdown() { h.down() }

// A mark that comes too late to be picked up is reported, and holds the merge.
func TestAMarkAfterTheLoopIsReported(t *testing.T) {
	w := newMergeRepo(t)
	w.verifyMode = "final"
	w.plan(pkgDef{id: "A"}, pkgDef{id: "B"})
	h := &shutdownHost{fakeHost: newFakeHost("herdr"), down: func() {
		mustMark(t, MarkOptions{State: w.statePath, Pkg: "B", Status: "ready"})
	}}
	rep, _ := w.runWithHost(newFake(t, map[string][]round{
		"A": {edit(map[string]string{"a.txt": "a\n"})}, "B": {escalates(map[string]string{"b.txt": "b\n"})},
	}), Deps{Host: h}, func(o *Options) { o.Merge = true })
	eqJSON(t, "pending", rep.Pending, []string{"B"})
	if rep.Merge != nil {
		t.Errorf("merged without B: %+v", rep.Merge)
	}
}

// A package that is handed back while the run merges is not landed over.
func TestAHandBackDuringTheMergeStopsTheLand(t *testing.T) {
	w := newMergeRepo(t)
	setLandMode(t, w, "auto")
	w.verifyMode = "final"
	w.plan(pkgDef{id: "A"})
	withCommitMessage(t, w, "land it")
	done := startRun(t, w, newFake(t, map[string][]round{"A": {edit(map[string]string{"a.txt": "a\n"})}}), nil,
		func(o *Options) { o.Merge, o.Title, o.Full, o.OnGreen = true, "the run", "true", "true" })
	// The runner writes nothing between this event and the one that ends the
	// merge, so with the lock held it stops there.
	waitUntil(t, func() bool { return len(w.events("on-green")) == 1 })
	unlock, err := fsutil.Lock(w.statePath+".lock", fsutil.Exclusive, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool {
		reqs := mergeRequests(t)
		return len(reqs) == 1 && len(reqs[0].Repos) == 1 && mergeSubject(t, w, reqs[0].Repos[0].Assembly) == "the run"
	})
	st := w.state()
	st.Packages["A"].Status = "pending"
	b, err := st.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, w.statePath, string(b))
	_ = unlock()
	e := ended(t, done)
	eqJSON(t, "pending", e.rep.Pending, []string{"A"})
	if e.rep.Merge == nil || e.rep.Merge.Land != nil {
		t.Errorf("landed although A is pending: %+v", e.rep.Merge)
	}
}
