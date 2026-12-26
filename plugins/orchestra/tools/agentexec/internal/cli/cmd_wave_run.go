package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/config"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/gitx"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/host"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/host/herdr"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/host/orca"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/isolate"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/ledger"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/paths"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/planning"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/plan"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/runner"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/watch"
)

const waveMarkUsage = "usage: agent-exec wave mark --state STATE --pkg ID --status ready|pending|failed [--detail TEXT]\n" +
	"                  or --state STATE --pkg ID --widen GLOB[,GLOB...] [--detail TEXT]\n" +
	"                  or --state STATE --recheck ID[,ID...] [--detail TEXT]\n" +
	"                  or --state STATE --await ID\n" +
	"                  or --state STATE --clear-environment\n" +
	"                  (ready enters self-verifying; pending|failed are terminal handoffs;\n" +
	"                  a GLOB is relative to the repository root, without braces)\n"

// newWaveCmd is the wave group.
func newWaveCmd() *cobra.Command {
	wave := groupCommand("wave", "the deterministic outer loop over a plan")
	addWaveStatusCommands(wave)
	addWaveRunCommands(wave)
	wave.AddCommand(newWaveWaitCmd())
	return wave
}

func addWaveRunCommands(parent *cobra.Command) {
	run := &cobra.Command{
		Use:   "run",
		Short: "dispatch, check and integrate a plan wave by wave",
		Args:  cobra.NoArgs,
	}
	var o runner.Options
	fl := run.Flags()
	fl.StringVar(&o.Plan, "plan", "", "plan path")
	fl.StringVar(&o.State, "state", "", "state.json path (default: state.json beside --plan)")
	fl.StringVar(&o.Into, "into", "", "integration task id (default: prog-<run id>, else prog-<plan directory name>)")
	fl.StringVar(&o.Repo, "repo", "", "repository path (default cwd)")
	fl.StringVar(&o.Uncommitted, "uncommitted", "", "include|ignore: what the request's assembly does with your uncommitted changes when this run creates it")
	maxInFlight := fl.String("max-in-flight", "auto", "packages dispatched at once (N, or auto: every startable one)")
	fl.StringVar(&o.Gate, "gate", "", "command run after each integration")
	fl.StringVar(&o.Full, "full", "", "full verification command")
	fl.IntVar(&o.FullEvery, "full-every", 1, "run --full every N waves")
	fullTimeout := fl.Float64("full-timeout", 0, "seconds")
	fl.StringVar(&o.FullRetry, "full-retry", "", "command re-run on a red --full's failing files")
	fl.StringVar(&o.OnGreen, "on-green", "", "command run on a green --full")
	fl.StringVar(&o.NotifyCmd, "notify-cmd", "", "command run on notable events")
	stopAt := fl.Float64("stop-at", 0, "epoch seconds to stop at")
	maxWaves := fl.Int("max-waves", 0, "stop after N waves")
	maxPackages := fl.Int("max-packages", 0, "stop after N packages")
	budgetUSD := fl.Float64("budget-usd", 0, "start nothing new once the run's estimated cost reaches this (needs --run-id)")
	fl.StringVar(&o.RunID, "run-id", "", "run ledger id")
	fl.StringVar(&o.Title, "title", "", "short task title shown in the machine-wide status file (default: the run id)")
	fl.BoolVar(&o.ResumeOnReset, "resume-on-reset", false, "resume packages after a usage-limit reset")
	detach := fl.Bool("detach", false, "start the runner as a detached child and return at once")
	runFormat := formatFlags(run, "json", "text")
	_ = run.MarkFlagRequired("plan")
	run.RunE = func(cmd *cobra.Command, _ []string) error {
		bad := func(format string, args ...any) error {
			return exitf(2, "wave run: "+format, args...)
		}
		changed := cmd.Flags().Changed
		// Refused before anything else runs: a plan or state under a temporary
		// root is wiped by a reboot, and the preflight below may create a tree.
		s, err := waveStateResolve(o.Plan, o.State)
		if err != nil {
			return exitf(1, "wave run: %s", err)
		}
		o.State = s
		o.Into, err = waveIntoResolve(o.Plan, o.RunID, o.Into)
		if err != nil {
			return exitf(1, "wave run: %s", err)
		}
		if err := paths.RefuseTemp("--plan", o.Plan); err != nil {
			return bad("%s", err)
		}
		if err := paths.RefuseTemp("--state", o.State); err != nil {
			return bad("%s", err)
		}
		// A done run merges its integration tree into the request's assembly.
		o.Merge = true
		switch o.Uncommitted {
		case "", isolate.UncommittedInclude, isolate.UncommittedIgnore:
		default:
			return bad("--uncommitted must be include or ignore, got %q", o.Uncommitted)
		}
		if v := strings.TrimSpace(*maxInFlight); !strings.EqualFold(v, "auto") {
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 {
				return bad("--max-in-flight must be auto or at least 1, got %q", *maxInFlight)
			}
			o.MaxInFlight = n
		}
		if o.FullEvery < 1 {
			return bad("--full-every must be at least 1")
		}
		if !finiteNonNegative(*fullTimeout) {
			return bad("--full-timeout must be a non-negative number of seconds")
		}
		o.FullTimeout = duration(*fullTimeout, time.Second)
		if changed("stop-at") {
			if !finiteNonNegative(*stopAt) {
				return bad("--stop-at must be a non-negative epoch time")
			}
			o.StopAt = stopAt
		}
		if changed("max-waves") {
			if *maxWaves < 0 {
				return bad("--max-waves must not be negative")
			}
			o.MaxWaves = maxWaves
		}
		if changed("max-packages") {
			if *maxPackages < 0 {
				return bad("--max-packages must not be negative")
			}
			o.MaxPackages = maxPackages
		}
		if changed("run-id") && !ledger.RunIDPattern.MatchString(o.RunID) {
			return bad("invalid --run-id: %s", o.RunID)
		}
		if changed("budget-usd") {
			if !finiteNonNegative(*budgetUSD) {
				return bad("--budget-usd must be a non-negative number of US dollars")
			}
			if *budgetUSD > 0 && o.RunID == "" {
				return bad("--budget-usd needs --run-id (the budget is that run's estimated cost)")
			}
			o.BudgetUSD = budgetUSD
		}
		if _, err := config.Resolve(); err != nil {
			return exitf(3, "wave run: %s", err)
		}
		if !changed("repo") {
			if err := waveRunRepoCheck(cmd.OutOrStdout(), o.Plan, runFormat.is("text")); err != nil {
				return err
			}
		}
		if err := waveRunFreezeCheck(cmd.OutOrStdout(), o, runFormat.is("text")); err != nil {
			return err
		}
		if err := waveRunPreflight(cmd.OutOrStdout(), o.Repo, o.Uncommitted, runFormat.is("text")); err != nil {
			return err
		}
		if *detach {
			return runWaveDetach(cmd.OutOrStdout(), o.State)
		}
		return runWaveRun(cmd.OutOrStdout(), cmd.ErrOrStderr(), o, runFormat.is("text"))
	}

	parent.AddCommand(run, newWaveMarkCmd())
}

