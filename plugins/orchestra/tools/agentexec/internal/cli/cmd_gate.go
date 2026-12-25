package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/checks"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/config"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/fsutil"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/gate"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/gitx"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/ledger"
)

// newGateCmd is `agent-exec gate`: the deterministic checks of one task's
// tree, run before any reviewer reads it. The work is a long job, so a call
// that outlasts --max-wait reports it running, and the caller calls again
// with the same arguments to collect the result.
func newGateCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "gate",
		Short: "run the deterministic checks of one task's tree",
		Args:  cobra.NoArgs,
	}
	fl := cmd.Flags()
	task := fl.String("task", "", "task id (its worktree)")
	session := fl.String("session", "", "session id")
	repo := repoFlag(cmd)
	owned := fl.String("owned", "", "comma-separated paths the task may change")
	frozen := fl.String("frozen", "", "comma-separated paths the task must not change")
	run := fl.String("run", "", "the task's verification command")
	timeout := fl.Int("timeout", 900, "seconds the verification command may run")
	maxWait := maxWaitFlag(cmd)
	child := addChildFlag(cmd)
	_ = cmd.MarkFlagRequired("task")
	_ = cmd.MarkFlagRequired("owned")
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		w := cmd.OutOrStdout()
		name := cmdName(cmd)
		if err := checkMaxWait(name, *maxWait); err != nil {
			return err
		}
		ownedPaths := splitFilesFlag(*owned)
		if len(ownedPaths) == 0 {
			return exitf(2, "%s: --owned must name at least one path", name)
		}
		if *timeout < 1 {
			return exitf(2, "%s: --timeout must be 1 or more", name)
		}
		root, ok := gitx.RepoRoot(*repo)
		if !ok {
			return gateLine(w, "error", "not a git repository", 3)
		}
		opts := gate.Options{
			Root: root, Task: *task, Session: *session,
			Owned: ownedPaths, Frozen: splitFilesFlag(*frozen),
			Run: *run, Timeout: time.Duration(*timeout) * time.Second,
		}
		if *child != "" {
			return gateChild(opts, *child)
		}

		// The child gets the resolved root and the cleaned path lists, so
		// its key and its gate see what this call saw.
		args := []string{
			"gate", "--task=" + opts.Task, "--repo=" + opts.Root,
			"--owned=" + strings.Join(opts.Owned, ","),
			"--timeout=" + strconv.Itoa(*timeout),
		}
		if opts.Session != "" {
			args = append(args, "--session="+opts.Session)
		}
		if len(opts.Frozen) > 0 {
			args = append(args, "--frozen="+strings.Join(opts.Frozen, ","))
		}
		if opts.Run != "" {
			args = append(args, "--run="+opts.Run)
		}
		job := longJob{Key: gateKey(opts), Args: args}
		out, running, err := job.wait(time.Duration(*maxWait) * time.Second)
		if err != nil {
			return gateLine(w, "error", err.Error(), 3)
		}
		if running {
			return gateLine(w, "running", "", 0)
		}
		var res gate.Result
		if err := json.Unmarshal(out, &res); err != nil {
			return gateLine(w, "error", "gate result: "+err.Error(), 3)
		}
		if res.Findings == nil {
			res.Findings = []gate.Finding{}
		}
		_ = writeJSONLine(w, res)
		switch res.Status {
		case "pass":
			return nil
		case "fail":
			return &ExitError{Code: 1}
		default:
			return &ExitError{Code: 3}
		}
	}
	return cmd
}

// gateLine prints one gate result with no findings and exits with code (0
// prints and returns nil). It is the whole output of a call that cannot run
// the gate, so the caller always reads one JSON line.
func gateLine(w io.Writer, status, reason string, code int) error {
	_ = writeJSONLine(w, gate.Result{Status: status, Findings: []gate.Finding{}, Reason: reason})
	if code == 0 {
		return nil
	}
	return &ExitError{Code: code}
}

// gateKey names one gate run for the long job. Each option that changes the
// verdict is in it, so two calls that differ never share a result. The
// max-wait of a call is not: it only decides how long that call waits.
func gateKey(o gate.Options) string {
	parts := []string{
		o.Root, o.Task, o.Session,
		strings.Join(o.Owned, ","), strings.Join(o.Frozen, ","),
		o.Run, strconv.FormatInt(int64(o.Timeout/time.Second), 10),
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

// gateChild is the detached half of a gate call: it runs the gate and leaves
// the result for the caller's next wait. A config that does not load is the
// gate's error, not a crash, so the caller still gets a result line.
func gateChild(o gate.Options, key string) error {
	data, err := fsutil.MarshalJSON(gateRun(o))
	if err != nil {
		return err
	}
	return finishJob(key, data)
}

// gateRun loads the config the way runCheck does and runs the gate over the
// task's tree.
func gateRun(o gate.Options) gate.Result {
	cfg, err := config.Resolve()
	if err != nil {
		return gate.Result{Status: "error", Findings: []gate.Finding{}, Reason: err.Error()}
	}
	cc, err := checks.LoadConfig(cfg)
	if err != nil {
		return gate.Result{Status: "error", Findings: []gate.Finding{}, Reason: "checks: " + err.Error()}
	}
	o.Config = cfg
	o.Checks = cc
	o.SlotDir = filepath.Join(filepath.Dir(absPath(ledger.Dir(cfg))), "check-slots")
	return gate.Run(o)
}
