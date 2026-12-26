// Package runner is `agent-exec wave run` / `wave mark`: the deterministic
// outer loop that drives a plan through dispatch -> self-verify ->
// integrate, every state change going through wave/state's Store. A run that
// ends done with no needs merges its integration tree into the request's
// assembly, then lands that assembly as `isolation.land` says: auto lands it
// on the checked-out branch (a new feature/<slug> on the default branch), ask
// lands nothing. Any other run leaves both to `agent-exec isolate`.
//
// Scheduling is rolling: every package that may start runs as a goroutine
// (an integer max_in_flight caps them; memory pressure holds new starts),
// and whenever one finishes, every package that reached `ready` is
// integrated (one integrate call at a time, plan order, skip on conflict,
// gate + bisect) and the scheduler is asked again, so a dependent starts as
// soon as its dependencies are integrated. A "wave" is one scheduling round
// that started something. `wave.verify_mode: final` (default) runs only
// `fast` checks per package, never gates integration on checks, and
// converges at the end: the full checks run on the integration tree and
// red ones become `fix-<n>` packages. `gated` keeps per-package checks, the
// integration gate and `--full` pausing the run on red. Anything only the
// instructor can decide lands on the state's `needs` list instead of
// stopping the loop.
//
// Dispatch goes through an Executor (CliExecutor re-runs this binary's
// `dispatch` in production, a fake in tests). A package the dispatch hands
// back as `delegate` (a Claude tier) runs in an interactive host session
// (herdr or Orca) when one is available; corrections then go to that same
// live session.
package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/config"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/fsutil"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/host"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/isolate"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/plan"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/state"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/watch"
)

// Options are the `wave run` options. A nil pointer is "not given".
type Options struct {
	Plan, State, Into string
	// Repo is the repository (default: the cwd).
	Repo string
	// MaxInFlight is the width; 0 (or "auto" on the CLI) resolves from
	// `wave.max_in_flight`, else every package that may start does.
	MaxInFlight int
	// BudgetUSD overrides `wave.budget_usd`: no new starts once the run's
	// estimated cost reaches it (0 = none; needs RunID).
	BudgetUSD *float64
	// VerifyMode / ConvergeRounds override `wave.verify_mode` /
	// `wave.converge_rounds` (not CLI flags; tests and callers).
	VerifyMode     string
	ConvergeRounds *int
	// InteractiveHost overrides the `interactive_host` config.
	InteractiveHost string
	Gate, Full      string
	FullEvery       int // 0 = 1
	FullTimeout     time.Duration
	FullRetry       string
	OnGreen         string
	ResumeOnReset   bool
	NotifyCmd       string
	StopAt          *float64
	MaxWaves        *int
	MaxPackages     *int
	RunID           string
	// Title is the short task title shown in the status file; default the run id.
	Title string
	// Uncommitted is the request's choice when its assembly must be created
	// from a dirty checkout: "" | "include" | "ignore" (isolate.Uncommitted*).
	Uncommitted string
	// Merge squashes the integration tree into its assembly when the run ends
	// done with no needs; the CLI always sets it.
	Merge bool
}

// Deps are the runner's collaborators; zero values pick the production
// ones.
type Deps struct {
	// Executor dispatches packages; nil is a CliExecutor re-running
	// AgentExec.
	Executor Executor
	// Host is an injected interactive host; it wins over the candidates.
	Host host.Host
	// Herdr and Orca are the interactive-host candidates `interactive_host`
	// selects from (either may be nil).
	Herdr, Orca host.Host
	// Config loads the config each time the runner consults it (the
	// runner re-reads it, so edits apply to a running wave); nil is
	// config.Resolve.
	Config func() (*config.Resolved, error)
	// AgentExec is the argv prefix running this agent-exec (the default
	// gate, the child dispatches, self-verify checks); nil is
	// [os.Executable()].
	AgentExec []string
	// Check runs `agent-exec check ARGS` and returns its stdout and exit
	// code (gated self-verify); nil runs AgentExec as a child process.
	Check func(args []string) (stdout string, exit int)
	// Cost is the run's estimated cost in USD (budget, usage notices); nil
	// runs AgentExec `usage --run ID`.
	Cost func(runID string) (usd float64, ok bool)
	// Clock is epoch seconds; Sleep waits that many seconds.
	Clock func() float64
	Sleep func(seconds float64)
	// Stderr receives progress lines (max-in-flight, plan warnings, ui).
	Stderr io.Writer

	// resting is told when the scheduler begins to wait for its jobs, and gets
	// nil when it goes on (tests).
	resting func(*rest)
}

// Report is the end-of-run report. A Status of "error" (with Kind "plan",
// "environment" or "uncommitted") means the loop never started, or that the
// wave's state could no longer be read or written and the run gave up.
type Report struct {
	Status         string
	Reason         *string
	Kind           string
	Waves          int
	Approvals      int
	State          string
	Integrated     []string
	Needs          []NeedRef
	NetworkDenials []map[string]any
	Pending        []string
	Blocked        []string
	FlakyTests     []FlakyTest
	Merge          *isolate.MergeResult // the end-of-run merge; nil when none ran
	// Carry names the packages that left notes nobody has dealt with yet.
	Carry []state.CarryNote
}

