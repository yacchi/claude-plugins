package planning

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/config"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/formal"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/plan"
)

// vrunFake drives the fake tool: missing makes it absent, gen is the runs it
// generates, checks counts the calls that answer obligations.
var vrunFake struct {
	missing bool
	version string
	gen     []byte
	checks  int
}

var vrunRegisterOnce sync.Once

// vrunTool is a formal tool that answers every obligation as proved and generates
// vrunFake.gen as its runs.
type vrunTool struct{}

func (vrunTool) Info() plan.ToolInfo {
	return plan.ToolInfo{ID: "vrun-fake", Means: []string{"model-check", "proof"}, Runs: true}
}

func (vrunTool) Version() string { return vrunFake.version }

func (vrunTool) Parts(goos, goarch string) []formal.Part { return nil }

func (vrunTool) Locate(dir string) (formal.Located, error) {
	if vrunFake.missing {
		return formal.Located{}, &formal.Missing{Tool: "vrun-fake", Version: vrunFake.version, Why: "not installed", Install: "agent-exec tools install vrun-fake"}
	}
	return formal.Located{Version: vrunFake.version}, nil
}

func (vrunTool) Check(ctx context.Context, l formal.Located, j formal.Job) []formal.Result {
	vrunFake.checks++
	out := make([]formal.Result, 0, len(j.Want))
	for range j.Want {
		out = append(out, formal.Result{Outcome: formal.Proved, Extent: formal.Extent{Domain: "proved"}})
	}
	return out
}

func (vrunTool) Generate(ctx context.Context, l formal.Located, j formal.Job) ([]byte, error) {
	return vrunFake.gen, nil
}

// vrunReset registers the fake tool once per test binary and restores its state.
func vrunReset(t *testing.T) {
	t.Helper()
	vrunRegisterOnce.Do(func() { formal.Register(vrunTool{}) })
	vrunFake.missing = false
	vrunFake.version = "0.1.0"
	vrunFake.gen = nil
	vrunFake.checks = 0
}

// vrunNoScratch fails when a scratch tree or its branch is left in repo.
func vrunNoScratch(t *testing.T, repo string) {
	t.Helper()
	out, err := exec.Command("git", "-C", repo, "for-each-ref", "--format=%(refname)", "refs/heads").Output()
	if err != nil {
		t.Fatal(err)
	}
	trees, err := exec.Command("git", "-C", repo, "worktree", "list", "--porcelain").Output()
	if err != nil {
		t.Fatal(err)
	}
	if text := string(out) + string(trees); strings.Contains(text, "plan-verify-") {
		t.Errorf("a scratch tree is left:\n%s", text)
	}
}

