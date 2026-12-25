package formal

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/plan"
)

// leanFakeLake stands in for lake. It logs its arguments, copies the audit
// file it is given, and prints and exits what the test wrote beside it.
const leanFakeLake = `#!/bin/sh
D='%s'
echo "$*" >> "$D/log"
case "$1" in
build)
	if [ -f "$D/build.sleep" ]; then sleep "$(cat "$D/build.sleep")"; fi
	cat "$D/build.out" 2>/dev/null
	exit "$(cat "$D/build.code" 2>/dev/null || echo 0)"
	;;
env)
	case "$2" in
	lean)
		cp "$3" "$D/audit.lean"
		cat "$D/lean.out" 2>/dev/null
		exit "$(cat "$D/lean.code" 2>/dev/null || echo 0)"
		;;
	leanchecker)
		cat "$D/checker.out" 2>/dev/null
		exit "$(cat "$D/checker.code" 2>/dev/null || echo 0)"
		;;
	esac
	;;
esac
exit 0
`

// leanEnv points the elan home, HOME and the state directory at temporary
// directories, and returns the elan home.
func leanEnv(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake toolchain is a shell script")
	}
	root := t.TempDir()
	elan := filepath.Join(root, "elan")
	t.Setenv("ELAN_HOME", elan)
	t.Setenv("HOME", filepath.Join(root, "home"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "state"))
	return elan
}

