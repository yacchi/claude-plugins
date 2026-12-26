package runner

import (
	"errors"
	"fmt"
	"os"
	"slices"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/approvals"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/config"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/plan"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/state"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/watch"
)

// MarkOptions is one `wave mark`. The CLI has checked the combination:
// exactly one of ClearEnvironment, Await, Recheck, Widen or Status applies
// (in that order). Widen/Recheck nil = not given.
type MarkOptions struct {
	State, Pkg, Status, Detail string
	Widen, Recheck             []string
	ClearEnvironment           bool
	Await                      string
}

// markError is a refused mark: its exit code and what to do instead.
type markError struct {
	code int
	msg  string
}

func (e *markError) Error() string { return e.msg }

func refuse(code int, format string, args ...any) error {
	return &markError{code, fmt.Sprintf(format, args...)}
}

// Mark hands packages back to the runner. The result is the JSON object
// to print; on failure (exit != 0) it holds only "error", the message, and
// nothing was changed.
func Mark(o MarkOptions) (map[string]any, int) {
	res, err := mark(o)
	if err == nil {
		return res, 0
	}
	var refused *markError
	if errors.As(err, &refused) {
		return map[string]any{"error": refused.msg}, refused.code
	}
	return map[string]any{"error": "the mark was not stored: " + err.Error()}, 1
}

func mark(o MarkOptions) (map[string]any, error) {
	if !isFile(o.State) {
		return nil, refuse(3, "no state file at %s", o.State)
	}
	store := &state.Store{Path: o.State, Clock: wallClock}
	st, err := store.Load()
	if err != nil {
		return nil, refuse(3, "%s", err)
	}
	if o.ClearEnvironment {
		err := store.Update(func(st *state.State) error {
			st.Needs = slices.DeleteFunc(st.Needs, func(n state.Need) bool { return n.ID == nil })
			st.Stopped = nil
			return nil
		})
		return map[string]any{"environment_cleared": true}, err
	}
	named := o.Recheck
	if named == nil {
		named = []string{o.Pkg}
		if o.Await != "" {
			named[0] = o.Await
		}
	}
	if err := inPlan(o.State, &st, named); err != nil {
		return nil, err
	}
	if o.Await != "" {
		if code, msg := approvals.AwaitPackage(o.State, o.Await); code != 0 {
			return nil, refuse(code, "%s", msg)
		}
		return map[string]any{"pkg": o.Await, "status": "implementing", "detail": "await-orca"}, nil
	}
	detail := func(otherwise string) string {
		if o.Detail != "" {
			return o.Detail
		}
		return otherwise
	}
	if o.Recheck != nil {
		if len(o.Recheck) == 0 {
			return nil, unknownPackage("")
		}
		err := updateMarked(store, func(st *state.State) error {
			for _, id := range o.Recheck {
				if err := mayHandBack(st, id); err != nil {
					return err
				}
				if p := st.Packages[id]; p.Tree == nil || *p.Tree == "" || !isDir(*p.Tree) {
					return refuse(2, "package has no tree: %s", id)
				}
			}
			for _, id := range o.Recheck {
				handBack(o.State, st, id, "verifying", detail("marked for recheck"))
			}
			return nil
		})
		return map[string]any{"pkg": o.Recheck, "status": "verifying"}, err
	}
	if err := mayHandBack(&st, o.Pkg); err != nil {
		return nil, err
	}
	if o.Widen != nil {
		globs, err := widen(store, &st, o.Pkg, o.Widen, detail("widened ownership"))
		return map[string]any{"pkg": o.Pkg, "status": "pending", "widen": globs}, err
	}
	stored := o.Status
	switch stored {
	case "ready":
		stored = "verifying"
	case "pending", "failed":
	default:
		return nil, refuse(2, "the status must be ready, pending or failed, not %q", o.Status)
	}
	err = updateMarked(store, func(st *state.State) error {
		if err := mayHandBack(st, o.Pkg); err != nil {
			return err
		}
		handBack(o.State, st, o.Pkg, stored, detail("marked by the instructor"))
		return nil
	})
	return map[string]any{"pkg": o.Pkg, "status": stored}, err
}

func unknownPackage(id string) error {
	if id == "" {
		id = "(none)"
	}
	return refuse(2, "unknown package: %s", id)
}

// inPlan refuses a package that the plan and its fix-ups no longer have: no run
// would ever take it up. A plan that cannot be read refuses nothing here; it
// keeps the next run from starting, which says why.
func inPlan(statePath string, st *state.State, ids []string) error {
	p, err := plan.Load(st.Plan)
	if err != nil {
		return nil
	}
	if err := withFixups(p, statePath); err != nil {
		return refuse(3, "%s", err)
	}
	for _, id := range ids {
		if _, ok := p.Package(id); !ok && st.Packages[id] != nil {
			return refuse(2, "%s is no longer in the plan %s, so no run would take it up; put it back into the plan first", id, st.Plan)
		}
	}
	return nil
}

// mayHandBack refuses a package the state does not know, and one whose work is
// integrated: run again, it would get a second integration commit, and what
// already built on the first one would not be looked at again.
func mayHandBack(st *state.State, id string) error {
	p := st.Packages[id]
	if p == nil {
		return unknownPackage(id)
	}
	if p.Status == "integrated" {
		return refuse(1, "%s is integrated and cannot be handed back; add a new package to the plan for further changes "+
			"to its files and start wave run again", id)
	}
	return nil
}

// updateMarked is one locked change of the state in which fn hands packages
// back. The store appends the events after it wrote the state, so whether it
// can is found out first: a failed mark changes nothing.
func updateMarked(store *state.Store, fn func(*state.State) error) error {
	return store.Update(func(st *state.State) error {
		log, err := os.OpenFile(store.EventsPath(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		if err := log.Close(); err != nil {
			return err
		}
		return fn(st)
	})
}

// handBack sets a package's status and drops its needs in one change of the
// state, so that nobody reads it in needs without a need.
func handBack(statePath string, st *state.State, id, status, detail string) {
	p := st.Packages[id]
	// A mark does not end a worker: its package stays in the run's hands until
	// the job is over. One that is ready has none any more.
	job := p.Job
	kept := p.Status != "ready" && stillRuns(statePath, p)
	st.Emit("status", map[string]any{"pkg": id, "from": p.Status, "to": status, "detail": detail})
	if p.Status != status {
		p.Since = st.Now()
	}
	p.Status, p.Detail = status, detail
	if p.HandBack(); kept {
		p.Job = job
	}
	st.DropNeeds(id)
}

// stillRuns is what the model calls busy: from the choice until the work is
// integrated or the package is given back. A package that was handed back and
// waits does not run, whatever its status says, and neither does anything of a
// runner that is gone.
func stillRuns(statePath string, p *state.Package) bool {
	if p == nil || !p.Runs() {
		return false
	}
	if p.Job == nil { // written by a version that did not name the run
		rec, ok := watch.ReadRecord(statePath)
		return !ok || rec.Alive(statePath)
	}
	return true
}

// configOrDefaults is the current config, or the defaults when it cannot
// be resolved.
func (r *runner) configOrDefaults() *config.Resolved {
	if cfg := r.config(); cfg != nil {
		return cfg
	}
	return &config.Resolved{Values: config.Defaults()}
}
