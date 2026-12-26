package runner

import (
	"slices"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/host"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/trace"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/plan"
)

// loop runs the plan until nothing is left that this run could do: a package a
// `wave mark` hands back during the last checks is picked up too, never left
// behind by a run that answers done.
func (r *runner) loop() {
	// However the run ends, a hold it recorded is over.
	defer r.endHold()
	for {
		r.runWaves()
		switch {
		case r.verifyMode == "final":
			r.converge()
		case r.fullOwed():
			// A red --full that sent packages back re-enters the loop.
			r.fullAtTip()
			if !r.stopped() {
				continue
			}
		}
		if r.verifyMode != "final" {
			r.gatedSpecChecks()
		}
		if r.stopped() || r.isUnavailable() || !r.hasHandedBack() {
			return
		}
	}
}

// fullOwed is whether something was integrated since the last --full.
func (r *runner) fullOwed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.opts.Full != "" && r.integratedSinceFull > 0
}

func (r *runner) fullAtTip() {
	fullLock.Lock()
	defer fullLock.Unlock()
	trace.Lock(&r.intLock, "wave integration", trace.Attrs{})
	defer r.intLock.Unlock()
	r.full()
}

type job struct{ pid, phase, note string }

// pool runs package jobs on at most width goroutines at once (any number
// for a width below 1); done receives each finished job's id.
type pool struct {
	sem  chan struct{}
	done chan int
	next int
}

func newPool(width int) *pool {
	p := &pool{done: make(chan int, 64)}
	if width >= 1 {
		p.sem = make(chan struct{}, width)
	}
	return p
}

func (p *pool) submit(r *runner, j job) int {
	id := p.next
	p.next++
	go func() {
		if p.sem != nil {
			p.sem <- struct{}{}
		}
		defer func() {
			if p.sem != nil {
				<-p.sem
			}
			p.done <- id
		}()
		defer r.endJob(j.pid)
		r.runPackage(j.pid, j.phase, j.note)
	}()
	return id
}

// schedule submits every job that can start now. It returns whether
// anything was picked and whether the run is stopping. A package that was
// handed back with its work is chosen by the same rules as one that starts.
func (r *runner) schedule(p *pool, running map[int]string) (progressed, halted bool) {
	if r.stopped() {
		return false, true
	}
	if r.isUnavailable() {
		return false, false
	}
	if n, ok := r.host.(host.Network); ok && r.host != nil {
		n.NetworkTick()
	}
	l, ok := r.lookAt(running)
	if !ok {
		return false, true
	}
	limit := r.maxInFlight
	if limit < 1 {
		limit = unboundedWidth
	}
	selected := plan.Select(r.plan, l.view, limit)
	starts := func() int { return len(selected) - len(l.handedBack(selected)) }
	if starts() == 0 {
		r.endHold() // nothing left to hold
	}
	if len(selected) == 0 {
		return l.ready, false
	}
	reason := r.stopCheck()
	if reason == "" && starts() > 0 {
		if reason = r.startCheck(); reason != "" {
			if rest := plan.Select(r.plan, l.withoutStarts(), limit); len(rest) > 0 {
				selected, reason = rest, "" // the run stops when only starts are left
			}
		}
	}
	if reason != "" {
		r.stop(reason)
		return false, true
	}
	if starts() > 0 && r.holdStarts() {
		// What is only verified may go on, also where a held start went first.
		selected = plan.Select(r.plan, l.withoutStarts(), limit)
	}
	if r.stopped() {
		return false, true
	}
	if r.opts.MaxPackages != nil {
		r.mu.Lock()
		left := max(*r.opts.MaxPackages-r.started, 0)
		r.mu.Unlock()
		selected = slices.DeleteFunc(selected, func(pid string) bool {
			if l.phase[pid] != phaseImplement {
				return false
			}
			left--
			return left < 0
		})
	}
	if len(selected) == 0 {
		return l.ready, false
	}

	// From here on a mark sees that these packages run.
	if selected, ok = r.choose(selected, l); !ok {
		return false, true
	}
	if len(selected) == 0 {
		return true, false // marked since the look: look again
	}
	r.mu.Lock()
	r.waves++
	r.mu.Unlock()
	var jobs []job
	trace.Lock(&r.intLock, "wave integration", trace.Attrs{})
	head := r.intHead()
	for _, pid := range selected {
		phase := l.phase[pid]
		// The session of an awaited package still works in its tree, which is
		// moved when it has answered (runPackage).
		note := ""
		if phase != phaseAwait {
			if ok, note = r.refresh(pid, head); !ok {
				r.looked.status[pid] = "needs"
				continue
			}
			if phase == phaseVerify {
				r.refreshedWork(pid, note != "")
			}
		}
		if phase == phaseImplement {
			r.mu.Lock()
			r.started++
			r.mu.Unlock()
		}
		jobs = append(jobs, job{pid, phase, note})
	}
	r.intLock.Unlock()
	for _, j := range jobs {
		running[p.submit(r, j)] = j.pid
	}
	return true, false
}

// afterJobs integrates every ready package; in gated mode it runs --full
// every full_every integrating rounds. Serialized on the scheduler.
func (r *runner) afterJobs() {
	trace.Lock(&r.intLock, "wave integration", trace.Attrs{})
	defer r.intLock.Unlock()
	integrated := r.integrateReady()
	if integrated > 0 {
		r.integrateRounds++
		r.noteIntegrated(integrated)
	}
	every := r.opts.FullEvery
	if every < 1 {
		every = 1
	}
	r.mu.Lock()
	pending := r.integratedSinceFull
	r.mu.Unlock()
	if r.verifyMode == "gated" && r.opts.Full != "" && integrated > 0 && pending > 0 &&
		r.integrateRounds%every == 0 && !r.stopped() {
		fullLock.Lock()
		r.full()
		fullLock.Unlock()
	}
}

// runWaves is the rolling scheduler: start every job that may start (up to
// an integer max_in_flight); each finished job is integrated at once and
// frees its slot. A `wave mark`, a widening and a stop make it look again
// without waiting for a job, and while memory pressure holds new starts it
// looks again every memoryRecheck.
func (r *runner) runWaves() {
	running := map[int]string{}
	p := newPool(r.maxInFlight)
	halted := false
	r.afterJobs() // what an earlier runner left ready
	for {
		progressed, stopNow := r.schedule(p, running)
		halted = halted || stopNow
		if len(running) > 0 {
			id, ended := r.wait(p, running)
			if !ended {
				continue
			}
			delete(running, id)
			for drained := false; !drained; {
				select {
				case id := <-p.done:
					delete(running, id)
				default:
					drained = true
				}
			}
			r.afterJobs()
			continue
		}
		if r.isUnavailable() {
			if r.stopped() || !r.waitForReset() {
				break
			}
			continue
		}
		r.afterJobs()
		if r.holding && !halted && !r.stopped() {
			r.pause()
			continue
		}
		if halted || r.stopped() || !progressed {
			break
		}
	}
}
