package runner

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/hostref"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/isolate"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/state"
)

// fakeHerdrBin is a herdr stand-in that logs its arguments, then runs body.
// It returns the binary and the log.
func fakeHerdrBin(t *testing.T, body string) (bin, log string) {
	t.Helper()
	dir := t.TempDir()
	bin, log = filepath.Join(dir, "herdr"), filepath.Join(dir, "calls.log")
	script := fmt.Sprintf("#!/bin/sh\necho \"$*\" >> %q\n%s\n", log, body)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, log
}

// recordHerdrTree creates a worktree for task in repo and records a herdr
// session in it, run through bin. It returns the tree path.
func recordHerdrTree(t *testing.T, repo, task, bin string) string {
	t.Helper()
	res, err := isolate.Create(repo, task, isolate.CreateOptions{Backend: isolate.BackendGit})
	if err != nil {
		t.Fatal(err)
	}
	ref := hostref.Ref{Host: hostref.Herdr, Binary: bin, Session: "orchestra-abcdef12",
		Home: t.TempDir(), Workspace: "w1", Agent: "p-x"}
	if err := isolate.WriteHostSession(res.Path, ref); err != nil {
		t.Fatal(err)
	}
	return res.Path
}

func writeRegistry(t *testing.T, path string, data map[string]any) {
	t.Helper()
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, path, string(raw))
}

func readLog(path string) string {
	raw, _ := os.ReadFile(path)
	return string(raw)
}

func TestCloseHostedSessionsClosesEveryRegisteredTree(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a shell script host")
	}
	w := newWaveRepo(t)
	bin, log := fakeHerdrBin(t, "")
	warmBin, warmLog := fakeHerdrBin(t, "")
	ta := recordHerdrTree(t, w.repo, "pkg-a", bin)
	tb := recordHerdrTree(t, w.repo, "pkg-b", bin)
	ta2 := recordHerdrTree(t, w.repo, "pkg-a-orca", bin)
	tw := recordHerdrTree(t, w.repo, "pkg-warm", warmBin)
	writeRegistry(t, filepath.Join(w.waveDir, "herdr-sessions.json"), map[string]any{
		"b":     map[string]any{"worktree": tb},
		"a":     map[string]any{"worktree": ta},
		"_warm": map[string]any{"opus": map[string]any{"worktree": tw}},
		"gone":  map[string]any{"worktree": "/no/such/dir"},
		"empty": map[string]any{"worktree": ""},
	})
	writeRegistry(t, filepath.Join(w.waveDir, "orca-sessions.json"), map[string]any{
		"a": map[string]any{"worktree": ta2},
	})

	closed, warnings := CloseHostedSessions(w.waveDir)
	eqJSON(t, "closed", closed, []string{"a", "b"})
	eqJSON(t, "warnings", warnings, []string(nil))
	if got := readLog(warmLog); got != "" {
		t.Errorf("warm binary was called: %q", got)
	}
	if got := readLog(log); !strings.Contains(got, "workspace close w1") {
		t.Errorf("workspace not closed: %q", got)
	}
}

func TestCloseHostedSessionsReportsWhatStaysOpen(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a shell script host")
	}
	w := newWaveRepo(t)
	bin, _ := fakeHerdrBin(t, "exit 1")
	tc := recordHerdrTree(t, w.repo, "pkg-c", bin)
	writeRegistry(t, filepath.Join(w.waveDir, "herdr-sessions.json"), map[string]any{
		"c": map[string]any{"worktree": tc},
	})

	closed, warnings := CloseHostedSessions(w.waveDir)
	eqJSON(t, "closed", closed, []string(nil))
	if len(warnings) != 1 || !strings.HasPrefix(warnings[0], "c: could not close herdr workspace w1 of orchestra-abcdef12: ") {
		t.Errorf("warnings %v", warnings)
	}

	closed, warnings = CloseHostedSessions(t.TempDir())
	eqJSON(t, "missing registry closed", closed, []string(nil))
	eqJSON(t, "missing registry warnings", warnings, []string(nil))
}

func TestStopClosesHostedSessionsEvenWithoutAHost(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a shell script host")
	}
	w := newWaveRepo(t)
	w.plan(pkgDef{id: "A"})
	bin, log := fakeHerdrBin(t, "")
	tree := recordHerdrTree(t, w.repo, "pkg-old", bin)
	writeRegistry(t, filepath.Join(w.waveDir, "herdr-sessions.json"), map[string]any{
		"old": map[string]any{"worktree": tree},
	})
	ex := newFake(t, map[string][]round{"A": {edit(map[string]string{"a.txt": "a\n"})}})
	ex.onStart = func(string, spec) { _ = state.RequestStop(w.statePath, "enough") }
	w.run(ex)

	eqJSON(t, "host-closed", w.details("host-closed", ""),
		[]map[string]any{{"reason": "stop", "pkgs": []string{"old"}}})
	if got := readLog(log); !strings.Contains(got, "workspace close w1") {
		t.Errorf("workspace not closed: %q", got)
	}
}

// stopOrderHost records whether a hosted session was already closed when the
// host shuts down.
type stopOrderHost struct {
	*fakeHost
	log         string
	closedFirst bool
}

func (h *stopOrderHost) Shutdown() {
	h.closedFirst = readLog(h.log) != ""
	h.fakeHost.Shutdown()
}

func TestStopClosesHostedSessionsBeforeTheHostShutsDown(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a shell script host")
	}
	w := newWaveRepo(t)
	w.plan(pkgDef{id: "A"})
	bin, log := fakeHerdrBin(t, "")
	tree := recordHerdrTree(t, w.repo, "pkg-old", bin)
	writeRegistry(t, filepath.Join(w.waveDir, "herdr-sessions.json"), map[string]any{
		"old": map[string]any{"worktree": tree},
	})
	h := &stopOrderHost{fakeHost: newFakeHost("herdr"), log: log}
	ex := newFake(t, map[string][]round{"A": {edit(map[string]string{"a.txt": "a\n"})}})
	ex.onStart = func(string, spec) { _ = state.RequestStop(w.statePath, "enough") }
	w.runWithHost(ex, Deps{Host: h})

	if !h.closedFirst {
		t.Error("the hosted session was not closed before the host shut down")
	}
	if !h.down {
		t.Error("the host was not shut down")
	}
}

func TestRunWithoutStopKeepsHostedSessions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a shell script host")
	}
	w := newWaveRepo(t)
	w.plan(pkgDef{id: "A"})
	bin, log := fakeHerdrBin(t, "")
	tree := recordHerdrTree(t, w.repo, "pkg-old", bin)
	writeRegistry(t, filepath.Join(w.waveDir, "herdr-sessions.json"), map[string]any{
		"old": map[string]any{"worktree": tree},
	})
	h := newFakeHost("herdr")
	ex := newFake(t, map[string][]round{"A": {edit(map[string]string{"a.txt": "a\n"})}})
	w.runWithHost(ex, Deps{Host: h})

	if got := readLog(log); got != "" {
		t.Errorf("hosted session was closed without a stop: %q", got)
	}
	for _, e := range w.details("host-closed", "") {
		t.Errorf("unexpected host-closed event: %v", e)
	}
}
