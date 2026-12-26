package runner

import (
	"slices"
	"strings"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/host"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/state"
)

// What a package owns: the plan's files_owned and what `wave mark --widen`
// added, and which of it its worker has been told.

// toldKey is the package's field in state.json that lists the widenings a
// dispatch has carried to its worker.
const toldKey = "widen_told"

// applyOverrides merges the `wave mark --widen` globs into the plan. A mark
// lands while the run is live, so every look calls it, after it read the state.
func (r *runner) applyOverrides() error {
	more, err := state.ReadOverrides(r.statePath)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.overrides = more
	for i := range r.plan.Packages {
		pkg := &r.plan.Packages[i]
		for _, glob := range more[pkg.ID] {
			if !containsStr(pkg.FilesOwned, glob) {
				pkg.FilesOwned = append(slices.Clone(pkg.FilesOwned), glob)
			}
		}
	}
	return nil
}

// owned is what pid may change in the job it is in: a path added since it was
// chosen may belong to a package in flight, and comes with the next choice.
func (r *runner) owned(pid string) []string {
	r.mu.Lock()
	j, ok := r.jobs[pid]
	r.mu.Unlock()
	if ok && j.owned != nil {
		return j.owned
	}
	return r.pkg(pid).FilesOwned
}

// widenNews is the widened paths no dispatch has carried to pid's worker yet,
// and the note that does. The told ones are in the state, so neither a restart
// nor a dispatch that never reached the worker loses or repeats any.
func (r *runner) widenNews(pid string) (untold []string, note string) {
	told := asList(r.pkgState(pid).Extra[toldKey])
	more, err := state.ReadOverrides(r.statePath)
	if err != nil {
		r.fail(err)
		panic(runnerError{"StateError", err.Error()})
	}
	owned := r.owned(pid)
	for _, glob := range more[pid] {
		if containsStr(owned, glob) && !slices.Contains(told, any(glob)) {
			untold = append(untold, glob)
		}
	}
	if len(untold) == 0 {
		return nil, ""
	}
	note = "files_owned was widened by the instructor; you now also own: " + strings.Join(untold, ", ") + "."
	for _, d := range r.markDetails(pid) {
		note += "\nInstructor note: " + d
	}
	return untold, note
}

// markDetails is what the marks that handed pid back since its worker was last
// told said, oldest first. The runner's own moves to pending are not among them.
func (r *runner) markDetails(pid string) []string {
	var out []string
	for _, ev := range state.ReadEvents(r.statePath, -1) {
		if ev["pkg"] != pid {
			continue
		}
		switch ev["event"] {
		case "widen-told":
			out = nil
		case "status":
			if d := str(ev["detail"]); ev["to"] == "pending" && ev["by"] == nil && d != "" && !containsStr(out, d) {
				out = append(out, d)
			}
		}
	}
	return out
}

// toldOf records that pid's worker got globs.
func (r *runner) toldOf(pid string, globs []string) {
	err := r.store.Update(func(st *state.State) error {
		p := st.Pkg(pid)
		if p.Extra == nil {
			p.Extra = map[string]any{}
		}
		told := asList(p.Extra[toldKey])
		for _, g := range globs {
			told = append(told, g)
		}
		p.Extra[toldKey] = told
		st.Emit("widen-told", map[string]any{"pkg": pid, "detail": strings.Join(globs, ", ")})
		return nil
	})
	if err != nil {
		r.fail(err)
	}
}

// reachedAgent is whether a dispatch with this result put its prompt before an
// agent. When that is not certain it says no: hearing of a path twice does no
// harm, never hearing of it does.
func reachedAgent(result map[string]any) bool {
	switch str(result["status"]) {
	case "ok", "delegate", "needs-permission", "runaway":
		return true
	case "_orca_need":
		return str(result["kind"]) == host.KindTimeout
	}
	return false
}
