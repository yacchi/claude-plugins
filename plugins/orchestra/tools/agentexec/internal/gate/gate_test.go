package gate

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/checks"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/config"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/isolate"
)

// setup makes a throwaway repository with the given committed files, creates
// the task t1 as a git worktree, and returns the options that judge it. The
// tree is the returned path.
func setup(t *testing.T, files map[string]string) (string, Options) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("ORCHESTRA_CONFIG_ROOT", t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	t.Setenv("GIT_AUTHOR_NAME", "T")
	t.Setenv("GIT_AUTHOR_EMAIL", "t@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "T")
	t.Setenv("GIT_COMMITTER_EMAIL", "t@example.com")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ORCHESTRA_ALIVE_DIR", filepath.Join(tmp, "alive"))
	t.Setenv("ORCHESTRA_REQUEST_ROOT", filepath.Join(tmp, "requests"))

	repo := filepath.Join(tmp, "repo")
	files["README.md"] = "hello\n"
	for name, body := range files {
		write(t, filepath.Join(repo, name), body)
	}
	git(t, repo, "init", "-q", "-b", "main")
	git(t, repo, "add", "-A")
	git(t, repo, "commit", "-q", "-m", "init")

	res, err := isolate.Create(repo, "t1", isolate.CreateOptions{Backend: isolate.BackendGit, Session: "s1"})
	if err != nil || res.Status == "error" {
		t.Fatalf("create task tree: %v %+v", err, res)
	}
	cfg, err := config.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	return res.Path, Options{
		Root: repo, Task: "t1", Session: "s1", Config: cfg, SlotDir: t.TempDir(),
	}
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// families lists the family of each finding, in order: the assertion most
// tests need.
func families(r Result) []string {
	var out []string
	for _, f := range r.Findings {
		out = append(out, f.Family)
	}
	return out
}

func TestCheckRedAtBaselineIsNotTheTasks(t *testing.T) {
	tree, o := setup(t, map[string]string{"src/a.txt": "a\n"})
	write(t, filepath.Join(tree, "src/a.txt"), "changed\n")
	o.Owned = []string{"src/"}
	o.Checks = checks.Config{Items: []checks.Item{{Name: "lint", Run: "false"}}}

	r := Run(o)
	if r.Status != "pass" || len(r.Findings) != 0 {
		t.Fatalf("a check red at the baseline must not be a finding: %+v", r)
	}
}

func TestCheckTheTaskMadeRedIsReported(t *testing.T) {
	tree, o := setup(t, map[string]string{"src/a.txt": "a\n"})
	write(t, filepath.Join(tree, "bad.txt"), "x\n")
	o.Owned = []string{"bad.txt"}
	o.Checks = checks.Config{Items: []checks.Item{{Name: "types", Run: "test ! -e bad.txt"}}}

	r := Run(o)
	if r.Status != "fail" || len(r.Findings) != 1 {
		t.Fatalf("want one finding: %+v", r)
	}
	f := r.Findings[0]
	if f.ID != "G1" || f.Family != "checks" || f.Case != "types" || f.Expected != "pass" || f.Cites != "checks.items" {
		t.Fatalf("wrong finding: %+v", f)
	}
}

func TestFailingCommandKeepsUncommittedAndUntrackedFiles(t *testing.T) {
	tree, o := setup(t, map[string]string{"src/a.txt": "a\n"})
	write(t, filepath.Join(tree, "src/a.txt"), "uncommitted\n")
	write(t, filepath.Join(tree, "new.txt"), "untracked\n")
	o.Owned = []string{"src/a.txt", "new.txt"}
	o.Run = "false"

	r := Run(o)
	if r.Status != "fail" || !slices.Equal(families(r), []string{"verification"}) {
		t.Fatalf("want one verification finding: %+v", r)
	}
	if got := read(t, filepath.Join(tree, "src/a.txt")); got != "uncommitted\n" {
		t.Fatalf("tracked change lost: %q", got)
	}
	if got := read(t, filepath.Join(tree, "new.txt")); got != "untracked\n" {
		t.Fatalf("untracked file lost: %q", got)
	}
}

func TestOwnedEntries(t *testing.T) {
	cases := []struct {
		path    string
		entries []string
		want    bool
	}{
		{"src/x", []string{"src/"}, true},
		{"src2/x", []string{"src/"}, false},
		{"src/x", []string{"src/**"}, true},
		{"src2/x", []string{"src/**"}, false},
		{"dir/x", []string{"dir/*"}, true},
		{"dir/x", []string{"dir/**"}, true},
		{"dir2/x", []string{"dir/*"}, false},
		{"a.txt", []string{"./a.txt"}, true},
		{"a.txt2", []string{"a.txt"}, false},
		{"src/x", []string{"a.txt", "src/"}, true},
	}
	for _, c := range cases {
		if got := owned(c.path, c.entries); got != c.want {
			t.Errorf("owned(%q, %q) = %v, want %v", c.path, c.entries, got, c.want)
		}
	}
}

func TestRenameOutOfOwnedDirectoryIsReported(t *testing.T) {
	tree, o := setup(t, map[string]string{"a/x.txt": "x\n"})
	if err := os.MkdirAll(filepath.Join(tree, "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, tree, "mv", "a/x.txt", "b/x.txt")
	o.Owned = []string{"b/"}

	r := Run(o)
	if r.Status != "fail" || len(r.Findings) != 1 {
		t.Fatalf("want one ownership finding: %+v", r)
	}
	if f := r.Findings[0]; f.Family != "ownership" || f.Actual != "a/x.txt" {
		t.Fatalf("the old name must be the finding: %+v", f)
	}
}

// git quotes such names unless it is asked for them as they are.
func TestOwnedFileWithAnUnusualNameIsOwned(t *testing.T) {
	tree, o := setup(t, map[string]string{"a/日本語.md": "x\n", `a/with "quotes".md`: "x\n"})
	for _, name := range []string{"日本語.md", `with "quotes".md`} {
		if err := os.WriteFile(filepath.Join(tree, "a", name), []byte("y\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	o.Owned = []string{"a/日本語.md", `a/with "quotes".md`}
	if r := Run(o); r.Status != "pass" {
		t.Fatalf("both files are owned: %+v", r)
	}
}

func TestNoCommandRunsAfterOwnershipOrFrozenFinding(t *testing.T) {
	cases := []struct {
		name   string
		change string
		owned  []string
		frozen []string
		family string
	}{
		{"ownership", "other.txt", []string{"src/"}, nil, "ownership"},
		{"frozen", "spec/lock.qnt", []string{"spec/**"}, []string{"spec/"}, "frozen"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tree, o := setup(t, map[string]string{"src/a.txt": "a\n", "spec/lock.qnt": "m\n"})
			write(t, filepath.Join(tree, c.change), "x\n")
			o.Owned, o.Frozen = c.owned, c.frozen
			o.Run = "touch marker"

			r := Run(o)
			if r.Status != "fail" || !slices.Contains(families(r), c.family) {
				t.Fatalf("want a %s finding: %+v", c.family, r)
			}
			if slices.Contains(families(r), "verification") {
				t.Fatalf("the command must not run: %+v", r)
			}
			if _, err := os.Stat(filepath.Join(tree, "marker")); err == nil {
				t.Fatal("the verification command ran and created its marker file")
			}
		})
	}
}

func TestMissingTreeIsAnError(t *testing.T) {
	_, o := setup(t, map[string]string{"src/a.txt": "a\n"})
	o.Task = "t9"

	r := Run(o)
	if r.Status != "error" || r.Reason != "no tree for task t9" || r.Findings == nil || len(r.Findings) != 0 {
		t.Fatalf("want an error without findings: %+v", r)
	}
}

func TestOrchestraDirectoryNeverCounts(t *testing.T) {
	tree, o := setup(t, map[string]string{"src/a.txt": "a\n"})
	write(t, filepath.Join(tree, ".orchestra/note.txt"), "bookkeeping\n")

	r := Run(o)
	if r.Status != "pass" || len(r.Findings) != 0 {
		t.Fatalf("a change under .orchestra/ must not be reported: %+v", r)
	}
}
