package plan

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/fsutil"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/trace"
)

// This file names the code that the command of a spec check runs. A command
// may read any file of the repository, so its pass depends on all of them. The
// code is what a wave starts from (Start). In a checkout that is what git
// tracks, as it is on disk: a file git does not track is left out of the runs
// too, so a pass never stands for one, and a wave that would start with one is
// refused. Ignored files (installed dependencies, build output) are not code.

// Start is the code a wave starts from, which is also what the spec checks run
// on. The frozen files come on top of it.
type Start struct {
	// Dir is the working tree the code is in; "" is the repository's.
	Dir string
	// Commit is the code when a request has settled it. "" is the tracked files
	// of the repository's working tree as they are on disk.
	Commit string
	// Extra are untracked files that would come along with them.
	Extra []string
}

// files maps each file of the start to what git records for it.
func (at Start) files(repoRoot string) (map[string]codeFile, error) {
	if at.Commit != "" {
		return commitCode(repoRoot, at.Commit)
	}
	return diskCode(repoRoot, false, at.Extra)
}

// gitlink is the mode git records for a nested repository.
const gitlink = "160000"

// copyAttempts bounds how often MaterializeCode copies what still differs. The
// second pass may find more: a copied .gitignore changes what is ignored.
const copyAttempts = 3

// codeFile is one file as git would record it: its mode and its blob id.
type codeFile struct {
	Mode string `json:"mode"`
	ID   string `json:"id"`
}

// codePath is a codeFile with its repository-relative path.
type codePath struct {
	Path string `json:"path"`
	codeFile
}

// frozenCode is one frozen file as a command sees it. SHA256 is "" for the
// files of the check itself, whose bytes CheckHash covers.
type frozenCode struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Exec   bool   `json:"exec"`
}

// codeInput is what a code digest covers. The frozen files stand apart from the
// repository's own, so that a file counts the same in the overlay and once the
// wave has committed it.
type codeInput struct {
	Code   []codePath   `json:"code"`
	Frozen []frozenCode `json:"frozen"`
}

// runsCode reports whether the pass of c depends on the repository's code: it
// has a command, and it owes something before the freeze.
func runsCode(p *Plan, c SpecCheck) bool {
	return c.Run != "" && len(Wants(p, c)) > 0
}

// CodeHash is the digest of the code that the command of c runs on, with the
// frozen files of every check in place, as the wave commits them. It is "" for
// a check that runs no command before the freeze: its tool reads only the files
// that CheckHash covers. The runs file that c itself generates is left out.
func CodeHash(planPath, repoRoot string, at Start, p *Plan, c SpecCheck) (string, error) {
	return CodeHashWith(planPath, repoRoot, at, p, c, p.SpecChecks)
}

// CodeHashWith is CodeHash with the frozen files of c and of the checks in with
// only. The files of any other check count as the start has them.
func CodeHashWith(planPath, repoRoot string, at Start, p *Plan, c SpecCheck, with []SpecCheck) (string, error) {
	if !runsCode(p, c) {
		return "", nil
	}
	code, err := planCode(planPath, repoRoot, at)
	if err != nil {
		return "", err
	}
	return codeDigest([]string{FrozenDir(planPath), repoRoot}, code, c, with)
}

// CodeBase is the digest of the start without any frozen file. Unlike CodeHash
// it does not move when a verifier writes a frozen file.
func CodeBase(planPath, repoRoot string, at Start, p *Plan) (string, error) {
	code, err := planCode(planPath, repoRoot, at)
	if err != nil {
		return "", err
	}
	frozen, err := frozenEntries(p.SpecChecks)
	if err != nil {
		return "", err
	}
	return digestJSON(codeWithout(code, frozen))
}

// CodeOnly returns the paths in files that count as code of the plan: neither
// frozen nor written by the plan stage itself.
func CodeOnly(planPath, repoRoot string, p *Plan, files []string) ([]string, error) {
	frozen, err := frozenEntries(p.SpecChecks)
	if err != nil {
		return nil, err
	}
	written, err := stageFiles(planPath, repoRoot)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, rel := range files {
		if !frozen(rel) && !written(rel) {
			out = append(out, rel)
		}
	}
	return out, nil
}

