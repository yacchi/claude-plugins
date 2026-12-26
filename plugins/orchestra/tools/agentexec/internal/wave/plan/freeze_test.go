package plan

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// freezeEnv is a plan beside a frozen overlay and a checkout, all under one
// temporary directory. The checkout starts with spec/a.txt and spec/b.txt.
type freezeEnv struct {
	plan, repo string
}

func newFreezeEnv(t *testing.T) freezeEnv {
	t.Helper()
	dir := t.TempDir()
	env := freezeEnv{plan: filepath.Join(dir, "plan.json"), repo: filepath.Join(dir, "repo")}
	mustWrite(t, env.repo, "spec/a.txt", "repo a\n")
	mustWrite(t, env.repo, "spec/b.txt", "repo b\n")
	return env
}

func (e freezeEnv) frozen() string { return FrozenDir(e.plan) }

func mustWrite(t *testing.T, root, rel, body string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mustRead(t *testing.T, root, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func exists(root, rel string) bool {
	_, err := os.Lstat(filepath.Join(root, filepath.FromSlash(rel)))
	return err == nil
}

func paths(files []FrozenFile) []string {
	out := []string{}
	for _, f := range files {
		out = append(out, f.Path)
	}
	return out
}

// spec returns a plan with one property (P1, requirement R1) established by
// check "model" over the given files.
func spec(files ...string) *Plan {
	return &Plan{
		Requirements: []Requirement{{ID: "R1", Text: "the spec holds"}},
		Properties:   []Property{{ID: "P1", Requirement: "R1", Text: "a is a", By: []Evidence{{Means: "tests", Check: "model"}}}},
		SpecChecks:   []SpecCheck{{ID: "model", Files: files}},
	}
}

func TestFrozenFilesOverlayWinsAndSkipsDotDirs(t *testing.T) {
	env := newFreezeEnv(t)
	mustWrite(t, env.frozen(), "spec/a.txt", "overlay a\n")
	mustWrite(t, env.frozen(), "spec/c.txt", "c\n")
	mustWrite(t, env.frozen(), "spec/.lake/x", "build output\n")

	got, err := FrozenFiles(env.plan, env.repo, SpecCheck{ID: "model", Files: []string{"spec/"}})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"spec/a.txt", "spec/b.txt", "spec/c.txt"}; !reflect.DeepEqual(paths(got), want) {
		t.Fatalf("paths = %v, want %v", paths(got), want)
	}
	if want := sha256Hex([]byte("overlay a\n")); got[0].SHA256 != want {
		t.Errorf("spec/a.txt digest is the checkout's, want the overlay's")
	}
}

func TestFrozenFilesMissingEntryNamesFrozenDir(t *testing.T) {
	env := newFreezeEnv(t)
	_, err := FrozenFiles(env.plan, env.repo, SpecCheck{ID: "model", Files: []string{"nope/"}})
	want := "spec check model: nope/ is in neither " + env.frozen() + " nor the repository"
	if err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %q", err, want)
	}
}

func TestFrozenFilesAbsentRunsFileIsNotAnError(t *testing.T) {
	env := newFreezeEnv(t)
	c := SpecCheck{ID: "replay", Files: []string{"spec/gen.ndjson", "spec/a.txt"}, Runs: &Runs{File: "spec/gen.ndjson"}}
	got, err := FrozenFiles(env.plan, env.repo, c)
	if err != nil {
		t.Fatalf("absent runs file: %v", err)
	}
	if want := []string{"spec/a.txt"}; !reflect.DeepEqual(paths(got), want) {
		t.Fatalf("paths = %v, want %v", paths(got), want)
	}
	c.Runs = nil
	if _, err := FrozenFiles(env.plan, env.repo, c); err == nil {
		t.Fatal("a missing entry that is not the runs file must fail")
	}
}

func TestMaterializeKeepsRepoFilesDropsStaleAndSkipsDotDirs(t *testing.T) {
	env := newFreezeEnv(t)
	mustWrite(t, env.frozen(), "spec/a.txt", "overlay a\n")
	mustWrite(t, env.frozen(), "spec/c.txt", "c\n")
	tree := t.TempDir()
	mustWrite(t, tree, "spec/a.txt", "old\n")
	mustWrite(t, tree, "spec/stale", "x\n")
	mustWrite(t, tree, "spec/.lake/out", "keep\n")

	if err := Materialize(env.plan, env.repo, SpecCheck{ID: "model", Files: []string{"spec/"}}, tree); err != nil {
		t.Fatal(err)
	}
	if got := mustRead(t, tree, "spec/a.txt"); got != "overlay a\n" {
		t.Errorf("spec/a.txt = %q, want the overlay's copy", got)
	}
	if got := mustRead(t, tree, "spec/b.txt"); got != "repo b\n" {
		t.Errorf("spec/b.txt = %q, want the checkout's copy", got)
	}
	if got := mustRead(t, tree, "spec/c.txt"); got != "c\n" {
		t.Errorf("spec/c.txt = %q", got)
	}
	if exists(tree, "spec/stale") {
		t.Error("spec/stale survived Materialize")
	}
	if got := mustRead(t, tree, "spec/.lake/out"); got != "keep\n" {
		t.Error("build output in a dot directory was deleted")
	}
}