// leanToolchain installs a fake toolchain for pin and returns its bin directory.
func leanToolchain(t *testing.T, elan, pin string) string {
	t.Helper()
	bin := filepath.Join(elan, "toolchains", leanToolchainDir(pin), "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "lake"), []byte(fmt.Sprintf(leanFakeLake, bin)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "lean"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

// leanFixture is a project tree that runs against a fake toolchain.
type leanFixture struct {
	t    *testing.T
	bin  string
	tree string
}

// newLeanFixture installs the fake default toolchain and makes an empty
// project, marked as a repository so that the pin search stops in it.
func newLeanFixture(t *testing.T) leanFixture {
	t.Helper()
	elan := leanEnv(t)
	bin := leanToolchain(t, elan, leanDefaultPin)
	tree := t.TempDir()
	if err := os.Mkdir(filepath.Join(tree, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	return leanFixture{t: t, bin: bin, tree: tree}
}

// set writes a file beside the fake lake, which reads what the test wants printed.
func (f leanFixture) set(name, content string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.bin, name), []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

// log returns the arguments of each command the fake lake ran.
func (f leanFixture) log() []string {
	f.t.Helper()
	b, err := os.ReadFile(filepath.Join(f.bin, "log"))
	if err != nil {
		return nil
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

// check locates the fake toolchain for the tree and runs the wants against
// the claims.
func (f leanFixture) check(ctx context.Context, claims []plan.Claim, wants ...plan.Want) []Result {
	f.t.Helper()
	l, err := (leanTool{}).Locate(f.tree)
	if err != nil {
		f.t.Fatal(err)
	}
	return (leanTool{}).Check(ctx, l, Job{
		Tree:  f.tree,
		Check: plan.SpecCheck{ID: "c", Source: ".", Claims: claims},
		Want:  wants,
	})
}

// leanWant is a want for an obligation, on property P1 by proof.
func leanWant(obligation string) plan.Want {
	return plan.Want{Obligation: obligation, Property: "P1", Means: "proof"}
}

// leanClaims are two claims in two modules: A.x and B.y' (a name with a prime).
var leanClaims = []plan.Claim{
	{Property: "P1", Role: "proof", Name: "A.x", Module: "A", Statement: "True"},
	{Property: "P1", Role: "proof", Name: "B.y'", Module: "B", Statement: "True"},
}

// leanResult returns the result of an obligation.
func leanResult(t *testing.T, rs []Result, obligation string) Result {
	t.Helper()
	for _, r := range rs {
		if r.Obligation == obligation {
			return r
		}
	}
	t.Fatalf("no result for %s", obligation)
	return Result{}
}

// leanWriteTree writes files into the tree, creating directories as needed.
func leanWriteTree(t *testing.T, tree string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		p := filepath.Join(tree, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLeanWrappedAxiomListWithSorryRefuted(t *testing.T) {
	f := newLeanFixture(t)
	f.set("lean.out", "'A.x' depends on axioms: [propext,\n  sorryAx,\n  Classical.choice]\n")
	rs := f.check(context.Background(), leanClaims, leanWant("claim:A.x"))
	r := leanResult(t, rs, "claim:A.x")
	if r.Outcome != Refuted || r.Note != "A.x uses axiom sorryAx" {
		t.Fatalf("got %s %q", r.Outcome, r.Note)
	}
}

func TestLeanAllowedAxiomsAndPrimeNameProved(t *testing.T) {
	f := newLeanFixture(t)
	f.set("lean.out", "'A.x' depends on axioms: [propext,\n  Classical.choice, Quot.sound]\n'B.y'' does not depend on any axioms\n")
	rs := f.check(context.Background(), leanClaims, leanWant("claim:A.x"), leanWant("claim:B.y'"))
	for _, ob := range []string{"claim:A.x", "claim:B.y'"} {
		if r := leanResult(t, rs, ob); r.Outcome != Proved {
			t.Fatalf("%s: got %s %q", ob, r.Outcome, r.Note)
		}
	}
}

func TestLeanSorryWarningNotProved(t *testing.T) {
	f := newLeanFixture(t)
	f.set("build.out", "warning: declaration uses 'sorry'\n")
	f.set("lean.out", "'A.x' depends on axioms: [propext, sorryAx]\n")
	rs := f.check(context.Background(), leanClaims, leanWant("claim:A.x"))
	if r := leanResult(t, rs, "claim:A.x"); r.Outcome != Refuted {
		t.Fatalf("got %s %q", r.Outcome, r.Note)
	}
}

func TestLeanErrorInOneClaimLeavesOtherProved(t *testing.T) {
	f := newLeanFixture(t)
	// The audit file has imports on lines 1-2; B.y' spans lines 7-10.
	f.set("lean.code", "1\n")
	f.set("lean.out", "/some/dir/OrchestraAudit.lean:7:0: error: unknown constant 'B.y'\n'A.x' depends on axioms: [propext]\n")
	rs := f.check(context.Background(), leanClaims, leanWant("claim:A.x"), leanWant("claim:B.y'"))
	if r := leanResult(t, rs, "claim:A.x"); r.Outcome != Proved {
		t.Fatalf("A.x: got %s %q", r.Outcome, r.Note)
	}
	if r := leanResult(t, rs, "claim:B.y'"); r.Outcome != Refuted || !strings.Contains(r.Note, "unknown constant") {
		t.Fatalf("B.y': got %s %q", r.Outcome, r.Note)
	}
}

func TestLeanAuditFileIsOutsideTree(t *testing.T) {
	f := newLeanFixture(t)
	f.set("lean.out", "'A.x' depends on axioms: [propext]\n")
	f.check(context.Background(), leanClaims, leanWant("claim:A.x"))
	var audit string
	for _, line := range f.log() {
		if strings.HasPrefix(line, "env lean ") {
			audit = strings.TrimPrefix(line, "env lean ")
		}
	}
	if audit == "" {
		t.Fatalf("lake env lean was not run: %v", f.log())
	}
	if strings.HasPrefix(audit, f.tree+string(filepath.Separator)) {
		t.Fatalf("audit file %s is under the tree", audit)
	}
	if _, err := os.Stat(filepath.Join(f.tree, leanAuditFile)); err == nil {
		t.Fatal("audit file was written into the tree")
	}
}

func TestLeanBuildFailureRefutesEverything(t *testing.T) {
	f := newLeanFixture(t)
	f.set("build.code", "1\n")
	f.set("build.out", "error: bad syntax\n")
	rs := f.check(context.Background(), leanClaims, leanWant("claim:A.x"), leanWant("sound"))
	for _, ob := range []string{"claim:A.x", "sound"} {
		r := leanResult(t, rs, ob)
		if r.Outcome != Refuted || !strings.Contains(r.Note, "error: bad syntax") {
			t.Fatalf("%s: got %s %q", ob, r.Outcome, r.Note)
		}
	}
}

func TestLeanMissingClaimAndEmptyStatementRefuted(t *testing.T) {
	f := newLeanFixture(t)
	claims := []plan.Claim{{Name: "E", Module: "A", Statement: ""}}
	rs := f.check(context.Background(), claims, leanWant("claim:Z"), leanWant("claim:E"))
	if r := leanResult(t, rs, "claim:Z"); r.Outcome != Refuted || r.Note != "no claim named Z" {
		t.Fatalf("Z: got %s %q", r.Outcome, r.Note)
	}
	if r := leanResult(t, rs, "claim:E"); r.Outcome != Refuted || r.Note != "claim E needs module and statement" {
		t.Fatalf("E: got %s %q", r.Outcome, r.Note)
	}
}

func TestLeanSoundIgnoresWordsInCommentsAndLiterals(t *testing.T) {
	f := newLeanFixture(t)
	leanWriteTree(t, f.tree, map[string]string{
		"Good.lean": "-- axiom in a line comment\n" +
			"/-- admit in a doc comment -/\n" +
			"/-! unsafe in a module doc -/\n" +
			"/- sorry /- nested axiom -/ still a comment -/\n" +
			"def s : String := \"sorry \\\" native_decide\"\n" +
			"def q : Char := '\"'\n" +
			"def r : String := r#\"implemented_by\"#\n" +
			"def g := «axiom»\n" +
			"def sorryAx' := 1\n" +
			"def admitted := 2\n" +
			"theorem t : True := trivial\n",
		".lake/packages/dep/Dep.lean": "theorem d : False := sorry\naxiom e : False\n",
	})
	rs := f.check(context.Background(), leanClaims, leanWant("sound"))
	if r := leanResult(t, rs, "sound"); r.Outcome != Holds {
		t.Fatalf("got %s %q", r.Outcome, r.Note)
	}
}

func TestLeanSoundFindsCodeWordWithFileAndLine(t *testing.T) {
	f := newLeanFixture(t)
	leanWriteTree(t, f.tree, map[string]string{
		"Bad.lean": "-- axiom here is a comment\n" +
			"/- sorry block /- nested -/ still a comment -/\n" +
			"def ok := \"unsafe\"\n" +
			"axiom bad : False\n",
	})
	rs := f.check(context.Background(), leanClaims, leanWant("sound"))
	if r := leanResult(t, rs, "sound"); r.Outcome != Refuted || r.Note != "axiom at Bad.lean:4" {
		t.Fatalf("got %s %q", r.Outcome, r.Note)
	}
}

func TestLeanLeancheckerFailureRefutesSoundOnly(t *testing.T) {
	f := newLeanFixture(t)
	f.set("lean.out", "'A.x' depends on axioms: [propext]\n")
	f.set("checker.code", "1\n")
	f.set("checker.out", "uncaught exception\n")
	rs := f.check(context.Background(), leanClaims, leanWant("claim:A.x"), leanWant("sound"))
	if r := leanResult(t, rs, "claim:A.x"); r.Outcome != Proved {
		t.Fatalf("A.x: got %s %q", r.Outcome, r.Note)
	}
	if r := leanResult(t, rs, "sound"); r.Outcome != Refuted || !strings.HasPrefix(r.Note, "leanchecker A: ") {
		t.Fatalf("sound: got %s %q", r.Outcome, r.Note)
	}
}

func TestLeanContextEndingDuringBuildIsNotRun(t *testing.T) {
	f := newLeanFixture(t)
	f.set("build.sleep", "5\n")
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	rs := f.check(ctx, leanClaims, leanWant("claim:A.x"), leanWant("sound"))
	for _, ob := range []string{"claim:A.x", "sound"} {
		if r := leanResult(t, rs, ob); r.Outcome != NotRun || r.Note != "timeout" {
			t.Fatalf("%s: got %s %q", ob, r.Outcome, r.Note)
		}
	}
}

func TestLeanElanProxiesAloneAreMissing(t *testing.T) {
	elan := leanEnv(t)
	for _, name := range []string{"lake", "lean"} {
		if err := os.MkdirAll(filepath.Join(elan, "bin"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(elan, "bin", name), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_, err := (leanTool{}).Locate(t.TempDir())
	m, ok := err.(*Missing)
	if !ok {
		t.Fatalf("want *Missing, got %v", err)
	}
	if m.Why != "not installed" || m.Install != "agent-exec tools install lean" || m.Bytes == 0 {
		t.Fatalf("got %+v", m)
	}
}

func TestLeanEnvironDropsElanToolchain(t *testing.T) {
	elan := leanEnv(t)
	leanToolchain(t, elan, leanDefaultPin)
	l, err := (leanTool{}).Locate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	env := l.Environ([]string{"PATH=/usr/bin", "ELAN_TOOLCHAIN=other"})
	for _, e := range env {
		if strings.HasPrefix(e, "ELAN_TOOLCHAIN=") {
			t.Fatalf("ELAN_TOOLCHAIN is still set: %q", e)
		}
	}
	if !strings.HasPrefix(env[0], "PATH="+l.Bin[0]+string(os.PathListSeparator)) {
		t.Fatalf("bin is not first on PATH: %q", env[0])
	}
}

func TestLeanPinWithBlankLinesAndCRLFIsRead(t *testing.T) {
	const pin = "leanprover/lean4:v4.40.0"
	elan := leanEnv(t)
	bin := leanToolchain(t, elan, pin)
	tree := t.TempDir()
	if err := os.Mkdir(filepath.Join(tree, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tree, "lean-toolchain"), []byte("\r\n\r\n"+pin+"\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	l, err := (leanTool{}).Locate(tree)
	if err != nil {
		t.Fatal(err)
	}
	if l.Version != "4.40.0" || len(l.Bin) != 1 || l.Bin[0] != bin {
		t.Fatalf("got %+v", l)
	}
}

func TestLeanOtherPinNamesElanInstall(t *testing.T) {
	leanEnv(t)
	tree := t.TempDir()
	if err := os.Mkdir(filepath.Join(tree, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tree, "lean-toolchain"), []byte("leanprover/lean4:v4.40.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := (leanTool{}).Locate(tree)
	m, ok := err.(*Missing)
	if !ok {
		t.Fatalf("want *Missing, got %v", err)
	}
	if m.Install != "elan toolchain install leanprover/lean4:v4.40.0" || m.Bytes != 0 {
		t.Fatalf("got %+v", m)
	}
}

func TestLeanPinSearchStopsAtGit(t *testing.T) {
	leanEnv(t)
	outer := t.TempDir()
	if err := os.WriteFile(filepath.Join(outer, "lean-toolchain"), []byte("leanprover/lean4:v4.40.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	proj := filepath.Join(outer, "proj")
	if err := os.MkdirAll(filepath.Join(proj, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := (leanTool{}).Locate(proj)
	m, ok := err.(*Missing)
	if !ok {
		t.Fatalf("want *Missing, got %v", err)
	}
	if m.Install != "agent-exec tools install lean" {
		t.Fatalf("the search walked past .git: got %+v", m)
	}
}
