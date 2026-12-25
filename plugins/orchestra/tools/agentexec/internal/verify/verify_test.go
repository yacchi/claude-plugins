package verify

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/formal"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/plan"
)

// shellCheck is a spec check whose command is the given shell script.
func shellCheck(run string) plan.SpecCheck {
	return plan.SpecCheck{ID: "replay", Run: run, TimeoutSeconds: 10}
}

func TestJudgeReferenceMistakes(t *testing.T) {
	p1 := plan.Want{Obligation: "reference", Property: "P1", Means: "replay"}
	tests := []struct {
		name    string
		run     commandRun
		outcome string
		size    int
		note    string
	}{
		{"exit 0 with no record is refuted", commandRun{}, formal.Refuted, 0, "no record with at least one case for P1"},
		{"a record with zero cases is not a check", commandRun{Records: []Record{{Property: "P1", Outcome: formal.NoCounterexample}}}, formal.Refuted, 0, "no record with at least one case for P1"},
		{"a record of another property is ignored", commandRun{Records: []Record{{Property: "P9", Outcome: formal.NoCounterexample, Cases: 5}}}, formal.Refuted, 0, "no record with at least one case for P1"},
		{"a passing record counts its cases", commandRun{Records: []Record{{Property: "P1", Outcome: formal.NoCounterexample, Cases: 65, Note: "ok"}}}, formal.NoCounterexample, 65, "ok"},
		{"a non-zero exit refutes a passing record", commandRun{Exit: 3, Records: []Record{{Property: "P1", Outcome: formal.NoCounterexample, Cases: 65}}}, formal.Refuted, 65, "the command exited 3"},
		{"a refuted record gives its note", commandRun{Exit: 0, Records: []Record{{Property: "P1", Outcome: formal.Refuted, Cases: 4, Note: "two owners"}}}, formal.Refuted, 4, "two owners"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := judgeCommand([]plan.Want{p1}, shellCheck(""), tc.run, 0)
			if len(got) != 1 {
				t.Fatalf("got %d results, want 1", len(got))
			}
			r := got[0]
			if r.Outcome != tc.outcome || r.Extent.Size != tc.size || r.Note != tc.note {
				t.Errorf("got outcome %q size %d note %q; want %q %d %q", r.Outcome, r.Extent.Size, r.Note, tc.outcome, tc.size, tc.note)
			}
			if r.Extent.Classes == nil {
				t.Error("Extent.Classes is nil")
			}
		})
	}
}

func TestJudgeBrokenMistakes(t *testing.T) {
	broken := plan.Want{Obligation: "broken:ignoreOwner", Means: "replay"}
	ce := Record{Property: "P1", Outcome: formal.Refuted, Cases: 3, Counterexample: "two owners", Note: "x"}
	tests := []struct {
		name    string
		run     commandRun
		outcome string
		note    string
		ce      any
	}{
		{"a crash without a counterexample survives", commandRun{Exit: 2, Tail: "boom"}, formal.Survived, "the run failed without a counterexample", "boom"},
		{"a counterexample with exit 0 survives", commandRun{Exit: 0, Records: []Record{ce}}, formal.Survived, "the run reported a counterexample but exited 0", nil},
		{"a clean exit with no record survives", commandRun{Exit: 0}, formal.Survived, "the check passed with the wrong variant", nil},
		{"a failure with a counterexample is killed", commandRun{Exit: 1, Records: []Record{ce}}, formal.Killed, "", "two owners"},
		{"a refutation without a counterexample is not a kill", commandRun{Exit: 1, Records: []Record{{Property: "P1", Outcome: formal.Refuted, Note: "n"}}}, formal.Survived, "the run failed without a counterexample", nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := judgeCommand([]plan.Want{broken}, shellCheck(""), tc.run, 0)[0]
			if r.Outcome != tc.outcome || r.Note != tc.note {
				t.Errorf("got %q note %q; want %q note %q", r.Outcome, r.Note, tc.outcome, tc.note)
			}
			if tc.ce == nil && r.Counterexample != nil || tc.ce != nil && r.Counterexample != tc.ce {
				t.Errorf("counterexample %v; want %v", r.Counterexample, tc.ce)
			}
		})
	}
}

