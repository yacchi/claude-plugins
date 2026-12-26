package state

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/fsutil"
)

// Overrides are the globs `wave mark --widen` added to packages: package id
// to its files_owned_add, in the order they were added.
type Overrides map[string][]string

// OverridesPath is the plan-overrides.json beside a state file.
func OverridesPath(statePath string) string {
	if abs, err := filepath.Abs(statePath); err == nil {
		statePath = abs
	}
	return filepath.Join(filepath.Dir(statePath), "plan-overrides.json")
}

// ReadOverrides reads the widenings of the wave at statePath. Only a missing
// file means that there are none: a file that cannot be read or has another
// form is an error, because ownership read from it would be too small.
func ReadOverrides(statePath string) (Overrides, error) {
	path := OverridesPath(statePath)
	raw, err := fsutil.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Overrides{}, nil
	}
	if err != nil {
		return nil, err
	}
	bad := func(why string) (Overrides, error) {
		return nil, fmt.Errorf("%s: %s; repair the file, or remove it and repeat every `wave mark --widen`", path, why)
	}
	doc, err := fsutil.DecodeJSON(raw)
	if err != nil {
		return bad(err.Error())
	}
	obj, ok := doc.(map[string]any)
	if !ok {
		return bad("not a JSON object")
	}
	out := Overrides{}
	for id, v := range obj {
		entry, ok := v.(map[string]any)
		if !ok {
			return bad("the entry of " + id + " is not an object")
		}
		list, ok := entry["files_owned_add"].([]any)
		if !ok && entry["files_owned_add"] != nil {
			return bad("files_owned_add of " + id + " is not a list")
		}
		for _, g := range list {
			glob, ok := g.(string)
			if !ok {
				return bad("files_owned_add of " + id + " holds something that is not a string")
			}
			out[id] = append(out[id], glob)
		}
	}
	return out, nil
}
