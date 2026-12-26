package runner

import (
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/gitx"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/isolate"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/state"
)

// What a revert after a red --full means for the packages that build on the
// reverted ones: their dependency is not there any more, so nothing of them may
// stay integrated or go on, or the run would end with work nobody made fit.

// builtOn is every package that depends on one of ids, directly or not.
func (r *runner) builtOn(ids []string) []string {
	taken := map[string]bool{}
	for _, id := range ids {
		taken[id] = true
	}
	var out []string
	for grew := true; grew; {
		grew = false
		for _, pkg := range r.plan.Packages {
			if !taken[pkg.ID] && slices.ContainsFunc(pkg.DependsOn, func(d string) bool { return taken[d] }) {
				taken[pkg.ID], grew = true, true
				out = append(out, pkg.ID)
			}
		}
	}
	return out
}

// takeBackBuiltOn gives back every package that started from the work of the
// reverted ones. One whose work is done has its own commit reverted and is
// verified again on top of the redone dependency. One that runs starts again
// when its job ends, because its worker read code that is gone. One whose commit
// git cannot revert is the instructor's. The scheduler calls it with intLock
// held. It reports whether the integration tree changed.
func (r *runner) takeBackBuiltOn(reverted []string) (changed bool) {
	built := r.builtOn(reverted)
	st, ok := r.load()
	if !ok || len(built) == 0 {
		return false
	}
	done := map[string]bool{}
	for _, id := range built {
		if p := st.Packages[id]; p != nil && p.Status == "integrated" {
			done[id] = true
		}
	}
	commits, err := r.commitsOf(done)
	if err != nil {
		r.stop("full verification red: " + err.Error())
		return false
	}
	for _, c := range commits { // latest first
		if err := r.revertCommit(c.sha, c.pid); err != nil {
			delete(done, c.pid)
			r.need(c.pid, "post-integration", fmt.Sprintf("a red --full reverted %s, which this package builds on, and its own commit %s "+
				"cannot be reverted: %v\nThe commit is still in the integration tree %s. Make it fit there, or take it out, then hand the package back.",
				strings.Join(reverted, ", "), c.sha, err, r.intPath))
			continue
		}
		changed = true
	}
	why := "started from work that a red --full reverted: " + strings.Join(reverted, ", ")
	self := os.Getpid()
	err = r.store.Update(func(st *state.State) error {
		for _, id := range built {
			p := st.Pkg(id)
			status, fn := "pending", (*state.Package).HandBack
			switch {
			case done[id], p.Status == "ready":
				if tree, _, ok := isolate.ResolveWorktree(r.root, r.task(id), ""); ok {
					_ = isolate.ClearCollected(tree)
					status = "verifying"
				}
			case p.Job != nil && *p.Job == self && state.InFlight(p.Status):
				fn = func(p *state.Package) { p.Job = &self }
			default:
				continue // it has not started, or waits for the instructor
			}
			p.Commit = nil
			if err := r.store.Put(st, id, status, why, fn); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		r.fail(err)
	}
	return changed
}

type integratedCommit struct{ pid, sha string }

// commitsOf is the integration commits of the given packages, latest first.
func (r *runner) commitsOf(ids map[string]bool) ([]integratedCommit, error) {
	out, err := gitRun(r.intPath, "log", "--format=%H %s", r.base+"..HEAD")
	if err != nil {
		return nil, err
	}
	byTask, seen := r.taskMap(), map[string]bool{}
	var commits []integratedCommit
	for _, line := range splitLines(out) {
		sha, subject, _ := strings.Cut(line, " ")
		task, ok := strings.CutPrefix(subject, "orchestra integrate ")
		// Only the latest: an earlier one of the same package was reverted.
		if pid := byTask[task]; ok && ids[pid] && !seen[pid] {
			seen[pid] = true
			commits = append(commits, integratedCommit{pid, sha})
		}
	}
	return commits, nil
}

// revertCommit takes one package's commit out of the integration tree, which is
// left as it was when that fails.
func (r *runner) revertCommit(sha, pid string) error {
	_, err := gitRun(r.intPath, "revert", "--no-commit", sha)
	if err != nil {
		_, _ = gitRun(r.intPath, "revert", "--abort")
	} else {
		err = gitx.CommitAll(r.intPath, "orchestra revert "+r.sanitized(pid))
	}
	if err != nil {
		_, _ = gitRun(r.intPath, "reset", "-q", "--hard", "HEAD")
		r.emit("revert", pid, map[string]any{"result": "conflicted"})
		return err
	}
	r.emit("revert", pid, map[string]any{"result": "reverted"})
	return nil
}
