package plan

import (
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/fsutil"
)

const ownedForm = "; give a path or glob relative to the repository root, such as src/api/*.go, or src/api/** for everything below a directory"

func hasWildcard(segment string) bool { return strings.ContainsAny(segment, "*?[") }

// NormalizeOwned is the one form of a files_owned entry that Overlaps and the
// glob matching both understand: relative to the repository root, with
// slashes, without "." or ".." parts, in the letter case of the files on disk.
// A "/" at the end (a directory) stays. root is the repository's checkout; with
// "" a relative entry keeps its letter case and an absolute one is an error. An entry that cannot name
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
			return refuse("is absolute")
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

// Owns is whether a files_owned entry covers the repo-relative path. "**" as a
// whole part is any number of directories, "*" and "?" stay inside one part. An
// entry that names a directory covers everything below it, with or without a "/"
// at its end.
func Owns(entry, path string) bool {
	name := strings.TrimSuffix(entry, "/")
	if path == name || strings.HasPrefix(path, name+"/") {
		return true
	}
	parts := strings.Split(name, "/")
	if name != entry {
		parts = append(parts, "**")
	}
	return ownsParts(parts, strings.Split(path, "/"))
}

func ownsParts(entry, path []string) bool {
	switch {
	case len(entry) == 0:
		return len(path) == 0
	case entry[0] == "**":
		// At the end it covers what is below the directory, not the directory.
		return len(path) > 0 && (len(entry) == 1 || ownsParts(entry[1:], path) || ownsParts(entry, path[1:]))
	}
	return len(path) > 0 && ownsPart(entry[0], path[0]) && ownsParts(entry[1:], path[1:])
}

// ownsPart matches one part of a path; a "[" is just a character, as in the
// paths that some frameworks use.
func ownsPart(entry, name string) bool {
	for i, c := range entry {
		if c == '*' {
			rest := entry[i+1:]
			for at := 0; at <= len(name); at++ {
				if ownsPart(rest, name[at:]) {
					return true
				}
			}
			return false
		}
		if name == "" {
			return false
		}
		got, size := utf8.DecodeRuneInString(name)
		if c != '?' && c != got {
			return false
		}
		name = name[size:]
	}
	return name == ""
}

// InRepo fits the plan's files_owned to the checkout at root, as OwnedIn does.
func (p *Plan) InRepo(root string) {
	for i := range p.Packages {
		p.Packages[i].FilesOwned = OwnedIn(p.Packages[i].FilesOwned, root)
	}
}

// OwnedIn is entries, already normalized, as the checkout at root spells them,
// and after each one that leads through a symbolic link the path it leads to
// inside the repository: whoever writes the one writes the other.
func OwnedIn(entries []string, root string) []string {
	var out []string
	add := func(e string) {
		if !contains(out, e) {
			out = append(out, e)
		}
	}
	for _, e := range entries {
		if own, err := NormalizeOwned(e, root); err == nil {
			e = own
		}
		add(e)
		if to, ok := linkTarget(e, root); ok {
			add(to)
		}
	}
	return out
}

// linkTarget is where entry leads when a literal part of it is a link.
func linkTarget(entry, root string) (string, bool) {
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", false
	}
	segs := strings.Split(strings.TrimSuffix(entry, "/"), "/")
	n := 0 // the parts that exist
	for n < len(segs) && !hasWildcard(segs[n]) {
		if _, err := os.Lstat(filepath.Join(real, filepath.Join(segs[:n+1]...))); err != nil {
			break
		}
		n++
	}
	if n == 0 {
		return "", false
	}
	at, err := filepath.EvalSymlinks(filepath.Join(real, filepath.Join(segs[:n]...)))
	if err != nil {
		return "", false
	}
	rel, err := filepath.Rel(real, at)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	var parts []string
	if rel != "." {
		parts = strings.Split(filepath.ToSlash(rel), "/")
	}
	parts = append(parts, segs[n:]...)
	if len(parts) == 0 {
		return "**", true
	}
	to := strings.Join(parts, "/")
	if strings.HasSuffix(entry, "/") {
		to += "/"
	}
	return to, to != entry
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
