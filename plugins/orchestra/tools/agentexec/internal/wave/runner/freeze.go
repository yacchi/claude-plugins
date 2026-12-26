package runner

import (
	"fmt"
	"strings"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/gitx"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/trace"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/plan"
)

// applyFreeze puts the frozen spec into the integration tree and commits it
// as one `orchestra freeze` commit, so that every package starts from the
// spec that was reviewed. The commit's subject is not an integrate or revert
// subject, so it never counts as a package's commit.
func (r *runner) applyFreeze() error {
	f, err := plan.LoadFreeze(r.opts.Plan)
	if err != nil {
		return fmt.Errorf("apply the frozen spec: %w", err)
	}
	if f == nil {
		return nil
	}
	// The packages start from the integration tree's base. What the start command
	// looked at may have changed before the tree was made.
	if why := plan.CodeProblem(r.opts.Plan, r.root, plan.Start{Dir: r.intPath, Commit: r.base}, r.plan); why != "" {
		return fmt.Errorf("the wave in %s starts from %s: %s", r.intPath, r.base, why)
	}
	r.frozen = f
	trace.Lock(&r.intLock, "wave integration", trace.Attrs{})
	defer r.intLock.Unlock()

	// entries collects every entry of the checks processed so far, before
	// each copy, so that a failed copy can undo exactly what it touched.
	var entries []string
	seen := map[string]bool{}
	fail := func(err error) error {
		for _, e := range entries {
			_, _ = gitRun(r.intPath, "reset", "-q", "HEAD", "--", e)
			_, _ = gitRun(r.intPath, "clean", "-qfd", "--", e)
			_, _ = gitRun(r.intPath, "checkout", "-q", "HEAD", "--", e)
		}
		return fmt.Errorf("apply the frozen spec: %w", err)
	}

	for _, c := range r.plan.SpecChecks {
		if len(c.Files) == 0 {
			continue
		}
		for _, e := range c.Files {
			if !seen[e] {
				seen[e] = true
				entries = append(entries, e)
			}
		}
		if err := plan.Materialize(r.opts.Plan, r.root, c, r.intPath); err != nil {
			return fail(err)
		}
	}

	// Only the entries that changed are passed to git: `git add` fails on a
	// path that matches nothing, such as a runs file that does not exist yet.
	var changed []string
	for _, e := range entries {
		out, err := gitRun(r.intPath, "status", "--porcelain", "--untracked-files=all", "--", e)
		if err != nil {
			return fail(err)
		}
		if strings.TrimSpace(out) != "" {
			changed = append(changed, e)
		}
	}
	if len(changed) == 0 {
		return nil
	}
	if err := gitx.CommitAll(r.intPath, "orchestra freeze", append([]string{"--"}, changed...)...); err != nil {
		return fail(err)
	}
	return nil
}
