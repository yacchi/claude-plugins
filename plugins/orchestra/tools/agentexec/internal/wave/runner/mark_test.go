package runner

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/state"
)

// markRepo is a stored run of the plan whose packages have the given statuses;
// a package in needs has a need. Nothing runs.
func markRepo(t *testing.T, status map[string]string, pkgs ...pkgDef) *waveRepo {
	t.Helper()
	w := newWaveRepo(t)
	w.plan(pkgs...)
	ids := make([]string, len(pkgs))
	for i, p := range pkgs {
		ids[i] = p.id
	}
	store := &state.Store{Path: w.statePath, Clock: wallClock}
	if _, err := store.Init(w.planPath, ids, "wave-int"); err != nil {
		t.Fatal(err)
	}
	tree := filepath.Join(w.waveDir, "int")
	w.git(w.repo, "worktree", "add", "-q", "--detach", tree)
	if err := store.SetIntegration(state.Integration{Path: &tree}); err != nil {
		t.Fatal(err)
	}
	for id, s := range status {
		var err error
		if s == "needs" {
			err = store.AddNeed(id, "escalate", "ESCALATE: unclear")
		} else {
			err = store.SetStatus(id, s, "", func(p *state.Package) {
				p.Tree = &tree
				if state.InFlight(s) {
					p.Job = ptr(os.Getpid()) // this process plays the run
				}
			})
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	return w
}

func (w *waveRepo) overridesPath() string { return filepath.Join(w.waveDir, "plan-overrides.json") }

func (w *waveRepo) widenedBy(pid string) []string {
	w.t.Helper()
	text, ok := readFile(w.overridesPath())
	if !ok {
		return nil
	}
	var ov map[string]map[string][]string
	if err := json.Unmarshal([]byte(text), &ov); err != nil {
		w.t.Fatal(err)
	}
	return ov[pid]["files_owned_add"]
}

// refused checks that the mark fails with a message that holds every want and
// leaves the state, the overrides and the events as they were.
func (w *waveRepo) refused(o MarkOptions, want ...string) {
	w.t.Helper()
	files := []string{w.statePath, w.overridesPath(), state.EventsPath(w.statePath)}
	before := make([]string, len(files))
	for i, f := range files {
		before[i], _ = readFile(f)
	}
	o.State = w.statePath
	res, code := Mark(o)
	msg, _ := res["error"].(string)
	if code == 0 {
		w.t.Errorf("mark %+v answered success: %v", o, res)
	}
	for _, s := range want {
		if !strings.Contains(msg, s) {
			w.t.Errorf("mark %+v: %q lacks %q", o, msg, s)
		}
	}
	for i, f := range files {
		if after, _ := readFile(f); after != before[i] {
			w.t.Errorf("mark %+v failed but changed %s", o, filepath.Base(f))
		}
	}
}

func TestParallelWideningsAreAllStored(t *testing.T) {
	w := markRepo(t, map[string]string{"A": "needs", "B": "needs"}, pkgDef{id: "A"}, pkgDef{id: "B"})
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			pid := []string{"A", "B"}[i%2]
			if res, code := Mark(MarkOptions{State: w.statePath, Pkg: pid, Widen: []string{fmt.Sprintf("gen/f%02d", i)}}); code != 0 {
				t.Errorf("mark %d: %v", i, res["error"])
			}
		}()
	}
	wg.Wait()
	got := append(w.widenedBy("A"), w.widenedBy("B")...)
	slices.Sort(got)
	want := make([]string, 20)
	for i := range want {
		want[i] = fmt.Sprintf("gen/f%02d", i)
	}
	eqJSON(t, "stored globs", got, want)
}

func TestWideningKeepsADamagedOverridesFile(t *testing.T) {
	w := markRepo(t, map[string]string{"A": "needs"}, pkgDef{id: "A"})
	for _, damaged := range []string{
		"", `{"B": {"files_owned_add": ["src/`, `[]`, `{"B": []}`, `{"B": {"files_owned_add": "src/x"}}`, `{"B": {"files_owned_add": [1]}}`,
	} {
		writeFile(t, w.overridesPath(), damaged)
		w.refused(MarkOptions{Pkg: "A", Widen: []string{"src/a"}}, w.overridesPath(), "repair")
	}
}

func TestMarkThatCannotBeStoredFails(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("needs a directory this user cannot write")
	}
	w := markRepo(t, map[string]string{"A": "needs"}, pkgDef{id: "A"})
	store := &state.Store{Path: w.statePath, Clock: wallClock}
	if err := store.UpdatePackage("A", func(p *state.Package) { p.Tree = &w.repo }); err != nil {
		t.Fatal(err)
	}
	all := func() {
		t.Helper()
		w.refused(MarkOptions{Pkg: "A", Status: "ready"})
		w.refused(MarkOptions{Pkg: "A", Widen: []string{"src/a"}})
		w.refused(MarkOptions{Recheck: []string{"A"}})
	}
	if err := os.Chmod(w.waveDir, 0o555); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(w.waveDir, 0o755)
	all()
	w.refused(MarkOptions{ClearEnvironment: true})
	_ = os.Chmod(w.waveDir, 0o755)

	// Only the event log cannot be written: it comes after the state.
	events := state.EventsPath(w.statePath)
	if err := os.Chmod(events, 0o444); err != nil {
		t.Fatal(err)
	}
	all()
	_ = os.Chmod(events, 0o644)

	// Only the state cannot be written: the stored globs are taken back.
	lock := w.statePath + ".lock"
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(lock, 0o755); err != nil {
		t.Fatal(err)
	}
	all()
}

