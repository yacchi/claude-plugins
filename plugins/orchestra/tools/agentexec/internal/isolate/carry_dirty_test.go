package isolate

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// carryNames are file names that git quotes in its line-based output.
var carryNames = []string{"日本語.md", `a "quoted" name.txt`, "tab\there.txt", " lead and trail "}

func TestCarryDirtyTakesEveryFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the names are not valid there")
	}
	repo := newRepo(t)
	for _, name := range carryNames {
		writeFile(t, filepath.Join(repo, "tracked "+name), "old\n")
	}
	for _, rel := range []string{"gone.txt", "swap", "dir/x", "cached.env", "run.sh", "old.txt"} {
		writeFile(t, filepath.Join(repo, rel), rel+"\n")
	}
	git(t, repo, "add", "-A")
	git(t, repo, "commit", "-q", "-m", "files")
	for _, name := range carryNames {
		writeFile(t, filepath.Join(repo, "tracked "+name), "new\n")
		writeFile(t, filepath.Join(repo, "sub", name), "n\n")
	}
	os.Remove(filepath.Join(repo, "gone.txt"))
	os.Remove(filepath.Join(repo, "swap"))
	writeFile(t, filepath.Join(repo, "swap", "inner"), "i\n")
	os.RemoveAll(filepath.Join(repo, "dir"))
	writeFile(t, filepath.Join(repo, "dir"), "now a file\n")
	writeFile(t, filepath.Join(repo, ".gitignore"), "node_modules/\ncached.env\nforced\n")
	git(t, repo, "rm", "-q", "--cached", "cached.env")
	writeFile(t, filepath.Join(repo, "forced"), "f\n")
	git(t, repo, "add", "-f", "forced")
	git(t, repo, "mv", "old.txt", "renamed.txt")
	if err := os.Chmod(filepath.Join(repo, "run.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	for link, to := range map[string]string{"link": "README.md", "dangling": "nowhere"} {
		if err := os.Symlink(to, filepath.Join(repo, link)); err != nil {
			t.Fatal(err)
		}
	}
	// The user's diff settings must not decide what is carried.
	git(t, repo, "config", "diff.noprefix", "true")
	git(t, repo, "config", "diff.external", "false")

	res, err := Create(repo, "t", CreateOptions{Backend: BackendGit})
	if err != nil || res.Status != "created" || res.CarryNote != "" {
		t.Fatalf("%+v, %v", res, err)
	}
	// What the tree committed is what the user's work would commit.
	git(t, repo, "add", "-A")
	if want, got := git(t, repo, "write-tree"), git(t, res.Path, "rev-parse", "HEAD^{tree}"); got != want {
		t.Errorf("the tree differs from the checkout:\n%s", git(t, repo, "diff", "--stat", strings.TrimSpace(got), strings.TrimSpace(want)))
	}
	if st := git(t, res.Path, "status", "--porcelain"); st != "" {
		t.Errorf("the new tree is dirty: %q", st)
	}
}

func TestCarryDirtyFailsLoudly(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("needs file permissions")
	}
	for _, tracked := range []bool{true, false} {
		repo := newRepo(t)
		file := filepath.Join(repo, "secret.txt")
		writeFile(t, file, "one\n")
		if tracked {
			git(t, repo, "add", "-A")
			git(t, repo, "commit", "-q", "-m", "s")
			writeFile(t, file, "two, longer\n")
		}
		if err := os.Chmod(file, 0o000); err != nil {
			t.Fatal(err)
		}
		res, err := Create(repo, "t", CreateOptions{Backend: BackendGit})
		if err != nil || res.Status != "error" || !strings.Contains(res.Reason, "secret.txt") {
			t.Errorf("tracked %v: %+v, %v", tracked, res, err)
		}
		if b := branches(t, repo); b != "main" {
			t.Errorf("tracked %v: branches left: %q", tracked, b)
		}
	}
}