func TestJudgeReachCountsSumAndMinReach(t *testing.T) {
	reach := plan.Want{Obligation: "reach:contended"}
	tests := []struct {
		name    string
		records []Record
		outcome string
		note    string
	}{
		{"four is unreached", []Record{{Property: "P1", Outcome: formal.NoCounterexample, Cases: 9, Classes: map[string]int{"contended": 4}}}, formal.Unreached, "counted 4 times, 5 are needed"},
		{"five is reached", []Record{{Property: "P1", Outcome: formal.NoCounterexample, Cases: 9, Classes: map[string]int{"contended": 5}}}, formal.Reached, ""},
		{"counts are summed over records", []Record{
			{Property: "P1", Outcome: formal.NoCounterexample, Cases: 2, Classes: map[string]int{"contended": 2}},
			{Property: "P1", Outcome: formal.NoCounterexample, Cases: 3, Classes: map[string]int{"contended": 3}},
		}, formal.Reached, ""},
		{"a record of another property is not counted", []Record{{Property: "P9", Outcome: formal.NoCounterexample, Cases: 9, Classes: map[string]int{"contended": 9}}}, formal.Unreached, "counted 0 times, 5 are needed"},
	}
	p1 := plan.Want{Obligation: "reference", Property: "P1", Means: "replay"}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			run := commandRun{Exit: 0, Records: tc.records}
			got := judgeCommand([]plan.Want{p1, reach}, shellCheck(""), run, 0)
			r := got[1]
			if r.Outcome != tc.outcome || r.Note != tc.note {
				t.Errorf("got %q note %q; want %q note %q", r.Outcome, r.Note, tc.outcome, tc.note)
			}
		})
	}
}

func TestJudgeNotRunNotRefuted(t *testing.T) {
	tests := []struct {
		name string
		run  commandRun
		note string
	}{
		{"exit 127 is not run", commandRun{Exit: 127, Tail: "sh: 1: nosuch: not found"}, "command not found (exit 127): sh: 1: nosuch: not found"},
		{"a timeout is not run", commandRun{Exit: -1, TimedOut: true}, "timed out after 10 seconds"},
		{"a command that did not start is not run", commandRun{Err: os.ErrNotExist}, "did not start: file does not exist"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			check := shellCheck("")
			check.TimeoutSeconds = 10
			r := judgeCommand([]plan.Want{{Obligation: "broken:x", Means: "replay"}}, check, tc.run, 0)[0]
			if r.Outcome != formal.NotRun || r.Note != tc.note {
				t.Errorf("got %q note %q; want not-run note %q", r.Outcome, r.Note, tc.note)
			}
		})
	}
}

func TestJudgeImplementation(t *testing.T) {
	types := plan.Want{Obligation: "implementation", Means: "types"}
	pbt := plan.Want{Obligation: "implementation", Property: "P1", Means: "pbt"}
	if r := judgeCommand([]plan.Want{types}, shellCheck(""), commandRun{Exit: 0}, 0)[0]; r.Outcome != formal.Holds || r.Extent.Domain != "existing suite" {
		t.Errorf("exit 0 types: got %q domain %q; want holds on the existing suite", r.Outcome, r.Extent.Domain)
	}
	r := judgeCommand([]plan.Want{types}, shellCheck(""), commandRun{Exit: 1, Tail: "type error"}, 0)[0]
	if r.Outcome != formal.Refuted || r.Note != "the command exited 1" || r.Counterexample != "type error" {
		t.Errorf("exit 1 types: got %q note %q counterexample %v", r.Outcome, r.Note, r.Counterexample)
	}
	// Other means judge their records, as a reference does.
	if r := judgeCommand([]plan.Want{pbt}, shellCheck(""), commandRun{Exit: 0}, 0)[0]; r.Outcome != formal.Refuted {
		t.Errorf("pbt with no record: got %q; want refuted", r.Outcome)
	}
}

func TestJudgeBadLinesNoted(t *testing.T) {
	p1 := plan.Want{Obligation: "reference", Property: "P1", Means: "replay"}
	run := commandRun{Records: []Record{{Property: "P1", Outcome: formal.NoCounterexample, Cases: 1, Note: "ok"}}, Bad: 2}
	r := judgeCommand([]plan.Want{p1}, shellCheck(""), run, 0)[0]
	if r.Outcome != formal.NoCounterexample || r.Note != "ok; lines of ORCHESTRA_VERIFY_OUT that are no record: 2" {
		t.Errorf("got %q note %q", r.Outcome, r.Note)
	}
}

func TestJudgeSecondsOnFirstResult(t *testing.T) {
	wants := []plan.Want{{Obligation: "reference", Property: "P1", Means: "replay"}, {Obligation: "reach:x"}}
	got := judgeCommand(wants, shellCheck(""), commandRun{}, 2.5)
	if got[0].Seconds != 2.5 || got[1].Seconds != 0 {
		t.Errorf("seconds %v %v; want 2.5 and 0", got[0].Seconds, got[1].Seconds)
	}
}

