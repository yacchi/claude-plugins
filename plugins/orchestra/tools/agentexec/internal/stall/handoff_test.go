package stall

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/transcript"
)

func TestRenderHandoffCarriesGoalAndDiskState(t *testing.T) {
	runs := map[string]string{
		"git rev-parse --show-toplevel":                        "/repo",
		"git branch --show-current":                            "feature/x",
		"git status --short":                                   " M a.go\n?? b.go",
		"git rev-parse --abbrev-ref --symbolic-full-name @{u}": "origin/feature/x",
		"git rev-list --left-right --count @{u}...HEAD":        "0\t2",
	}
	run := func(_ string, _ time.Duration, name string, args ...string) (string, error) {
		key := name + " " + strings.Join(args, " ")
		if v, ok := runs[key]; ok {
			return v, nil
		}
		return "", errors.New("no")
	}
	dir := t.TempDir()
	d := ReadDiskState(dir, run)
	if d.Repo != "/repo" || d.Ahead != "ahead 2, behind 0" || d.PR != "" {
		t.Fatalf("disk = %+v", d)
	}
	e := Entry{Agent: "a1", Type: "general-purpose", Description: "stack", StartedAt: t0}
	text := RenderHandoff(e, Facts{Status: "waiting", Waiting: true, LastActivity: t0, Idle: 11 * time.Minute}, transcript.Handoff{Goal: "build the stack"}, []DiskState{d}, t0.Add(11*time.Minute))
	for _, want := range []string{"# Stall handoff: general-purpose a1", "build the stack", "branch: feature/x", "origin/feature/x (ahead 2, behind 0)", "?? b.go", "waiting on its own background work"} {
		if !strings.Contains(text, want) {
			t.Fatalf("handoff lacks %q:\n%s", want, text)
		}
	}
}

func TestHandoffWriterPrefersEngineCwd(t *testing.T) {
	f := newFixture(t)
	f.transcript("a1", t0)
	var seen []string
	run := func(dir string, _ time.Duration, name string, args ...string) (string, error) {
		seen = append(seen, dir)
		return "", errors.New("not a repo")
	}
	work := t.TempDir()
	path := FileHandoffWriter("s1", f.subs, run, t0, time.Now().Add(time.Minute))(Entry{Agent: "a1", Type: "x", StartedAt: t0}, Facts{Cwd: work})
	if path == "" || len(seen) == 0 || seen[0] != work {
		t.Fatalf("path %q, probed %v", path, seen)
	}
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), "do the work") || !strings.Contains(string(data), work) {
		t.Fatalf("handoff:\n%s", data)
	}
}

