package plan

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/fsutil"
)

// FrozenFile is one file of the frozen spec: its repository-relative path and
// the SHA-256 of the bytes that count as current.
type FrozenFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

// Freeze is the manifest that `plan next` writes once the freeze review has
// passed. It records the plan's hash, the entries the checks cover and the
// digest of every frozen file, so that a later change to any of them is named.
// Code holds, per check that runs a command, the CodeHash it was verified on,
// and Tools, per check with a tool, the version it was verified with.
type Freeze struct {
	Version int          `json:"version"`
	Hash    string       `json:"hash"`
	Entries []string     `json:"entries"`
	Files   []FrozenFile `json:"files"`

	Code  map[string]string `json:"code,omitempty"`
	Tools map[string]string `json:"tools,omitempty"`
}

// errAbsent reports that a repository-relative path exists on neither side.
var errAbsent = errors.New("absent")

// FrozenDir is the overlay beside the plan. Its files replace the checkout's
// copies of the same paths, because the verifiers write there and the
// checkout must not change while a freeze is pending.
func FrozenDir(planPath string) string {
	return filepath.Join(filepath.Dir(planPath), "frozen")
}

// FreezePath is the manifest beside the plan: <plan stem>.freeze.json.
func FreezePath(planPath string) string {
	dir, base := filepath.Split(planPath)
	return filepath.Join(dir, strings.TrimSuffix(base, ".json")+".freeze.json")
}

// cleanRel returns the cleaned, slash-separated form of a path inside the
// repository. An empty, absolute, "." or ".."-leading path is refused, since
// everything the freeze reads or writes must stay under its root.
func cleanRel(p string) (string, error) {
	c := path.Clean(p)
	if path.IsAbs(p) || c == "." || c == ".." || strings.HasPrefix(c, "../") {
		return "", fmt.Errorf("%q is not a path inside the repository", p)
	}
	return c, nil
}

// stripDot removes leading "./" so that "./spec/" and "spec/" name one entry.
func stripDot(p string) string {
	for strings.HasPrefix(p, "./") {
		p = p[2:]
	}
	return p
}

// parseEntry returns the stored form of a file entry of a spec check and its
// cleaned path. The stored form keeps a trailing "/", which says the entry is
// a directory; the cleaned path is what the filesystem is asked for.
func parseEntry(raw string) (stored, clean string, err error) {
	s := stripDot(raw)
	clean, err = cleanRel(s)
	if err != nil {
		return "", "", err
	}
	stored = clean
	if strings.HasSuffix(s, "/") {
		stored += "/"
	}
	return stored, clean, nil
}

// runsRel returns the cleaned path of the runs file of c, or "" when c has
// none. The check that generates that file may not have run yet.
func runsRel(c SpecCheck) (string, error) {
	if c.Runs == nil || c.Runs.File == "" {
		return "", nil
	}
	return cleanRel(c.Runs.File)
}

// under returns the path of rel below base and its Lstat result, or nil when
// it does not exist. Symbolic links below base are refused rather than
// followed, so a path inside the tree cannot lead out of it. base itself may
// be a link: the caller chose it, and macOS temporary directories are links.
func under(base, rel string) (string, fs.FileInfo, error) {
	full := filepath.Join(base, filepath.FromSlash(rel))
	cur := base
	parts := strings.Split(rel, "/")
	var info fs.FileInfo
	for i, part := range parts {
		cur = filepath.Join(cur, part)
		fi, err := os.Lstat(cur)
		if errors.Is(err, fs.ErrNotExist) {
			return full, nil, nil
		}
		if err != nil {
			return "", nil, err
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			return "", nil, fmt.Errorf("%s is a symbolic link; refusing to follow it", cur)
		}
		if i < len(parts)-1 && !fi.IsDir() {
			return "", nil, fmt.Errorf("%s is not a directory", cur)
		}
		info = fi
	}
	return full, info, nil
}

