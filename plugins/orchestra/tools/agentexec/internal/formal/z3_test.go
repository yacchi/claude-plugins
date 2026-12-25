package formal

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/plan"
)

// z3ClaimA is a claim with its goal, the shape most tests start from.
const z3ClaimA = "(echo \"claim a\")\n(assert (! false :named goal))\n(check-sat)\n"

// z3Fake writes a fake z3 that prints the given output for the run it is handed.
// The three runs differ only in their file, so the file picks the output: a copy
// with (get-model) gets model, a file with a goal gets plain, and anything else
// gets goalless, which defaults to plain. Every file it is handed is appended to
// runs.txt in the returned directory. exit is the status it returns.
func z3Fake(t *testing.T, plain, model, goalless string, exit int) (Located, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake z3 is a shell script")
	}
	dir := t.TempDir()
	if goalless == "" {
		goalless = plain
	}
	files := map[string]string{"plain.txt": plain, "model.txt": model, "goalless.txt": goalless}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	script := fmt.Sprintf(`#!/bin/sh
dir='%s'
cat "$3" >> "$dir/runs.txt"
echo "--end--" >> "$dir/runs.txt"
if grep -q '(get-model)' "$3"; then cat "$dir/model.txt"
elif grep -q ':named goal' "$3"; then cat "$dir/plain.txt"
else cat "$dir/goalless.txt"; fi
exit %d
`, dir, exit)
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "z3"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return Located{Version: z3Version, Bin: []string{bin}}, dir
}

// z3Run checks one source with the fake solver. It returns the results and the
// files the solver was handed. An empty src writes no file.
func z3Run(t *testing.T, src, plain, model, goalless string, exit int, wants ...plan.Want) ([]Result, string) {
	t.Helper()
	l, dir := z3Fake(t, plain, model, goalless, exit)
	tree := t.TempDir()
	if src != "" {
		if err := os.WriteFile(filepath.Join(tree, "spec.smt2"), []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	j := Job{
		Tree:  tree,
		Check: plan.SpecCheck{ID: "c", Source: "spec.smt2", Bound: "B", TimeoutSeconds: 30},
		Want:  wants,
	}
	results := z3Tool{}.Check(context.Background(), l, j)
	runs, _ := os.ReadFile(filepath.Join(dir, "runs.txt"))
	return results, string(runs)
}

// z3W is a want of the given obligation, such as "claim:a".
func z3W(obligation string) plan.Want {
	return plan.Want{Obligation: obligation, Property: "P1", Means: "solver"}
}

func TestSolverUnknownOrTimeoutIsNotAPass(t *testing.T) {
	cases := []struct {
		name, src, plain, goalless, note string
		want                             plan.Want
	}{
		{"claim unknown", z3ClaimA, "claim a\nunknown\n", "", "the solver gave up", z3W("claim:a")},
		{"broken timeout", "(echo \"broken b\")\n(check-sat)\n", "broken b\ntimeout\n", "", "the solver gave up", z3W("broken:b")},
		{"reach unknown", "(echo \"reach r\")\n(check-sat)\n", "reach r\nunknown\n", "", "the solver gave up", z3W("reach:r")},
		{"sound unknown", z3ClaimA, "", "claim a\nunknown\n", "the solver gave up", z3W("sound")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			results, _ := z3Run(t, c.src, c.plain, "", c.goalless, 0, c.want)
			r := results[0]
			if r.Outcome != NotRun || r.Passed() {
				t.Errorf("outcome %s passed %v, want not-run", r.Outcome, r.Passed())
			}
			if r.Note != c.note {
				t.Errorf("note %q, want %q", r.Note, c.note)
			}
		})
	}
}

func TestSolverAnswersBeforeTimeoutAreKept(t *testing.T) {
	src := z3ClaimA + "(echo \"claim b\")\n(assert (! false :named goal))\n(check-sat)\n"
	results, _ := z3Run(t, src, "claim a\nunsat\nclaim b\ntimeout\n", "", "", 0, z3W("claim:a"), z3W("claim:b"))
	if results[0].Outcome != Proved {
		t.Errorf("claim a: outcome %s, want proved", results[0].Outcome)
	}
	if results[1].Outcome != NotRun {
		t.Errorf("claim b: outcome %s, want not-run", results[1].Outcome)
	}
}

func TestSolverBadLabelStructureFailsWholeCheck(t *testing.T) {
	cases := []struct {
		name, src, note string
	}{
		{"label without check-sat", "(echo \"claim a\")\n(assert (! false :named goal))\n(echo \"claim b\")\n(check-sat)\n", `label "claim a" has no (check-sat)`},
		{"last label without check-sat", "(echo \"claim a\")\n(check-sat)\n(echo \"claim b\")\n", `label "claim b" has no (check-sat)`},
		{"two check-sat", "(echo \"claim a\")\n(check-sat)\n(check-sat)\n", `label "claim a" has two (check-sat)`},
		{"check-sat without label", "(check-sat)\n", "(check-sat) without a label"},
		{"check-sat-assuming", "(echo \"claim a\")\n(check-sat-assuming (p))\n", "(check-sat) without a label"},
		{"label given twice", "(echo \"claim a\")\n(check-sat)\n(echo \"claim a\")\n(check-sat)\n", `label "claim a" appears twice`},
		{"unbalanced", "(echo \"claim a\")\n(check-sat)\n(", "cannot read spec.smt2: unbalanced parentheses"},
		{"unterminated string", "(echo \"claim a\")\n(check-sat)\n(echo \"x)\n", "cannot read spec.smt2: unterminated string or symbol"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			results, runs := z3Run(t, c.src, "claim a\nunsat\n", "", "", 0, z3W("claim:a"), z3W("sound"))
			for i, r := range results {
				if r.Outcome != NotRun || r.Note != c.note {
					t.Errorf("result %d: outcome %s note %q, want not-run %q", i, r.Outcome, r.Note, c.note)
				}
			}
			if runs != "" {
				t.Errorf("solver was started for a broken file: %q", runs)
			}
		})
	}
}

