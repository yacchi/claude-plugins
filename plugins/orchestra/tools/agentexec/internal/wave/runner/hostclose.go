package runner

import (
	"maps"
	"path/filepath"
	"slices"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/host"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/host/herdr"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/host/orca"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/isolate"
)

// CloseHostedSessions closes the hosted session recorded in the tree of
// every package registered in stateDir's herdr and Orca registries, so a
// stopped wave leaves no worker open. closed lists the package ids whose
// session was closed, sorted and without duplicates. warnings holds one
// "<pkg>: <warning>" per session that could not be closed.
func CloseHostedSessions(stateDir string) (closed []string, warnings []string) {
	registries := []string{
		filepath.Join(stateDir, herdr.RegistryName),
		filepath.Join(stateDir, orca.RegistryName),
	}
	for _, path := range registries {
		reg := host.LoadRegistryFile(path)
		for _, key := range slices.Sorted(maps.Keys(reg)) {
			if key == herdr.WarmKey {
				continue
			}
			rec, _ := reg[key].(map[string]any)
			wt, _ := rec["worktree"].(string)
			if wt == "" || !isDir(wt) {
				continue
			}
			ok, warning := isolate.CloseHostSession(wt)
			if ok {
				closed = append(closed, key)
			}
			if warning != "" {
				warnings = append(warnings, key+": "+warning)
			}
		}
	}
	slices.Sort(closed)
	closed = slices.Compact(closed)
	return closed, warnings
}
