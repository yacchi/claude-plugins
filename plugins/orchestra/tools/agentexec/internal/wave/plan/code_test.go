package plan

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func codeTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.test", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// codeEnv is a freezeEnv whose checkout is a git repository, and a plan with
// check c (a command) beside check other.
func codeEnv(t *testing.T) (freezeEnv, *Plan) {
	t.Helper()
	env := newFreezeEnv(t)
	mustWrite(t, env.repo, "src.txt", "one\n")
	mustWrite(t, env.repo, "dir/x", "x\n")
	mustWrite(t, env.repo, "gone.txt", "g\n")
	mustWrite(t, env.repo, "swap", "s\n")
	codeTestGit(t, env.repo, "init", "-q")
	codeTestGit(t, env.repo, "add", "-A")
	codeTestGit(t, env.repo, "commit", "-q", "-m", "init")
	return env, &Plan{
		Requirements: []Requirement{{ID: "R1", Text: "r"}},
		Properties: []Property{{ID: "P1", Requirement: "R1", Text: "p", By: []Evidence{
			{Means: "pbt", Check: "c"}, {Means: "pbt", Check: "other"}}}},
		SpecChecks: []SpecCheck{{ID: "c", Run: "true", Files: []string{"spec/a.txt"}}, {ID: "other", Run: "true", Files: []string{"spec/b.txt", "spec/later/"}}},
	}
}

func codeHashOf(t *testing.T, env freezeEnv, p *Plan) string {
	t.Helper()
	h, err := CodeHash(env.plan, env.repo, Start{}, p, p.SpecChecks[0])
	if err != nil || h == "" {
		t.Fatalf("CodeHash = %q, %v", h, err)
	}
	return h
}

