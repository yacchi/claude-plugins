package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/formal"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/fsutil"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/paths"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/planning"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/plan"
)

// planVerifyRunning is the line a call prints while the checks are still at
// work. The lists are empty, not null, so the caller reads the same shape
// every time.
const planVerifyRunning = `{"status":"running","checks":[],"problems":[],"install":[]}`

// planVerifyResult is what the child leaves for the caller: the report, or
// the exit code and message of a run that could not be made.
type planVerifyResult struct {
	Report *planning.VerifyReport `json:"report,omitempty"`
	Code   int                    `json:"code,omitempty"`
	Error  string                 `json:"error,omitempty"`
}

// newPlanVerifyCmd is `agent-exec plan verify`: it runs what the plan's spec
// checks owe before the freeze. The work can outlast a call, so a call that
// reaches --max-wait prints the running line and the caller calls again with
// the same arguments to collect the report.
func newPlanVerifyCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "verify --plan P [--check ID]... [--repo DIR] [--max-wait SECONDS]",
		Short: "run what the plan's spec checks owe before the freeze",
		Args:  cobra.NoArgs,
	}
	fl := cmd.Flags()
	planPath := fl.String("plan", "", "plan.json path")
	checks := fl.StringArray("check", nil, "a spec check to run (repeatable; default: all)")
	repo := fl.String("repo", "", "the repository the checks run against (default: the plan's repo)")
	maxWait := maxWaitFlag(cmd)
	child := addChildFlag(cmd)
	_ = cmd.MarkFlagRequired("plan")
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		name := cmdName(cmd)
		if *child != "" {
			return planVerifyChild(name, *planPath, planning.VerifyOptions{Repo: *repo, Checks: *checks}, *child)
		}
		if err := checkMaxWait(name, *maxWait); err != nil {
			return err
		}
		if err := paths.RefuseTemp("--plan", *planPath); err != nil {
			return exitf(2, "%s: %v", name, err)
		}
		p, err := plan.LoadSkeleton(*planPath)
		if err != nil {
			return planFailure(name, err)
		}
		if err := plan.CheckVerification(p, formal.Infos()); err != nil {
			return planFailure(name, err)
		}
		for _, id := range *checks {
			if _, ok := p.SpecCheck(id); !ok {
				return exitf(2, "%s: unknown spec check %s", name, id)
			}
		}

		abs, err := filepath.Abs(*planPath)
		if err != nil {
			return exitf(1, "%s: %v", name, err)
		}
		args := []string{"plan", "verify", "--plan", abs}
		for _, id := range *checks {
			args = append(args, "--check", id)
		}
		if *repo != "" {
			args = append(args, "--repo", *repo)
		}
		job := longJob{Key: planVerifyKey(abs, *checks), Args: args}
		out, running, err := job.wait(time.Duration(*maxWait) * time.Second)
		if err != nil {
			return exitf(1, "%s: %v", name, err)
		}
		w := cmd.OutOrStdout()
		if running {
			_, err := fmt.Fprintln(w, planVerifyRunning)
			return err
		}

		var res planVerifyResult
		if err := json.Unmarshal(out, &res); err != nil {
			return exitf(1, "%s: verify result: %v", name, err)
		}
		if res.Error != "" {
			return &ExitError{Code: res.Code, Msg: res.Error}
		}
		if res.Report == nil {
			return exitf(1, "%s: verify result has no report", name)
		}
		if err := writeJSONLine(w, res.Report); err != nil {
			return err
		}
		switch res.Report.Status {
		case "pass", "nothing":
			return nil
		case "fail":
			return &ExitError{Code: 1}
		case "tool-missing":
			return &ExitError{Code: 4}
		default:
			return exitf(1, "%s: unknown status %s", name, res.Report.Status)
		}
	}
	return cmd
}

// planVerifyKey names one verify run for the long job: the plan's absolute
// path and the sorted, de-duplicated check ids. The order of --check and the
// max-wait of a call do not change the key, so the same work is shared.
func planVerifyKey(absPlan string, checks []string) string {
	ids := slices.Clone(checks)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	sum := sha256.Sum256([]byte(strings.Join(append([]string{absPlan}, ids...), "\n")))
	return hex.EncodeToString(sum[:])
}

// planVerifyChild is the detached half of a verify call: it runs the checks
// and leaves the outcome for the caller's next wait. It prints nothing; a
// failing report is the caller's to read, not an error of the child.
func planVerifyChild(name, planPath string, o planning.VerifyOptions, key string) error {
	var res planVerifyResult
	cfg, err := loadConfig()
	if err != nil {
		res = planVerifyFailure(planFailure(name, err))
	} else {
		rep, err := planning.RunVerify(cfg, planPath, o)
		if err != nil {
			res = planVerifyFailure(planFailure(name, err))
		} else {
			res.Report = &rep
		}
	}
	data, err := fsutil.MarshalJSON(res)
	if err != nil {
		return err
	}
	return finishJob(key, data)
}

// planVerifyFailure is the child's result for a run that could not be made:
// the exit code and message the call reports.
func planVerifyFailure(ee *ExitError) planVerifyResult {
	return planVerifyResult{Code: ee.Code, Error: ee.Msg}
}
