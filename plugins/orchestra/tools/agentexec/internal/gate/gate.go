// Package gate runs the deterministic checks of one task's tree before any
// reviewer reads it: the task may change only its owned paths, never the
// frozen ones, its verification command must exit 0, and the config's checks
// must pass over what it changed. A check that already fails at the tree's
// baseline is the repository's, not the task's, so it is no finding.
package gate

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/checks"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/config"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/gitx"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/isolate"
)

// defaultVerifyTimeout bounds the task's verification command when the caller
// gives no timeout.
const defaultVerifyTimeout = 900 * time.Second

// Finding is one thing the gate found wrong: the family it belongs to, the
// case that was judged, what was expected, what was seen, and the rule cited.
type Finding struct {
	ID       string `json:"id"`
	Family   string `json:"family"`
	Case     string `json:"case"`
	Expected string `json:"expected"`
	Actual   string `json:"actual"`
	Cites    string `json:"cites"`
}

// Options is one gate run over a task's tree in the repository Root.
type Options struct {
	Root, Task, Session string
	Owned, Frozen       []string
	Run                 string
	Timeout             time.Duration
	Config              *config.Resolved
	Checks              checks.Config
	SlotDir             string
}

// Result is the gate's verdict. Findings is never nil; Reason is set only
// when Status is "error".
type Result struct {
	Status   string    `json:"status"`
	Findings []Finding `json:"findings"`
	Seconds  float64   `json:"seconds"`
	Reason   string    `json:"reason"`
}

// Run judges the task's tree. Ownership and frozen findings stop the gate
// before any command runs, because a command must not act on a tree the
// task was not allowed to change.
func Run(o Options) Result {
	start := time.Now()
	finish := func(r Result) Result {
		r.Seconds = time.Since(start).Seconds()
		if r.Findings == nil {
			r.Findings = []Finding{}
		}
		return r
	}
	fail := func(reason string) Result {
		return finish(Result{Status: "error", Reason: reason})
	}

	diff, err := isolate.Diff(o.Root, o.Task, o.Session, false)
	if err != nil {
		return fail(err.Error())
	}
	switch diff.Status {
	case "absent":
		return fail("no tree for task " + o.Task)
	case "error":
		return fail(diff.Reason)
	}

	changed, err := changedPaths(diff)
	if err != nil {
		return fail(err.Error())
	}

	var findings []Finding
	for _, p := range changed {
		if !owned(p, o.Owned) {
			findings = append(findings, Finding{
				Family: "ownership", Case: "changed outside files_owned",
				Expected: "only files_owned change", Actual: p, Cites: "files_owned",
			})
		}
	}
	for _, p := range changed {
		if frozen(p, o.Frozen) {
			findings = append(findings, Finding{
				Family: "frozen", Case: "changed a frozen file",
				Expected: "frozen files stay as they are; a wrong spec comes back as ESCALATE",
				Actual:   p, Cites: "the frozen spec",
			})
		}
	}
	if len(findings) > 0 {
		return finish(Result{Status: "fail", Findings: numbered(findings)})
	}

	if o.Run != "" {
		timeout := o.Timeout
		if timeout <= 0 {
			timeout = defaultVerifyTimeout
		}
		res := checks.Run(diff.Path, []checks.Item{{Name: "verification", Run: o.Run, Timeout: timeout.Seconds()}}, checks.Options{
			Files: diff.Files, SlotDir: o.SlotDir, MaxParallel: o.Checks.MaxParallel,
		}).Checks
		if len(res) != 1 {
			return fail("verification did not run")
		}
		if res[0].Status == "fail" {
			if cannotStart(res[0]) {
				return fail(startReason("verification", res[0]))
			}
			findings = append(findings, Finding{
				Family: "verification", Case: o.Run, Expected: "exit 0",
				Actual: actual(res[0], timeout), Cites: "the task's verification command",
			})
		}
	}

	if len(o.Checks.Items) > 0 {
		results := checks.Run(diff.Path, o.Checks.Items, checks.Options{
			Files: diff.Files, SlotDir: o.SlotDir, MaxParallel: o.Checks.MaxParallel,
			Ensure: o.Checks.Ensure, RetryFailedAlone: o.Checks.RetryFailedAlone,
		}).Checks
		ref, _ := isolate.ReadBaseline(diff.Path)
		MarkPreexisting(o.Root, ref, diff.Files, o.Config, o.Checks, o.SlotDir, results)
		for _, r := range results {
			if r.Status != "fail" {
				continue
			}
			if cannotStart(r) {
				return fail(startReason(r.Name, r))
			}
			findings = append(findings, Finding{
				Family: "checks", Case: r.Name, Expected: "pass",
				Actual: actual(r, itemTimeout(o.Checks.Items, r.Name)), Cites: "checks.items",
			})
		}
	}

	res := Result{Status: "pass", Findings: numbered(findings)}
	if len(findings) > 0 {
		res.Status = "fail"
	}
	return finish(res)
}

// changedPaths is every path the task changed, the old side of a rename
// included (diff.Files holds only the new name), minus the orchestra's own
// bookkeeping under .orchestra/. Sorted, without duplicates.
func changedPaths(diff isolate.DiffResult) ([]string, error) {
	args := append([]string{"diff", "--no-renames", "--name-only", diff.Baseline}, isolate.CurrentFilter().Pathspec()...)
	out, err := gitx.Run(diff.Path, args...)
	if err != nil {
		return nil, err
	}
	set := map[string]bool{}
	for _, p := range diff.Files {
		set[p] = true
	}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if strings.TrimSpace(line) != "" {
			set[line] = true
		}
	}
	var paths []string
	for p := range set {
		if !strings.HasPrefix(p, ".orchestra/") {
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)
	return paths, nil
}

