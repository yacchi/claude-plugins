package runner

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/plan"
)

// freezeRunner gives a runner the integration worktree of w's repository and
// the plan p, which is all applyFreeze reads.
func freezeRunner(t *testing.T, w *waveRepo, p *plan.Plan) (*runner, string) {
	t.Helper()
	dir := filepath.Join(w.tmp, "int")
	w.git(w.repo, "worktree", "add", "-q", "--detach", dir)
	r := &runner{opts: Options{Plan: w.planPath}, root: w.repo, intPath: dir, plan: p}
	return r, dir
}

// freezeCommits counts the `orchestra freeze` commits in the history of dir.
func freezeCommits(t *testing.T, w *waveRepo, dir string) int {
	t.Helper()
	n := 0
	for _, s := range strings.Split(w.git(dir, "log", "--format=%s"), "\n") {
		if s == "orchestra freeze" {
			n++
		}
	}
	return n
}

// writeSpecFreeze commits spec/lock.txt ("frozen\n") to w.repo and writes the manifest of one spec check over spec/.
func writeSpecFreeze(t *testing.T, w *waveRepo) {
	writeFile(t, filepath.Join(w.repo, "spec", "lock.txt"), "frozen\n")
	w.git(w.repo, "add", "spec")
	w.git(w.repo, "commit", "-q", "-m", "spec")
	p, err := plan.Load(w.planPath)
	if err != nil {
		t.Fatal(err)
	}
	p.SpecChecks = []plan.SpecCheck{{ID: "s", Run: "true", Files: []string{"spec/"}}}
	if _, err := plan.WriteFreeze(w.planPath, w.repo, plan.Start{}, p, nil); err != nil {
		t.Fatal(err)
	}
}

func TestFreezeApplyCommitsTheOverlay(t *testing.T) {
	w := newWaveRepo(t)
	if err := plan.PutOverlay(w.planPath, "spec/lock.txt", []byte("frozen\n")); err != nil {
		t.Fatal(err)
	}
	p := &plan.Plan{SpecChecks: []plan.SpecCheck{{ID: "s", Run: "true", Files: []string{"spec/"}}}}
	if _, err := plan.WriteFreeze(w.planPath, w.repo, plan.Start{}, p, nil); err != nil {
		t.Fatal(err)
	}
	r, dir := freezeRunner(t, w, p)
	if err := r.applyFreeze(); err != nil {
		t.Fatal(err)
	}
	got, ok := readFile(filepath.Join(dir, "spec", "lock.txt"))
	eq(t, "lock.txt present", ok, true)
	eq(t, "lock.txt", got, "frozen\n")
	eq(t, "freeze commits", freezeCommits(t, w, dir), 1)
	eq(t, "status", w.git(dir, "status", "--porcelain", "--untracked-files=all"), "")
	eqJSON(t, "entries", r.frozen.Entries, []string{"spec/"})
}

func TestFreezeCopiesAnUncommittedCheckoutFile(t *testing.T) {
	w := newWaveRepo(t)
	writeFile(t, filepath.Join(w.repo, "spec", "local.txt"), "local\n")
	p := &plan.Plan{SpecChecks: []plan.SpecCheck{{ID: "s", Run: "true", Files: []string{"spec/"}}}}
	if _, err := plan.WriteFreeze(w.planPath, w.repo, plan.Start{}, p, nil); err != nil {
		t.Fatal(err)
	}
	r, dir := freezeRunner(t, w, p)
	if err := r.applyFreeze(); err != nil {
		t.Fatal(err)
	}
	got, ok := readFile(filepath.Join(dir, "spec", "local.txt"))
	eq(t, "local.txt present", ok, true)
	eq(t, "local.txt", got, "local\n")
	eq(t, "local.txt in the commit", w.git(dir, "show", "HEAD:spec/local.txt"), "local")
}

func TestFreezeWithoutManifestDoesNothing(t *testing.T) {
	w := newWaveRepo(t)
	p := &plan.Plan{SpecChecks: []plan.SpecCheck{{ID: "s", Run: "true", Files: []string{"spec/"}}}}
	r, dir := freezeRunner(t, w, p)
	before := w.git(dir, "rev-parse", "HEAD")
	if err := r.applyFreeze(); err != nil {
		t.Fatal(err)
	}
	eq(t, "r.frozen", r.frozen == nil, true)
	eq(t, "HEAD", w.git(dir, "rev-parse", "HEAD"), before)
}

func TestFreezeResumeCommitsOnce(t *testing.T) {
	w := newWaveRepo(t)
	if err := plan.PutOverlay(w.planPath, "spec/lock.txt", []byte("frozen\n")); err != nil {
		t.Fatal(err)
	}
	p := &plan.Plan{SpecChecks: []plan.SpecCheck{{ID: "s", Run: "true", Files: []string{"spec/"}}}}
	if _, err := plan.WriteFreeze(w.planPath, w.repo, plan.Start{}, p, nil); err != nil {
		t.Fatal(err)
	}
	r, dir := freezeRunner(t, w, p)
	for i := 0; i < 2; i++ {
		if err := r.applyFreeze(); err != nil {
			t.Fatalf("apply %d: %v", i+1, err)
		}
	}
	eq(t, "freeze commits", freezeCommits(t, w, dir), 1)
}

