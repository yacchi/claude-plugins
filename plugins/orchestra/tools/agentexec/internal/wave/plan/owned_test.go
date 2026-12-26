package plan

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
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

// planOwning loads a plan whose package A owns entry and B owns b/x.go.
func planOwning(t *testing.T, entry string) (*Plan, error) {
	t.Helper()
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"s.md": "spec\n", "plan.json": `{"packages": [
		{"id": "A", "spec": "s.md", "cls": "light", "files_owned": [` + strconv.Quote(entry) + `]},
		{"id": "B", "spec": "s.md", "cls": "light", "files_owned": ["b/x.go"]}]}`})
	return Load(filepath.Join(dir, "plan.json"))
}

func TestLoadNormalizesFilesOwned(t *testing.T) {
	for entry, want := range map[string]string{" b/x.go": "b/x.go", `b\x.go`: "b/x.go", "./b//": "b/", "a/../b/*.go": "b/*.go"} {
		p, err := planOwning(t, entry)
		if err != nil {
			t.Errorf("%q: %v", entry, err)
			continue
		}
		if got := p.Packages[0].FilesOwned; len(got) != 1 || got[0] != want {
			t.Errorf("%q: %q, want %q", entry, got, want)
		}
		if got := Select(p, Status{}, 9); len(got) != 1 {
			t.Errorf("%q: A and B are chosen together: %v", entry, got)
		}
	}
	for _, entry := range []string{"", "{a,b}/x.go", "/repo/b/x.go", "../b/x.go", "."} {
		if _, err := planOwning(t, entry); err == nil || !strings.Contains(err.Error(), "A: files_owned") ||
			!strings.Contains(err.Error(), "relative to the repository root, such as") {
			t.Errorf("%q: %v", entry, err)
		}
	}
}

func TestOwns(t *testing.T) {
	for _, c := range []struct {
		entry, path string
		want        bool
	}{
		{"src/", "src/a/b.go", true}, {"src", "src/a/b.go", true}, {"src", "src", true}, {"src/", "srcs/a.go", false},
		{"src/*", "src/a.go", true}, {"src/*", "src/a/b.go", false}, {"src/*/", "src/a/b/c.go", true}, {"src/*/", "src/a.go", false},
		{"**", "a/b.go", true}, {"src/**", "src", false}, {"**/x.go", "x.go", true}, {"a/**/x.go", "a/b/c/x.go", true},
		{"*.go", "a.go", true}, {"*.go", "a/b.go", false}, {"日?.md", "日本.md", true}, {"a*b*c", "abxbc", true},
		{"app/[id]/page.tsx", "app/[id]/page.tsx", true}, {"app/[id]", "app/i/page.tsx", false},
	} {
		if got := Owns(c.entry, c.path); got != c.want {
			t.Errorf("Owns(%q, %q) = %v", c.entry, c.path, got)
		}
		if c.want && !Overlaps([]string{c.entry}, []string{c.path}) {
			t.Errorf("%q owns %q and does not overlap it", c.entry, c.path)
		}
	}
}

func TestOwnedInFollowsLinksInsideTheRepository(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dir, "repo")
	writeTree(t, root, map[string]string{"packages/lib/x.go": "x", "AGENTS.md": "x"})
	writeTree(t, dir, map[string]string{"outside/x.go": "x"})
	for link, to := range map[string]string{"lib": "packages/lib", "CLAUDE.md": "AGENTS.md", "out": "../outside", "gone": "nowhere"} {
		if err := os.Symlink(to, filepath.Join(root, link)); err != nil {
			t.Skip(err)
		}
	}
	for entry, want := range map[string][]string{
		"lib/new.go": {"lib/new.go", "packages/lib/new.go"}, "lib/": {"lib/", "packages/lib/"}, "lib/**": {"lib/**", "packages/lib/**"},
		"CLAUDE.md": {"CLAUDE.md", "AGENTS.md"}, "out/x.go": {"out/x.go"}, "gone": {"gone"}, "new/x.go": {"new/x.go"},
		"packages/**": {"packages/**"}, "**": {"**"}, "l*/x.go": {"l*/x.go"},
	} {
		if got := OwnedIn([]string{entry}, root); !slices.Equal(got, want) {
			t.Errorf("%q: %q, want %q", entry, got, want)
		}
	}
}

// A glob that covers the jest config owns it, like the plain path does.
func TestTsJestConfigOwnedByAGlob(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{"web/jest.config.js": "module.exports = {preset: 'ts-jest'}\n"})
	for _, entry := range []string{"web/**", "web", "web/"} {
		if err := CheckTsJest(&Plan{Packages: []Package{{ID: "A", FilesOwned: []string{entry}}}}, root, false); err != nil {
			t.Errorf("%q: %v", entry, err)
		}
	}
}