func TestLine(t *testing.T) {
	tests := []struct {
		name string
		r    formal.Result
		want string
	}{
		{"replay reference", formal.Result{Check: "replay", Property: "P1", Means: "replay", Obligation: "reference", Outcome: formal.NoCounterexample,
			Extent: formal.Extent{Domain: "generated runs", Size: 65}}, "P1 replay reference: no counterexample in 65 generated runs"},
		{"model-check claim with bound", formal.Result{Check: "m", Property: "P1", Means: "model-check", Obligation: "claim:neverTwo", Outcome: formal.NoCounterexample,
			Extent: formal.Extent{Domain: "every reachable state", Size: 5120, Bound: "3 clients, one crash"}}, "P1 model-check claim:neverTwo: no counterexample in every reachable state (5120), bound: 3 clients, one crash"},
		{"proof", formal.Result{Check: "p", Property: "P2", Means: "proof", Obligation: "claim:x", Outcome: formal.Proved, Extent: formal.Extent{Domain: "all inputs"}}, "P2 proof claim:x: proved for all inputs"},
		{"broken variant named by its check", formal.Result{Check: "replay", Means: "replay", Obligation: "broken:ignoreOwner", Outcome: formal.Survived, Note: "the check passed with the wrong variant"},
			"replay replay broken:ignoreOwner: survived: the check passed with the wrong variant"},
		{"no size, no bound", formal.Result{Check: "c", Property: "P1", Means: "model-check", Obligation: "reference", Outcome: formal.NoCounterexample, Extent: formal.Extent{Domain: "every reachable state"}},
			"P1 model-check reference: no counterexample in every reachable state"},
		{"holds on an existing suite", formal.Result{Check: "c", Property: "P1", Means: "types", Obligation: "implementation", Outcome: formal.Holds, Extent: formal.Extent{Domain: "existing suite"}},
			"P1 types implementation: holds (existing suite)"},
		{"holds with no domain", formal.Result{Check: "c", Property: "P1", Means: "types", Obligation: "implementation", Outcome: formal.Holds}, "P1 types implementation: holds"},
		{"not run shows its note", formal.Result{Check: "c", Property: "P1", Means: "replay", Obligation: "reference", Outcome: formal.NotRun, Note: "timed out after 300 seconds"},
			"P1 replay reference: not run: timed out after 300 seconds"},
		{"a passing result hides its note", formal.Result{Check: "c", Property: "P1", Means: "replay", Obligation: "reference", Outcome: formal.NoCounterexample, Extent: formal.Extent{Domain: "generated runs", Size: 1}, Note: "ok"},
			"P1 replay reference: no counterexample in 1 generated runs"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := Line(tc.r); got != tc.want {
				t.Errorf("Line = %q\nwant    %q", got, tc.want)
			}
		})
	}
}

func TestExcerpt(t *testing.T) {
	passed := formal.Result{Check: "c", Property: "P1", Means: "replay", Obligation: "reference", Outcome: formal.NoCounterexample}
	if got := Excerpt([]formal.Result{passed}); got != "" {
		t.Errorf("all passed: Excerpt = %q; want empty", got)
	}
	var long []string
	for i := 0; i < 50; i++ {
		long = append(long, "line")
	}
	failed := formal.Result{Check: "c", Property: "P1", Means: "replay", Obligation: "reference", Outcome: formal.Refuted, Note: "bad", Counterexample: strings.Join(long, "\n")}
	got := strings.Split(Excerpt([]formal.Result{passed, failed}), "\n")
	if got[0] != "P1 replay reference: refuted: bad" || len(got) != 41 {
		t.Errorf("Excerpt has %d lines, first %q; want the line and 40 lines of counterexample", len(got), got[0])
	}
	structured := formal.Result{Check: "c", Property: "P1", Means: "replay", Obligation: "reference", Outcome: formal.Refuted, Note: "n", Counterexample: map[string]any{"a": 1}}
	if !strings.Contains(Excerpt([]formal.Result{structured}), "\"a\": 1") {
		t.Errorf("structured counterexample not rendered as indented JSON")
	}
}

