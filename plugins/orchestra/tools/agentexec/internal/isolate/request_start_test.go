package isolate

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/paths"
)

func TestStartCommitFollowsTheRequest(t *testing.T) {
	repo := newRepo(t)
	head := func(dir string) string { return strings.TrimSpace(git(t, dir, "rev-parse", "HEAD")) }
	want := func(name, into, tree, commit string) {
		t.Helper()
		gotTree, got, err := StartCommit(repo, into)
		if err != nil || got != commit || (tree != "" && paths.RealPath(gotTree) != paths.RealPath(tree)) {
			t.Fatalf("%s: %q %q %v, want %q %q", name, gotTree, got, err, tree, commit)
		}
	}
	want("no request", "feat", "", "")
	writeFile(t, filepath.Join(repo, "n.txt"), "n\n")
	asm, err := EnsureAssembly(repo, UncommittedInclude)
	if err != nil || asm.Status != "ready" {
		t.Fatalf("%+v %v", asm, err)
	}
	first := head(asm.Assembly)
	want("the assembly", "feat", asm.Assembly, first)
	in, err := EnsureIntegration(repo, "feat", "")
	if err != nil || in.Status != "ready" {
		t.Fatalf("%+v %v", in, err)
	}
	// Another feature lands, and the tree's own work goes on.
	for _, dir := range []string{asm.Assembly, in.Integration} {
		git(t, dir, "commit", "-q", "--allow-empty", "-m", "work")
	}
	want("the integration tree's base", "feat", in.Integration, first)
	want("a new integration tree", "other", asm.Assembly, head(asm.Assembly))
	t.Setenv("CLAUDE_CODE_SESSION_ID", sessB)
	want("another session", "feat", "", "")
	if _, _, err := StartCommit(t.TempDir(), ""); err == nil {
		t.Error("no error outside a repository")
	}
}

func TestUntrackedWorkIsWhatTheAssemblyTakes(t *testing.T) {
	repo := newRepo(t)
	for _, rel := range []string{"日本語.md", "CLAUDE.local.md", ".pnpm-store/x", ".env", "clone/f"} {
		writeFile(t, filepath.Join(repo, rel), "x\n")
	}
	git(t, filepath.Join(repo, "clone"), "init", "-q")
	writeFile(t, filepath.Join(repo, "README.md"), "edited\n")
	got, err := UntrackedWork(repo)
	if err != nil || len(got) != 1 || got[0] != "日本語.md" {
		t.Errorf("UntrackedWork = %q, %v", got, err)
	}
	res, err := EnsureAssembly(repo, UncommittedInclude)
	if err != nil || res.Status != "ready" || !strings.Contains(res.Note, "clone/") {
		t.Fatalf("%+v %v", res, err)
	}
	if files := git(t, res.Assembly, "-c", "core.quotepath=off", "ls-files"); files != ".gitignore\nREADME.md\n日本語.md\n" {
		t.Errorf("the assembly holds %q", files)
	}
}