func TestFreezeCommitIsNotAPackageCommit(t *testing.T) {
	w := newWaveRepo(t)
	if err := plan.PutOverlay(w.planPath, "spec/lock.txt", []byte("frozen\n")); err != nil {
		t.Fatal(err)
	}
	p := &plan.Plan{SpecChecks: []plan.SpecCheck{{ID: "s", Run: "true", Files: []string{"spec/"}}}}
	if _, err := plan.WriteFreeze(w.planPath, w.repo, plan.Start{}, p, nil); err != nil {
		t.Fatal(err)
	}
	r, dir := freezeRunner(t, w, p)
	before := w.git(dir, "rev-parse", "HEAD")
	if err := r.applyFreeze(); err != nil {
		t.Fatal(err)
	}
	eq(t, "freeze commits", freezeCommits(t, w, dir), 1)
	eq(t, "package commits after the freeze", len(r.fullCandidates(before)), 0)
}

func TestFreezeFailedCopyLeavesTreeClean(t *testing.T) {
	w := newWaveRepo(t)
	if err := plan.PutOverlay(w.planPath, "spec/lock.txt", []byte("frozen\n")); err != nil {
		t.Fatal(err)
	}
	if err := plan.PutOverlay(w.planPath, "other/x.txt", []byte("x\n")); err != nil {
		t.Fatal(err)
	}
	written := &plan.Plan{SpecChecks: []plan.SpecCheck{
		{ID: "s", Run: "true", Files: []string{"spec/"}},
		{ID: "t", Run: "true", Files: []string{"other/"}},
	}}
	if _, err := plan.WriteFreeze(w.planPath, w.repo, plan.Start{}, written, nil); err != nil {
		t.Fatal(err)
	}
	// The second check now names an entry that matches no file.
	broken := &plan.Plan{SpecChecks: []plan.SpecCheck{
		{ID: "s", Run: "true", Files: []string{"spec/"}},
		{ID: "t", Run: "true", Files: []string{"nowhere/"}},
	}}
	r, dir := freezeRunner(t, w, broken)
	if err := r.applyFreeze(); err == nil {
		t.Fatal("applyFreeze: no error for an entry that matches no file")
	}
	eq(t, "status", w.git(dir, "status", "--porcelain", "--untracked-files=all"), "")
	eq(t, "freeze commits", freezeCommits(t, w, dir), 0)
}

func TestFreezeBrokenManifestStopsInit(t *testing.T) {
	w := newWaveRepo(t)
	w.plan(pkgDef{id: "A"})
	writeFile(t, plan.FreezePath(w.planPath), "{")
	ex := newFake(t, nil)
	_, code := w.run(ex)
	if code == 0 {
		t.Fatal("exit 0 with a broken freeze manifest")
	}
	eq(t, "dispatched", len(ex.calls), 0)
}

// The checkout may change between the start command's look and the making of the
// integration tree, so the tree's base itself is compared with the freeze.
func TestFreezeRefusesABaseThatWasNotVerified(t *testing.T) {
	w := newWaveRepo(t)
	if err := plan.PutOverlay(w.planPath, "spec/lock.txt", []byte("frozen\n")); err != nil {
		t.Fatal(err)
	}
	p := &plan.Plan{
		Requirements: []plan.Requirement{{ID: "R1", Text: "r"}},
		Properties:   []plan.Property{{ID: "P1", Requirement: "R1", Text: "p", By: []plan.Evidence{{Means: "pbt", Check: "s"}}}},
		SpecChecks:   []plan.SpecCheck{{ID: "s", Run: "true", Files: []string{"spec/"}}},
	}
	if _, err := plan.WriteFreeze(w.planPath, w.repo, plan.Start{}, p, nil); err != nil {
		t.Fatal(err)
	}
	r, dir := freezeRunner(t, w, p)
	verified := w.git(dir, "rev-parse", "HEAD")
	writeFile(t, filepath.Join(dir, "late.txt"), "late\n")
	w.git(dir, "add", "late.txt")
	w.git(dir, "commit", "-q", "-m", "late")
	r.base = w.git(dir, "rev-parse", "HEAD")
	if err := r.applyFreeze(); err == nil || !strings.Contains(err.Error(), "the code that spec check s runs changed since it was verified: run agent-exec plan next") {
		t.Fatalf("applyFreeze = %v", err)
	}
	eq(t, "freeze commits", freezeCommits(t, w, dir), 0)
	r.base = verified
	if err := r.applyFreeze(); err != nil {
		t.Fatal(err)
	}
	eq(t, "freeze commits", freezeCommits(t, w, dir), 1)
}