func TestRunCommandGivesVariablesEnvAndCwd(t *testing.T) {
	tree := t.TempDir()
	if err := os.Mkdir(filepath.Join(tree, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	c := shellCheck(`printf '{"property":"P1","outcome":"no-counterexample","cases":1,"note":"%s|%s|%s"}\n' "$ORCHESTRA_VERIFY" "$ORCHESTRA_VERIFY_VARIANT" "$VERIFY_TEST_KEY" >> "$ORCHESTRA_VERIFY_OUT"; : > here.txt`)
	c.Cwd = "sub"
	env := []string{"PATH=" + os.Getenv("PATH"), "VERIFY_TEST_KEY=given"}
	run := runCommand(tree, c, env, "spec", "reference")
	if run.Err != nil || run.Exit != 0 {
		t.Fatalf("run: err %v exit %d", run.Err, run.Exit)
	}
	if _, err := os.Stat(filepath.Join(tree, "sub", "here.txt")); err != nil {
		t.Errorf("command did not run in its cwd: %v", err)
	}
	if len(run.Records) != 1 || run.Records[0].Note != "spec|reference|given" {
		t.Errorf("records %+v; want one record noting spec|reference|given", run.Records)
	}
}

func TestRunCommandCountsBadLines(t *testing.T) {
	c := shellCheck(`printf 'not json\n{"property":"P1","outcome":"no-counterexample","cases":1}\n[]\n' >> "$ORCHESTRA_VERIFY_OUT"`)
	run := runCommand(t.TempDir(), c, []string{"PATH=" + os.Getenv("PATH")}, "spec", "reference")
	if len(run.Records) != 1 || run.Bad != 2 {
		t.Errorf("records %d, bad %d; want 1 record and 2 bad lines", len(run.Records), run.Bad)
	}
}

func TestRunCommandMissingCwdDidNotStart(t *testing.T) {
	c := shellCheck("true")
	c.Cwd = "no-such-dir"
	run := runCommand(t.TempDir(), c, []string{"PATH=" + os.Getenv("PATH")}, "spec", "reference")
	if run.Err == nil {
		t.Fatal("missing cwd: Err is nil")
	}
	if r := judgeCommand([]plan.Want{{Obligation: "reference", Property: "P1", Means: "replay"}}, c, run, 0)[0]; r.Outcome != formal.NotRun || !strings.HasPrefix(r.Note, "did not start: ") {
		t.Errorf("got %q note %q; want not-run, did not start", r.Outcome, r.Note)
	}
}

func TestRunCommandNotFoundIsNotRun(t *testing.T) {
	c := shellCheck("verify-no-such-command-xyz")
	run := runCommand(t.TempDir(), c, []string{"PATH=" + os.Getenv("PATH")}, "spec", "reference")
	if run.Exit != 127 {
		t.Fatalf("exit %d; want 127", run.Exit)
	}
	r := judgeCommand([]plan.Want{{Obligation: "reference", Property: "P1", Means: "replay"}}, c, run, 0)[0]
	if r.Outcome != formal.NotRun || !strings.HasPrefix(r.Note, "command not found (exit 127): ") {
		t.Errorf("got %q note %q; want not-run, command not found", r.Outcome, r.Note)
	}
}

func TestRunCommandTimeoutIsNotRun(t *testing.T) {
	c := plan.SpecCheck{ID: "replay", Run: "sleep 30", TimeoutSeconds: 1}
	run := runCommand(t.TempDir(), c, []string{"PATH=" + os.Getenv("PATH")}, "spec", "reference")
	if !run.TimedOut {
		t.Fatal("TimedOut is false for a command over its timeout")
	}
	r := judgeCommand([]plan.Want{{Obligation: "reference", Property: "P1", Means: "replay"}}, c, run, 0)[0]
	if r.Outcome != formal.NotRun || r.Note != "timed out after 1 seconds" {
		t.Errorf("got %q note %q; want not-run, timed out", r.Outcome, r.Note)
	}
}

func TestRunCommandBackgroundChildDoesNotHang(t *testing.T) {
	c := shellCheck("sleep 60 &")
	run := runCommand(t.TempDir(), c, []string{"PATH=" + os.Getenv("PATH")}, "spec", "implementation")
	if run.Err != nil || run.Exit != 0 || run.TimedOut {
		t.Errorf("err %v exit %d timed out %v; want a clean exit 0", run.Err, run.Exit, run.TimedOut)
	}
}

func TestAppendRecordWritesOneLine(t *testing.T) {
	if err := AppendRecord("", Record{Property: "P1"}); err != nil {
		t.Fatalf("empty path: %v", err)
	}
	path := filepath.Join(t.TempDir(), "records.jsonl")
	for _, r := range []Record{
		{Property: "P1", Outcome: formal.NoCounterexample, Cases: 2},
		{Property: "P1", Outcome: formal.Refuted, Counterexample: "A"},
	} {
		if err := AppendRecord(path, r); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], `"classes":{}`) || !strings.Contains(lines[1], `"counterexample":"A"`) {
		t.Errorf("records file:\n%s", data)
	}
}
