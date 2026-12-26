package isolate

import (
	"fmt"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/gitx"
)

// StartCommit is the commit that EnsureIntegration(root, into, ...) of the
// calling session starts from, when that is settled already, and the tree it is
// recorded in: the base of the integration tree into when it exists, else the
// HEAD of the request's assembly. Both are "" while the start still depends on
// the user's checkout. into may be "". Nothing is created.
func StartCommit(root, into string) (tree, commit string, err error) {
	resolved, ok := gitx.RepoRoot(root)
	if !ok {
		return "", "", fmt.Errorf("not a git repository: %s", root)
	}
	if into != "" {
		task, err := SanitizeTaskID(into)
		if err != nil {
			return "", "", err
		}
		if wt := worktreeForBranch(resolved, Branch(task, currentSession())); wt != "" && ReadRole(wt) != RoleAssembly {
			base, ok := ReadBaseline(wt)
			if !ok {
				return "", "", fmt.Errorf("could not read the base of the integration tree %s", wt)
			}
			return wt, base, nil
		}
	}
	common, err := RepoCommon(resolved)
	if err != nil {
		return "", "", err
	}
	open, err := lookupOpen(func(Request) bool { return true })
	if err != nil {
		return "", "", err
	}
	_, rr, ok := liveAssembly(open, common)
	if !ok {
		return "", "", nil
	}
	head := RevParseCommit(rr.Assembly, "HEAD")
	if head == "" {
		return "", "", fmt.Errorf("could not resolve HEAD in the assembly %s", rr.Assembly)
	}
	return rr.Assembly, head, nil
}