// walkFiles calls visit with the slash-separated path, below root, of every
// file. Subdirectories whose name starts with "." hold build output and are
// not entered. A symbolic link met on the way is an error, not followed.
func walkFiles(root string, visit func(rel string) error) error {
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == root {
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%s is a symbolic link; refusing to follow it", p)
		}
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		return visit(filepath.ToSlash(rel))
	})
}

// collect adds to rels the files that entry names on one side (the overlay or
// the checkout): the entry itself when it is a file, every file below it when
// it is a directory. It reports whether the entry exists on that side.
func collect(base, entry string, rels map[string]bool) (bool, error) {
	_, info, err := under(base, entry)
	if err != nil || info == nil {
		return false, err
	}
	if !info.IsDir() {
		rels[entry] = true
		return true, nil
	}
	err = walkFiles(filepath.Join(base, filepath.FromSlash(entry)), func(rel string) error {
		rels[path.Join(entry, rel)] = true
		return nil
	})
	return true, err
}

// currentFile returns the file that counts for a repository-relative path: the
// overlay's copy when there is one, else the checkout's. It returns errAbsent
// when neither side has it.
func currentFile(planPath, repoRoot, file string) (string, error) {
	return currentFileIn([]string{FrozenDir(planPath), repoRoot}, file)
}

// currentFileIn is currentFile over any bases, the earlier one winning.
func currentFileIn(bases []string, file string) (string, error) {
	rel, err := cleanRel(file)
	if err != nil {
		return "", err
	}
	for _, base := range bases {
		abs, info, err := under(base, rel)
		if err != nil {
			return "", err
		}
		if info == nil {
			continue
		}
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("%s is not a regular file", abs)
		}
		return abs, nil
	}
	return "", errAbsent
}

// sha256Hex returns the lowercase hex SHA-256 of data.
func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// digestFile returns the SHA-256 of the file at abs.
func digestFile(abs string) (string, error) {
	data, err := os.ReadFile(abs)
	if err != nil {
		return "", err
	}
	return sha256Hex(data), nil
}

// digestJSON hashes the deterministic JSON encoding of v.
func digestJSON(v any) (string, error) {
	data, err := fsutil.MarshalJSON(v)
	if err != nil {
		return "", err
	}
	return sha256Hex(data), nil
}

// FrozenFiles lists every file under the file entries of c, sorted by path,
// each with the digest of its current copy. A directory entry is walked on both
// sides. An entry that exists on neither side is an error, except the runs file
// of c: the check generates it, so it may not exist yet.
func FrozenFiles(planPath, repoRoot string, c SpecCheck) ([]FrozenFile, error) {
	runs, err := runsRel(c)
	if err != nil {
		return nil, err
	}
	rels := map[string]bool{}
	for _, raw := range c.Files {
		stored, entry, err := parseEntry(raw)
		if err != nil {
			return nil, fmt.Errorf("spec check %s: %w", c.ID, err)
		}
		found := false
		for _, base := range []string{FrozenDir(planPath), repoRoot} {
			ok, err := collect(base, entry, rels)
			if err != nil {
				return nil, err
			}
			found = found || ok
		}
		if !found && entry != runs {
			return nil, fmt.Errorf("spec check %s: %s is in neither %s nor the repository", c.ID, stored, FrozenDir(planPath))
		}
	}
	names := make([]string, 0, len(rels))
	for rel := range rels {
		names = append(names, rel)
	}
	sort.Strings(names)
	out := make([]FrozenFile, 0, len(names))
	for _, rel := range names {
		abs, err := currentFile(planPath, repoRoot, rel)
		if err != nil {
			return nil, err
		}
		sum, err := digestFile(abs)
		if err != nil {
			return nil, err
		}
		out = append(out, FrozenFile{Path: rel, SHA256: sum})
	}
	return out, nil
}

