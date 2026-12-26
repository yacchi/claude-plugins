package runner

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/fsutil"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/gitx"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/isolate"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/plan"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/state"
)

// widen adds globs to pkg's files_owned_add in plan-overrides.json (the runner
// applies them before it chooses what starts) and hands pkg back as pending. It
// returns the globs in the form they are stored in. On an error the file and
// the state are as before.
func widen(store *state.Store, st *state.State, pkg string, globs []string, detail string) ([]string, error) {
	root := repoOf(st)
	if len(globs) == 0 {
		globs = []string{""} // refused like any entry that names nothing
	}
	added := make([]string, len(globs))
	for i, g := range globs {
		var err error
		if added[i], err = plan.NormalizeOwned(g, root); err != nil {
			return nil, refuse(2, "--widen %s", err)
		}
	}
	if root != "" {
		added = plan.OwnedIn(added, root)
	}
	path := state.OverridesPath(store.Path)
	// Taken before the state's lock, by marks only, and held until a failed
	// mark has taken its globs back.
	unlock, err := fsutil.Lock(path+".lock", fsutil.Exclusive, -1)
	if err != nil {
		return nil, err
	}
	defer unlock()
	before, overrides, err := readOverrides(path)
	if err != nil {
		return nil, err
	}
	entry := asMap(overrides[pkg])
	if entry == nil {
		entry = map[string]any{}
		overrides[pkg] = entry
	}
	owned := append([]any{}, asList(entry["files_owned_add"])...)
	for _, g := range added {
		if !slices.Contains(owned, any(g)) {
			owned = append(owned, g)
		}
	}
	entry["files_owned_add"] = owned
	after, err := fsutil.MarshalJSONIndent(overrides)
	if err != nil {
		return nil, err
	}

	p, planErr := planOf(st)
	if planErr == nil {
		widenPlan(p, overrides)
		// What the next `wave run` checks before it starts.
		if root != "" {
			if err := plan.CheckTsJest(p, root, false); err != nil {
				return nil, refuse(1, "wave run would refuse to start after this widening: %s\n"+
					"Or name the jest config in the same --widen, so that this package changes it.", err)
			}
		}
		if err := withFixups(p, store.Path); err != nil {
			return nil, err
		}
		widenPlan(p, overrides)
	}
	wrote := false
	err = updateMarked(store, func(st *state.State) error {
		if err := mayHandBack(st, pkg); err != nil {
			return err
		}
		if err := ownedInFlight(store.Path, st, p, planErr, pkg, added); err != nil {
			return err
		}
		if err := fsutil.AtomicWriteFile(path, append(after, '\n'), 0o644); err != nil {
			return err
		}
		wrote = true
		handBack(store.Path, st, pkg, "pending", detail)
		return nil
	})
	if err != nil && wrote {
		undo := func() error { return fsutil.AtomicWriteFile(path, before, 0o644) }
		if before == nil {
			undo = func() error { return os.Remove(path) }
		}
		if uerr := undo(); uerr != nil {
			err = fmt.Errorf("%w; and the globs could not be taken out of %s again: %w", err, path, uerr)
		}
	}
	return added, err
}

// planOf is the plan of the wave, without fix-up packages and widenings.
func planOf(st *state.State) (*plan.Plan, error) {
	p, err := plan.Load(st.Plan)
	if err != nil {
		return nil, err
	}
	if root := repoOf(st); root != "" {
		p.InRepo(root)
	}
	return p, nil
}

// withFixups adds the fix-up packages of the wave at statePath to its plan.
func withFixups(p *plan.Plan, statePath string) error {
	fixups, err := loadFixups(filepath.Join(filepath.Dir(absPath(statePath)), "fixups.json"))
	for _, f := range fixups.packages {
		p.Packages = append(p.Packages, f.pkg)
	}
	return err
}

// ownedInFlight refuses to widen a package that runs onto a path of another
// one that runs: nothing could keep them apart any more. In every other case
// one of the two waits for the other by itself.
func ownedInFlight(statePath string, st *state.State, p *plan.Plan, planErr error, pkg string, added []string) error {
	if !stillRuns(statePath, st.Packages[pkg]) {
		return nil
	}
	for id := range st.Packages {
		if id == pkg || !stillRuns(statePath, st.Packages[id]) {
			continue
		}
		if planErr != nil {
			return refuse(1, "%s and %s are running, and who owns what cannot be read: %s; repair the plan and mark again", pkg, id, planErr)
		}
		owner, _ := p.Package(id)
		for _, g := range added {
			if plan.Overlaps([]string{g}, owner.FilesOwned) {
				return refuse(1, "%s is running and %s, which is running too, owns %s; wait until %s is integrated, then widen %s", pkg, id, g, id, pkg)
			}
		}
	}
	return nil
}

// readOverrides reads plan-overrides.json, nil and empty when there is none.
// It holds every earlier widening, so a damaged one is an error.
func readOverrides(path string) ([]byte, map[string]any, error) {
	raw, err := fsutil.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, map[string]any{}, nil
	}
	if err != nil {
		return nil, nil, err
	}
	damaged := func(why string) error {
		return refuse(1, "%s is damaged (%s) and holds the earlier widenings; repair it, or delete it and give every --widen again", path, why)
	}
	doc, err := fsutil.DecodeJSON(raw)
	if err != nil {
		return nil, nil, damaged(err.Error())
	}
	overrides, ok := doc.(map[string]any)
	if !ok {
		return nil, nil, damaged("not a JSON object")
	}
	for id, e := range overrides {
		entry, ok := e.(map[string]any)
		if !ok {
			return nil, nil, damaged(id + " is not an object")
		}
		list, ok := entry["files_owned_add"].([]any)
		if _, given := entry["files_owned_add"]; given && !ok || slices.ContainsFunc(list, func(g any) bool { _, ok := g.(string); return !ok }) {
			return nil, nil, damaged(id + ": files_owned_add is not a list of strings")
		}
	}
	return raw, overrides, nil
}

// widenPlan adds every widening to the plan's packages.
func widenPlan(p *plan.Plan, overrides map[string]any) {
	for i := range p.Packages {
		pkg := &p.Packages[i]
		for _, g := range asList(asMap(overrides[pkg.ID])["files_owned_add"]) {
			if !slices.Contains(pkg.FilesOwned, str(g)) {
				pkg.FilesOwned = append(slices.Clip(pkg.FilesOwned), str(g))
			}
		}
	}
}

// repoOf is the checkout `wave run` works for: the one mark is called in when
// it belongs to the run's repository, else that repository's main one. "" when
// the state names no tree yet and mark is not called in a repository.
func repoOf(st *state.State) string {
	here := ""
	if cwd, err := os.Getwd(); err == nil {
		here, _ = gitRepoRoot(cwd)
	}
	trees := []*string{st.Integration.Path}
	for _, p := range st.Packages {
		trees = append(trees, p.Tree)
	}
	for _, t := range trees {
		if t == nil || !isDir(*t) {
			continue
		}
		if here != "" && isolate.SameRepo(here, *t) {
			return here
		}
		if list, err := gitx.WorktreeList(*t); err == nil && len(list) > 0 && isDir(list[0].Path) {
			return list[0].Path
		}
	}
	return here
}