// owned reports whether path is covered by one of the owned entries. An entry
// ending in "/", "/*" or "/**" covers the directory below it, so "src/" owns
// "src/x" but not "src2/x"; any other entry covers exactly that path.
func owned(path string, entries []string) bool {
	path = strings.TrimPrefix(path, "./")
	for _, e := range entries {
		e = strings.TrimPrefix(e, "./")
		switch {
		case strings.HasSuffix(e, "/**"):
			e = strings.TrimSuffix(e, "**")
		case strings.HasSuffix(e, "/*"):
			e = strings.TrimSuffix(e, "*")
		}
		if strings.HasSuffix(e, "/") {
			if strings.HasPrefix(path, e) {
				return true
			}
		} else if path == e {
			return true
		}
	}
	return false
}

// frozen reports whether path is one of the frozen entries or lies under one.
// The trailing "/", "/*" or "/**" of an entry is only notation for its
// directory, so it is dropped before the comparison.
func frozen(path string, entries []string) bool {
	path = strings.TrimPrefix(path, "./")
	for _, e := range entries {
		e = strings.TrimPrefix(e, "./")
		switch {
		case strings.HasSuffix(e, "/**"):
			e = strings.TrimSuffix(e, "/**")
		case strings.HasSuffix(e, "/*"):
			e = strings.TrimSuffix(e, "/*")
		default:
			e = strings.TrimSuffix(e, "/")
		}
		if path == e || strings.HasPrefix(path, e+"/") {
			return true
		}
	}
	return false
}

// cannotStart reports a command that never began: it failed without an exit
// status and without timing out, which is a broken setup, not a finding.
func cannotStart(r checks.CheckResult) bool {
	return r.Status == "fail" && r.Exit == nil && !r.TimedOut
}

// startReason names the command that could not start, with the reason the
// shell gave for it.
func startReason(name string, r checks.CheckResult) string {
	detail := strings.TrimSpace(r.Excerpt)
	if detail == "" {
		detail = r.Reason
	}
	return fmt.Sprintf("cannot start %s: %s", name, detail)
}

// itemTimeout is the timeout the named check ran under, the checks' default
// when it declares none.
func itemTimeout(items []checks.Item, name string) time.Duration {
	for _, it := range items {
		if it.Name == name && it.Timeout > 0 {
			return time.Duration(it.Timeout * float64(time.Second))
		}
	}
	return checks.DefaultTimeout * time.Second
}

// actual is what a failed command shows as its finding: its output excerpt,
// preceded by the timeout, or the exit code when it printed nothing.
func actual(r checks.CheckResult, timeout time.Duration) string {
	if r.TimedOut {
		return fmt.Sprintf("timed out after %ds\n%s", int(timeout.Seconds()), r.Excerpt)
	}
	if r.Excerpt == "" && r.Exit != nil {
		return fmt.Sprintf("exit %d", *r.Exit)
	}
	return r.Excerpt
}

// numbered gives the findings their IDs G1, G2, ... in order.
func numbered(findings []Finding) []Finding {
	out := make([]Finding, 0, len(findings))
	for i, f := range findings {
		f.ID = fmt.Sprintf("G%d", i+1)
		out = append(out, f)
	}
	return out
}

// MarkPreexisting re-runs the failed checks at ref in a throwaway worktree and
// relabels those that fail there too as "preexisting". `agent-exec check`
// calls it here, so both commands judge alike.
func MarkPreexisting(root, ref string, files []string, cfg *config.Resolved, cc checks.Config, slotDir string, results []checks.CheckResult) {
	type failure struct {
		index int
		item  checks.Item
	}
	var failed []failure
	unused := append([]checks.Item(nil), cc.Items...)
	for i, r := range results {
		if r.Status != "fail" {
			continue
		}
		for pos, it := range unused {
			if it.Name == r.Name {
				failed = append(failed, failure{i, it})
				unused = append(unused[:pos], unused[pos+1:]...)
				break
			}
		}
	}
	if ref == "" || len(failed) == 0 {
		return
	}
	tmp, err := os.MkdirTemp("", "orchestra-check-baseline-")
	if err != nil {
		return
	}
	baseTree := filepath.Join(tmp, "wt")
	defer func() {
		_, _ = gitx.Run(root, "worktree", "remove", "--force", baseTree)
		_, _ = gitx.Run(root, "worktree", "prune")
		_ = os.RemoveAll(tmp)
	}()
	if _, err := gitx.Run(root, "worktree", "add", "--detach", "-q", baseTree, ref); err != nil {
		return
	}
	_, _, _, _ = isolate.CarryDependencies(root, baseTree, cfg.StringList("isolation", "carry_extra"))
	items := make([]checks.Item, len(failed))
	for i, f := range failed {
		items[i] = f.item
	}
	base := checks.Run(baseTree, items, checks.Options{
		Files: files, SlotDir: slotDir, MaxParallel: cc.MaxParallel, RunAll: true, RetryFailedAlone: true,
	}).Checks
	for i, f := range failed {
		if i < len(base) && base[i].Status == "fail" {
			results[f.index].Status = "preexisting"
		}
	}
}