// waveRunPreflight refuses a start that the request's assembly cannot take (a
// dirty checkout without --uncommitted) before any runner starts, so the
// caller sees the refusal at once rather than in a crashed detached runner.
// It only looks: nothing is created, so a refused start leaves no tree behind.
func waveRunPreflight(out io.Writer, repo, uncommitted string, text bool) error {
	if _, ok := gitx.RepoRoot(repo); !ok {
		return nil // not a repository: the runner reports that itself
	}
	res, err := isolate.CheckAssembly(repo, uncommitted)
	if err != nil {
		return exitf(2, "wave run: %s", err)
	}
	if res.Status != "uncommitted" {
		return nil
	}
	rep := runner.Report{Status: "error", Reason: &res.Reason, Kind: "uncommitted"}
	if err := writeResult(out, text, rep, func() string { return runner.FormatText(rep) }); err != nil {
		return err
	}
	return &ExitError{Code: runner.ExitCode(rep)}
}

// waveRunRepoCheck refuses a start without --repo from a working directory
// outside the repository the plan was made for (recorded by plan next --repo):
// a wave started there would resume or build its trees in the wrong
// repository. It only looks, so a refusal creates nothing. A plan with no
// planning state, an unreadable one or no recorded repo is not checked.
func waveRunRepoCheck(out io.Writer, planPath string, text bool) error {
	st, err := planning.Load(planPath)
	if err != nil || st.Repo == "" {
		return nil
	}
	wd, _ := os.Getwd()
	if isolate.SameRepo(wd, st.Repo) {
		return nil
	}
	reason := fmt.Sprintf("the plan was made for %s (plan next --repo), but the working directory is not in a git repository; run wave run again with --repo %s", st.Repo, st.Repo)
	if root, ok := gitx.RepoRoot(""); ok {
		reason = fmt.Sprintf("the plan was made for %s (plan next --repo), but the working directory is in %s; run wave run again with --repo %s", st.Repo, root, st.Repo)
	}
	rep := runner.Report{Status: "error", Kind: "repo", Reason: &reason}
	if err := writeResult(out, text, rep, func() string { return runner.FormatText(rep) }); err != nil {
		return err
	}
	return &ExitError{Code: runner.ExitCode(rep)}
}