func TestCodeHashFollowsContentNotCommits(t *testing.T) {
	env, p := codeEnv(t)
	base := codeHashOf(t, env, p)
	status := codeTestGit(t, env.repo, "status", "--porcelain")
	changes := []struct {
		name   string
		change func()
		same   bool
	}{
		{"touched", func() {
			when := time.Now().Add(time.Hour)
			if err := os.Chtimes(filepath.Join(env.repo, "src.txt"), when, when); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"own frozen file", func() { mustWrite(t, env.frozen(), "spec/a.txt", "own\n") }, true},
		{"tracked edit", func() { mustWrite(t, env.repo, "src.txt", "two\n") }, false},
		{"staged", func() { codeTestGit(t, env.repo, "add", "src.txt") }, true},
		{"committed", func() { codeTestGit(t, env.repo, "commit", "-q", "-m", "two") }, true},
		{"untracked file", func() { mustWrite(t, env.repo, "new.txt", "n\n") }, true},
		{"added", func() { codeTestGit(t, env.repo, "add", "new.txt") }, false},
		{"stale file under a frozen entry", func() {
			mustWrite(t, env.repo, "spec/later/.cache/x", "x\n")
			codeTestGit(t, env.repo, "add", "spec/later")
		}, false},
		{"mode", func() {
			if err := os.Chmod(filepath.Join(env.repo, "src.txt"), 0o755); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"deleted", func() { os.Remove(filepath.Join(env.repo, "gone.txt")) }, false},
		{"another check's frozen file", func() { mustWrite(t, env.frozen(), "spec/b.txt", "b2\n") }, false},
		{"that file committed", func() {
			mustWrite(t, env.repo, "spec/b.txt", "b2\n")
			codeTestGit(t, env.repo, "add", "spec/b.txt")
			codeTestGit(t, env.repo, "commit", "-q", "-m", "freeze")
		}, true},
	}
	if status != "" {
		t.Fatalf("status %q", status)
	}
	for _, ch := range changes {
		ch.change()
		now := codeHashOf(t, env, p)
		if (now == base) != ch.same {
			t.Errorf("%s: digest unchanged = %v, want %v", ch.name, now == base, ch.same)
		}
		base = now
	}
}

// An edit of the same size in the same instant as the last index write is what
// git's own "racy" check is for; the copied index must keep it working.
func TestCodeHashSeesAnEditInTheIndexInstant(t *testing.T) {
	env, p := codeEnv(t)
	codeTestGit(t, env.repo, "config", "core.trustctime", "false") // as on a file system that has none
	when := time.Now().Add(-time.Minute).Truncate(time.Second)
	at := func(rel string) {
		t.Helper()
		if err := os.Chtimes(filepath.Join(env.repo, rel), when, when); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite(t, env.repo, "src.txt", "aaa\n")
	at("src.txt")
	codeTestGit(t, env.repo, "add", "src.txt")
	at(".git/index")
	before := codeHashOf(t, env, p)
	mustWrite(t, env.repo, "src.txt", "bbb\n")
	at("src.txt")
	if codeHashOf(t, env, p) == before {
		t.Fatal("the edit was missed")
	}
}

func TestCodeHashLeavesOutWhatTheStageWrites(t *testing.T) {
	env, p := codeEnv(t)
	env.plan = filepath.Join(env.repo, "plans", "plan.json")
	mustWrite(t, env.repo, "plans/plan.json", "{}\n")
	codeTestGit(t, env.repo, "add", "-A")
	base := codeHashOf(t, env, p)
	for _, rel := range []string{"plan.verify.json", "plan.verify.json.lock", "plan.verify.json.c.lock", ".plan.verify.json.tmp-1", "plan.freeze.json", "plan.planning.json", "frozen/spec/a.txt"} {
		mustWrite(t, env.repo, "plans/"+rel, "x\n")
		codeTestGit(t, env.repo, "add", "-A")
		if codeHashOf(t, env, p) != base {
			t.Errorf("%s changed the digest", rel)
		}
	}
	mustWrite(t, env.repo, "plans/plan.go", "package plans\n")
	codeTestGit(t, env.repo, "add", "-A")
	if codeHashOf(t, env, p) == base {
		t.Error("code beside the plan did not change the digest")
	}
}

func TestMaterializeCodeMakesTheTreeCurrent(t *testing.T) {
	env, p := codeEnv(t)
	tree := filepath.Join(filepath.Dir(env.plan), "tree")
	codeTestGit(t, env.repo, "worktree", "add", "-q", "--detach", tree)
	// What an earlier copy may have left behind.
	mustWrite(t, tree, "stray.txt", "s\n")
	mustWrite(t, tree, "src.txt", "stale\n")

	mustWrite(t, env.repo, "src.txt", "two\n")
	mustWrite(t, env.repo, "日本語 名.txt", "j\n")
	mustWrite(t, env.repo, ".gitignore", "out/\n")
	mustWrite(t, env.repo, "out/x", "ignored\n")
	mustWrite(t, env.repo, "nested/f", "f\n")
	codeTestGit(t, filepath.Join(env.repo, "nested"), "init", "-q")
	os.Remove(filepath.Join(env.repo, "gone.txt"))
	os.Remove(filepath.Join(env.repo, "swap"))
	mustWrite(t, env.repo, "swap/inner", "i\n")
	os.RemoveAll(filepath.Join(env.repo, "dir"))
	mustWrite(t, env.repo, "dir", "now a file\n")
	if err := os.Symlink("src.txt", filepath.Join(env.repo, "link")); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, env.repo, "out/forced", "forced\n")
	codeTestGit(t, env.repo, "add", "-f", "out/forced")
	for _, rel := range []string{"日本語 名.txt", ".gitignore", "swap/inner", "link", "gone.txt", "swap", "dir"} {
		codeTestGit(t, env.repo, "add", "-A", "--", rel)
	}
	mustWrite(t, env.repo, "note.md", "untracked\n")
	mustWrite(t, env.frozen(), "spec/a.txt", "overlay a\n")
	mustWrite(t, env.frozen(), "spec/b.txt", "overlay b\n")

	code, err := MaterializeCode(env.plan, env.repo, Start{}, p, p.SpecChecks[0], p.SpecChecks, tree)
	if err != nil {
		t.Fatal(err)
	}
	if want := codeHashOf(t, env, p); code != want {
		t.Errorf("the tree's digest %s, want the repository's %s", code, want)
	}
	for rel, want := range map[string]string{"src.txt": "two\n", "日本語 名.txt": "j\n", "swap/inner": "i\n", "dir": "now a file\n",
		"link": "two\n", "out/forced": "forced\n", "spec/a.txt": "overlay a\n", "spec/b.txt": "overlay b\n"} {
		if got := mustRead(t, tree, rel); got != want {
			t.Errorf("%s = %q, want %q", rel, got, want)
		}
	}
	for _, rel := range []string{"gone.txt", "stray.txt", "out/x", "note.md"} {
		if exists(tree, rel) {
			t.Errorf("%s is in the tree", rel)
		}
	}
	if got := mustRead(t, env.repo, "spec/a.txt"); got != "repo a\n" {
		t.Errorf("the checkout changed: %q", got)
	}
	if _, err := MaterializeCode(env.plan, env.repo, Start{}, p, p.SpecChecks[0], p.SpecChecks, env.repo); err == nil || !strings.Contains(err.Error(), "checkout itself") {
		t.Errorf("the checkout as the tree: %v", err)
	}
}

func TestFreezeProblemNamesTheCheckWhoseCodeChanged(t *testing.T) {
	env, p := codeEnv(t)
	p.SpecChecks[1].Files = []string{"spec/b.txt"}
	f, err := WriteFreeze(env.plan, env.repo, Start{}, p, nil)
	if err != nil || len(f.Code) != 2 {
		t.Fatalf("%+v, %v", f, err)
	}
	if got := FreezeProblem(env.plan, env.repo, Start{}, p); got != "" {
		t.Fatalf("unchanged: %q", got)
	}
	mustWrite(t, env.repo, "src.txt", "two\n")
	want := "the code that spec check c runs changed since it was verified: run agent-exec plan next until it answers done"
	if got := FreezeProblem(env.plan, env.repo, Start{}, p); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	// A check that owes nothing before the freeze was never run on that code.
	p.Properties[0].By = []Evidence{{Means: "tests", Check: "c"}, {Means: "tests", Check: "other"}}
	if _, err := WriteFreeze(env.plan, env.repo, Start{}, p, nil); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, env.repo, "src.txt", "three\n")
	if got := FreezeProblem(env.plan, env.repo, Start{}, p); got != "" {
		t.Errorf("owes nothing: %q", got)
	}
}