// withCheck is c and the checks in with, each once.
func withCheck(c SpecCheck, with []SpecCheck) []SpecCheck {
	out := []SpecCheck{c}
	for _, o := range with {
		if o.ID != c.ID {
			out = append(out, o)
		}
	}
	return out
}

// codeDigest is the digest of code and of the frozen files of c and with found
// in bases, the earlier base winning.
func codeDigest(bases []string, code map[string]codeFile, c SpecCheck, with []SpecCheck) (string, error) {
	checks := withCheck(c, with)
	entries, err := frozenEntries(checks)
	if err != nil {
		return "", err
	}
	frozen, err := frozenPaths(bases, checks)
	if err != nil {
		return "", err
	}
	own, err := frozenPaths(bases, []SpecCheck{c})
	if err != nil {
		return "", err
	}
	runs, err := runsRel(c)
	if err != nil {
		return "", err
	}
	in := codeInput{Code: codeWithout(code, entries), Frozen: []frozenCode{}}
	for _, rel := range sortedPaths(frozen) {
		if rel == runs {
			continue
		}
		abs, err := currentFileIn(bases, rel)
		if errors.Is(err, errAbsent) {
			continue // a runs file that is not generated yet
		}
		if err != nil {
			return "", err
		}
		info, err := os.Stat(abs)
		if err != nil {
			return "", err
		}
		f := frozenCode{Path: rel, Exec: info.Mode().Perm()&0o111 != 0}
		if !own[rel] {
			if f.SHA256, err = digestFile(abs); err != nil {
				return "", err
			}
		}
		in.Frozen = append(in.Frozen, f)
	}
	return digestJSON(in)
}

// frozenEntries reports whether a path is one that the frozen files of checks
// replace: a file entry, a runs file, or below a directory entry. What the start
// has there and the frozen files do not is deleted, so it is no code. Dot
// directories below an entry are not frozen (walkFiles).
func frozenEntries(checks []SpecCheck) (func(rel string) bool, error) {
	exact := map[string]bool{}
	for _, c := range checks {
		for _, raw := range c.Files {
			_, entry, err := parseEntry(raw)
			if err != nil {
				return nil, fmt.Errorf("spec check %s: %w", c.ID, err)
			}
			exact[entry] = true
		}
		runs, err := runsRel(c)
		if err != nil {
			return nil, err
		}
		if runs != "" {
			exact[runs] = true
		}
	}
	return func(rel string) bool {
		if exact[rel] {
			return true
		}
		for dir := path.Dir(rel); dir != "."; dir = path.Dir(dir) {
			if exact[dir] {
				return true
			}
			if strings.HasPrefix(path.Base(dir), ".") {
				return false
			}
		}
		return false
	}, nil
}

// ShareFiles reports whether a file entry of a lies in one of b or the reverse,
// apart from the runs files of the plan.
func ShareFiles(p *Plan, a, b SpecCheck) bool {
	runs := map[string]bool{}
	for _, c := range p.SpecChecks {
		if rel, err := runsRel(c); err == nil && rel != "" {
			runs[rel] = true
		}
	}
	for _, ra := range a.Files {
		_, x, err := parseEntry(ra)
		if err != nil || runs[x] {
			continue
		}
		for _, rb := range b.Files {
			_, y, err := parseEntry(rb)
			if err == nil && !runs[y] && (x == y || strings.HasPrefix(x, y+"/") || strings.HasPrefix(y, x+"/")) {
				return true
			}
		}
	}
	return false
}

// frozenPaths is every file under the file entries of checks in one of bases,
// and every runs file. An entry that is nowhere yet names nothing: its verifier
// has not written it.
func frozenPaths(bases []string, checks []SpecCheck) (map[string]bool, error) {
	rels := map[string]bool{}
	for _, c := range checks {
		for _, raw := range c.Files {
			_, entry, err := parseEntry(raw)
			if err != nil {
				return nil, fmt.Errorf("spec check %s: %w", c.ID, err)
			}
			for _, base := range bases {
				if _, err := collect(base, entry, rels); err != nil {
					return nil, err
				}
			}
		}
		runs, err := runsRel(c)
		if err != nil {
			return nil, err
		}
		if runs != "" {
			rels[runs] = true
		}
	}
	return rels, nil
}