// staleFiles lists the files of tree under the file entries of c that are not
// destinations: the files Materialize must delete. A symbolic link there is
// listed as itself, so that removing it never touches its target. Dot
// directories are not entered.
func staleFiles(tree string, c SpecCheck, dest map[string]bool) ([]string, error) {
	seen := map[string]bool{}
	var stale []string
	add := func(rel string) {
		if !dest[rel] && !seen[rel] {
			seen[rel] = true
			stale = append(stale, rel)
		}
	}
	for _, raw := range c.Files {
		_, entry, err := parseEntry(raw)
		if err != nil {
			return nil, err
		}
		_, info, err := under(tree, entry)
		if err != nil {
			return nil, err
		}
		if info == nil {
			continue
		}
		if !info.IsDir() {
			add(entry)
			continue
		}
		root := filepath.Join(tree, filepath.FromSlash(entry))
		err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if p == root {
				return nil
			}
			if d.IsDir() {
				if strings.HasPrefix(d.Name(), ".") {
					return filepath.SkipDir
				}
				return nil
			}
			rel, err := filepath.Rel(tree, p)
			if err != nil {
				return err
			}
			add(filepath.ToSlash(rel))
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return stale, nil
}

// copyFrozen writes the current copy of rel into tree. A file whose bytes and
// permission bits already match is left alone, so build caches stay warm.
func copyFrozen(planPath, repoRoot, tree, rel string) error {
	src, err := currentFile(planPath, repoRoot, rel)
	if err != nil {
		return err
	}
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	dst := filepath.Join(tree, filepath.FromSlash(rel))
	if old, err := os.ReadFile(dst); err == nil && bytes.Equal(old, data) {
		if oi, err := os.Stat(dst); err == nil && oi.Mode().Perm() == info.Mode().Perm() {
			return nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return fsutil.AtomicWriteFile(dst, data, info.Mode().Perm())
}

// Materialize makes tree hold exactly the frozen files of c. Everything else
// under c's entries is deleted, except inside dot directories. Every path is
// checked before anything is deleted or written, so a refusal changes nothing.
func Materialize(planPath, repoRoot string, c SpecCheck, tree string) error {
	if err := refuseCheckout(tree, repoRoot); err != nil {
		return err
	}
	files, err := FrozenFiles(planPath, repoRoot, c)
	if err != nil {
		return err
	}
	dest := make(map[string]bool, len(files))
	for _, f := range files {
		_, info, err := under(tree, f.Path)
		if err != nil {
			return err
		}
		if info != nil && !info.Mode().IsRegular() {
			return fmt.Errorf("%s in the tree is not a regular file", f.Path)
		}
		dest[f.Path] = true
	}
	stale, err := staleFiles(tree, c, dest)
	if err != nil {
		return err
	}
	for _, rel := range stale {
		if err := os.Remove(filepath.Join(tree, filepath.FromSlash(rel))); err != nil {
			return err
		}
	}
	for _, f := range files {
		if err := copyFrozen(planPath, repoRoot, tree, f.Path); err != nil {
			return err
		}
	}
	return nil
}

// PutOverlay writes data to file in the frozen overlay, atomically. file must
// stay inside the overlay directory.
func PutOverlay(planPath, file string, data []byte) error {
	rel, err := cleanRel(file)
	if err != nil {
		return err
	}
	abs, info, err := under(FrozenDir(planPath), rel)
	if err != nil {
		return err
	}
	if info != nil && info.IsDir() {
		return fmt.Errorf("%s is a directory", abs)
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return err
	}
	return fsutil.AtomicWriteFile(abs, data, 0o644)
}

// checkHashInput is what a spec check's hash covers: the check itself, the
// properties it establishes with their requirements, and its frozen files
// except the runs file it generates. Briefs, specs and packages are left out,
// since editing them must not make the frozen spec stale.
type checkHashInput struct {
	Check        SpecCheck     `json:"check"`
	Properties   []Property    `json:"properties"`
	Requirements []Requirement `json:"requirements"`
	Files        []FrozenFile  `json:"files"`
}

// CheckHash returns the digest of what check c establishes and freezes.
func CheckHash(planPath, repoRoot string, p *Plan, c SpecCheck) (string, error) {
	in := checkHashInput{Check: c}
	for _, prop := range p.Properties {
		if !namesCheck(prop, c.ID) {
			continue
		}
		in.Properties = append(in.Properties, prop)
		req, ok := requirementOf(p, prop.Requirement)
		if !ok {
			return "", fmt.Errorf("property %s names requirement %s, which the plan lacks", prop.ID, prop.Requirement)
		}
		in.Requirements = append(in.Requirements, req)
	}
	runs, err := runsRel(c)
	if err != nil {
		return "", err
	}
	files, err := FrozenFiles(planPath, repoRoot, c)
	if err != nil {
		return "", err
	}
	for _, f := range files {
		if f.Path != runs {
			in.Files = append(in.Files, f)
		}
	}
	return digestJSON(in)
}

// namesCheck reports whether one of the evidence entries of prop names check id.
func namesCheck(prop Property, id string) bool {
	for _, e := range prop.By {
		if e.Check == id {
			return true
		}
	}
	return false
}

// requirementOf returns the requirement of the plan with the given ID.
func requirementOf(p *Plan, id string) (Requirement, bool) {
	for _, r := range p.Requirements {
		if r.ID == id {
			return r, true
		}
	}
	return Requirement{}, false
}

// runsDigest is the digest of one generated runs file; "" when it is absent.
type runsDigest struct {
	File   string `json:"file"`
	SHA256 string `json:"sha256"`
}

// planHashInput is what the plan hash covers: every check hash in plan order,
// then every runs file. A runs file therefore changes the plan hash even
// though it does not change the hash of the check that generates it.
type planHashInput struct {
	Checks []string     `json:"checks"`
	Runs   []runsDigest `json:"runs"`
}

// PlanHash returns the digest of the spec side of the plan.
func PlanHash(planPath, repoRoot string, p *Plan) (string, error) {
	var in planHashInput
	for _, c := range p.SpecChecks {
		h, err := CheckHash(planPath, repoRoot, p, c)
		if err != nil {
			return "", err
		}
		in.Checks = append(in.Checks, h)
	}
	for _, c := range p.SpecChecks {
		if c.Runs == nil {
			continue
		}
		rel, err := cleanRel(c.Runs.File)
		if err != nil {
			return "", err
		}
		d := runsDigest{File: rel}
		abs, err := currentFile(planPath, repoRoot, rel)
		switch {
		case errors.Is(err, errAbsent):
		case err != nil:
			return "", err
		default:
			if d.SHA256, err = digestFile(abs); err != nil {
				return "", err
			}
		}
		in.Runs = append(in.Runs, d)
	}
	return digestJSON(in)
}

// WriteFreeze records the current spec as frozen: the plan hash, the union of
// the checks' entries and the union of their frozen files, runs files included.
// tools is Freeze.Tools: this package does not know the tools.
func WriteFreeze(planPath, repoRoot string, at Start, p *Plan, tools map[string]string) (Freeze, error) {
	hash, err := PlanHash(planPath, repoRoot, p)
	if err != nil {
		return Freeze{}, err
	}
	code, err := checkCode(planPath, repoRoot, at, p)
	if err != nil {
		return Freeze{}, err
	}
	entries := []string{}
	seenEntry := map[string]bool{}
	files := map[string]string{}
	for _, c := range p.SpecChecks {
		for _, raw := range c.Files {
			stored, _, err := parseEntry(raw)
			if err != nil {
				return Freeze{}, fmt.Errorf("spec check %s: %w", c.ID, err)
			}
			if !seenEntry[stored] {
				seenEntry[stored] = true
				entries = append(entries, stored)
			}
		}
		ff, err := FrozenFiles(planPath, repoRoot, c)
		if err != nil {
			return Freeze{}, err
		}
		for _, f := range ff {
			files[f.Path] = f.SHA256
		}
	}
	sort.Strings(entries)
	list := make([]FrozenFile, 0, len(files))
	for file, sum := range files {
		list = append(list, FrozenFile{Path: file, SHA256: sum})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Path < list[j].Path })
	f := Freeze{Version: 1, Hash: hash, Entries: entries, Files: list, Code: code, Tools: tools}
	if err := fsutil.AtomicWriteJSON(FreezePath(planPath), f, 0o644); err != nil {
		return Freeze{}, err
	}
	return f, nil
}

// LoadFreeze reads the manifest beside the plan. It returns nil, nil when there
// is none, so that a plan that was never frozen is told apart from a broken one.
func LoadFreeze(planPath string) (*Freeze, error) {
	file := FreezePath(planPath)
	data, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read freeze manifest %s: %w", file, err)
	}
	var f Freeze
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("read freeze manifest %s: %w", file, err)
	}
	return &f, nil
}

