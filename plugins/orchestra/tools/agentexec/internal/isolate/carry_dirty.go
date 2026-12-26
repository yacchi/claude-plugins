package isolate

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/gitx"
)

// This file carries the user's uncommitted work into a fresh worktree. It
// copies files rather than applying a patch: a patch depends on the user's
// diff settings and can fail as a whole. Every git call that lists paths uses
// -z, because git quotes unusual names in its line-based output.

// gitlinkMode is the mode git records for a submodule.
const gitlinkMode = "160000"

// carryNamesShown bounds the paths that a carry note names.
const carryNamesShown = 5

// zPaths runs a git command that lists paths with -z and returns them.
func zPaths(dir string, args ...string) ([]string, error) {
	out, err := gitx.Run(dir, args...)
	if err != nil {
		return nil, err
	}
	return splitZ(out), nil
}

// splitZ is the non-empty entries of a NUL-separated git listing.
func splitZ(out string) []string {
	return slices.DeleteFunc(strings.Split(out, "\x00"), func(p string) bool { return p == "" })
}

// trackedChange is one path whose content in the checkout differs from HEAD.
type trackedChange struct {
	path             string
	deleted, gitlink bool
}

// trackedChanges are the tracked paths of root that differ from HEAD, staged or
// not. A submodule counts only when its commit moved: its own edits belong to
// another repository.
func trackedChanges(root string, spec []string) ([]trackedChange, error) {
	out, err := gitx.Run(root, append([]string{"diff", "--raw", "--no-renames", "--no-ext-diff", "--ignore-submodules=dirty", "-z", "HEAD"}, spec...)...)
	if err != nil {
		return nil, err
	}
	fields := splitZ(out)
	var list []trackedChange
	// ":<old mode> <new mode> <old id> <new id> <status>", then the path.
	for i := 0; i+1 < len(fields); i += 2 {
		meta := strings.Fields(fields[i])
		if len(meta) != 5 {
			return nil, fmt.Errorf("git diff --raw printed %q", fields[i])
		}
		list = append(list, trackedChange{path: fields[i+1], deleted: meta[4] == "D", gitlink: meta[1] == gitlinkMode})
	}
	return list, nil
}

// untrackedFiles are the files of root that git neither tracks nor ignores,
// without the excluded paths, and apart from them the nested repositories
// ("dir/"), whose files belong to another repository.
func untrackedFiles(root string) (files, nested []string, err error) {
	list, err := zPaths(root, append([]string{"ls-files", "--others", "--exclude-standard", "-z"}, CurrentFilter().Pathspec()...)...)
	for _, rel := range list {
		if strings.HasSuffix(rel, "/") {
			nested = append(nested, rel)
		} else {
			files = append(files, rel)
		}
	}
	return files, nested, err
}

// UntrackedWork is the untracked files that an assembly made with
// UncommittedInclude takes from the checkout containing root.
func UntrackedWork(root string) ([]string, error) {
	resolved, ok := gitx.RepoRoot(root)
	if !ok {
		return nil, fmt.Errorf("not a git repository: %s", root)
	}
	files, _, err := untrackedFiles(resolved)
	return slices.DeleteFunc(files, isDefaultCarryFile), err
}

// carryUncommitted reproduces root's uncommitted state in the fresh worktree:
// tracked changes, and untracked (not ignored) files except those named in
// skip. Without it a worker would work against stale code whenever the user has
// work in progress, so a file that cannot be carried is an error. Paths under
// the ChangeFilter's excluded directories stay out on purpose; note names them
// when git tracks them, since the tree then differs from what the user sees.
func carryUncommitted(root, worktree string, skip []string) (note string, err error) {
	changes, err := trackedChanges(root, CurrentFilter().Pathspec())
	if err != nil {
		return "", err
	}
	untracked, nested, err := untrackedFiles(root)
	if err != nil {
		return "", err
	}
	// Deletions first: a file may have become a directory, or the reverse.
	for _, c := range changes {
		if c.deleted {
			if err := os.Remove(filepath.Join(worktree, filepath.FromSlash(c.path))); err != nil && !os.IsNotExist(err) {
				return "", err
			}
		}
	}
	// The index takes the tracked ones here, because a file that was added in
	// spite of .gitignore is invisible to the `git add -A` of the baseline.
	var index strings.Builder
	for _, c := range changes {
		switch {
		case c.deleted:
		case c.gitlink:
			id := RevParseCommit(filepath.Join(root, filepath.FromSlash(c.path)), "HEAD")
			if id == "" {
				return "", fmt.Errorf("%s: cannot read the submodule's commit", c.path)
			}
			if err := os.MkdirAll(filepath.Join(worktree, filepath.FromSlash(c.path)), 0o755); err != nil {
				return "", err
			}
			if _, err := gitx.Run(worktree, "update-index", "--add", "--cacheinfo", gitlinkMode+","+id+","+c.path); err != nil {
				return "", fmt.Errorf("%s: %w", c.path, err)
			}
		default:
			if err := carryPath(root, worktree, c.path); err != nil {
				return "", fmt.Errorf("%s: %w", c.path, err)
			}
			index.WriteString(c.path + "\x00")
		}
	}
	if index.Len() > 0 {
		if _, err := gitx.RunInput(worktree, []byte(index.String()), "update-index", "--add", "--remove", "--replace", "-z", "--stdin"); err != nil {
			return "", err
		}
	}
	for _, rel := range untracked {
		if slices.Contains(skip, rel) {
			continue
		}
		if err := carryPath(root, worktree, rel); err != nil {
			return "", fmt.Errorf("%s: %w", rel, err)
		}
	}

	if len(nested) > 0 {
		note = "Not carried, repositories of their own: " + someNames(nested) + "."
	}
	if spec := CurrentFilter().ExcludedPathspec(); spec != nil {
		left, err := trackedChanges(root, spec)
		if err != nil {
			return "", err
		}
		if len(left) > 0 {
			names := make([]string, len(left))
			for i, c := range left {
				names[i] = c.path
			}
			note = joinNote(note, "Your changes to tracked files under isolation.exclude_paths were not carried: "+someNames(names)+".")
		}
	}
	return note, nil
}

// someNames lists the first names and counts the rest.
func someNames(names []string) string {
	shown := strings.Join(names[:min(len(names), carryNamesShown)], ", ")
	if extra := len(names) - carryNamesShown; extra > 0 {
		shown += fmt.Sprintf(" and %d more", extra)
	}
	return shown
}

// carryPath makes rel in worktree what it is in root: a file, a symbolic link,
// or nothing when it was deleted since it was listed.
func carryPath(root, worktree, rel string) error {
	src, dst := filepath.Join(root, filepath.FromSlash(rel)), filepath.Join(worktree, filepath.FromSlash(rel))
	st, err := os.Lstat(src)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	// Never written through: dst may be a link, or a directory that the user
	// replaced by a file.
	if rerr := os.RemoveAll(dst); rerr != nil || err != nil {
		return rerr
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	switch {
	case st.Mode()&os.ModeSymlink != 0 && runtime.GOOS == "windows":
		return copyLinkWindows(root, worktree, src, dst, true)
	case st.Mode()&os.ModeSymlink != 0:
		target, err := os.Readlink(src)
		if err != nil {
			return err
		}
		return os.Symlink(target, dst)
	case st.Mode().IsRegular():
		return copyFile(src, dst)
	}
	return fmt.Errorf("neither a file nor a symbolic link (%s)", st.Mode().Type())
}
