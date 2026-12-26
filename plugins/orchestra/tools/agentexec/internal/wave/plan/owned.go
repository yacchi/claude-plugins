package plan

import (
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/fsutil"
)

const ownedForm = "; give a path or glob relative to the repository root, such as src/api/*.go, or src/api/** for everything below a directory"

func hasWildcard(segment string) bool { return strings.ContainsAny(segment, "*?[") }

// NormalizeOwned is the one form of a files_owned entry that Overlaps and the
// glob matching both understand: relative to the repository root, with
// slashes, without "." or ".." parts, in the letter case of the files on disk.
// A "/" at the end (a directory) stays. root is the repository's checkout; with
// "" only a relative entry can be normalized. An entry that cannot name
// anything in the repository is an error that says which form to use.
func NormalizeOwned(entry, root string) (string, error) {
	refuse := func(why string) (string, error) { return "", errf("%q %s%s", entry, why, ownedForm) }
	g := strings.TrimSpace(entry)
	switch {
	case g == "":
		return refuse("names no path")
	case strings.ContainsAny(g, "{}"):
		return refuse("has braces, which are not expanded; write each alternative as its own entry")
	case strings.ContainsFunc(g, unicode.IsControl):
		return refuse("has a control character")
	}
	g = strings.ReplaceAll(fsutil.ExpandUser(g), `\`, "/")
	abs := strings.HasPrefix(g, "/") || filepath.IsAbs(g)
	var segs []string
	for _, s := range strings.Split(g, "/") {
		switch {
		case s == "" || s == ".":
		case s != "..":
			segs = append(segs, s)
		case len(segs) == 0:
			return refuse("leaves the repository")
		case hasWildcard(segs[len(segs)-1]):
			return refuse(`has ".." after a wildcard`)
		default:
			segs = segs[:len(segs)-1]
		}
	}
	if abs {
		if root == "" {
			return refuse("is absolute, and the repository of this run is not known")
		}
		inside := false
		if segs, inside = below(root, segs, strings.HasPrefix(g, "/")); !inside {
			return refuse("is outside the repository " + root)
		}
	}
	if len(segs) == 0 {
		return refuse("names the whole repository; if that is meant, use **")
	}
	if root != "" {
		diskCase(root, segs)
	}
	out := strings.Join(segs, "/")
	if strings.HasSuffix(g, "/") && segs[len(segs)-1] != "**" {
		out += "/"
	}
	return out, nil
}

// below cuts the absolute path segs down to what follows root. It compares
// files, not names: root may be reached through a symlink or in another case.
func below(root string, segs []string, slash bool) ([]string, bool) {
	want, err := os.Stat(root)
	if err != nil {
		return nil, false
	}
	dir := ""
	if slash {
		dir = "/"
	}
	for i, s := range segs {
		if hasWildcard(s) {
			break
		}
		dir += s
		if got, err := os.Stat(dir); err == nil && os.SameFile(got, want) {
			return segs[i+1:], true
		}
		dir += "/"
	}
	return nil, false
}

// diskCase gives the literal head of segs the spelling the disk has, where the
// disk finds a name in another case. What does not exist yet stays as it is.
func diskCase(root string, segs []string) {
	dir := root
	for i, s := range segs {
		if hasWildcard(s) {
			return
		}
		if _, err := os.Lstat(filepath.Join(dir, s)); err != nil {
			return
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		other := ""
		for _, e := range entries {
			if e.Name() == s {
				other = ""
				break
			}
			if strings.EqualFold(e.Name(), s) {
				other = e.Name()
			}
		}
		if other != "" {
			segs[i] = other
		}
		dir = filepath.Join(dir, segs[i])
	}
}
