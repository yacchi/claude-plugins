package runner

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/isolate"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/state"
)

// refuseFrozen stops a package before it can become ready when its tree
// changed a frozen file: the frozen spec is what the work is checked
// against, so the work may not edit it. The first change is sent back as a
// correction; a change that stays is a need. It reports true when the caller
// must stop; false means nothing frozen was changed.
func (r *runner) refuseFrozen(pid string) bool {
	if r.frozen == nil {
		return false
	}
	for round := 0; round < 2; round++ {
		touched, baseline, ok := r.frozenLook(pid)
		if !ok {
			r.need(pid, "self-verify", "check could not run (status error)")
			return true
		}
		if len(touched) == 0 {
			return false
		}
		if round == 1 {
			r.emit("frozen", pid, map[string]any{"files": touched, "action": "need"})
			r.need(pid, "frozen", marshal(map[string]any{"files": touched}))
			return true
		}
		r.emit("frozen", pid, map[string]any{"files": touched, "action": "correction"})
		if !r.dispatchFrozenCorrection(pid, touched, baseline) {
			return true
		}
	}
	return false
}

// frozenLook lists the files the package's tree changed, renames included
// as both their old and new paths, and returns those that are frozen with
// the baseline they were compared against. ok is false when the tree or its
// diff cannot be read.
func (r *runner) frozenLook(pid string) (touched []string, baseline string, ok bool) {
	tree, _, _ := isolate.ResolveWorktree(r.root, r.task(pid), "")
	files, ok := r.treeFiles(pid)
	if tree == "" || !ok {
		return nil, "", false
	}
	baseline, ok = isolate.ReadBaseline(tree)
	if !ok {
		return nil, "", false
	}
	// treeFiles names only the new path of a rename; the diff against the
	// baseline also names the old one. It runs after treeFiles, which makes
	// new files visible to git diff.
	out, err := gitRun(tree, "diff", "--name-only", "--no-renames", "-z", baseline)
	if err != nil {
		return nil, "", false
	}
	seen := map[string]bool{}
	var all []string
	for _, f := range append(append([]string{}, files...), strings.Split(out, "\x00")...) {
		if f != "" && !seen[f] {
			seen[f] = true
			all = append(all, f)
		}
	}
	sort.Strings(all)
	return r.frozen.Touched(all), baseline, true
}

// dispatchFrozenCorrection sends the package back to restore its frozen
// files. It reports false when handle recorded an outcome that ends the
// package's work (an ESCALATE answer included).
func (r *runner) dispatchFrozenCorrection(pid string, touched []string, baseline string) bool {
	var b strings.Builder
	fmt.Fprintf(&b, "# Correction for %s\n\n", pid)
	b.WriteString("These files are frozen: they are the spec your work is checked against, and you changed them:\n")
	for _, f := range touched {
		fmt.Fprintf(&b, "- %s\n", f)
	}
	fmt.Fprintf(&b, "\nRestore each one with `git checkout %s -- <path>`, or take it away when you added it. "+
		"If the frozen spec is wrong, change nothing and answer with a first line `ESCALATE: <reason>`. Do not commit.\n", baseline)
	correction := r.correctionPath(pid)
	if err := os.WriteFile(correction, []byte(b.String()), 0o644); err != nil {
		panic(runnerError{"OSError", err.Error()})
	}
	prev := r.store.Snapshot().Packages[pid]
	attempts := 0
	hasSession := false
	if prev != nil {
		attempts, hasSession = prev.Attempts, truthy(prev.Session)
	}
	_ = r.store.SetStatus(pid, "fixing", "frozen files changed", func(p *state.Package) { p.Attempts = attempts + 1 })
	var token string
	var result map[string]any
	if hasSession {
		token, result = r.dispatch(pid, []string{correction}, false, "correction", attempts+2)
	} else {
		token, result = r.dispatch(pid, append(r.fullFiles(pid), correction), true, "correction", attempts+2)
	}
	return r.handle(pid, token, result)
}