func TestMaterializeRefusalChangesNothing(t *testing.T) {
	env := newFreezeEnv(t)
	outside := t.TempDir()
	mustWrite(t, outside, "victim", "v\n")

	t.Run("dotdot entry", func(t *testing.T) {
		tree := t.TempDir()
		mustWrite(t, tree, "spec/stale", "s\n")
		c := SpecCheck{ID: "model", Files: []string{"spec/", "../" + filepath.Base(outside) + "/"}}
		if err := Materialize(env.plan, env.repo, c, tree); err == nil {
			t.Fatal("a .. entry was accepted")
		}
		if got := mustRead(t, tree, "spec/stale"); got != "s\n" {
			t.Error("tree changed although Materialize refused")
		}
	})

	t.Run("symlink in tree", func(t *testing.T) {
		tree := t.TempDir()
		mustWrite(t, tree, "spec/stale", "s\n")
		if err := os.RemoveAll(filepath.Join(tree, "spec")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(tree, "spec")); err != nil {
			t.Fatal(err)
		}
		if err := Materialize(env.plan, env.repo, SpecCheck{ID: "model", Files: []string{"spec/"}}, tree); err == nil {
			t.Fatal("a symlinked destination was accepted")
		}
		if got := mustRead(t, outside, "victim"); got != "v\n" {
			t.Error("a file outside the tree was touched")
		}
	})

	t.Run("symlink in checkout", func(t *testing.T) {
		repo := t.TempDir()
		mustWrite(t, repo, "spec/a.txt", "a\n")
		if err := os.Symlink(filepath.Join(outside, "victim"), filepath.Join(repo, "spec", "link")); err != nil {
			t.Fatal(err)
		}
		tree := t.TempDir()
		err := Materialize(env.plan, repo, SpecCheck{ID: "model", Files: []string{"spec/"}}, tree)
		if err == nil {
			t.Fatal("a symlink in the checkout was followed")
		}
	})
}

func TestMaterializeStaleSymlinkIsRemovedNotFollowed(t *testing.T) {
	env := newFreezeEnv(t)
	outside := t.TempDir()
	mustWrite(t, outside, "victim", "v\n")
	tree := t.TempDir()
	mustWrite(t, tree, "spec/keep.txt", "k\n")
	if err := os.Symlink(filepath.Join(outside, "victim"), filepath.Join(tree, "spec", "link")); err != nil {
		t.Fatal(err)
	}
	if err := Materialize(env.plan, env.repo, SpecCheck{ID: "model", Files: []string{"spec/"}}, tree); err != nil {
		t.Fatal(err)
	}
	if exists(tree, "spec/link") {
		t.Error("stale symlink survived")
	}
	if got := mustRead(t, outside, "victim"); got != "v\n" {
		t.Error("the target of a stale symlink was touched")
	}
}

func TestMaterializeRejectsCheckoutAsTree(t *testing.T) {
	env := newFreezeEnv(t)
	err := Materialize(env.plan, env.repo, SpecCheck{ID: "model", Files: []string{"spec/"}}, env.repo)
	if err == nil {
		t.Fatal("the checkout was accepted as the tree")
	}
}