func TestTreesFollowChangedFiles(t *testing.T) {
	session := t.TempDir()
	wt1 := t.TempDir()
	wt2 := t.TempDir()
	roots := map[string]string{session: "/main", wt1: "/wt1", wt2: "/wt2"}
	run := func(dir string, _ time.Duration, name string, args ...string) (string, error) {
		if name == "git" && strings.Join(args, " ") == "rev-parse --show-toplevel" {
			for prefix, root := range roots {
				if strings.HasPrefix(dir, prefix) {
					return root, nil
				}
			}
		}
		return "", errors.New("no")
	}
	if err := os.MkdirAll(filepath.Join(wt1, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	changed := []string{filepath.Join(wt1, "pkg", "a.go"), filepath.Join(wt1, "b.go"), filepath.Join(wt2, "gone", "c.go")}
	trees := Trees(session, changed, run)
	var got []string
	for _, d := range trees {
		got = append(got, d.Repo)
	}
	if strings.Join(got, ",") != "/main,/wt1,/wt2" {
		t.Fatalf("trees = %v", got)
	}
}

func TestHandoffWriterStopsProbingAtTheDeadline(t *testing.T) {
	f := newFixture(t)
	f.transcript("a1", t0)
	probed := map[string]int{}
	slow := func(dir string, timeout time.Duration, _ string, _ ...string) (string, error) {
		probed[dir]++
		time.Sleep(timeout) // a git that hangs until it is killed
		return "", errors.New("killed")
	}
	begin := time.Now()
	write := FileHandoffWriter("s1", f.subs, slow, t0, begin.Add(time.Second))
	d1, d2 := t.TempDir(), t.TempDir()
	p1 := write(Entry{Agent: "a1", StartedAt: t0}, Facts{Cwd: d1})
	p2 := write(Entry{Agent: "a2", StartedAt: t0}, Facts{Cwd: d2})
	if took := time.Since(begin); took > 5*time.Second {
		t.Fatalf("the handoffs took %v past a 1s budget", took)
	}
	if p1 == "" || p2 == "" {
		t.Fatalf("handoffs %q %q: a spent budget still writes what the transcript says", p1, p2)
	}
	if probed[d1] > 1 || probed[d2] != 0 {
		t.Fatalf("probes = %v: none may start after the budget is spent", probed)
	}
	// what was not read is unknown, not absent: the probe cut at the
	// deadline (whatever its own error) and the one never started alike
	for _, p := range []string{p1, p2} {
		data, _ := os.ReadFile(p)
		if !strings.Contains(string(data), "not probed: the disk probe timed out") || strings.Contains(string(data), "not a git work tree") {
			t.Fatalf("handoff %s:\n%s", p, data)
		}
	}
}

func TestATimedOutProbeIsUnknownNotAbsent(t *testing.T) {
	run := func(_ string, _ time.Duration, name string, args ...string) (string, error) {
		switch name + " " + strings.Join(args, " ") {
		case "git rev-parse --show-toplevel":
			return "/repo", nil
		case "git branch --show-current":
			return "feature/x", nil
		}
		if name == "gh" {
			return "", errProbeTimeout // the network hangs where the agent hung
		}
		return "", errors.New("no")
	}
	d := ReadDiskState(t.TempDir(), run)
	if !d.Cut {
		t.Fatalf("disk = %+v", d)
	}
	text := strings.Join(renderTree(d), "\n")
	if !strings.Contains(text, "- pull request: unknown (the probe timed out") {
		t.Fatalf("tree:\n%s", text)
	}
	// what was answered stays as answered
	if !strings.Contains(text, "- branch: feature/x") {
		t.Fatalf("tree:\n%s", text)
	}
}

func TestATimedOutUpstreamProbeIsNotNotPushed(t *testing.T) {
	run := func(_ string, _ time.Duration, name string, args ...string) (string, error) {
		switch strings.Join(args, " ") {
		case "rev-parse --show-toplevel":
			return "/repo", nil
		case "branch --show-current":
			return "feature/x", nil
		case "status --short":
			return " M a.go", nil
		case "rev-parse --abbrev-ref --symbolic-full-name @{u}":
			return "", errProbeTimeout
		}
		return "", errors.New("no")
	}
	text := strings.Join(renderTree(ReadDiskState(t.TempDir(), run)), "\n")
	if strings.Contains(text, "not pushed") || !strings.Contains(text, "- upstream: unknown (the probe timed out") {
		t.Fatalf("tree:\n%s", text)
	}
}

func TestExecRunnerReportsATimeout(t *testing.T) {
	if _, err := exec.LookPath("sleep"); err != nil {
		t.Skip("no sleep")
	}
	if _, err := ExecRunner(t.TempDir(), 100*time.Millisecond, "sleep", "5"); !errors.Is(err, errProbeTimeout) {
		t.Fatalf("err = %v", err)
	}
}

func TestExecRunnerDoesNotWaitOnAGrandchildHoldingThePipe(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	// the shell is killed at the timeout; the sleep it started keeps stdout open
	begin := time.Now()
	_, err := ExecRunner(t.TempDir(), 100*time.Millisecond, "sh", "-c", "sleep 5; :")
	if took := time.Since(begin); took > 3*time.Second {
		t.Fatalf("took %v: the probe outlived its timeout", took)
	}
	if !errors.Is(err, errProbeTimeout) {
		t.Fatalf("err = %v", err)
	}
}

func TestATimedOutAheadBehindProbeIsUnknown(t *testing.T) {
	run := func(_ string, _ time.Duration, name string, args ...string) (string, error) {
		switch strings.Join(args, " ") {
		case "rev-parse --show-toplevel":
			return "/repo", nil
		case "branch --show-current":
			return "feature/x", nil
		case "rev-parse --abbrev-ref --symbolic-full-name @{u}":
			return "origin/feature/x", nil
		case "rev-list --left-right --count @{u}...HEAD":
			return "", errProbeBudget
		}
		return "", errors.New("no")
	}
	text := strings.Join(renderTree(ReadDiskState(t.TempDir(), run)), "\n")
	if !strings.Contains(text, "- upstream: origin/feature/x (unknown (the probe timed out") {
		t.Fatalf("tree:\n%s", text)
	}
}

func TestATimedOutBranchOrStatusProbeIsUnknown(t *testing.T) {
	run := func(_ string, _ time.Duration, name string, args ...string) (string, error) {
		switch strings.Join(args, " ") {
		case "rev-parse --show-toplevel":
			return "/repo", nil
		case "branch --show-current", "status --short":
			return "", errProbeTimeout
		}
		return "", errors.New("no")
	}
	text := strings.Join(renderTree(ReadDiskState(t.TempDir(), run)), "\n")
	// with the branch unknown, so is its pull request (gh was never asked)
	for _, want := range []string{"- branch: unknown (", "- pull request: unknown (", "- git status --short: unknown ("} {
		if !strings.Contains(text, want) {
			t.Fatalf("tree lacks %q:\n%s", want, text)
		}
	}
}

func TestTreesProbeEachRepositoryOnce(t *testing.T) {
	repo := t.TempDir()
	var changed []string
	for i := 0; i < 10; i++ {
		dir := filepath.Join(repo, "pkg", string(rune('a'+i)))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		changed = append(changed, filepath.Join(dir, "x.go"))
	}
	calls := map[string]int{}
	run := func(dir string, _ time.Duration, name string, args ...string) (string, error) {
		key := name + " " + strings.Join(args, " ")
		calls[key]++
		switch key {
		case "git rev-parse --show-toplevel":
			return repo, nil
		case "git branch --show-current":
			return "feature/x", nil
		}
		return "", errors.New("no")
	}
	if trees := Trees(repo, changed, run); len(trees) != 1 {
		t.Fatalf("trees = %d", len(trees))
	}
	// the other nine directories cost one rev-parse each, not a full probe
	if calls["git status --short"] != 1 || calls["gh pr view --json number,url,state,baseRefName,isDraft --template #{{.number}} {{.state}}{{if .isDraft}} (draft){{end}} base {{.baseRefName}} {{.url}}"] != 1 {
		t.Fatalf("calls = %v", calls)
	}
}

func TestATreeWhoseRootProbeTimesOutIsProbedOnce(t *testing.T) {
	dir := t.TempDir()
	var changed []string
	for _, sub := range []string{"a", "b", "c"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
		changed = append(changed, filepath.Join(dir, sub, "x.go"))
	}
	calls := 0
	run := func(_ string, _ time.Duration, name string, args ...string) (string, error) {
		calls++
		return "", errProbeTimeout
	}
	trees := Trees(dir, changed, run)
	if len(trees) != 1 || !trees[0].Cut || calls != 1 {
		t.Fatalf("trees %+v after %d probes: a hung git costs its timeout once", trees, calls)
	}
}

func TestBoundedTakesAFailureAtTheDeadlineForTheBudget(t *testing.T) {
	deadline := time.Now().Add(50 * time.Millisecond)
	run := bounded(func(_ string, timeout time.Duration, _ string, _ ...string) (string, error) {
		time.Sleep(timeout)
		return "", errors.New("killed") // its own error, not a timeout
	}, deadline)
	if _, err := run("", time.Minute, "git"); !errors.Is(err, errProbeBudget) {
		t.Fatalf("err = %v", err)
	}
	if _, err := run("", time.Minute, "git"); !errors.Is(err, errProbeBudget) {
		t.Fatalf("after the deadline: err = %v", err)
	}
}

func TestExecRunnerTakesTheAnswerOfACommandThatLeftAChildHoldingThePipe(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	begin := time.Now()
	out, err := ExecRunner(t.TempDir(), 10*time.Second, "sh", "-c", "sleep 5 & echo /repo")
	if took := time.Since(begin); took > 3*time.Second {
		t.Fatalf("took %v", took)
	}
	if err != nil || out != "/repo" {
		t.Fatalf("out %q, err %v: the answer was given, a lingering child does not undo it", out, err)
	}
}