func TestSolverPlanClaimMissingFromFileIsNotProved(t *testing.T) {
	results, _ := z3Run(t, z3ClaimA, "claim a\nunsat\n", "", "", 0, z3W("claim:zzz"), z3W("claim:a"))
	if results[0].Outcome != NotRun || results[0].Note != "no such label" {
		t.Errorf("claim zzz: outcome %s note %q, want not-run no such label", results[0].Outcome, results[0].Note)
	}
	if results[1].Outcome != Proved {
		t.Errorf("claim a: outcome %s, want proved", results[1].Outcome)
	}
}

func TestSolverErrorLineFailsWholeReading(t *testing.T) {
	src := z3ClaimA + "(echo \"broken b\")\n(check-sat)\n"
	plain := "claim a\nunsat\n(error \"line 9 column 2: unknown constant x\")\nbroken b\nsat\n"
	results, _ := z3Run(t, src, plain, "", "", 0, z3W("claim:a"), z3W("broken:b"))
	want := `(error "line 9 column 2: unknown constant x")`
	for i, r := range results {
		if r.Outcome != NotRun || r.Note != want {
			t.Errorf("result %d: outcome %s note %q, want not-run %q", i, r.Outcome, r.Note, want)
		}
	}
}

func TestSolverDelimitersInStringsAndSymbolsDoNotBreakSplit(t *testing.T) {
	src := "(declare-const |a(;b| Bool)\n" +
		"(assert (= \"x)(;\" \"x)(;\"))\n" +
		"(echo \"claim a\")\n" +
		"(assert (! (not |a(;b|) :named goal))\n" +
		"(check-sat)\n"
	results, _ := z3Run(t, src, "claim a\nunsat\n", "", "", 0, z3W("claim:a"))
	if results[0].Outcome != Proved {
		t.Errorf("outcome %s note %q, want proved", results[0].Outcome, results[0].Note)
	}
}

func TestSolverGoalRemovalTakesWholeCommand(t *testing.T) {
	src := "(declare-const x Int)\n" +
		"(echo \"claim a\")\n" +
		"(assert (> x 0))\n" +
		"(assert\n  (! (< x 0)\n     :named goal))\n" +
		"(check-sat)\n"
	results, runs := z3Run(t, src, "", "", "claim a\nsat\n", 0, z3W("sound"))
	if results[0].Outcome != Holds {
		t.Errorf("outcome %s note %q, want holds", results[0].Outcome, results[0].Note)
	}
	if !strings.Contains(runs, "(assert (> x 0))") {
		t.Errorf("the neighbour of the goal was removed:\n%s", runs)
	}
	if strings.Contains(runs, "(< x 0)") || strings.Contains(runs, "goal") {
		t.Errorf("part of the goal command was left:\n%s", runs)
	}
}