// codeWithout lists code by path, without the paths in drop.
func codeWithout(code map[string]codeFile, drop func(rel string) bool) []codePath {
	out := []codePath{}
	for rel, f := range code {
		if !drop(rel) {
			out = append(out, codePath{Path: rel, codeFile: f})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

func sortedPaths(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for rel := range set {
		out = append(out, rel)
	}
	sort.Strings(out)
	return out
}

// planCode is the files of the start without what the plan stage itself writes:
// a plan kept in the repository would otherwise undo its own verification by
// recording it.
func planCode(planPath, repoRoot string, at Start) (map[string]codeFile, error) {
	code, err := at.files(repoRoot)
	if err != nil {
		return nil, err
	}
	written, err := stageFiles(planPath, repoRoot)
	if err != nil {
		return nil, err
	}
	for file := range code {
		if written(file) {
			delete(code, file)
		}
	}
	return code, nil
}

// stageFiles reports whether a path of the repository is a file that the plan
// stage writes beside the plan.
func stageFiles(planPath, repoRoot string) (func(rel string) bool, error) {
	abs, err := filepath.Abs(planPath)
	if err != nil {
		return nil, err
	}
	// git answers with the real path of the root; the plan's may hold a link.
	root, err := filepath.EvalSymlinks(repoRoot)
	if err != nil {
		return nil, err
	}
	planDir, err := filepath.EvalSymlinks(filepath.Dir(abs))
	if err != nil {
		return nil, err
	}
	rel, err := filepath.Rel(root, planDir)
	if err != nil || !filepath.IsLocal(rel) {
		return func(string) bool { return false }, nil
	}
	dir := filepath.ToSlash(rel)
	written := []string{path.Join(dir, filepath.Base(FrozenDir(abs))) + "/"}
	stem := strings.TrimSuffix(filepath.Base(abs), ".json")
	for _, suffix := range []string{".verify.json", ".freeze.json", ".freeze-review.json", ".planning.json",
		".review.json", ".review-prompt.md", ".integration.md"} {
		// Prefixes, so the lock files and the half-written ones (".name.tmp-") match.
		written = append(written, path.Join(dir, stem+suffix), path.Join(dir, "."+stem+suffix))
	}
	return func(rel string) bool {
		for _, prefix := range written {
			if strings.HasPrefix(rel, prefix) {
				return true
			}
		}
		return false
	}, nil
}

// commitCode maps each file of commit to what git records for it.
func commitCode(repo, commit string) (map[string]codeFile, error) {
	out, err := codeGit(repo, "", nil, "ls-tree", "-r", "-z", "--full-tree", commit)
	if err != nil {
		return nil, err
	}
	code := map[string]codeFile{}
	for _, line := range strings.Split(string(out), "\x00") {
		meta, rel, ok := strings.Cut(line, "\t")
		if f := strings.Fields(meta); ok && len(f) == 3 {
			code[rel] = codeFile{Mode: f[0], ID: f[2]}
		}
	}
	return code, nil
}

// diskCode maps each file of the working tree at root to what git would record
// for it now: the tracked files, the paths in also, and with untracked every
// file that is not ignored. It works on a copy of the index and stores no
// object, so the repository does not change. A nested repository that is not
// added is skipped: its files belong to another repository.
func diskCode(root string, untracked bool, also []string) (map[string]codeFile, error) {
	dir, err := os.MkdirTemp("", "agent-exec-code-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	index := filepath.Join(dir, "index")
	if err := copyIndex(root, index); err != nil {
		return nil, err
	}
	listings := [][]string{{"--modified", "--deleted"}}
	if untracked {
		listings = append(listings, []string{"--others", "--exclude-standard"})
	}
	var list bytes.Buffer
	for _, rel := range also {
		list.WriteString(rel + "\x00")
	}
	for _, args := range listings {
		out, err := codeGit(root, index, nil, append([]string{"ls-files", "-z"}, args...)...)
		if err != nil {
			return nil, err
		}
		for _, rel := range strings.Split(string(out), "\x00") {
			if rel != "" && !strings.HasSuffix(rel, "/") {
				list.WriteString(rel + "\x00")
			}
		}
	}
	if list.Len() > 0 {
		if _, err := codeGit(root, index, list.Bytes(), "update-index", "--add", "--remove", "--replace", "--info-only", "-z", "--stdin"); err != nil {
			return nil, err
		}
	}
	out, err := codeGit(root, index, nil, "ls-files", "-z", "--stage")
	if err != nil {
		return nil, err
	}
	code := map[string]codeFile{}
	for _, line := range strings.Split(string(out), "\x00") {
		meta, rel, ok := strings.Cut(line, "\t")
		if f := strings.Fields(meta); ok && len(f) == 3 {
			code[rel] = codeFile{Mode: f[0], ID: f[1]}
		}
	}
	return code, nil
}

// copyIndex copies the index of the working tree at root to dst. The copy keeps
// the modification time: git compares it with a file's to tell whether an edit
// in the same instant could have been missed.
func copyIndex(root, dst string) error {
	out, err := codeGit(root, "", nil, "rev-parse", "--git-path", "index")
	if err != nil {
		return err
	}
	src := filepath.FromSlash(strings.TrimRight(string(out), "\r\n"))
	if !filepath.IsAbs(src) {
		src = filepath.Join(root, src)
	}
	in, err := os.Open(src)
	if os.IsNotExist(err) {
		return nil // nothing was ever added
	}
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	data, err := io.ReadAll(in)
	if err != nil {
		return err
	}
	if err := os.WriteFile(dst, data, 0o600); err != nil {
		return err
	}
	return os.Chtimes(dst, info.ModTime(), info.ModTime())
}

// codeGit runs git in dir on the index file ("" is the repository's own) and
// returns its stdout. The file monitor is off: it answers for the real index.
func codeGit(dir, index string, input []byte, args ...string) ([]byte, error) {
	end := trace.Begin(trace.KindGit, "git "+args[0], trace.Attrs{Cwd: dir, Detail: strings.Join(args, " ")})
	cmd := exec.Command("git", append([]string{"-c", "core.fsmonitor=false"}, args...)...)
	cmd.Dir = dir
	if index != "" {
		cmd.Env = append(os.Environ(), "GIT_INDEX_FILE="+index)
	}
	if input != nil {
		cmd.Stdin = bytes.NewReader(input)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		end(-1)
		return nil, fmt.Errorf("git %s in %s: %w: %s", args[0], dir, err, strings.TrimSpace(stderr.String()))
	}
	end(0)
	return out, nil
}

// MaterializeCode makes tree, a scratch worktree of the repository, hold what
// check c is judged on: the start, then the frozen files of c. A check with a
// command also gets the frozen files of the checks in with, because the
// wave commits all of them together. It returns the code digest of the tree as
// it then is, which equals CodeHashWith unless something was edited meanwhile.
func MaterializeCode(planPath, repoRoot string, at Start, p *Plan, c SpecCheck, with []SpecCheck, tree string) (string, error) {
	if err := refuseCheckout(tree, repoRoot); err != nil {
		return "", err
	}
	want, err := planCode(planPath, repoRoot, at)
	if err != nil {
		return "", err
	}
	if err := copyCode(repoRoot, at.Commit, tree, want); err != nil {
		return "", err
	}
	if err := Materialize(planPath, repoRoot, c, tree); err != nil {
		return "", err
	}
	if !runsCode(p, c) {
		return "", nil
	}
	bases := []string{FrozenDir(planPath), repoRoot}
	frozen, err := frozenPaths(bases, withCheck(c, with))
	if err != nil {
		return "", err
	}
	for _, o := range with {
		stale, err := staleFiles(tree, o, frozen)
		if err != nil {
			return "", err
		}
		for _, rel := range stale {
			if err := os.Remove(filepath.Join(tree, filepath.FromSlash(rel))); err != nil {
				return "", err
			}
		}
	}
	for _, rel := range sortedPaths(frozen) {
		if _, err := currentFileIn(bases, rel); errors.Is(err, errAbsent) {
			continue
		}
		if err := copyFrozen(planPath, repoRoot, tree, rel); err != nil {
			return "", err
		}
	}
	code, err := treeCode(tree, want)
	if err != nil {
		return "", err
	}
	return codeDigest([]string{tree}, code, c, with)
}

// treeCode is diskCode of a scratch tree that should hold want. Its index knows
// only the commit it was made from, so the files of want are looked at by name:
// one that git tracks in spite of .gitignore is not listed as untracked.
func treeCode(tree string, want map[string]codeFile) (map[string]codeFile, error) {
	have, err := diskCode(tree, true, nil)
	if err != nil {
		return nil, err
	}
	var also []string
	for rel, f := range want {
		if _, ok := have[rel]; ok || f.Mode == gitlink {
			continue
		}
		// Not copied yet, a directory may still stand there.
		if info, err := os.Lstat(filepath.Join(tree, filepath.FromSlash(rel))); err == nil && !info.IsDir() {
			also = append(also, rel)
		}
	}
	if len(also) == 0 {
		return have, nil
	}
	return diskCode(tree, true, also)
}

// copyCode makes the files of tree equal to want: the files of commit, or of the
// working tree at root when commit is "".
func copyCode(root, commit, tree string, want map[string]codeFile) error {
	for attempt := 0; ; attempt++ {
		have, err := treeCode(tree, want)
		if err != nil {
			return err
		}
		var gone, differ []string
		for rel := range have {
			if _, ok := want[rel]; !ok {
				gone = append(gone, rel)
			}
		}
		for rel, f := range want {
			if have[rel] != f {
				differ = append(differ, rel)
			}
		}
		if len(gone)+len(differ) == 0 {
			return nil
		}
		sort.Strings(gone)
		sort.Strings(differ)
		if attempt == copyAttempts {
			return fmt.Errorf("the scratch tree %s does not become a copy of the repository: %s still differs; "+
				"run it again once nothing edits the repository", tree, append(gone, differ...)[0])
		}
		// Deletions first: a file may have become a directory, or the reverse.
		for _, rel := range gone {
			if err := os.RemoveAll(filepath.Join(tree, filepath.FromSlash(rel))); err != nil {
				return err
			}
		}
		for _, rel := range differ {
			if commit != "" {
				_, err = codeGit(tree, "", nil, "checkout", "-q", commit, "--", ":(top,literal)"+rel)
			} else {
				err = copyCodeFile(root, tree, rel, want[rel])
			}
			if err != nil {
				return err
			}
		}
	}
}

// copyCodeFile copies one file or symbolic link of root to tree. A file that
// is gone from root since it was listed is left to the next comparison.
func copyCodeFile(root, tree, rel string, f codeFile) error {
	if f.Mode == gitlink {
		_, err := codeGit(tree, "", nil, "update-index", "--add", "--cacheinfo", f.Mode+","+f.ID+","+rel)
		return err
	}
	src, dst := filepath.Join(root, filepath.FromSlash(rel)), filepath.Join(tree, filepath.FromSlash(rel))
	info, err := os.Lstat(src)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if dir := path.Dir(rel); dir != "." {
		// A link among the parents would lead the write out of the tree.
		if _, _, err := under(tree, dir); err != nil {
			return err
		}
	}
	if err := os.RemoveAll(dst); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(src)
		if err != nil {
			return err
		}
		return os.Symlink(target, dst)
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return fsutil.AtomicWriteFile(dst, data, info.Mode().Perm())
}

// refuseCheckout refuses a tree that is the repository checkout itself.
func refuseCheckout(tree, repoRoot string) error {
	ti, err := os.Stat(tree)
	if err != nil {
		return err
	}
	ri, err := os.Stat(repoRoot)
	if err != nil {
		return err
	}
	if os.SameFile(ti, ri) {
		return fmt.Errorf("tree %s is the repository checkout itself", tree)
	}
	return nil
}

// checkCode maps each check that has files and runs code to its code digest,
// nil when the plan has none.
func checkCode(planPath, repoRoot string, at Start, p *Plan) (map[string]string, error) {
	var out map[string]string
	for _, c := range p.SpecChecks {
		if len(c.Files) == 0 || !runsCode(p, c) {
			continue
		}
		code, err := CodeHash(planPath, repoRoot, at, p, c)
		if err != nil {
			return nil, err
		}
		if out == nil {
			out = map[string]string{}
		}
		out[c.ID] = code
	}
	return out, nil
}
