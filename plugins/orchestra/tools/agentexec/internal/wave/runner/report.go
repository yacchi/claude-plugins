package runner

import (
	"encoding/json"
	"maps"
	"sort"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/approvals"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/plan"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/state"
)

// report is the end-of-run report. Every package is in one of its lists: a
// run that says nothing about a package would pass for done with it.
func (r *runner) report() Report {
	st, ok := r.load()
	if !ok || r.failed() != nil {
		rep := errorReport("environment", r.failed())
		rep.Carry = state.OpenCarryNotes(r.statePath)
		return rep
	}
	view := plan.Status{}
	for id, ps := range st.Packages {
		view[id] = ps.Status
	}
	blocked := plan.Blocked(r.plan, view)
	withStatus := func(status string) []string {
		var out []string
		for _, pkg := range r.plan.Packages {
			if ps := st.Packages[pkg.ID]; ps != nil && ps.Status == status {
				out = append(out, pkg.ID)
			}
		}
		return out
	}
	threshold := r.checksConfig().flakyThreshold
	flaky := map[string]int{}
	for _, ev := range state.ReadEvents(r.statePath, -1) {
		if kind, _ := ev["event"]; kind != "flaky" {
			continue
		}
		detail := ev["detail"]
		var d struct {
			Files []any `json:"files"`
		}
		_ = json.Unmarshal([]byte(str(detail)), &d)
		for _, f := range d.Files {
			flaky[valText(f)]++
		}
	}
	approvalsN := 0
	if items, err := approvals.PendingIn(r.statePath, r.configOrDefaults()); err == nil {
		approvalsN = len(items)
	}
	r.mu.Lock()
	rep := Report{Reason: r.stopReason, Waves: r.waves}
	r.mu.Unlock()
	rep.Status = "done"
	if rep.Reason != nil {
		rep.Status = "stopped"
	}
	rep.Approvals, rep.State = approvalsN, r.statePath
	rep.Carry = state.OpenCarryNotes(r.statePath)
	rep.Integrated = withStatus("integrated")
	recorded := map[string]bool{}
	for _, n := range st.Needs {
		rep.Needs = append(rep.Needs, NeedRef{ID: n.ID, Kind: n.Kind})
		if n.ID != nil {
			recorded[*n.ID] = true
		}
	}
	for _, pkg := range r.plan.Packages {
		ps := st.Packages[pkg.ID]
		if ps == nil {
			continue
		}
		for _, d := range ps.NetworkDenials {
			m := asMap(d)
			if m == nil {
				continue
			}
			o := maps.Clone(m)
			o["id"] = pkg.ID
			rep.NetworkDenials = append(rep.NetworkDenials, o)
		}
	}
	for _, pkg := range r.plan.Packages {
		id, status := pkg.ID, view[pkg.ID]
		_, isBlocked := blocked[id]
		switch {
		case status == "integrated":
		case status == "needs" || status == "failed":
			// Only the instructor can go on with it, also when no need says so.
			if !recorded[id] {
				rep.Needs = append(rep.Needs, NeedRef{ID: &id, Kind: status})
			}
		case isBlocked || status == "blocked":
			rep.Blocked = append(rep.Blocked, id)
		default:
			// Waiting, or handed back and not verified yet.
			rep.Pending = append(rep.Pending, id)
		}
	}
	files := make([]string, 0, len(flaky))
	for f, n := range flaky {
		if n >= threshold {
			files = append(files, f)
		}
	}
	sort.Slice(files, func(i, j int) bool {
		if flaky[files[i]] != flaky[files[j]] {
			return flaky[files[i]] > flaky[files[j]]
		}
		return files[i] < files[j]
	})
	for _, f := range files {
		rep.FlakyTests = append(rep.FlakyTests, FlakyTest{File: f, Count: flaky[f]})
	}
	return rep
}