// waveRunFreezeCheck refuses a start whose plan has spec checks that are not
// frozen, whose frozen spec changed since it was verified, or whose checks passed
// on other code than this start gives the packages: they would be built on a
// spec that no check has established there. A refusal creates no tree, request
// workspace or state directory. A plan that
// does not load, or a directory outside any repository, is left to the runner
// to report.
func waveRunFreezeCheck(out io.Writer, o runner.Options, text bool) error {
	p, err := plan.Load(o.Plan)
	if err != nil {
		return nil
	}
	root, ok := gitx.RepoRoot(o.Repo)
	if !ok {
		return nil
	}
	reason, err := planning.WaveProblem(o.Plan, root, o.Into, o.Uncommitted, p)
	if err != nil {
		return exitf(1, "wave run: %s", err)
	}
	if reason == "" {
		return nil
	}
	rep := runner.Report{Status: "error", Kind: "freeze", Reason: &reason}
	if err := writeResult(out, text, rep, func() string { return runner.FormatText(rep) }); err != nil {
		return err
	}
	return &ExitError{Code: runner.ExitCode(rep)}
}

func runWaveRun(out, errw io.Writer, o runner.Options, text bool) error {
	// The project layers (including the untracked .claude/orchestra.local.yaml)
	// are the ones of --repo's checkout, whatever directory the runner was
	// started in; the variable pins them for every child it runs.
	if o.Repo != "" && os.Getenv("ORCHESTRA_CONFIG_ROOT") == "" {
		os.Setenv("ORCHESTRA_CONFIG_ROOT", config.ProjectBaseAt(o.Repo))
	}
	cfg := configOrDefaults()
	var herdrHost, orcaHost host.Host = herdr.New(cfg), orca.New(cfg)
	report, code := runner.Run(context.Background(), o, runner.Deps{
		Herdr: herdrHost, Orca: orcaHost,
		Config: config.Resolve,
		Check:  inProcessCheck,
		Stderr: errw,
	})
	if text {
		fmt.Fprintln(out, runner.FormatText(report))
	} else if err := writeJSONLine(out, report); err != nil {
		return err
	}
	if code != 0 {
		return &ExitError{Code: code}
	}
	return nil
}

// waveStateResolve is the --state a run uses: the flag as given, or else
// state.json beside the absolute --plan. A plan's state lives in its plan
// directory, which survives a reboot, so the default never points at a
// temporary root.
func waveStateResolve(plan, state string) (string, error) {
	if state != "" {
		return state, nil
	}
	abs, err := filepath.Abs(plan)
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(abs), "state.json"), nil
}

// waveIntoResolve is the --into a run uses: the flag as given, else
// prog-<run id> when --run-id is set, else prog-<base name of the plan's
// directory> (the plan id for a plan `plan next` made). The detached runner
// re-runs the same command line, so it derives the same value.
func waveIntoResolve(plan, runID, into string) (string, error) {
	if into != "" {
		return into, nil
	}
	if runID != "" {
		return "prog-" + runID, nil
	}
	abs, err := filepath.Abs(plan)
	if err != nil {
		return "", err
	}
	return "prog-" + filepath.Base(filepath.Dir(abs)), nil
}

// runWaveDetach re-runs this command line without --detach as a detached
// runner (its end report goes to runner.log as JSON, where `wave wait`
// reads it). Exit 2 when one already runs the state.
func runWaveDetach(out io.Writer, statePath string) error {
	exe, err := os.Executable()
	if err != nil {
		return exitf(1, "wave run: %s", err)
	}
	abs, err := filepath.Abs(statePath)
	if err != nil {
		return exitf(1, "wave run: %s", err)
	}
	res, err := watch.Detach(abs, exe, detachedArgs(os.Args[1:], abs))
	if err != nil {
		return exitf(1, "wave run: %s", err)
	}
	if err := writeJSONLine(out, res); err != nil {
		return err
	}
	if res["status"] == "running" {
		return &ExitError{Code: 2}
	}
	return nil
}

