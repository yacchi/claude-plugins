package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const japaneseName = "資料/日本語 版.md"

func TestRefreshNoteNamesAFileOutsideASCII(t *testing.T) {
	w := newWaveRepo(t)
	w.plan(pkgDef{id: "A", owned: []string{"資料"}}, pkgDef{id: "B", dependsOn: []string{"A"}})
	refreshCloseStaleB(w, map[string]string{"b.txt": "b from before\n"})
	ex := newFake(t, map[string][]round{
		"A": {edit(map[string]string{japaneseName: "a\n"})},
		"B": {edit(map[string]string{"b2.txt": "b2\n"})},
	})
	_, code := w.run(ex)
	eq(t, "exit", code, 0)
	ctx, _ := readFile(filepath.Join(w.waveDir, "context", "B.md"))
	if !strings.Contains(ctx, "\n- "+japaneseName+"\n") {
		t.Errorf("B is not told of %s:\n%s", japaneseName, ctx)
	}
}

func TestFinalChecksSeeAFileOutsideASCIIAndMapItsFailure(t *testing.T) {
	w := newWaveRepo(t)
	w.verifyMode = "final"
	w.checks("checks:\n  items:\n    - name: docs\n      paths: [\"**/*.md\"]\n" +
		"      run: \"! grep -l BAD {files} | sed 's/ .*//' | grep .\"\n")
	// A owns only a.txt, so the commit alone says whose file it is. B's commit
	// comes last and is empty of it.
	w.plan(pkgDef{id: "A"}, pkgDef{id: "B", dependsOn: []string{"A"}})
	name := "日本語.md"
	ex := newFake(t, map[string][]round{
		"A":     {edit(map[string]string{name: "BAD\n"})},
		"B":     {edit(map[string]string{"b.txt": "b\n", "b2.txt": "b\n"})},
		"fix-1": {edit(map[string]string{name: "good\n"})},
	})
	_, code := w.run(ex)
	eq(t, "exit", code, 0)
	eqJSON(t, "fixup", w.details("fixup", "*"), []any{map[string]any{
		"round": 1, "for": "A", "cls": "standard", "checks": []any{"docs"}}})
	spec, _ := readFile(filepath.Join(w.waveDir, "fixups", "fix-1.md"))
	if !strings.Contains(spec, "Files it changed:\n- "+name+"\n") {
		t.Errorf("the fix-up does not name the file:\n%s", spec)
	}
}

// A moved file is gone from its old path, which the next worker and a failure
// that names it have to go by.
func TestAMovedFileCountsUnderItsOldPathToo(t *testing.T) {
	w := newWaveRepo(t)
	w.verifyMode = "final"
	w.checks("checks:\n  items:\n    - name: docs\n      run: \"[ -f fixed.txt ] || { echo cannot find shared.txt; exit 1; }\"\n")
	w.plan(pkgDef{id: "A"}, pkgDef{id: "B", dependsOn: []string{"A"}})
	refreshCloseStaleB(w, map[string]string{"b.txt": "b from before\n"})
	move := func(t *testing.T, s spec, ex []string) map[string]any {
		path := createTree(t, s)
		if err := os.Rename(filepath.Join(path, "shared.txt"), filepath.Join(path, "moved.txt")); err != nil {
			t.Error(err)
		}
		return edit(nil)(t, s, ex)
	}
	ex := newFake(t, map[string][]round{
		"A": {move}, "B": {edit(map[string]string{"b2.txt": "b2\n"})},
		"fix-1": {edit(map[string]string{"fixed.txt": "x\n"})},
	})
	_, code := w.run(ex)
	eq(t, "exit", code, 0)
	ctx, _ := readFile(filepath.Join(w.waveDir, "context", "B.md"))
	if !strings.Contains(ctx, "\n- moved.txt\n- shared.txt\n") {
		t.Errorf("B is not told that shared.txt is gone:\n%s", ctx)
	}
	eqJSON(t, "fixup", w.details("fixup", "*"), []any{map[string]any{
		"round": 1, "for": "A", "cls": "standard", "checks": []any{"docs"}}})
}

func TestPathLikeTakesLettersWithMarks(t *testing.T) {
	for _, p := range []string{"日本語.md", "か\u3099.md", "ที่.md", "docs/हिन्दी.md"} {
		eq(t, p, pathLike(p), true)
	}
}

func TestNamedCommitsKeepsCommitsWithoutFilesApart(t *testing.T) {
	w := newWaveRepo(t)
	base := w.git(w.repo, "rev-parse", "HEAD")
	commit := func(subject string, files ...string) {
		for _, f := range files {
			writeFile(t, filepath.Join(w.repo, f), "x\n")
		}
		w.git(w.repo, "add", "-A")
		w.git(w.repo, "commit", "-q", "--allow-empty", "-m", subject)
	}
	commit("one", "a b.txt", "日本語.md")
	commit("none")
	commit("two", "c.txt")
	out, err := gitRun(w.repo, "log", "-z", "--reverse", "--format=%x00%s", "--name-only", base+"..HEAD")
	if err != nil {
		t.Fatal(err)
	}
	var got []any
	for _, c := range namedCommits(out) {
		got = append(got, []any{c.subject, orEmpty(c.files)})
	}
	eqJSON(t, "commits", got, []any{
		[]any{"one", []string{"a b.txt", "日本語.md"}}, []any{"none", []string{}}, []any{"two", []string{"c.txt"}}})
	eq(t, "commits of an empty log", len(namedCommits("")), 0)
}