func TestSolverGoalMustBeTheWholeSymbolOutsideStrings(t *testing.T) {
	src := "(declare-const p Bool)\n" +
		"(echo \"claim a\")\n" +
		"(assert (! (not p) :named goal2))\n" +
		"(echo \":named goal\")\n" +
		"(check-sat)\n"
	results, _ := z3Run(t, src, "", "", "claim a\nsat\n", 0, z3W("sound"))
	if results[0].Outcome != Refuted || results[0].Note != "claim a asserts no goal" {
		t.Errorf("outcome %s note %q, want refuted claim a asserts no goal", results[0].Outcome, results[0].Note)
	}
}

func TestSolverContradictingPremisesRefuteSound(t *testing.T) {
	results, _ := z3Run(t, z3ClaimA, "", "", "claim a\nunsat\n", 0, z3W("sound"))
	want := "the premises of claim a contradict each other: anything follows from them"
	if results[0].Outcome != Refuted || results[0].Note != want {
		t.Errorf("outcome %s note %q, want refuted %q", results[0].Outcome, results[0].Note, want)
	}
}

func TestSolverBrokenUnsatSurvivesWithoutModel(t *testing.T) {
	src := "(echo \"broken b\")\n(check-sat)\n"
	results, runs := z3Run(t, src, "broken b\nunsat\n", "", "", 0, z3W("broken:b"))
	if results[0].Outcome != Survived {
		t.Errorf("outcome %s, want survived", results[0].Outcome)
	}
	if strings.Contains(runs, "(get-model)") {
		t.Errorf("a model was requested for an unsat answer:\n%s", runs)
	}
}

func TestSolverBrokenSatIsKilledWithCounterexample(t *testing.T) {
	src := "(echo \"broken b\")\n(check-sat)\n"
	results, _ := z3Run(t, src, "broken b\nsat\n", "broken b\nsat\n((p true))\n", "", 0, z3W("broken:b"))
	if results[0].Outcome != Killed {
		t.Fatalf("outcome %s, want killed", results[0].Outcome)
	}
	if results[0].Counterexample != "((p true))" {
		t.Errorf("counterexample %v, want ((p true))", results[0].Counterexample)
	}
}

func TestSolverClaimSatIsRefutedWithCounterexample(t *testing.T) {
	results, _ := z3Run(t, z3ClaimA, "claim a\nsat\n", "claim a\nsat\n((p false))\n", "", 0, z3W("claim:a"))
	if results[0].Outcome != Refuted {
		t.Fatalf("outcome %s, want refuted", results[0].Outcome)
	}
	if results[0].Counterexample != "((p false))" {
		t.Errorf("counterexample %v, want ((p false))", results[0].Counterexample)
	}
}

func TestSolverReachClasses(t *testing.T) {
	src := "(echo \"reach r\")\n(check-sat)\n"
	cases := []struct {
		answer  string
		outcome string
	}{
		{"sat", Reached},
		{"unsat", Unreached},
	}
	for _, c := range cases {
		results, _ := z3Run(t, src, "reach r\n"+c.answer+"\n", "", "", 0, z3W("reach:r"))
		if results[0].Outcome != c.outcome {
			t.Errorf("answer %s: outcome %s, want %s", c.answer, results[0].Outcome, c.outcome)
		}
	}
}

func TestSolverExitWithoutAnswerIsNotRun(t *testing.T) {
	src := "(echo \"broken b\")\n(check-sat)\n"
	results, _ := z3Run(t, src, "boom", "", "", 3, z3W("broken:b"))
	if results[0].Outcome != NotRun || results[0].Note != "z3 exited 3: boom" {
		t.Errorf("outcome %s note %q, want not-run z3 exited 3: boom", results[0].Outcome, results[0].Note)
	}
}

func TestSolverUnreadableSourceIsNotRun(t *testing.T) {
	results, _ := z3Run(t, "", "", "", "", 0, z3W("claim:a"))
	if results[0].Outcome != NotRun || !strings.Contains(results[0].Note, "no such file") {
		t.Errorf("outcome %s note %q, want not-run with the os error", results[0].Outcome, results[0].Note)
	}
}