// detachedArgs is a `wave run --detach` command line as the detached
// runner gets it: --detach and the output switch dropped. The runner's argv
// always carries --state=<statePath>, whether the flag was given or defaulted,
// so the runner never has to derive the state from its own --plan.
func detachedArgs(args []string, statePath string) []string {
	var out []string
	hasState := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		name, _, _ := strings.Cut(a, "=")
		switch name {
		case "--detach", "--json", "--text":
			continue
		case "--state":
			hasState = true
			if a == name {
				i++ // the value is the next argument
			}
			out = append(out, "--state="+statePath)
			continue
		}
		out = append(out, a)
	}
	if !hasState {
		out = append(out, "--state="+statePath)
	}
	return out
}

// inProcessCheck is `agent-exec check ARGS` run in this process (gated
// self-verify), its stdout captured.
func inProcessCheck(args []string) (string, int) {
	var buf bytes.Buffer
	cmd := newCheckCmd()
	rejectRepeats(cmd, args)
	cmd.SetArgs(args)
	cmd.SetOut(&buf)
	cmd.SetErr(io.Discard)
	cmd.SilenceErrors, cmd.SilenceUsage = true, true
	if err := cmd.Execute(); err != nil {
		return buf.String(), asExitError(cmd, err).Code
	}
	return buf.String(), 0
}

func newWaveMarkCmd() *cobra.Command {
	mark := &cobra.Command{
		Use:   "mark",
		Short: "hand a package back to the runner and clear its needs",
		Args:  cobra.NoArgs,
	}
	var o runner.MarkOptions
	var widen, recheck string
	fl := mark.Flags()
	fl.StringVar(&o.State, "state", "", "state.json path")
	fl.StringVar(&o.Pkg, "pkg", "", "package id")
	fl.StringVar(&o.Status, "status", "", "ready|pending|failed")
	fl.StringVar(&o.Detail, "detail", "", "note")
	fl.StringVar(&widen, "widen", "", "comma-separated globs, relative to the repository root, to widen the package's files_owned by")
	fl.StringVar(&recheck, "recheck", "", "comma-separated packages to send back to self-verify")
	fl.StringVar(&o.Await, "await", "", "package whose interactive session to wait for")
	fl.BoolVar(&o.ClearEnvironment, "clear-environment", false, "clear the wave-level environment need")
	_ = mark.MarkFlagRequired("state")
	mark.MarkFlagsMutuallyExclusive("await", "clear-environment")
	mark.RunE = func(cmd *cobra.Command, _ []string) error {
		changed := cmd.Flags().Changed
		split := func(name, v string) []string {
			if !changed(name) {
				return nil
			}
			// One comma may end the list; any other empty entry is refused.
			return strings.Split(strings.TrimSuffix(v, ","), ",")
		}
		o.Widen, o.Recheck = split("widen", widen), split("recheck", recheck)
		usage := func() error {
			_, _ = io.WriteString(cmd.ErrOrStderr(), waveMarkUsage)
			return &ExitError{Code: 2}
		}
		switch {
		case o.State == "":
			return usage()
		case o.ClearEnvironment:
			if given := given(cmd, "pkg", "status", "detail", "widen", "recheck"); len(given) > 0 {
				return usage()
			}
		case changed("await"):
			if o.Pkg != "" || o.Status != "" || o.Detail != "" || o.Widen != nil || o.Recheck != nil {
				return usage()
			}
			if o.Await == "" {
				return exitf(2, "wave mark: --await needs a package id")
			}
		case o.Recheck != nil:
			// Only one of them would be stored.
			if o.Pkg != "" || o.Status != "" || o.Widen != nil {
				return usage()
			}
		case o.Pkg == "" || (o.Status == "" && o.Widen == nil):
			return usage()
		case o.Widen != nil && o.Status != "" && o.Status != "pending":
			return exitf(2, "wave mark: --widen hands the package back as pending; leave --status out")
		}
		if changed("status") && o.Status != "ready" && o.Status != "pending" && o.Status != "failed" {
			return exitf(2, "wave mark: --status must be ready|pending|failed")
		}
		res, code := runner.Mark(o)
		if code != 0 {
			return exitf(code, "wave mark: %s", res["error"])
		}
		noteGoneRunner(o.State, res)
		return writeJSONLine(cmd.OutOrStdout(), res)
	}
	return mark
}

// noteGoneRunner adds "runner": "gone" and a hint to a successful mark's
// result when the state's runner record (runner.pid) shows its runner has
// ended: nothing will pick the handed-back package up. Without a record
// liveness is unknown and nothing is added.
func noteGoneRunner(statePath string, res map[string]any) {
	if rec, ok := watch.ReadRecord(statePath); ok && !rec.Alive(statePath) {
		res["runner"] = "gone"
		res["hint"] = "no runner is running this state; start the same wave run command again to pick it up"
	}
}