func TestWidenedGlobsAreStoredRepositoryRelative(t *testing.T) {
	w := markRepo(t, map[string]string{"A": "needs"}, pkgDef{id: "A"})
	for in, want := range map[string]string{
		"src//a/./*.go": "src/a/*.go", "././b": "b", "x/../c": "c", " d ": "d", "e/": "e/",
		w.repo + "/f/**": "f/**", "app/[id]/page.tsx": "app/[id]/page.tsx",
	} {
		res, code := Mark(MarkOptions{State: w.statePath, Pkg: "A", Widen: []string{in}})
		if code != 0 {
			t.Errorf("%q: %v", in, res["error"])
			continue
		}
		eqJSON(t, in, res["widen"], []string{want})
		if !slices.Contains(w.widenedBy("A"), want) {
			t.Errorf("%q: stored %v, want %q in it", in, w.widenedBy("A"), want)
		}
	}
	const form = "relative to the repository root"
	for _, bad := range []string{"", "  ", "/etc/hosts", "../x", "a/../../x", "a/*/../x", "{a,b}/x", "{a", ".", w.waveDir + "/x"} {
		w.refused(MarkOptions{Pkg: "A", Widen: []string{"ok/a", bad}}, form)
	}
	w.refused(MarkOptions{Pkg: "A", Widen: []string{}}, form)
}

func TestWideningThatWaveRunWouldRefuseIsRefused(t *testing.T) {
	w := markRepo(t, map[string]string{"A": "needs"}, pkgDef{id: "A"})
	writeFile(t, filepath.Join(w.repo, "web", "jest.config.js"), "module.exports = {preset: 'ts-jest'}\n")
	w.refused(MarkOptions{Pkg: "A", Widen: []string{"web/src/x.ts"}}, "wave run", "web/jest.config.js")
	if res, code := Mark(MarkOptions{State: w.statePath, Pkg: "A", Widen: []string{"web/src/x.ts", "web/jest.config.js"}}); code != 0 {
		t.Errorf("widening that also owns the config: %v", res["error"])
	}
}

func TestWideningAPackageInFlightOntoAnotherInFlight(t *testing.T) {
	pkgs := []pkgDef{{id: "A", owned: []string{"a/**"}}, {id: "B"}, {id: "C", owned: []string{"c/x"}}}
	for _, s := range []string{"implementing", "verifying", "fixing", "ready"} {
		w := markRepo(t, map[string]string{"A": s, "B": "implementing", "C": "needs"}, pkgs...)
		w.refused(MarkOptions{Pkg: "B", Widen: []string{"free", "a/x.go"}}, "A", "a/x.go", "integrated")
	}
	mark := func(w *waveRepo, pid, glob string) {
		t.Helper()
		if res, code := Mark(MarkOptions{State: w.statePath, Pkg: pid, Widen: []string{glob}}); code != 0 {
			t.Errorf("widen %s by %s: %v", pid, glob, res["error"])
		}
	}
	w := markRepo(t, map[string]string{"A": "implementing", "B": "implementing", "C": "needs"}, pkgs...)
	mark(w, "B", "c/x") // C is not in flight
	mark(w, "C", "a/x") // C waits for A
	// The first mark made B pending, but nothing ended its worker.
	w.refused(MarkOptions{Pkg: "B", Widen: []string{"a/x"}}, "A")
	// A path that only an earlier widening gave to the owner.
	mark(w, "A", "more/a")
	w.refused(MarkOptions{Pkg: "B", Widen: []string{"more/**"}}, "A")

	// Without the plan nobody knows who owns what.
	if err := os.Remove(w.planPath); err != nil {
		t.Fatal(err)
	}
	w.refused(MarkOptions{Pkg: "B", Widen: []string{"free"}}, w.planPath)
	mark(w, "C", "free")
}

func TestAnIntegratedPackageIsNotHandedBack(t *testing.T) {
	w := markRepo(t, map[string]string{"A": "integrated", "B": "needs"}, pkgDef{id: "A"}, pkgDef{id: "B"})
	for _, o := range []MarkOptions{
		{Pkg: "A", Status: "pending"}, {Pkg: "A", Status: "ready"}, {Pkg: "A", Status: "failed"},
		{Pkg: "A", Widen: []string{"x"}}, {Recheck: []string{"A"}},
	} {
		w.refused(o, "A is integrated", "new package")
	}
}

// Whoever reads the state while marks and needs alternate never sees a package
// in needs without its need.
func TestMarkNeverLeavesNeedsWithoutANeed(t *testing.T) {
	w := markRepo(t, map[string]string{"A": "needs"}, pkgDef{id: "A"})
	store := &state.Store{Path: w.statePath, Clock: wallClock}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { // the runner, which raises a need again at once
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			if store.Snapshot().Packages["A"].Status != "needs" {
				_ = store.AddNeed("A", "escalate", "again")
			}
		}
	}()
	bad := 0
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline) && bad == 0; {
		if res, code := Mark(MarkOptions{State: w.statePath, Pkg: "A", Status: "pending"}); code != 0 {
			t.Fatal(res["error"])
		}
		if st := store.Snapshot(); st.Packages["A"].Status == "needs" && len(st.Needs) == 0 {
			bad++
		}
	}
	close(stop)
	wg.Wait()
	if bad > 0 {
		t.Error("A is in needs without a need")
	}
}