// vrunGit runs git in dir with neutral identity values and fails the test on error.
func vrunGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	full := append([]string{"-C", dir, "-c", "user.name=tester", "-c", "user.email=tester@example.test", "-c", "commit.gpgsign=false"}, args...)
	if out, err := exec.Command("git", full...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// vrunWrite writes s to file, creating its directories.
func vrunWrite(t *testing.T, file, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

// vrunRepo is a repository with spec/a.txt committed, and the planning state kept
// out of the user's home.
func vrunRepo(t *testing.T) string {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	dir := t.TempDir()
	vrunGit(t, dir, "init", "-q")
	vrunWrite(t, filepath.Join(dir, "spec", "a.txt"), "a\n")
	vrunGit(t, dir, "add", "-A")
	vrunGit(t, dir, "commit", "-q", "-m", "init")
	return dir
}

// vrunPlan writes a plan beside its spec a.md and returns the plan's path.
func vrunPlan(t *testing.T, props, checks []any) string {
	t.Helper()
	dir := t.TempDir()
	vrunWrite(t, filepath.Join(dir, "a.md"), "# a\n")
	body := map[string]any{
		"requirements": []any{map[string]any{"id": "R1", "text": "one sentence"}},
		"properties":   props,
		"spec_checks":  checks,
		"packages": []any{map[string]any{"id": "a", "spec": "a.md", "cls": "light", "brief": "b", "risks": []string{},
			"est_seconds": 5, "files_owned": []string{"x"}, "verification": "go test ./x"}},
	}
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "plan.json")
	vrunWrite(t, file, string(data))
	return file
}

// vrunProp is property P1 established by one means through check id.
func vrunProp(means, id string) map[string]any {
	return map[string]any{"id": "P1", "requirement": "R1", "text": "one sentence",
		"by": []any{map[string]any{"means": means, "check": id}}}
}

// vrunClaim is the claim neverTwo on P1.
var vrunClaim = []any{map[string]any{"property": "P1", "name": "neverTwo"}}

// vrunCmdCheck is a spec check with a command, its files and extra keys.
func vrunCmdCheck(id, run string, files ...string) map[string]any {
	return map[string]any{"id": id, "run": run, "files": files, "timeout_seconds": 60}
}

// vrunRunCmd is a command that counts its runs in log and appends one passing
// reference record for P1. Its pbt means owe only the reference.
func vrunRunCmd(log string) string {
	return "echo run >> " + vrunQ(log) + "; printf '%s\\n' " + vrunQ(`{"property":"P1","outcome":"no-counterexample","cases":3}`) + ` >> "$ORCHESTRA_VERIFY_OUT"`
}

// vrunQ quotes s for /bin/sh.
func vrunQ(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// vrunCount is the number of lines in log, 0 when it does not exist.
func vrunCount(t *testing.T, log string) int {
	t.Helper()
	data, err := os.ReadFile(log)
	if err != nil {
		return 0
	}
	return strings.Count(string(data), "\n")
}

// vrunConfig is a configuration with no isolation settings.
func vrunConfig() *config.Resolved {
	return &config.Resolved{Values: map[string]any{}}
}

// vrunVerify runs the named checks, or all of them, and fails the test on error.
func vrunVerify(t *testing.T, planPath, repo string, checks ...string) VerifyReport {
	t.Helper()
	rep, err := RunVerify(vrunConfig(), planPath, VerifyOptions{Repo: repo, Checks: checks})
	if err != nil {
		t.Fatalf("RunVerify: %v", err)
	}
	return rep
}

func TestVrunPassIsReusedOnlyForTheCurrentHash(t *testing.T) {
	vrunReset(t)
	repo := vrunRepo(t)
	notes := filepath.Join(repo, "notes.txt")
	vrunWrite(t, notes, "mine\n")
	log := filepath.Join(t.TempDir(), "runs.log")
	planPath := vrunPlan(t, []any{vrunProp("pbt", "c")}, []any{vrunCmdCheck("c", vrunRunCmd(log), "spec/a.txt")})

	rep := vrunVerify(t, planPath, repo)
	if rep.Status != verifyPass || len(rep.Checks) != 1 || rep.Checks[0].Status != verifyPass {
		t.Fatalf("first run: %+v", rep)
	}
	if n := vrunCount(t, log); n != 1 {
		t.Fatalf("first run ran the command %d times, want 1", n)
	}
	vrunNoScratch(t, repo)

	rep = vrunVerify(t, planPath, repo)
	if rep.Status != verifyPass || vrunCount(t, log) != 1 {
		t.Errorf("unchanged plan: status %s, command runs %d; the pass should be reused", rep.Status, vrunCount(t, log))
	}

	vrunWrite(t, filepath.Join(filepath.Dir(planPath), "frozen", "spec", "a.txt"), "changed\n")
	rep = vrunVerify(t, planPath, repo)
	if rep.Status != verifyPass || vrunCount(t, log) != 2 {
		t.Errorf("changed frozen file: status %s, command runs %d; the old pass must not be reused", rep.Status, vrunCount(t, log))
	}
	if data, err := os.ReadFile(notes); err != nil || string(data) != "mine\n" {
		t.Errorf("the checkout's uncommitted file changed: %q, %v", data, err)
	}
}

func TestVrunNothingOwedLeavesNoRecordAndNoProblem(t *testing.T) {
	vrunReset(t)
	repo := vrunRepo(t)
	log := filepath.Join(t.TempDir(), "runs.log")
	planPath := vrunPlan(t, []any{vrunProp("tests", "c")}, []any{vrunCmdCheck("c", vrunRunCmd(log), "spec/a.txt")})

	rep := vrunVerify(t, planPath, repo)
	if rep.Status != "nothing" || len(rep.Checks) != 0 || rep.Problems == nil || rep.Install == nil || len(rep.Problems) != 0 {
		t.Errorf("report: %+v", rep)
	}
	if _, err := os.Stat(VerifyPath(planPath)); !os.IsNotExist(err) {
		t.Errorf("a check that owes nothing wrote a record: %v", err)
	}
	if vrunCount(t, log) != 0 {
		t.Errorf("a check that owes nothing ran")
	}
}

func TestVrunUnknownCheckIsRefusedBeforeAnythingRuns(t *testing.T) {
	vrunReset(t)
	repo := vrunRepo(t)
	log := filepath.Join(t.TempDir(), "runs.log")
	planPath := vrunPlan(t, []any{vrunProp("pbt", "c")}, []any{vrunCmdCheck("c", vrunRunCmd(log), "spec/a.txt")})

	_, err := RunVerify(vrunConfig(), planPath, VerifyOptions{Repo: repo, Checks: []string{"nope"}})
	if err == nil || err.Error() != "unknown spec check nope" {
		t.Errorf("error %v, want unknown spec check nope", err)
	}
	if vrunCount(t, log) != 0 {
		t.Errorf("a check ran before the unknown name was refused")
	}
}

func TestVrunReplayWaitsForTheModelRuns(t *testing.T) {
	vrunReset(t)
	repo := vrunRepo(t)
	log := filepath.Join(t.TempDir(), "replay.log")
	vrunFake.gen = []byte("{\"variant\":\"reference\"}\n")
	props := []any{map[string]any{"id": "P1", "requirement": "R1", "text": "one sentence", "by": []any{
		map[string]any{"means": "model-check", "check": "gen"},
		map[string]any{"means": "pbt", "check": "replay"},
	}}}
	gen := map[string]any{"id": "gen", "tool": "vrun-fake", "claims": vrunClaim, "files": []string{"spec/a.txt"},
		"runs": map[string]any{"file": "spec/runs.jsonl", "count": 1, "steps": 1, "seed": 1}}
	replay := vrunCmdCheck("replay", vrunRunCmd(log), "spec/a.txt", "spec/runs.jsonl")
	planPath := vrunPlan(t, props, []any{gen, replay})

	rep := vrunVerify(t, planPath, repo, "replay")
	want := "replay: needs the runs of gen: agent-exec plan verify --check gen comes first"
	if rep.Status != verifyFail || len(rep.Problems) != 1 || rep.Problems[0] != want {
		t.Fatalf("replay alone: %+v", rep)
	}
	if vrunCount(t, log) != 0 {
		t.Errorf("replay ran before the runs existed")
	}

	rep = vrunVerify(t, planPath, repo)
	if rep.Status != verifyPass || len(rep.Checks) != 2 || rep.Checks[0].ID != "gen" || rep.Checks[1].ID != "replay" {
		t.Fatalf("all checks: %+v", rep)
	}
	if vrunCount(t, log) != 1 {
		t.Errorf("replay ran %d times, want 1", vrunCount(t, log))
	}
	if data, err := os.ReadFile(filepath.Join(filepath.Dir(planPath), "frozen", "spec", "runs.jsonl")); err != nil || string(data) != "{\"variant\":\"reference\"}\n" {
		t.Errorf("new runs not written to the overlay: %q, %v", data, err)
	}

	// Nothing changed: both records are reused, so the fake tool is not asked again.
	calls := vrunFake.checks
	rep = vrunVerify(t, planPath, repo)
	if rep.Status != verifyPass || vrunCount(t, log) != 1 || vrunFake.checks != calls {
		t.Errorf("unchanged: status %s, replay runs %d, tool calls %d -> %d", rep.Status, vrunCount(t, log), calls, vrunFake.checks)
	}
}

func TestVrunEditedRunsFileIsNotVerified(t *testing.T) {
	vrunReset(t)
	repo := vrunRepo(t)
	vrunFake.gen = []byte("{\"variant\":\"reference\"}\n")
	gen := map[string]any{"id": "gen", "tool": "vrun-fake", "claims": vrunClaim, "files": []string{"spec/a.txt"},
		"runs": map[string]any{"file": "spec/runs.jsonl", "count": 1, "steps": 1, "seed": 1}}
	planPath := vrunPlan(t, []any{map[string]any{"id": "P1", "requirement": "R1", "text": "one sentence",
		"by": []any{map[string]any{"means": "model-check", "check": "gen"}}}}, []any{gen})

	if rep := vrunVerify(t, planPath, repo); rep.Status != verifyPass {
		t.Fatalf("first run: %+v", rep)
	}
	recs, err := LoadVerify(planPath)
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.LoadSkeleton(planPath)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := p.SpecCheck("gen")
	if !Verified(planPath, repo, plan.Start{Dir: repo}, p, c, recs) {
		t.Fatalf("a passing check with its runs in force is not verified")
	}

	vrunWrite(t, filepath.Join(filepath.Dir(planPath), "frozen", "spec", "runs.jsonl"), "{\"variant\":\"edited\"}\n")
	if Verified(planPath, repo, plan.Start{Dir: repo}, p, c, recs) {
		t.Errorf("a runs file edited by hand still counts as verified")
	}
}

func TestVrunGeneratedRunsEqualToCheckoutWriteNoOverlay(t *testing.T) {
	vrunReset(t)
	repo := vrunRepo(t)
	runs := "{\"variant\":\"reference\"}\n"
	vrunWrite(t, filepath.Join(repo, "spec", "runs.jsonl"), runs)
	vrunGit(t, repo, "add", "-A")
	vrunGit(t, repo, "commit", "-q", "-m", "runs")
	vrunFake.gen = []byte(runs)
	gen := map[string]any{"id": "gen", "tool": "vrun-fake", "claims": vrunClaim, "files": []string{"spec/a.txt"},
		"runs": map[string]any{"file": "spec/runs.jsonl", "count": 1, "steps": 1, "seed": 1}}
	planPath := vrunPlan(t, []any{map[string]any{"id": "P1", "requirement": "R1", "text": "one sentence",
		"by": []any{map[string]any{"means": "model-check", "check": "gen"}}}}, []any{gen})

	if rep := vrunVerify(t, planPath, repo); rep.Status != verifyPass {
		t.Fatalf("run: %+v", rep)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(planPath), "frozen", "spec", "runs.jsonl")); !os.IsNotExist(err) {
		t.Errorf("runs equal to the checkout's copy made an overlay copy: %v", err)
	}
}

func TestVrunToolMissingNamesTheInstallAndRecordsIt(t *testing.T) {
	vrunReset(t)
	repo := vrunRepo(t)
	vrunFake.missing = true
	gen := map[string]any{"id": "c", "tool": "vrun-fake", "claims": vrunClaim, "files": []string{"spec/a.txt"}}
	planPath := vrunPlan(t, []any{map[string]any{"id": "P1", "requirement": "R1", "text": "one sentence",
		"by": []any{map[string]any{"means": "proof", "check": "c"}}}}, []any{gen})

	rep := vrunVerify(t, planPath, repo)
	if rep.Status != verifyToolMissing || len(rep.Install) != 1 || rep.Install[0] != "agent-exec tools install vrun-fake" {
		t.Fatalf("report: %+v", rep)
	}
	if len(rep.Problems) != 1 || rep.Problems[0] != "c: vrun-fake 0.1.0 is not ready: not installed" {
		t.Errorf("problems: %v", rep.Problems)
	}
	recs, err := LoadVerify(planPath)
	if err != nil {
		t.Fatal(err)
	}
	if r := recs["c"]; r.Status != verifyToolMissing || r.Results == nil || len(r.Results) != 0 || len(r.Install) != 1 {
		t.Errorf("record: %+v", r)
	}

	vrunFake.missing = false
	if rep := vrunVerify(t, planPath, repo); rep.Status != verifyPass {
		t.Errorf("after install: %+v", rep)
	}
}

func TestVrunProblemLinesNameCheckObligationOutcomeAndNote(t *testing.T) {
	got := verifyProblems("overlap", []formal.Result{
		{Obligation: "broken:wrong", Outcome: formal.Survived, Note: "the check passed with the wrong variant"},
		{Obligation: "sound", Outcome: formal.Proved},
		{Obligation: "reach:contended", Outcome: formal.Unreached},
	})
	want := []string{
		"overlap: broken:wrong survived: the check passed with the wrong variant",
		"overlap: reach:contended unreached",
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("problems %q, want %q", got, want)
	}
	if verifyProblems("c", nil) == nil {
		t.Errorf("no results gave nil problems, want an empty list")
	}
}

func TestVrunUpdateVerifyKeepsEveryRecordAndNeverWritesNull(t *testing.T) {
	planPath := filepath.Join(t.TempDir(), "plan.json")
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			err := updateVerify(planPath, func(recs map[string]VerifyRecord) {
				recs[id] = VerifyRecord{Hash: id, Status: verifyPass}
			})
			if err != nil {
				t.Error(err)
			}
		}(fmt.Sprintf("c%02d", i))
	}
	wg.Wait()
	recs, err := LoadVerify(planPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 12 {
		t.Errorf("%d records survived, want 12", len(recs))
	}
	data, err := os.ReadFile(VerifyPath(planPath))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "null") {
		t.Errorf("record file holds null: %s", data)
	}
}