// rerun is what every freeze problem asks for.
const rerun = "run agent-exec plan next until it answers done"

// HasFrozen reports whether any spec check of p has files, so that a wave needs
// a freeze.
func HasFrozen(p *Plan) bool {
	return slices.ContainsFunc(p.SpecChecks, func(c SpecCheck) bool { return len(c.Files) > 0 })
}

// FreezeProblem says why a wave may not start on the spec from at, or "" when it
// may: SpecProblem, else CodeProblem.
func FreezeProblem(planPath, repoRoot string, at Start, p *Plan) string {
	if why := SpecProblem(planPath, repoRoot, p); why != "" {
		return why
	}
	return CodeProblem(planPath, repoRoot, at, p)
}

// SpecProblem says why the spec does not stand as frozen, or "". It names the
// first file that changed since the manifest was written, or the plan file
// itself when only a property or requirement text changed.
func SpecProblem(planPath, repoRoot string, p *Plan) string {
	if !HasFrozen(p) {
		return ""
	}
	f, err := LoadFreeze(planPath)
	if err != nil || f == nil {
		return "the plan's spec checks are not frozen: " + rerun
	}
	changed := func(file string) string {
		return fmt.Sprintf("the frozen spec changed since it was verified (%s): %s", file, rerun)
	}
	manifest := make(map[string]bool, len(f.Files))
	for _, mf := range f.Files {
		manifest[mf.Path] = true
		abs, err := currentFile(planPath, repoRoot, mf.Path)
		if err != nil {
			return changed(mf.Path)
		}
		if sum, err := digestFile(abs); err != nil || sum != mf.SHA256 {
			return changed(mf.Path)
		}
	}
	hash, herr := PlanHash(planPath, repoRoot, p)
	if herr == nil && hash == f.Hash {
		return ""
	}
	for _, c := range p.SpecChecks {
		ff, err := FrozenFiles(planPath, repoRoot, c)
		if err != nil {
			break
		}
		for _, cf := range ff {
			if !manifest[cf.Path] {
				return changed(cf.Path)
			}
		}
	}
	return changed(planPath)
}

// CodeProblem names the check whose code at the start is not what the freeze was
// verified on, or is "". A plan without a readable manifest is SpecProblem's.
func CodeProblem(planPath, repoRoot string, at Start, p *Plan) string {
	f, err := LoadFreeze(planPath)
	if err != nil || f == nil {
		return ""
	}
	code, err := checkCode(planPath, repoRoot, at, p)
	if err != nil {
		return fmt.Sprintf("the code that the spec checks run cannot be read (%v): repair the repository, then %s", err, rerun)
	}
	for _, c := range p.SpecChecks {
		if code[c.ID] != f.Code[c.ID] {
			return fmt.Sprintf("the code that spec check %s runs changed since it was verified: %s", c.ID, rerun)
		}
	}
	return ""
}

// Touched returns, in input order, the files that equal an entry of f or lie
// below one. A nil receiver has no entries, so it touches nothing.
func (f *Freeze) Touched(files []string) []string {
	if f == nil {
		return nil
	}
	var out []string
	for _, file := range files {
		x := stripDot(file)
		for _, e := range f.Entries {
			en := strings.TrimSuffix(stripDot(e), "/")
			if x == en || strings.HasPrefix(x, en+"/") {
				out = append(out, file)
				break
			}
		}
	}
	return out
}
