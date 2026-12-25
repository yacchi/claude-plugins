package formal

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/plan"
)

// quintTestRule answers the calls whose arguments contain pattern. The body is
// shell that runs in place of quint.
type quintTestRule struct{ pattern, body string }

// quintTestFake writes a fake `quint` into a bin directory and returns that
// directory and the log the fake appends to. The rules are tried in order; a
// call that no rule matches exits 99, so that a test shows the missing answer.
func quintTestFake(t *testing.T, rules ...quintTestRule) (bin, log string) {
	t.Helper()
	dir := t.TempDir()
	log = filepath.Join(dir, "calls.log")
	bin = filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	b.WriteString("args=\"| $* |\"\n")
	b.WriteString("tmp=$(cd \"$TMPDIR\" && pwd -P)\n")
	b.WriteString("printf '%s\\n' \"cwd=$(pwd -P) tmpdir=$tmp $args\" >> '" + log + "'\n")
	b.WriteString("case \"$args\" in\n")
	for _, r := range rules {
		b.WriteString("  *'" + r.pattern + "'*) " + r.body + " ;;\n")
	}
	b.WriteString("  *) echo \"fake quint: no rule for $args\" >&2; exit 99 ;;\n")
	b.WriteString("esac\n")
	if err := os.WriteFile(filepath.Join(bin, "quint"), []byte(b.String()), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, log
}

// quintTestSay is the body of a rule that prints out and exits with code.
func quintTestSay(out string, code int) string {
	return fmt.Sprintf("cat <<'OUT'\n%s\nOUT\nexit %d", out, code)
}

// quintTestSearch is the output of a TLC search over distinct states with left
// states on the queue, finished without an error when completed.
func quintTestSearch(distinct, left int, completed bool) string {
	s := fmt.Sprintf("1203 states generated, %d distinct states found, %d states left on queue.\n", distinct, left)
	if completed {
		s = "Model checking completed. No error has been found.\n" + s
	}
	return s
}

// quintTestJob writes source as model.qnt in a new tree and returns the job for
// the given claims and obligations.
func quintTestJob(t *testing.T, source string, claims []plan.Claim, want ...plan.Want) Job {
	t.Helper()
	tree := t.TempDir()
	if err := os.WriteFile(filepath.Join(tree, "model.qnt"), []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	return Job{
		Tree:  tree,
		Check: plan.SpecCheck{ID: "model", Source: "model.qnt", Bound: "two nodes", Claims: claims},
		Want:  want,
	}
}

// quintTestLocated is the Located that puts the fake first on PATH.
func quintTestLocated(bin string) Located {
	return Located{Version: quintVersion, Bin: []string{bin}}
}

// quintTestSkipWindows skips the tests that need a POSIX shell.
func quintTestSkipWindows(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake quint is a POSIX shell script")
	}
}

// quintTestInstall lays out an installed Quint, with the files Locate looks
// for, except the one named by omit: "quint", "java" or "jar". It returns the
// install directory.
func quintTestInstall(t *testing.T, omit string) string {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	d := Dir("quint", quintVersion)
	java := filepath.Join(d, "jre")
	javaExe, quintExe := "java", "quint"
	if runtime.GOOS == "darwin" {
		java = filepath.Join(d, "jre", "Contents", "Home")
	}
	if runtime.GOOS == "windows" {
		javaExe, quintExe = "java.exe", "quint.cmd"
	}
	files := map[string]string{
		"quint": filepath.Join(d, "node_modules", ".bin", quintExe),
		"java":  filepath.Join(java, "bin", javaExe),
		"jar":   filepath.Join(d, "home", "apalache-dist-0.62.4", "apalache", "lib", "apalache.jar"),
	}
	for name, p := range files {
		if name == omit {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

// quintTestPath sets PATH to a directory holding the named executables, each
// of which does nothing, and returns that directory.
func quintTestPath(t *testing.T, names ...string) string {
	t.Helper()
	dir := t.TempDir()
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
	return dir
}

// quintTestMissing checks that err is a *Missing for the reason.
func quintTestMissing(t *testing.T, err error, why string) {
	t.Helper()
	var m *Missing
	if !errors.As(err, &m) {
		t.Fatalf("Locate error = %v, want *Missing", err)
	}
	if m.Why != why {
		t.Errorf("Why = %q, want %q", m.Why, why)
	}
	if m.Tool != "quint" || m.Version != quintVersion {
		t.Errorf("Tool, Version = %q, %q", m.Tool, m.Version)
	}
	if m.Install != "agent-exec tools install quint" {
		t.Errorf("Install = %q", m.Install)
	}
	if m.Bytes <= 0 {
		t.Errorf("Bytes = %d, want the download size", m.Bytes)
	}
}

func TestQuintLocateNotInstalled(t *testing.T) {
	quintTestSkipWindows(t)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	_, err := quintTool{}.Locate("")
	quintTestMissing(t, err, "not installed")
}

// A missing jar is Missing, and the installed quint is never started to find out.
func TestQuintLocateMissingJarDoesNotStartQuint(t *testing.T) {
	quintTestSkipWindows(t)
	d := quintTestInstall(t, "jar")
	marker := filepath.Join(t.TempDir(), "started")
	script := "#!/bin/sh\ntouch '" + marker + "'\n"
	if err := os.WriteFile(filepath.Join(d, "node_modules", ".bin", "quint"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	quintTestPath(t, "node")
	_, err := quintTool{}.Locate("")
	quintTestMissing(t, err, "not installed")
	if _, statErr := os.Stat(marker); statErr == nil {
		t.Error("Locate started quint")
	}
}

func TestQuintLocateNoNodeOnPath(t *testing.T) {
	quintTestSkipWindows(t)
	quintTestInstall(t, "")
	quintTestPath(t)
	_, err := quintTool{}.Locate("")
	quintTestMissing(t, err, "no node on PATH")
}

// A java on PATH is not the pinned runtime: without the pinned one, Locate is Missing.
func TestQuintLocateJavaOnPathIsNotPinned(t *testing.T) {
	quintTestSkipWindows(t)
	quintTestInstall(t, "java")
	quintTestPath(t, "node", "java")
	_, err := quintTool{}.Locate("")
	quintTestMissing(t, err, "not installed")
}

func TestQuintLocateInstalled(t *testing.T) {
	quintTestSkipWindows(t)
	d := quintTestInstall(t, "")
	quintTestPath(t, "node")
	loc, err := quintTool{}.Locate("")
	if err != nil {
		t.Fatal(err)
	}
	java := filepath.Join(d, "jre")
	if runtime.GOOS == "darwin" {
		java = filepath.Join(d, "jre", "Contents", "Home")
	}
	if loc.Version != quintVersion {
		t.Errorf("Version = %q", loc.Version)
	}
	wantBin := []string{filepath.Join(d, "node_modules", ".bin"), filepath.Join(java, "bin")}
	if strings.Join(loc.Bin, "\n") != strings.Join(wantBin, "\n") {
		t.Errorf("Bin = %q, want %q", loc.Bin, wantBin)
	}
	wantEnv := []string{"QUINT_HOME=" + filepath.Join(d, "home"), "JAVA_HOME=" + java}
	if strings.Join(loc.Env, "\n") != strings.Join(wantEnv, "\n") {
		t.Errorf("Env = %q, want %q", loc.Env, wantEnv)
	}
}

// A sound claim needs a search that finished without an error over two or more
// states with nothing left on the queue. Each other case must be refuted.
func TestQuintCheckSoundNeedsCompleteSearch(t *testing.T) {
	quintTestSkipWindows(t)
	cases := []struct {
		name    string
		out     string
		outcome string
		note    string
	}{
		{"one state", quintTestSearch(1, 0, true), Refuted, "1 distinct state"},
		{"states left on queue", quintTestSearch(512, 3, true), Refuted, "3 states left on queue"},
		{"search did not finish", quintTestSearch(512, 0, false), Refuted, "did not finish"},
		{"complete search", quintTestSearch(512, 0, true), Holds, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bin, _ := quintTestFake(t, quintTestRule{"--backend tlc", quintTestSay(tc.out, 0)})
			j := quintTestJob(t, "module model {}\n", nil, plan.Want{Obligation: "sound", Means: "model-check"})
			got := quintTool{}.Check(context.Background(), quintTestLocated(bin), j)
			if len(got) != 1 {
				t.Fatalf("got %d results, want 1", len(got))
			}
			if got[0].Outcome != tc.outcome {
				t.Fatalf("Outcome = %q (note %q), want %q", got[0].Outcome, got[0].Note, tc.outcome)
			}
			if !strings.Contains(got[0].Note, tc.note) {
				t.Errorf("Note = %q, want it to say %q", got[0].Note, tc.note)
			}
		})
	}
}

// temporal liveness does not make the claim live temporal, and a commented-out
// temporal declaration does not count: only `temporal done` is temporal here.
func TestQuintCheckTemporalDeclarationsAreWholeNames(t *testing.T) {
	quintTestSkipWindows(t)
	source := "module model {\n" +
		"  temporal liveness\n" +
		"  // temporal ghost\n" +
		"  temporal done\n" +
		"}\n"
	bin, log := quintTestFake(t, quintTestRule{"--backend tlc", quintTestSay(quintTestSearch(512, 0, true), 0)})
	claims := []plan.Claim{{Name: "live"}, {Name: "ghost"}, {Name: "done"}}
	j := quintTestJob(t, source, claims,
		plan.Want{Obligation: "claim:live"}, plan.Want{Obligation: "claim:ghost"}, plan.Want{Obligation: "claim:done"})
	got := quintTool{}.Check(context.Background(), quintTestLocated(bin), j)
	for _, r := range got {
		if r.Outcome != NoCounterexample {
			t.Errorf("%s: Outcome = %q (note %q), want %q", r.Obligation, r.Outcome, r.Note, NoCounterexample)
		}
	}
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "--temporal done --invariants live ghost |") {
		t.Errorf("calls do not split the claims as expected:\n%s", data)
	}
	if strings.Contains(string(data), "--temporal live") {
		t.Errorf("liveness was read as the claim live:\n%s", data)
	}
}

// When the combined run refutes one of two claims, each claim is checked alone:
// the first stays no-counterexample and only the second is refuted. Every call
// runs in its own empty directory that is its TMPDIR, on its own port.
func TestQuintCheckSecondClaimNamedAlone(t *testing.T) {
	quintTestSkipWindows(t)
	bin, log := quintTestFake(t,
		quintTestRule{"--invariants a b |", quintTestSay("Error: Invariant b is violated.\n", 1)},
		quintTestRule{"--invariants a |", quintTestSay(quintTestSearch(7, 0, false), 0)},
		quintTestRule{"--invariants b |", quintTestSay("Error: Invariant b is violated.\n", 1)},
	)
	claims := []plan.Claim{{Name: "a"}, {Name: "b"}}
	j := quintTestJob(t, "module model {}\n", claims,
		plan.Want{Obligation: "claim:a"}, plan.Want{Obligation: "claim:b"})
	got := quintTool{}.Check(context.Background(), quintTestLocated(bin), j)
	if got[0].Outcome != NoCounterexample {
		t.Errorf("claim a: Outcome = %q (note %q), want %q", got[0].Outcome, got[0].Note, NoCounterexample)
	}
	if got[1].Outcome != Refuted {
		t.Fatalf("claim b: Outcome = %q (note %q), want %q", got[1].Outcome, got[1].Note, Refuted)
	}
	if ce, _ := got[1].Counterexample.(string); !strings.HasPrefix(ce, "Error: Invariant b is violated") {
		t.Errorf("Counterexample = %q, want it to start at the error line", got[1].Counterexample)
	}

	calls := quintTestCalls(t, log)
	if len(calls) != 3 {
		t.Fatalf("got %d calls, want 3 (combined, a alone, b alone):\n%v", len(calls), calls)
	}
	seen := map[string]bool{}
	for _, c := range calls {
		if !strings.HasPrefix(c.args, "verify /") {
			t.Errorf("source is not absolute in %q", c.args)
		}
		if !strings.Contains(c.args, "--server-endpoint localhost:") {
			t.Errorf("no server endpoint in %q", c.args)
		}
		if c.cwd != c.tmp {
			t.Errorf("cwd %q is not TMPDIR %q", c.cwd, c.tmp)
		}
		if seen[c.cwd] {
			t.Errorf("two calls share the directory %q", c.cwd)
		}
		seen[c.cwd] = true
	}
}

// A random run that ends cleanly has shown nothing, so the broken variant goes on to the
// exhaustive check; a clean search leaves it survived, never killed.
func TestQuintCheckBrokenCleanRunSurvives(t *testing.T) {
	quintTestSkipWindows(t)
	bin, _ := quintTestFake(t,
		quintTestRule{"--mbt", quintTestSay("random runs found nothing\n", 0)},
		quintTestRule{"--backend tlc", quintTestSay(quintTestSearch(512, 0, true), 0)},
	)
	claims := []plan.Claim{{Name: "q_inv"}}
	j := quintTestJob(t, "module model {}\n", claims, plan.Want{Obligation: "broken:bad"})
	got := quintTool{}.Check(context.Background(), quintTestLocated(bin), j)
	r := got[0]
	if r.Outcome != Survived {
		t.Fatalf("Outcome = %q (note %q), want %q", r.Outcome, r.Note, Survived)
	}
	if r.Extent.Size != 512 || r.Extent.Domain != "every reachable state" {
		t.Errorf("Extent = %+v", r.Extent)
	}
}

// A violation that a random run shows kills the broken variant, and the trace is
// read from the run's own file: the actions and the last state, without the
// meta and mbt keys.
func TestQuintCheckBrokenKilledByRunTrace(t *testing.T) {
	quintTestSkipWindows(t)
	body := "cat > violation.itf.json <<'ITF'\n" +
		`{"states":[{"#meta":{"index":0},"mbt::actionTaken":"init","x":{"#bigint":"0"}},` +
		`{"#meta":{"index":1},"mbt::actionTaken":"step","x":{"#bigint":"1"},"mbt::nondetPicks":{}}]}` + "\n" +
		"ITF\n" +
		"printf '%s\\n' '[violation] Found an issue'\n" +
		"exit 1"
	bin, _ := quintTestFake(t, quintTestRule{"--mbt", body})
	j := quintTestJob(t, "module model {}\n", []plan.Claim{{Name: "q_inv"}}, plan.Want{Obligation: "broken:bad"})
	got := quintTool{}.Check(context.Background(), quintTestLocated(bin), j)
	r := got[0]
	if r.Outcome != Killed {
		t.Fatalf("Outcome = %q (note %q), want %q", r.Outcome, r.Note, Killed)
	}
	ce, ok := r.Counterexample.(map[string]any)
	if !ok {
		t.Fatalf("Counterexample = %#v, want the trace", r.Counterexample)
	}
	if actions, _ := ce["actions"].([]any); len(actions) != 2 {
		t.Errorf("actions = %v, want one per state", ce["actions"])
	}
	state, _ := ce["state"].(map[string]any)
	if _, ok := state["x"]; !ok {
		t.Errorf("state = %v, want the variable x", state)
	}
	for k := range state {
		if k == "#meta" || strings.HasPrefix(k, "mbt::") {
			t.Errorf("state keeps %q", k)
		}
	}
}

// A broken variant that only a temporal claim catches is killed by TLC: the text is what the
// pinned Quint prints, with the property named in the singular.
func TestQuintCheckBrokenKilledByTemporalViolation(t *testing.T) {
	quintTestSkipWindows(t)
	out := "Error: Temporal property q_temporalProps was violated.\n" +
		"Error: The following behavior constitutes a counter-example:\nState 1: <Initial predicate>\n"
	bin, _ := quintTestFake(t, quintTestRule{"--temporal ends", quintTestSay(out, 1)})
	claims := []plan.Claim{{Name: "ends"}}
	j := quintTestJob(t, "module model { temporal ends = true }\n", claims, plan.Want{Obligation: "broken:sleeps"})
	r := quintTool{}.Check(context.Background(), quintTestLocated(bin), j)[0]
	if r.Outcome != Killed {
		t.Fatalf("Outcome = %q (note %q), want %q", r.Outcome, r.Note, Killed)
	}
	if ce, _ := r.Counterexample.(string); !strings.HasPrefix(ce, "Error: Temporal property q_temporalProps") {
		t.Errorf("Counterexample = %q, want it to start at the error line", r.Counterexample)
	}
}

// A tool error that prints no violation is not-run, for a claim and for sound alike.
func TestQuintCheckToolErrorIsNotRun(t *testing.T) {
	quintTestSkipWindows(t)
	bin, _ := quintTestFake(t, quintTestRule{"--backend tlc", quintTestSay("java: out of memory\n", 1)})
	claims := []plan.Claim{{Name: "a"}}
	j := quintTestJob(t, "module model {}\n", claims, plan.Want{Obligation: "claim:a"}, plan.Want{Obligation: "sound"})
	got := quintTool{}.Check(context.Background(), quintTestLocated(bin), j)
	for _, r := range got {
		if r.Outcome != NotRun {
			t.Errorf("%s: Outcome = %q, want %q", r.Obligation, r.Outcome, NotRun)
		}
		if !strings.Contains(r.Note, "out of memory") {
			t.Errorf("%s: Note = %q, want the last lines of the output", r.Obligation, r.Note)
		}
	}
}

// A child that quint leaves running, and that holds its output, neither hangs
// the call nor survives it.
func TestQuintCheckBackgroundChildIsKilled(t *testing.T) {
	quintTestSkipWindows(t)
	pidFile := filepath.Join(t.TempDir(), "pid")
	body := "sleep 60 &\necho $! > '" + pidFile + "'\nexit 0"
	bin, _ := quintTestFake(t, quintTestRule{"--backend tlc", body})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	j := quintTestJob(t, "module model {}\n", []plan.Claim{{Name: "a"}}, plan.Want{Obligation: "claim:a"})
	start := time.Now()
	got := quintTool{}.Check(ctx, quintTestLocated(bin), j)
	if elapsed := time.Since(start); elapsed > 20*time.Second {
		t.Errorf("Check took %v; the background child held the call", elapsed)
	}
	if got[0].Outcome != NoCounterexample {
		t.Fatalf("Outcome = %q (note %q), want %q", got[0].Outcome, got[0].Note, NoCounterexample)
	}
	data, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	var pid int
	if _, err := fmt.Sscan(string(data), &pid); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			t.Fatalf("background child %d survived the call", pid)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// A random run that holds the class reaches it; one that ends otherwise leaves it unreached.
func TestQuintCheckReachOutcomes(t *testing.T) {
	quintTestSkipWindows(t)
	bin, _ := quintTestFake(t,
		quintTestRule{"--observation r1 |", quintTestSay("", 0)},
		quintTestRule{"--observation r2 |", quintTestSay("no state with r2\n", 1)},
	)
	j := quintTestJob(t, "module model {}\n", nil,
		plan.Want{Obligation: "reach:r1"}, plan.Want{Obligation: "reach:r2"})
	got := quintTool{}.Check(context.Background(), quintTestLocated(bin), j)
	if got[0].Outcome != Reached {
		t.Errorf("reach:r1: Outcome = %q (note %q), want %q", got[0].Outcome, got[0].Note, Reached)
	}
	if got[1].Outcome != Unreached || !strings.Contains(got[1].Note, "no state with r2") {
		t.Errorf("reach:r2: Outcome = %q, Note = %q, want unreached with the output", got[1].Outcome, got[1].Note)
	}
}

// quintTestCall is one call the fake quint logged.
type quintTestCall struct{ cwd, tmp, args string }

// quintTestCalls reads the calls the fake logged.
func quintTestCalls(t *testing.T, log string) []quintTestCall {
	t.Helper()
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	var out []quintTestCall
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		cwd, rest, _ := strings.Cut(strings.TrimPrefix(line, "cwd="), " tmpdir=")
		tmp, args, _ := strings.Cut(rest, " | ")
		out = append(out, quintTestCall{cwd: cwd, tmp: tmp, args: args})
	}
	return out
}