func TestPutOverlayStaysInsideFrozenDir(t *testing.T) {
	env := newFreezeEnv(t)
	if err := PutOverlay(env.plan, "spec/new.txt", []byte("n\n")); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(env.frozen(), "spec", "new.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o644 {
		t.Errorf("mode = %o, want 644", info.Mode().Perm())
	}

	dir := filepath.Dir(env.plan)
	if err := PutOverlay(env.plan, "../escape.txt", []byte("e")); err == nil {
		t.Fatal(`"../escape.txt" was accepted`)
	}
	if exists(dir, "escape.txt") {
		t.Error("PutOverlay wrote outside the frozen dir")
	}

	outside := t.TempDir()
	if err := os.MkdirAll(env.frozen(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(env.frozen(), "link")); err != nil {
		t.Fatal(err)
	}
	if err := PutOverlay(env.plan, "link/x", []byte("x")); err == nil {
		t.Fatal("a write through a symlink was accepted")
	}
	if exists(outside, "x") {
		t.Error("PutOverlay wrote through a symlink")
	}
}

func TestFreezeProblemNamesWhatChanged(t *testing.T) {
	// Each case changes the frozen spec once, after WriteFreeze, and names the
	// path FreezeProblem must report; "" means the plan file itself.
	cases := []struct {
		name   string
		change func(t *testing.T, env freezeEnv, p *Plan)
		named  string
	}{
		{"checkout file changed", func(t *testing.T, env freezeEnv, p *Plan) {
			mustWrite(t, env.repo, "spec/b.txt", "edited\n")
		}, "spec/b.txt"},
		{"checkout file removed", func(t *testing.T, env freezeEnv, p *Plan) {
			if err := os.Remove(filepath.Join(env.repo, "spec", "b.txt")); err != nil {
				t.Fatal(err)
			}
		}, "spec/b.txt"},
		{"overlay copy changed", func(t *testing.T, env freezeEnv, p *Plan) {
			mustWrite(t, env.frozen(), "spec/a.txt", "o\n")
		}, "spec/a.txt"},
		{"file added", func(t *testing.T, env freezeEnv, p *Plan) {
			mustWrite(t, env.repo, "spec/new.txt", "n\n")
		}, "spec/new.txt"},
		{"property text changed", func(t *testing.T, env freezeEnv, p *Plan) {
			p.Properties[0].Text = "a is b"
		}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newFreezeEnv(t)
			p := spec("spec/")
			if _, err := WriteFreeze(env.plan, env.repo, Start{}, p, nil); err != nil {
				t.Fatal(err)
			}
			if got := FreezeProblem(env.plan, env.repo, Start{}, p); got != "" {
				t.Fatalf("unchanged spec reported %q", got)
			}
			tc.change(t, env, p)
			named := tc.named
			if named == "" {
				named = env.plan
			}
			want := "the frozen spec changed since it was verified (" + named + "): run agent-exec plan next until it answers done"
			if got := FreezeProblem(env.plan, env.repo, Start{}, p); got != want {
				t.Fatalf("FreezeProblem = %q, want %q", got, want)
			}
		})
	}
}

func TestFreezeProblemNotFrozen(t *testing.T) {
	env := newFreezeEnv(t)
	p := spec("spec/")
	want := "the plan's spec checks are not frozen: run agent-exec plan next until it answers done"
	if got := FreezeProblem(env.plan, env.repo, Start{}, p); got != want {
		t.Fatalf("no manifest: %q", got)
	}
	if got := FreezeProblem(env.plan, env.repo, Start{}, spec()); got != "" {
		t.Fatalf("a plan without files reported %q", got)
	}
}

func TestLoadFreezeAbsentAndBroken(t *testing.T) {
	env := newFreezeEnv(t)
	f, err := LoadFreeze(env.plan)
	if f != nil || err != nil {
		t.Fatalf("absent manifest: %v, %v", f, err)
	}
	mustWrite(t, filepath.Dir(env.plan), "plan.freeze.json", "{not json")
	_, err = LoadFreeze(env.plan)
	if err == nil || !strings.HasPrefix(err.Error(), "read freeze manifest "+FreezePath(env.plan)+": ") {
		t.Fatalf("broken manifest: %v", err)
	}
}