// NeedRef is one need in the report.
type NeedRef struct {
	ID   *string `json:"id"`
	Kind string  `json:"kind"`
}

// FlakyTest is a test file seen flaky at least checks.flaky_threshold times.
type FlakyTest struct {
	File  string `json:"file"`
	Count int    `json:"count"`
}

func orEmpty[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func (r Report) MarshalJSON() ([]byte, error) {
	if r.Status == "error" {
		return fsutil.MarshalJSON(r.withCarry(map[string]any{"status": r.Status, "reason": deref(r.Reason), "kind": r.Kind}))
	}
	var merge any
	if r.Merge != nil {
		merge = *r.Merge
	}
	return fsutil.MarshalJSON(r.withCarry(map[string]any{
		"status":          r.Status,
		"reason":          deref(r.Reason),
		"waves":           r.Waves,
		"approvals":       r.Approvals,
		"state":           r.State,
		"integrated":      orEmpty(r.Integrated),
		"needs":           orEmpty(r.Needs),
		"network_denials": orEmpty(r.NetworkDenials),
		"pending":         orEmpty(r.Pending),
		"blocked":         orEmpty(r.Blocked),
		"flaky_tests":     orEmpty(r.FlakyTests),
		"merge":           merge,
	}))
}

// withCarry adds the notes to a report's object, only when there are any.
func (r Report) withCarry(o map[string]any) map[string]any {
	if len(r.Carry) > 0 {
		o["carry"] = r.Carry
	}
	return o
}

func deref(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

// ExitCode is the CLI exit status of a report: 0 done, 1 done with needs,
// 5 stopped, 2 a plan error, 3 any other error.
func ExitCode(r Report) int {
	switch r.Status {
	case "stopped":
		return 5
	case "done":
		if len(r.Needs) > 0 {
			return 1
		}
		return 0
	}
	if r.Kind == "plan" {
		return 2
	}
	return 3
}

// FormatText is the `--text` report.
func FormatText(r Report) string {
	if r.Status == "error" {
		text := "wave run error: " + derefOr(r.Reason, "unknown")
		if line := state.CarryLine(r.Carry); line != "" {
			text += "\n  " + line
		}
		return text
	}
	line := fmt.Sprintf("wave run %s  waves=%d", r.Status, r.Waves)
	if r.Reason != nil && *r.Reason != "" {
		line += "  reason: " + *r.Reason
	}
	lines := []string{line}
	for _, kv := range []struct {
		key  string
		vals []string
	}{{"integrated", r.Integrated}, {"pending", r.Pending}, {"blocked", r.Blocked}} {
		if len(kv.vals) > 0 {
			lines = append(lines, fmt.Sprintf("  %s: %s", kv.key, strings.Join(kv.vals, ", ")))
		}
	}
	if len(r.Needs) > 0 {
		parts := make([]string, len(r.Needs))
		for i, n := range r.Needs {
			parts[i] = fmt.Sprintf("%s(%s)", derefOr(n.ID, "-"), n.Kind)
		}
		lines = append(lines, "  needs: "+strings.Join(parts, ", "))
	}
	if r.Merge != nil {
		lines = append(lines, "  merge: "+isolate.FormatMergeText(*r.Merge))
	}
	if len(r.NetworkDenials) > 0 {
		parts := make([]string, len(r.NetworkDenials))
		for i, d := range r.NetworkDenials {
			id := d["id"]
			h := d["host"]
			port := d["port"]
			parts[i] = fmt.Sprintf("%s(%s:%s)", valText(id), valText(h), valText(port))
		}
		lines = append(lines, "  network denied: "+strings.Join(parts, ", "))
	}
	if r.Approvals > 0 {
		lines = append(lines, fmt.Sprintf("  approvals: %d pending — agent-exec approvals --state %s", r.Approvals, r.State))
	}
	if line := state.CarryLine(r.Carry); line != "" {
		lines = append(lines, "  "+line)
	}
	return strings.Join(lines, "\n")
}

func derefOr(s *string, def string) string {
	if s == nil {
		return def
	}
	return *s
}

func errorReport(kind string, err error) Report {
	msg := err.Error()
	return Report{Status: "error", Reason: &msg, Kind: kind}
}

// Run drives the plan to done or stopped and returns the report with its
// exit code (0 / 1 / 5; 2 or 3 when the loop never started: a bad plan, or
// no repository / integration worktree).
func Run(ctx context.Context, o Options, d Deps) (Report, int) {
	r := newRunner(ctx, o, d)
	defer func() {
		if r.release != nil {
			_ = r.release()
		}
	}()
	if err := r.init(); err != nil {
		kind := "environment"
		var unc *uncommittedError
		var busy *watch.BusyError
		if _, ok := err.(*plan.Error); ok {
			kind = "plan"
		} else if errors.As(err, &unc) {
			kind = "uncommitted"
		} else if errors.As(err, &busy) {
			kind = "running"
		}
		rep := errorReport(kind, err)
		return rep, ExitCode(rep)
	}
	sw := r.startStatus()
	func() {
		defer r.shutdownHost()
		r.loop()
	}()
	rep := r.report()
	if r.opts.Merge && rep.Status == "done" && len(rep.Needs) == 0 && len(rep.Pending) == 0 && len(rep.Blocked) == 0 {
		r.collectIntegrated()
		// A mark can hand a package back at any moment: look right before each step.
		if r.allIntegrated() {
			m := r.mergeIntegration()
			if r.allIntegrated() {
				r.landAssembly(&m)
			} else {
				r.emit("land", "", map[string]any{"status": "skipped", "reason": "a package was handed back during the merge"})
			}
			// a merge or land that failed adds a need, so the report is built again
			rep = r.report()
			rep.Merge = &m
		} else {
			rep = r.report()
		}
	}
	sw.finish(rep)
	if rep.Status == "done" {
		payload := reportObject(rep)
		payload["event"] = "done"
		payload["at"] = r.clock()
		r.notify("done", payload)
	}
	r.notifyWG.Wait()
	if rep.Status == "done" && isDir(r.greenPath) {
		_, _ = gitRun(r.root, "worktree", "remove", "--force", r.greenPath)
	}
	return rep, ExitCode(rep)
}

// mergeIntegration squashes the integration tree into the request's assembly
// under the run's title. A merge that does not succeed becomes a wave-level
// need, so the instructor sees it like any other.
func (r *runner) mergeIntegration() isolate.MergeResult {
	subject := r.opts.Title
	if subject == "" {
		subject = r.opts.RunID
	}
	if subject == "" {
		subject = r.into
	}
	res, err := isolate.Merge(r.root, r.into, subject)
	if err != nil {
		res = isolate.MergeResult{Status: "error", Task: r.into, Reason: err.Error()}
	}
	r.emit("merge", "", map[string]any{
		"status":   res.Status,
		"assembly": res.Assembly,
		"commit":   res.Commit,
		"files":    len(res.Files),
		"removed":  res.Removed,
		"reason":   res.Reason,
	})
	if res.Status != "merged" && res.Status != "empty" {
		r.need("", "merge", isolate.FormatMergeText(res))
	}
	return res
}

// collectIntegrated collects every integrated package's tree and clears its
// activity stamp before the merge. An integrated package's work is already in
// the integration tree, so its own tree only blocks the merge: a tree handed
// back with `wave mark ready` was never collected, and a read such as `cmp`
// stamps activity. A fresh writer lease still keeps its tree.
func (r *runner) collectIntegrated() {
	st, ok := r.load()
	if !ok {
		return
	}
	for _, pkg := range r.plan.Packages {
		ps := st.Packages[pkg.ID]
		if ps == nil || ps.Status != "integrated" {
			continue
		}
		tree, _, ok := isolate.ResolveWorktree(r.root, r.task(pkg.ID), "")
		if !ok {
			continue
		}
		// Errors are ignored on purpose: the merge reports whatever still blocks.
		_, _ = isolate.Collect(r.root, r.task(pkg.ID), "")
		_ = isolate.ClearActivity(tree)
	}
}

// landAssembly lands the merged assembly on the checkout as isolation.land
// says. It runs only after a merge that produced an assembly, so a tree that
// failed to merge is never landed. Only a land that cannot go ahead becomes a
// need: ask and empty are normal outcomes.
func (r *runner) landAssembly(m *isolate.MergeResult) {
	if (m.Status != "merged" && m.Status != "empty") || m.Assembly == "" {
		return
	}
	slug := isolate.FeatureSlug(r.opts.RunID, r.opts.Title, r.into, m.Assembly)
	l := isolate.FinishLand(isolate.LandMode(r.configOrDefaults()), r.root, m.Assembly, r.plan.CommitMessage, slug)
	m.Land = &l
	r.emit("land", "", map[string]any{
		"status":  l.Status,
		"branch":  l.Branch,
		"commit":  l.Commit,
		"created": l.Created,
		"reason":  l.Reason,
	})
	if l.Status == "landed" || l.Status == "empty" || l.Status == "ask" {
		return
	}
	r.need("", "land", isolate.FormatLandText(l)+"; then land it from the checkout: agent-exec isolate land --request "+m.Assembly+" --feature "+slug+" -m \"<commit message>\"")
}

// reportObject is the report as an ordered object (the notify payload).
func reportObject(rep Report) map[string]any {
	o := map[string]any{}
	b, err := rep.MarshalJSON()
	if err != nil {
		return o
	}
	if v, err := fsutil.DecodeJSON(b); err == nil {
		if obj, ok := v.(map[string]any); ok {
			return obj
		}
	}
	return o
}
