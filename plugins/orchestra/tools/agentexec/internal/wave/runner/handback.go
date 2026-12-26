package runner

import (
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/trace"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/plan"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/state"
)

// Other processes change the wave while it runs: `wave mark` hands packages
// back, `wave stop` stops it. This file is how the scheduler sees that, and how
// a job keeps from overwriting it.

// How a package goes on once it is chosen.
const (
	phaseImplement = "implement" // dispatch it, then verify
	phaseVerify    = "verify"    // its work is in its tree
	phaseAwait     = "await"     // its session still owes the result
)

// markPoll is how often a scheduler that waits for its jobs looks for a mark or
// a stop from another process (tests shorten it).
var markPoll = time.Second

// jobState is what a package's job was started with, and where it left the
// package.
type jobState struct {
	owned  []string // files_owned when it was chosen
	widens int      // how many of them a widening added
	status string   // the status this runner last gave it, or chose it at
}

// look is what one choice of the scheduler goes by.
type look struct {
	view   plan.Status       // for plan.Select: whatever waits is pending
	status map[string]string // as stored
	phase  map[string]string // of the packages that wait
	ready  bool              // a package waits for its integration
	wave   int
}

// handedBack is those of ids that need no new dispatch.
func (l look) handedBack(ids []string) []string {
	return slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return l.phase[id] == phaseImplement })
}

// withoutStarts is the view in which only what was handed back may go on. What
// depends on a waiting package waits too, so blocking it changes nothing.
func (l look) withoutStarts() plan.Status {
	view := maps.Clone(l.view)
	for id, phase := range l.phase {
		if phase == phaseImplement {
			view[id] = "failed"
		}
	}
	return view
}

// looked is what the last look saw, to tell a mark made since.
type looked struct {
	stop   bool
	status map[string]string
	widens map[string]int
}

// lookAt reads the state for a choice; running are the jobs that have not
// ended. A package handed back with its work waits like a pending one, so it
// keeps off the files of whatever is in flight, and nothing is kept off for it.
// false: the state cannot be read and the run ends.
func (r *runner) lookAt(running map[int]string) (look, bool) {
	stop := state.StopRequested(r.statePath)
	st, ok := r.load()
	if !ok {
		return look{}, false
	}
	// After the state: a mark writes the globs before it hands the package back.
	if err := r.applyOverrides(); err != nil {
		r.fail(err)
		return look{}, false
	}
	l := look{view: plan.Status{}, status: map[string]string{}, phase: map[string]string{}, wave: st.Wave}
	busy := map[string]bool{}
	for _, pid := range running {
		busy[pid] = true
	}
	for _, pkg := range r.plan.Packages {
		id, ps := pkg.ID, st.Packages[pkg.ID]
		if ps == nil {
			ps = state.NewPackage(0)
		}
		l.status[id], l.view[id] = ps.Status, ps.Status
		switch {
		case busy[id]:
			// Not started yet in its goroutine, or marked while it runs: it
			// keeps its files until its job has ended.
			if ps.Status == "pending" {
				l.view[id] = "implementing"
			}
		case ps.Status == "pending":
			l.phase[id] = phaseImplement
		case ps.Status == "verifying":
			l.phase[id], l.view[id] = phaseVerify, "pending"
		case r.awaits(id, ps):
			l.phase[id], l.view[id] = phaseAwait, "pending"
		case ps.Status == "ready":
			l.ready = true
		}
	}
	widens := map[string]int{}
	for id, globs := range r.overrides {
		widens[id] = len(globs)
	}
	r.looked = looked{stop: stop, status: maps.Clone(l.status), widens: widens}
	return l, true
}

// awaits is whether the package waits for the answer of a session that is
// still there (`wave mark --await`).
func (r *runner) awaits(pid string, ps *state.Package) bool {
	return ps.Status == "implementing" && ps.Detail == "await-orca" && r.hostSession(pid) != nil
}

// marked is whether another process changed something the last look did not
// see. Packages with a job change by themselves; a mark on one of them is
// seen when the job ends.
func (r *runner) marked(running map[int]string) bool {
	if state.StopRequested(r.statePath) != r.looked.stop {
		return true
	}
	more, err := state.ReadOverrides(r.statePath)
	if err != nil {
		return true
	}
	for id, globs := range more {
		if len(globs) != r.looked.widens[id] {
			return true
		}
	}
	st, err := r.store.Load()
	if err != nil {
		return true
	}
	busy := slices.Collect(maps.Values(running))
	for id, status := range r.looked.status {
		if ps := st.Packages[id]; ps != nil && ps.Status != status && !slices.Contains(busy, id) {
			return true
		}
	}
	return false
}

// rest is a scheduler that waits.
type rest struct {
	jobs  int         // that it waits for
	quiet func() bool // nothing happened that it has not looked at
}

