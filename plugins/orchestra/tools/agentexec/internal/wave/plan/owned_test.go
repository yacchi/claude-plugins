package plan

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOverlapsSeesThroughSpelling(t *testing.T) {
	for _, entry := range []string{"a//b", "x/../a/b", "././a/b", "a/./b/", "a/b//*.go", "a/b/c/.."} {
		if !Overlaps([]string{entry}, []string{"a/b/x.go"}) || !Overlaps([]string{"a/b/x.go"}, []string{entry}) {
			t.Errorf("%q does not overlap a/b/x.go", entry)
		}
		if Overlaps([]string{entry}, []string{"x/y"}) {
			t.Errorf("%q overlaps x/y", entry)
		}
	}
}

func TestNormalizeOwnedFindsTheRepositoryByFile(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dir, "repo")
	if err := os.MkdirAll(filepath.Join(root, "Src", "api"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", dir)
	check := func(entry, want string) {
		t.Helper()
		if got, err := NormalizeOwned(entry, root); err != nil || got != want {
			t.Errorf("%q: %q, %v; want %q", entry, got, err, want)
		}
	}
	check(root+"/Src/**", "Src/**")
	check("~/repo/new/*.go", "new/*.go")
	check(`Src\api\x.go`, "Src/api/x.go")
	link := filepath.Join(dir, "link")
	if err := os.Symlink(root, link); err == nil {
		check(link+"/Src/api/", "Src/api/")
	}
	if _, err := os.Lstat(filepath.Join(root, "src")); err == nil {
		// The disk ignores case, so git and the glob matching see one spelling.
		check("src/API/New.go", "Src/api/New.go")
		check(filepath.Join(dir, "REPO")+"/src/x", "Src/x")
	}
	for _, entry := range []string{root, root + "/", root + "-other/x", dir + "/*/x"} {
		if got, err := NormalizeOwned(entry, root); err == nil {
			t.Errorf("%q was accepted as %q", entry, got)
		}
	}
	if got, err := NormalizeOwned(root+"/x", ""); err == nil {
		t.Errorf("an absolute entry without a repository was accepted as %q", got)
	}
}
