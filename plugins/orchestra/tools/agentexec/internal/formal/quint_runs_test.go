package formal

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/plan"
)

// qrunsScript is the fake quint. It logs its arguments, reads the seed from
// them, and answers with the first rule whose pattern the arguments contain.
const qrunsScript = `#!/bin/sh
args="$*"
printf '%s\n' "$args" >> 'LOG'
seed=$(printf '%s' "$args" | sed 's/.*--seed \([0-9]*\).*/\1/')
case "$args" in
RULES
  *) echo "fake quint: no rule for $args" >&2; exit 99 ;;
esac
`

// qrunsRule answers the calls whose arguments contain pattern. The body is
// shell that runs in place of quint.
type qrunsRule struct{ pattern, body string }

// qrunsFake writes the fake quint into a bin directory and returns that
// directory and the log that the fake appends each call to.
func qrunsFake(t *testing.T, rules ...qrunsRule) (bin, log string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake quint is a POSIX shell script")
	}
	dir := t.TempDir()
	log = filepath.Join(dir, "calls.log")
	bin = filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, r := range rules {
		b.WriteString("  *'" + r.pattern + "'*) " + r.body + " ;;\n")
	}
	script := strings.NewReplacer("LOG", log, "RULES", b.String()).Replace(qrunsScript)
	if err := os.WriteFile(filepath.Join(bin, "quint"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, log
}

// qrunsWrite writes text into a new directory as name and returns the path.
func qrunsWrite(t *testing.T, name, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// qrunsSeedTraces writes, for each seed, a one-state trace whose n is seed*10,
// as s-<seed>.itf.json in a new directory, and returns the directory.
func qrunsSeedTraces(t *testing.T, seeds ...int) string {
	t.Helper()
	dir := t.TempDir()
	for _, s := range seeds {
		name := filepath.Join(dir, fmt.Sprintf("s-%d.itf.json", s))
		if err := os.WriteFile(name, []byte(qrunsTrace(s*10)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// qrunsSeedCopy copies the trace of the call's seed to run_0.itf.json.
func qrunsSeedCopy(dir string) string {
	return "cp '" + dir + "/s-'\"$seed\"'.itf.json' run_0.itf.json"
}

// qrunsViolate ends a call the way quint run does when an invariant breaks.
func qrunsViolate(copy string) string {
	return copy + "; echo '[violation] Found an issue'; exit 1"
}

// qrunsRefCopy copies each path to run_<index>.itf.json and ends cleanly.
func qrunsRefCopy(paths ...string) string {
	var parts []string
	for i, p := range paths {
		parts = append(parts, fmt.Sprintf("cp '%s' run_%d.itf.json", p, i))
	}
	return strings.Join(append(parts, "exit 0"), "; ")
}

// qrunsTrace is a one-state trace whose only variable is n.
func qrunsTrace(n int) string {
	return fmt.Sprintf(`{"#meta":{},"vars":["n"],"states":[{"#meta":{},"mbt::actionTaken":"init","mbt::nondetPicks":{},"n":%d}]}`, n)
}

// qrunsSource is the source of a model without replay declarations.
const qrunsSource = "module model {\n  var n: int\n}\n"

// qrunsJob writes source into a new tree as model.qnt and returns the job for
// the spec check, which gets the ID model.
func qrunsJob(t *testing.T, check plan.SpecCheck, source string) Job {
	t.Helper()
	tree := t.TempDir()
	if err := os.WriteFile(filepath.Join(tree, "model.qnt"), []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	check.ID = "model"
	check.Source = "model.qnt"
	return Job{Tree: tree, Check: check}
}

// qrunsRuns is the runs description of a check that asks for count reference runs.
func qrunsRuns(count int) *plan.Runs {
	return &plan.Runs{File: "runs.jsonl", Count: count, Steps: 3, Seed: 7}
}

// qrunsGenerate runs Generate with the fake in bin first on PATH.
func qrunsGenerate(bin string, j Job) ([]byte, error) {
	return quintTool{}.Generate(context.Background(), Located{Version: quintVersion, Bin: []string{bin}}, j)
}

// qrunsCount returns how many calls in the log contain text.
func qrunsCount(t *testing.T, log, text string) int {
	t.Helper()
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(data), text)
}

// qrunsWant is the one-line run of a one-state trace whose n is n.
func qrunsWant(id, reach string, seed int64, n int, variant string) string {
	return fmt.Sprintf(`{"id":"%s","reach":"%s","seed":%d,"steps":[{"action":"init","picks":{},"state":{"n":%d}}],"variant":"%s"}`+"\n",
		id, reach, seed, n, variant)
}

// qrunsValues is a trace with one value of each form the translation handles.
const qrunsValues = `{"#meta":{},"vars":["b"],"states":[{"#meta":{"index":0},"mbt::actionTaken":"init","mbt::nondetPicks":{},"b":true,"big":{"#bigint":"9223372036854775808"},"e":{"#map":[]},"m":{"#map":[[{"#bigint":"1"},"x"],["b","y"]]},"owner":{"#map":[["a",{"tag":"None","value":{"#tup":[]}}]]},"pay":{"tag":"Some","value":5},"small":{"#bigint":"-7"},"sum":{"tag":"Some","value":{"#tup":[]}},"t":{"#tup":[1,"a"]}},{"#meta":{"index":1},"mbt::actionTaken":"finish","mbt::nondetPicks":{"p":{"tag":"Some","value":"A"},"q":{"tag":"None","value":{"#tup":[]}}},"b":false}]}`

// qrunsValuesLine is the run that qrunsValues translates to.
const qrunsValuesLine = `{"id":"reference-001","reach":"","seed":7,"steps":[{"action":"init","picks":{},"state":{"b":true,"big":"9223372036854775808","e":{},"m":[["b","y"],[1,"x"]],"owner":{"a":"None"},"pay":{"tag":"Some","value":5},"small":-7,"sum":"Some","t":[1,"a"]}},{"action":"finish","picks":{"p":"A"},"state":{"b":false}}],"variant":"reference"}` + "\n"

// qrunsSetTrace is a one-state trace whose q is the set of items, in the order given.
func qrunsSetTrace(items string) string {
	return fmt.Sprintf(`{"#meta":{},"vars":["q"],"states":[{"mbt::actionTaken":"init","mbt::nondetPicks":{},"q":{"#set":[%s]}}]}`, items)
}

func TestQuintRunsDeterministicBytes(t *testing.T) {
	ref := qrunsWrite(t, "ref.itf.json", qrunsTrace(0))
	bin, _ := qrunsFake(t, qrunsRule{"--n-traces", qrunsRefCopy(ref)})
	j := qrunsJob(t, plan.SpecCheck{Runs: qrunsRuns(1)}, qrunsSource)
	first, err := qrunsGenerate(bin, j)
	if err != nil {
		t.Fatal(err)
	}
	second, err := qrunsGenerate(bin, j)
	if err != nil {
		t.Fatal(err)
	}
	if string(first) != string(second) {
		t.Errorf("two calls gave different bytes:\n%s\n%s", first, second)
	}
}

func TestQuintRunsSetOrderDoesNotChange(t *testing.T) {
	want := `{"id":"reference-001","reach":"","seed":7,"steps":[{"action":"init","picks":{},"state":{"q":[10,2]}}],"variant":"reference"}` + "\n"
	orders := []string{`{"#bigint":"2"},{"#bigint":"10"}`, `{"#bigint":"10"},{"#bigint":"2"}`}
	for _, items := range orders {
		ref := qrunsWrite(t, "ref.itf.json", qrunsSetTrace(items))
		bin, _ := qrunsFake(t, qrunsRule{"--n-traces", qrunsRefCopy(ref)})
		got, err := qrunsGenerate(bin, qrunsJob(t, plan.SpecCheck{Runs: qrunsRuns(1)}, qrunsSource))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want {
			t.Errorf("set written as %s:\ngot  %s\nwant %s", items, got, want)
		}
	}
}

func TestQuintRunsValueForms(t *testing.T) {
	ref := qrunsWrite(t, "ref.itf.json", qrunsValues)
	bin, _ := qrunsFake(t, qrunsRule{"--n-traces", qrunsRefCopy(ref)})
	got, err := qrunsGenerate(bin, qrunsJob(t, plan.SpecCheck{Runs: qrunsRuns(1)}, qrunsSource))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != qrunsValuesLine {
		t.Errorf("translation:\ngot  %s\nwant %s", got, qrunsValuesLine)
	}
}

// A replay reads the same variable name from the design and from every broken variant.
func TestQuintRunsVariableNames(t *testing.T) {
	steps, err := qrunsSteps([]byte(`{"states":[{"#meta":{"index":0},"mbt::actionTaken":"init","mbt::nondetPicks":{},` +
		`"sched::scheduler::s":1,"a::x":2,"b::x":3,"y":4}]}`))
	if err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(steps[0].(map[string]any)["state"])
	if want := `{"a::x":2,"b::x":3,"s":1,"y":4}`; string(got) != want {
		t.Errorf("state = %s, want %s", got, want)
	}
}

func TestQuintRunsInitOnlyWhenDeclared(t *testing.T) {
	ref := qrunsWrite(t, "ref.itf.json", `{"#meta":{},"vars":["n"],"states":[{"mbt::actionTaken":"something","mbt::nondetPicks":{},"n":0}]}`)
	cases := []struct {
		name, source string
		wantFlags    bool
	}{
		{"declared", "module model {\n  action replayInit = n' = 0\n  action replayStep = n' = n\n}\n", true},
		{"commented", "module model {\n  // action replayInit = n' = 0\n  /* action replayStep = n' = n */\n}\n", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			bin, log := qrunsFake(t, qrunsRule{"--n-traces", qrunsRefCopy(ref)})
			got, err := qrunsGenerate(bin, qrunsJob(t, plan.SpecCheck{Runs: qrunsRuns(1)}, c.source))
			if err != nil {
				t.Fatal(err)
			}
			data, _ := os.ReadFile(log)
			hasFlags := strings.Contains(string(data), "--init replayInit --step replayStep")
			if hasFlags != c.wantFlags {
				t.Errorf("flags in the call: %v, want %v; calls:\n%s", hasFlags, c.wantFlags, data)
			}
			if want := qrunsWant("reference-001", "", 7, 0, "reference"); string(got) != want {
				t.Errorf("first step should be init:\ngot  %s\nwant %s", got, want)
			}
		})
	}
}

func TestQuintRunsOrderSeedsAndIDs(t *testing.T) {
	ref0 := qrunsWrite(t, "r0.itf.json", qrunsTrace(0))
	ref1 := qrunsWrite(t, "r1.itf.json", qrunsTrace(1))
	seeds := qrunsSeedTraces(t, 4, 5, 6, 7, 8, 9, 10, 11)
	bin, _ := qrunsFake(t,
		qrunsRule{"--n-traces", qrunsRefCopy(ref0, ref1)},
		qrunsRule{"--main bad", qrunsViolate(qrunsSeedCopy(seeds))},
		qrunsRule{"--invariants not(c)", qrunsViolate(qrunsSeedCopy(seeds))},
	)
	runs := qrunsRuns(2)
	runs.Seed = 3
	j := qrunsJob(t, plan.SpecCheck{Claims: []plan.Claim{{Name: "inv"}}, Reach: []string{"c"}, Broken: []string{"bad"}, Runs: runs}, qrunsSource)
	got, err := qrunsGenerate(bin, j)
	if err != nil {
		t.Fatal(err)
	}
	want := qrunsWant("reference-001", "", 3, 0, "reference") +
		qrunsWant("reference-002", "", 3, 1, "reference") +
		qrunsWant("reference-003", "c", 4, 40, "reference") +
		qrunsWant("reference-004", "c", 5, 50, "reference") +
		qrunsWant("reference-005", "c", 6, 60, "reference") +
		qrunsWant("reference-006", "c", 7, 70, "reference") +
		qrunsWant("reference-007", "c", 8, 80, "reference") +
		qrunsWant("bad-001", "", 9, 90, "bad") +
		qrunsWant("bad-002", "", 10, 100, "bad") +
		qrunsWant("bad-003", "", 11, 110, "bad")
	if string(got) != want {
		t.Errorf("runs:\ngot  %s\nwant %s", got, want)
	}
}

func TestQuintRunsNoViolationEndsClass(t *testing.T) {
	ref := qrunsWrite(t, "ref.itf.json", qrunsTrace(0))
	seeds := qrunsSeedTraces(t, 8, 9)
	// The trace is written even though the call does not violate: it must be ignored.
	clean := qrunsSeedCopy(seeds) + "; exit 0"
	bin, log := qrunsFake(t,
		qrunsRule{"--n-traces", qrunsRefCopy(ref)},
		qrunsRule{"--invariants not(c)", clean},
		qrunsRule{"--main bad", clean},
	)
	j := qrunsJob(t, plan.SpecCheck{Claims: []plan.Claim{{Name: "inv"}}, Reach: []string{"c"}, Broken: []string{"bad"}, Runs: qrunsRuns(1)}, qrunsSource)
	got, err := qrunsGenerate(bin, j)
	if err != nil {
		t.Fatalf("a call without a violation is not an error: %v", err)
	}
	if want := qrunsWant("reference-001", "", 7, 0, "reference"); string(got) != want {
		t.Errorf("runs:\ngot  %s\nwant %s", got, want)
	}
	if n := qrunsCount(t, log, "not(c)"); n != 1 {
		t.Errorf("reach class called %d times, want 1", n)
	}
	if n := qrunsCount(t, log, "--main bad"); n != 1 {
		t.Errorf("broken variant called %d times, want 1", n)
	}
}

func TestQuintRunsRedrawsStopAfterForty(t *testing.T) {
	ref := qrunsWrite(t, "ref.itf.json", qrunsTrace(0))
	// Every draw violates with the run already kept, so each one is a redraw.
	bin, log := qrunsFake(t,
		qrunsRule{"--n-traces", qrunsRefCopy(ref)},
		qrunsRule{"--invariants not(c)", qrunsViolate("cp '" + ref + "' run_0.itf.json")},
	)
	j := qrunsJob(t, plan.SpecCheck{Claims: []plan.Claim{{Name: "inv"}}, Reach: []string{"c"}, Runs: qrunsRuns(1)}, qrunsSource)
	got, err := qrunsGenerate(bin, j)
	if err != nil {
		t.Fatalf("a class that only repeats a kept run is not an error: %v", err)
	}
	if want := qrunsWant("reference-001", "", 7, 0, "reference"); string(got) != want {
		t.Errorf("runs:\ngot  %s\nwant %s", got, want)
	}
	// One draw, then 40 redraws, before the class ends.
	if n := qrunsCount(t, log, "not(c)"); n != 41 {
		t.Errorf("reach class called %d times, want 41", n)
	}
}

func TestQuintRunsBrokenNeedsInvariants(t *testing.T) {
	ref := qrunsWrite(t, "ref.itf.json", qrunsTrace(0))
	// The claim is temporal, so no invariant is left for a broken variant to violate.
	bin, log := qrunsFake(t, qrunsRule{"--n-traces", qrunsRefCopy(ref)})
	source := "module model {\n  temporal live = true\n}\n"
	j := qrunsJob(t, plan.SpecCheck{Claims: []plan.Claim{{Name: "live"}}, Broken: []string{"bad"}, Runs: qrunsRuns(1)}, source)
	if _, err := qrunsGenerate(bin, j); err != nil {
		t.Fatal(err)
	}
	if n := qrunsCount(t, log, "--main bad"); n != 0 {
		t.Errorf("broken variant called %d times without an invariant, want 0", n)
	}
}

func TestQuintRunsToolErrorIsError(t *testing.T) {
	bin, _ := qrunsFake(t, qrunsRule{"--n-traces", "echo boom >&2; exit 1"})
	got, err := qrunsGenerate(bin, qrunsJob(t, plan.SpecCheck{Runs: qrunsRuns(1)}, qrunsSource))
	if err == nil || !strings.Contains(err.Error(), "quint run:") || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("error = %v, want a quint run error that shows the output", err)
	}
	if got != nil {
		t.Errorf("runs file = %q, want none", got)
	}
}

func TestQuintRunsNoTraceIsError(t *testing.T) {
	bin, _ := qrunsFake(t, qrunsRule{"--n-traces", "exit 0"})
	got, err := qrunsGenerate(bin, qrunsJob(t, plan.SpecCheck{Runs: qrunsRuns(1)}, qrunsSource))
	if err == nil || err.Error() != "quint run: no trace was written" {
		t.Fatalf("error = %v, want quint run: no trace was written", err)
	}
	if got != nil {
		t.Errorf("runs file = %q, want none", got)
	}
}

func TestQuintRunsNoRunsIsError(t *testing.T) {
	_, err := quintTool{}.Generate(context.Background(), Located{}, qrunsJob(t, plan.SpecCheck{}, qrunsSource))
	if err == nil || err.Error() != "check model asks for no runs" {
		t.Fatalf("error = %v, want check model asks for no runs", err)
	}
}