// wait blocks until a job ends and returns it, or false when the scheduler has
// to look again: a mark or a stop came, or held starts are due for a look.
func (r *runner) wait(p *pool, running map[int]string) (int, bool) {
	if f := r.deps.resting; f != nil {
		f(&rest{jobs: len(running), quiet: func() bool { return r.stopped() || !r.marked(running) }})
		defer f(nil)
	}
	var recheck <-chan time.Time
	if r.holding {
		recheck = time.After(memoryRecheck)
	}
	tick := time.NewTicker(markPoll)
	defer tick.Stop()
	for {
		select {
		case id := <-p.done:
			return id, true
		case <-recheck:
			return 0, false
		case <-tick.C:
			// A run that ends or waits for a reset starts nothing anyway.
			if !r.stopped() && !r.isUnavailable() && r.marked(running) {
				return 0, false
			}
		}
	}
}

// pause waits until held starts are due for another look, or a mark or a stop
// comes. Nothing runs.
func (r *runner) pause() {
	if r.deps.Sleep != nil {
		r.sleep(memoryRecheck.Seconds())
		return
	}
	for until := time.Now().Add(memoryRecheck); time.Now().Before(until) && !r.marked(nil); {
		time.Sleep(min(markPoll, time.Until(until)))
	}
}

// --- a job and the marks made while it runs ----------------------------------------------

// beginJob records what pid is chosen with.
func (r *runner) beginJob(pid, status string) {
	p := r.pkg(pid)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.jobs[pid] = jobState{owned: slices.Clone(p.FilesOwned), widens: len(r.overrides[pid]), status: status}
}

func (r *runner) jobStatus(pid string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.jobs[pid].status
}

func (r *runner) setJobStatus(pid, status string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.jobs == nil {
		r.jobs = map[string]jobState{}
	}
	j := r.jobs[pid]
	j.status = status
	r.jobs[pid] = j
}

// move gives pid its next status. It reports false when a `wave mark` moved the
// package since the runner last did: the job ends there and the scheduler goes
// on as the mark says.
func (r *runner) move(pid, status, detail string, fn func(*state.Package)) bool {
	ok, err := r.store.Move(pid, r.jobStatus(pid), status, detail, fn)
	if err != nil {
		r.fail(err)
		return false
	}
	if !ok {
		r.emit("mark-kept", pid, map[string]any{"instead_of": status})
		return false
	}
	r.setJobStatus(pid, status)
	return true
}

// put gives pid a status whatever it had.
func (r *runner) put(pid, status, detail string, fn func(*state.Package)) {
	if err := r.store.SetStatus(pid, status, detail, fn); err != nil {
		r.fail(err)
	}
	r.setJobStatus(pid, status)
}

// reWidened sends a package back that was widened between the choice and the
// first write of its job. Such a mark leaves the status as it was or is
// overwritten by that write, so only the globs tell; they are stored first.
func (r *runner) reWidened(pid string) bool {
	more, err := state.ReadOverrides(r.statePath)
	if err != nil {
		r.fail(err)
		return true
	}
	r.mu.Lock()
	known := r.jobs[pid].widens
	r.mu.Unlock()
	if len(more[pid]) == known {
		return false
	}
	r.move(pid, "pending", "widened before it started", nil)
	return true
}

// refreshedWork prepares a refreshed tree for its verification alone: when the
// work is already in the integration tree, the package changed nothing, and no
// session knows the tree as it is now, so a correction goes out as a fresh
// dispatch.
func (r *runner) refreshedWork(pid string, moved bool) {
	r.setRefresh(pid, refreshState{})
	if moved {
		_ = r.store.UpdatePackage(pid, func(p *state.Package) { p.Session = false })
	}
}

// refreshAwaited moves the tree of an awaited session, once it has answered,
// onto the integration HEAD like every other start. The package kept its files
// since it was chosen, so nothing they overlap was integrated in between.
func (r *runner) refreshAwaited(pid string) bool {
	trace.Lock(&r.intLock, "wave integration", trace.Attrs{Pkg: pid})
	defer r.intLock.Unlock()
	ok, note := r.refresh(pid, r.intHead())
	if ok {
		r.refreshedWork(pid, note != "")
		r.mu.Lock()
		r.notes[pid] = note
		r.mu.Unlock()
	}
	return ok
}

// --- a state that cannot be used ------------------------------------------------------------

// load reads the wave's state. false: it cannot be read and the run ends with
// that error, because every decision made from an empty state would be wrong.
func (r *runner) load() (state.State, bool) {
	st, err := r.store.Load()
	if err != nil {
		r.fail(err)
		return state.State{}, false
	}
	return st, true
}

// pkgState is a package's entry, for a worker: when the state cannot be read
// the job ends here.
func (r *runner) pkgState(pid string) *state.Package {
	st, ok := r.load()
	if !ok {
		panic(runnerError{"StateError", r.failed().Error()})
	}
	if p := st.Packages[pid]; p != nil {
		return p
	}
	return state.NewPackage(0)
}

// fail ends the run with err: nothing new starts, what runs may finish, and
// nothing is merged or landed.
func (r *runner) fail(err error) {
	err = fmt.Errorf("the wave's state cannot be used, so the run gave up without merging: %w; "+
		"repair it, then run the same command again", err)
	r.mu.Lock()
	first := r.failure == nil
	if first {
		r.failure = err
	}
	r.mu.Unlock()
	if first {
		r.stop(err.Error())
	}
}

func (r *runner) failed() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.failure
}