func TestWriteFreezeEmptyListsAreArrays(t *testing.T) {
	env := newFreezeEnv(t)
	f, err := WriteFreeze(env.plan, env.repo, Start{}, &Plan{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if f.Entries == nil || f.Files == nil {
		t.Fatal("entries and files must be empty lists, not nil")
	}
	if got := mustRead(t, filepath.Dir(env.plan), "plan.freeze.json"); !strings.Contains(got, `"entries": []`) || !strings.Contains(got, `"files": []`) {
		t.Errorf("manifest = %s", got)
	}
}

func TestTouched(t *testing.T) {
	f := &Freeze{Entries: []string{"spec/", "go/lock/replay_test.go"}}
	got := f.Touched([]string{"spec/a.qnt", "spec/new.txt", "src2/x", "spec2/x", "go/lock/replay_test.go"})
	want := []string{"spec/a.qnt", "spec/new.txt", "go/lock/replay_test.go"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Touched = %v, want %v", got, want)
	}
	if got := (&Freeze{Entries: []string{"src/"}}).Touched([]string{"src2/x"}); got != nil {
		t.Fatalf("src/ matched src2/x: %v", got)
	}
	if got := (&Freeze{Entries: []string{"./spec/"}}).Touched([]string{"./spec/a"}); len(got) != 1 {
		t.Fatalf("./ prefixes not stripped: %v", got)
	}
	var nilFreeze *Freeze
	if got := nilFreeze.Touched([]string{"spec/a"}); got != nil {
		t.Fatalf("nil receiver touched %v", got)
	}
}

func TestCheckHashCoversPropertiesNotBriefs(t *testing.T) {
	env := newFreezeEnv(t)
	p := spec("spec/")
	p.Packages = []Package{{ID: "x", Brief: "one", Spec: "x.md"}}
	c := p.SpecChecks[0]
	h := func() string {
		t.Helper()
		got, err := CheckHash(env.plan, env.repo, p, c)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	base := h()

	p.Packages[0].Brief = "two"
	p.Packages[0].Spec = "y.md"
	if h() != base {
		t.Error("a brief or spec change altered the check hash")
	}

	p.Properties[0].Text = "changed"
	if h() == base {
		t.Error("a property text change did not alter the check hash")
	}
	p.Properties[0].Text = "a is a"

	p.Requirements[0].Text = "changed"
	if h() == base {
		t.Error("a requirement text change did not alter the check hash")
	}
}

func TestCheckHashIgnoresDotDirectories(t *testing.T) {
	env := newFreezeEnv(t)
	p := spec("spec/")
	c := p.SpecChecks[0]
	first, err := CheckHash(env.plan, env.repo, p, c)
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, env.frozen(), "spec/.lake/x", "build\n")
	second, err := CheckHash(env.plan, env.repo, p, c)
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Error("build output in a dot directory changed the check hash")
	}
}

func TestRunsFileChangesPlanHashNotItsProducer(t *testing.T) {
	env := newFreezeEnv(t)
	mustWrite(t, env.repo, "spec/model.txt", "m\n")
	mustWrite(t, env.repo, "spec/runs.ndjson", "run 1\n")
	p := &Plan{SpecChecks: []SpecCheck{
		{ID: "gen", Files: []string{"spec/model.txt", "spec/runs.ndjson"}, Runs: &Runs{File: "spec/runs.ndjson", Count: 1, Steps: 1, Seed: 1}},
		{ID: "replay", Files: []string{"spec/runs.ndjson"}},
	}}
	gen0, _ := CheckHash(env.plan, env.repo, p, p.SpecChecks[0])
	rep0, _ := CheckHash(env.plan, env.repo, p, p.SpecChecks[1])
	plan0, err := PlanHash(env.plan, env.repo, p)
	if err != nil {
		t.Fatal(err)
	}

	mustWrite(t, env.repo, "spec/runs.ndjson", "run 2\n")
	gen1, _ := CheckHash(env.plan, env.repo, p, p.SpecChecks[0])
	rep1, _ := CheckHash(env.plan, env.repo, p, p.SpecChecks[1])
	plan1, err := PlanHash(env.plan, env.repo, p)
	if err != nil {
		t.Fatal(err)
	}
	if gen0 != gen1 {
		t.Error("the runs file changed the hash of the check that generates it")
	}
	if rep0 == rep1 {
		t.Error("the runs file did not change the hash of the check that lists it")
	}
	if plan0 == plan1 {
		t.Error("the runs file did not change the plan hash")
	}
}

func TestWriteFreezeThenProblemIsEmpty(t *testing.T) {
	env := newFreezeEnv(t)
	mustWrite(t, env.frozen(), "spec/a.txt", "o\n")
	p := spec("spec/")
	f, err := WriteFreeze(env.plan, env.repo, Start{}, p, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"spec/"}; !reflect.DeepEqual(f.Entries, want) {
		t.Errorf("entries = %v, want %v", f.Entries, want)
	}
	if want := []string{"spec/a.txt", "spec/b.txt"}; !reflect.DeepEqual(paths(f.Files), want) {
		t.Errorf("files = %v, want %v", paths(f.Files), want)
	}
	loaded, err := LoadFreeze(env.plan)
	if err != nil || loaded == nil || loaded.Hash != f.Hash {
		t.Fatalf("LoadFreeze = %v, %v", loaded, err)
	}
	if got := FreezeProblem(env.plan, env.repo, Start{}, p); got != "" {
		t.Fatalf("FreezeProblem after WriteFreeze = %q", got)
	}
}