func TestCarryDirtyNamesWhatStaysOut(t *testing.T) {
	repo := newRepo(t)
	writeFile(t, filepath.Join(repo, ".pnpm-store", "日本.txt"), "one\n")
	git(t, repo, "add", "-A", "-f")
	git(t, repo, "commit", "-q", "-m", "store")
	writeFile(t, filepath.Join(repo, ".pnpm-store", "new.txt"), "untracked: left out on purpose\n")
	res, err := Create(repo, "quiet", CreateOptions{Backend: BackendGit})
	if err != nil || res.Status != "created" || res.CarryNote != "" {
		t.Fatalf("%+v, %v", res, err)
	}

	writeFile(t, filepath.Join(repo, ".pnpm-store", "日本.txt"), "two\n")
	writeFile(t, filepath.Join(repo, "clone", "f"), "f\n")
	git(t, filepath.Join(repo, "clone"), "init", "-q")
	res, err = Create(repo, "t", CreateOptions{Backend: BackendGit})
	if err != nil || res.Status != "created" {
		t.Fatalf("%+v, %v", res, err)
	}
	for _, want := range []string{"isolation.exclude_paths", ".pnpm-store/日本.txt", "clone/"} {
		if !strings.Contains(res.CarryNote, want) {
			t.Errorf("note %q does not name %s", res.CarryNote, want)
		}
	}
	if got := readFile(t, filepath.Join(res.Path, ".pnpm-store", "日本.txt")); got != "one\n" {
		t.Errorf("excluded edit carried: %q", got)
	}
}

func TestCarryDirtySubmodule(t *testing.T) {
	repo := newRepo(t)
	lib := filepath.Join(filepath.Dir(repo), "lib")
	writeFile(t, filepath.Join(lib, "l"), "1\n")
	git(t, lib, "init", "-q")
	git(t, lib, "add", "-A")
	git(t, lib, "commit", "-q", "-m", "l")
	git(t, repo, "-c", "protocol.file.allow=always", "submodule", "add", "-q", lib, "lib")
	git(t, repo, "commit", "-q", "-m", "lib")
	sub := filepath.Join(repo, "lib")
	writeFile(t, filepath.Join(sub, "l"), "dirty\n")
	if res, err := Create(repo, "dirty", CreateOptions{Backend: BackendGit}); err != nil || res.Status != "created" {
		t.Fatalf("dirty submodule: %+v, %v", res, err)
	}
	git(t, sub, "commit", "-q", "-am", "2")
	res, err := Create(repo, "moved", CreateOptions{Backend: BackendGit})
	if err != nil || res.Status != "created" {
		t.Fatalf("moved submodule: %+v, %v", res, err)
	}
	if want := strings.TrimSpace(git(t, sub, "rev-parse", "HEAD")); !strings.Contains(git(t, res.Path, "ls-tree", "HEAD", "lib"), want) {
		t.Errorf("the submodule's commit was not carried")
	}
}

func TestPathsAreNotQuoted(t *testing.T) {
	repo := newRepo(t)
	for _, name := range []string{"日本語.md", "a b.txt"} {
		writeFile(t, filepath.Join(repo, name), "old\n")
	}
	git(t, repo, "add", "-A")
	git(t, repo, "commit", "-q", "-m", "f")
	path := create(t, repo, "t", "")
	writeFile(t, filepath.Join(path, "日本語.md"), "new\n")
	writeFile(t, filepath.Join(path, "追加.md"), "new\n")
	writeFile(t, filepath.Join(path, ".pnpm-store", "店.txt"), "x\n")
	git(t, path, "mv", "a b.txt", "ろ.txt")
	diff, err := Diff(repo, "t", "", true)
	if err != nil || !slices.Equal(diff.Files, []string{"ろ.txt", "日本語.md", "追加.md"}) || diff.Added != 1 {
		t.Errorf("files %q added %d, %v", diff.Files, diff.Added, err)
	}
	if diff.Excluded != 1 || !slices.Equal(diff.ExcludedDirs, []string{".pnpm-store/"}) {
		t.Errorf("excluded %d %q", diff.Excluded, diff.ExcludedDirs)
	}

	writeFile(t, filepath.Join(repo, "日本語.md"), "theirs\n")
	git(t, repo, "commit", "-q", "-am", "theirs")
	res, err := Refresh(repo, "t", "HEAD", "")
	if err != nil || res.Status != "conflicted" || len(res.Conflicts) != 1 || res.Conflicts[0].File != "日本語.md" {
		t.Errorf("refresh: %+v, %v", res, err)
	}
}
