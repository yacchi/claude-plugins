package formal

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/paths"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/procx"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/plan"
)

const (
	// leanVersion is the pinned Lean release.
	leanVersion = "4.37.0"
	// leanDefaultPin is the toolchain name of that release, as elan writes it.
	leanDefaultPin = "leanprover/lean4:v4.37.0"
	// leanAuditFile is the generated file that asks Lean for each claim's axioms.
	leanAuditFile = "OrchestraAudit.lean"
	// leanNoteLines is how many lines of command output a Note keeps.
	leanNoteLines = 40
	// leanWaitDelay bounds how long output is still read after a killed group.
	leanWaitDelay = 5 * time.Second
)

// leanTool is the Lean 4 adapter. It establishes a claim by the axioms its
// proof depends on, and it checks a whole project for escape hatches and
// replays its declarations through the kernel.
type leanTool struct{}

func init() { Register(leanTool{}) }

// leanAllowedAxioms are the only axioms a proof may depend on.
var leanAllowedAxioms = map[string]bool{"propext": true, "Classical.choice": true, "Quot.sound": true}

// leanForbidden are the words that let a declaration skip the kernel or stand
// unproved.
var leanForbidden = map[string]bool{
	"sorry": true, "admit": true, "axiom": true, "unsafe": true,
	"implemented_by": true, "extern": true, "native_decide": true,
}

// leanPartTable holds the release download per platform, as tools install fetches it.
var leanPartTable = map[string]Part{
	"darwin/arm64": {Name: "toolchain", Kind: "zip", Strip: 1,
		Source: "https://github.com/leanprover/lean4/releases/download/v4.37.0/lean-4.37.0-darwin_aarch64.zip",
		SHA256: "22a9cc9e9455c02ffa94cbdc6ba4159a8e947785cb95772b536f84efd7337c1d", Bytes: 973461828},
	"darwin/amd64": {Name: "toolchain", Kind: "zip", Strip: 1,
		Source: "https://github.com/leanprover/lean4/releases/download/v4.37.0/lean-4.37.0-darwin.zip",
		SHA256: "98f08a2bbaee6cdc6c35e2987cf3f4621e5aeea1bff0c59b9e73ad5f304c235b", Bytes: 987076694},
	"linux/amd64": {Name: "toolchain", Kind: "zip", Strip: 1,
		Source: "https://github.com/leanprover/lean4/releases/download/v4.37.0/lean-4.37.0-linux.zip",
		SHA256: "aba0baaef9b6d0bbf98a512ffc3c00eb0902a1c2ed51abf150a684b6d057f06f", Bytes: 1017495917},
	"linux/arm64": {Name: "toolchain", Kind: "zip", Strip: 1,
		Source: "https://github.com/leanprover/lean4/releases/download/v4.37.0/lean-4.37.0-linux_aarch64.zip",
		SHA256: "5c81efcac349b67655a1d377f0031e860373e5cd242150b713cff2643603303c", Bytes: 1021619253},
	"windows/amd64": {Name: "toolchain", Kind: "zip", Strip: 1,
		Source: "https://github.com/leanprover/lean4/releases/download/v4.37.0/lean-4.37.0-windows.zip",
		SHA256: "549861eabe3115f8af3dcfffb72a0c92e768ae17a9df1900c0c719d5d49d2b73", Bytes: 991911423},
}

// Info names the tool, its means, and that it generates no runs.
func (leanTool) Info() plan.ToolInfo {
	return plan.ToolInfo{ID: "lean", Means: []string{"judge", "proof"}, Runs: false}
}

// Version returns the pinned release.
func (leanTool) Version() string { return leanVersion }

// Parts returns the release download for the platform, or nil when there is none.
func (leanTool) Parts(goos, goarch string) []Part {
	p, ok := leanPartTable[goos+"/"+goarch]
	if !ok {
		return nil
	}
	return []Part{p}
}

// Locate finds the toolchain of the pin that governs dir. It looks only at
// files: elan's proxies in ELAN_HOME/bin would download a toolchain, so they
// are never run and never counted.
func (leanTool) Locate(dir string) (Located, error) {
	pin := leanPin(dir)
	v := leanPinVersion(pin)
	home := os.Getenv("ELAN_HOME")
	if home == "" {
		home = filepath.Join(paths.Home(), ".elan")
	}
	if l, ok := leanLocated(v, filepath.Join(home, "toolchains", leanToolchainDir(pin), "bin")); ok {
		return l, nil
	}
	if pin != leanDefaultPin {
		return Located{}, &Missing{Tool: "lean", Version: v, Why: "not installed", Install: "elan toolchain install " + pin}
	}
	base := Dir("lean", leanVersion)
	if l, ok := leanLocated(v, filepath.Join(base, "bin")); ok {
		return l, nil
	}
	why := "not installed"
	if _, err := os.Stat(base); err == nil {
		why = "no lake and lean in " + filepath.Join(base, "bin")
	}
	return Located{}, &Missing{Tool: "lean", Version: v, Why: why, Install: "agent-exec tools install lean", Bytes: leanDownloadBytes()}
}

// leanLocated reports the toolchain in bin when it holds both lake and lean.
// ELAN_TOOLCHAIN is cleared, so that elan does not pick another toolchain.
func leanLocated(version, bin string) (Located, bool) {
	for _, name := range []string{"lake", "lean"} {
		if !leanExecutable(filepath.Join(bin, name+leanExeSuffix())) {
			return Located{}, false
		}
	}
	return Located{Version: version, Bin: []string{bin}, Env: []string{"ELAN_TOOLCHAIN="}}, true
}

// leanExeSuffix is the executable suffix of the platform.
func leanExeSuffix() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}

// leanExecutable reports whether p is a file that may be run. Windows has no
// execute bit, so the file alone counts there.
func leanExecutable(p string) bool {
	fi, err := os.Stat(p)
	if err != nil || fi.IsDir() {
		return false
	}
	return runtime.GOOS == "windows" || fi.Mode().Perm()&0o111 != 0
}

// leanPin returns the toolchain named by the nearest lean-toolchain at or
// above dir. The search stops at the directory that holds .git, so that a
// project never inherits a toolchain from outside its repository.
func leanPin(dir string) string {
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	for d := dir; ; {
		if b, err := os.ReadFile(filepath.Join(d, "lean-toolchain")); err == nil {
			// The file may start with blank lines and end with CRLF.
			s := strings.TrimSpace(string(b))
			if i := strings.IndexByte(s, '\n'); i >= 0 {
				s = s[:i]
			}
			if s = strings.TrimSpace(s); s != "" {
				return s
			}
			return leanDefaultPin
		}
		if _, err := os.Stat(filepath.Join(d, ".git")); err == nil {
			break
		}
		parent := filepath.Dir(d)
		if parent == d {
			break
		}
		d = parent
	}
	return leanDefaultPin
}

// leanPinVersion is the release a pin names: what follows its last colon,
// without the leading v.
func leanPinVersion(pin string) string {
	v := pin
	if i := strings.LastIndex(pin, ":"); i >= 0 {
		v = pin[i+1:]
	}
	return strings.TrimPrefix(v, "v")
}

// leanToolchainDir is the name elan gives the toolchain of a pin on disk.
func leanToolchainDir(pin string) string {
	return strings.NewReplacer("/", "--", ":", "---").Replace(pin)
}

// leanDownloadBytes is the largest release download over the download platforms.
func leanDownloadBytes() int64 {
	var most int64
	for _, p := range downloadPlatforms {
		var sum int64
		for _, part := range (leanTool{}).Parts(p.goos, p.goarch) {
			sum += part.Bytes
		}
		most = max(most, sum)
	}
	return most
}

// leanCheck is the state of one Check call.
type leanCheck struct {
	ctx     context.Context
	l       Located
	j       Job
	src     string
	claims  map[string]plan.Claim
	results []Result
}

// Check returns one Result per want. A claim is established by the axioms of
// its proof; sound covers the whole project. Anything else is not run.
func (leanTool) Check(ctx context.Context, l Located, j Job) []Result {
	if ctx == nil {
		ctx = context.Background()
	}
	c := &leanCheck{
		ctx:     ctx,
		l:       l,
		j:       j,
		src:     filepath.Join(j.Tree, filepath.FromSlash(j.Check.Source)),
		claims:  map[string]plan.Claim{},
		results: make([]Result, len(j.Want)),
	}
	for _, cl := range j.Check.Claims {
		if _, ok := c.claims[cl.Name]; !ok {
			c.claims[cl.Name] = cl
		}
	}
	var idx []int
	for i, w := range j.Want {
		c.results[i] = Result{
			Check: j.Check.ID, Property: w.Property, Means: w.Means, Obligation: w.Obligation,
			Outcome: NotRun, Extent: leanExtent(),
		}
		if w.Obligation == "sound" || strings.HasPrefix(w.Obligation, "claim:") {
			idx = append(idx, i)
		} else {
			c.results[i].Note = "lean does not answer " + w.Obligation
		}
	}
	if len(idx) > 0 {
		c.run(idx)
	}
	return c.results
}

// leanExtent is the extent of every lean result: the check reads all inputs.
func leanExtent() Extent {
	return Extent{Domain: "all inputs", Size: 0, Bound: "", Classes: map[string]int{}}
}

// set records the outcome and note of result i.
func (c *leanCheck) set(i int, outcome, note string) {
	c.results[i].Outcome = outcome
	c.results[i].Note = note
}

// run builds the project, then answers the claims and sound from that build.
// A build that fails refutes everything it would have answered.
func (c *leanCheck) run(idx []int) {
	build := c.exec("exec lake build")
	if build.notRun != "" {
		for _, i := range idx {
			c.set(i, NotRun, build.notRun)
		}
		return
	}
	if build.code != 0 {
		for _, i := range idx {
			c.set(i, Refuted, leanLast(build.out))
		}
		c.results[idx[0]].Seconds = build.seconds
		return
	}
	var claims, sound []int
	for _, i := range idx {
		if c.j.Want[i].Obligation == "sound" {
			sound = append(sound, i)
		} else {
			claims = append(claims, i)
		}
	}
	if len(claims) > 0 {
		c.results[claims[0]].Seconds = build.seconds
		c.audit(claims)
	}
	if len(sound) > 0 {
		c.sound(sound)
	}
}

// audit asks Lean which axioms each claim's proof depends on. The claims go
// into one generated file outside the tree, so that nothing of the project is
// written.
func (c *leanCheck) audit(idx []int) {
	type span struct{ first, last int }
	var modules, names []string
	seenMod, seenName := map[string]bool{}, map[string]bool{}
	var valid []int
	for _, i := range idx {
		name := strings.TrimPrefix(c.j.Want[i].Obligation, "claim:")
		cl, ok := c.claims[name]
		switch {
		case !ok:
			c.set(i, Refuted, "no claim named "+name)
			continue
		case strings.TrimSpace(cl.Module) == "" || strings.TrimSpace(cl.Statement) == "":
			c.set(i, Refuted, "claim "+name+" needs module and statement")
			continue
		}
		valid = append(valid, i)
		if !seenMod[cl.Module] {
			seenMod[cl.Module] = true
			modules = append(modules, cl.Module)
		}
		if !seenName[name] {
			seenName[name] = true
			names = append(names, name)
		}
	}
	if len(valid) == 0 {
		return
	}
	var lines []string
	for _, m := range modules {
		lines = append(lines, "import "+m)
	}
	// The parentheses sit on their own lines, so that a -- comment at the end
	// of the statement cannot cut off ":= @name".
	spans := map[string]span{}
	for _, name := range names {
		cl := c.claims[name]
		lines = append(lines, "#print axioms "+name)
		first := len(lines)
		lines = append(lines, "example : (")
		lines = append(lines, strings.Split(strings.TrimSpace(cl.Statement), "\n")...)
		lines = append(lines, ") := @"+name)
		spans[name] = span{first, len(lines)}
	}
	dir, err := os.MkdirTemp("", "orchestra-lean-*")
	if err != nil {
		for _, i := range valid {
			c.set(i, Refuted, "cannot make the audit directory: "+err.Error())
		}
		return
	}
	defer os.RemoveAll(dir)
	file := filepath.Join(dir, leanAuditFile)
	if err := os.WriteFile(file, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		for _, i := range valid {
			c.set(i, Refuted, "cannot write the audit file: "+err.Error())
		}
		return
	}
	run := c.exec("exec lake env lean " + leanQuote(file))
	c.results[idx[0]].Seconds += run.seconds
	if run.notRun != "" {
		for _, i := range valid {
			c.set(i, NotRun, run.notRun)
		}
		return
	}

	outLines := strings.Split(run.out, "\n")
	var errs []leanErr
	for k, line := range outLines {
		if m := leanErrRe.FindStringSubmatch(line); m != nil {
			n, _ := strconv.Atoi(m[1])
			errs = append(errs, leanErr{line: n, at: k})
		}
	}
	importErr, anyInRange := false, false
	for _, e := range errs {
		if e.line <= len(modules) {
			importErr = true
		}
		for _, sp := range spans {
			if e.line >= sp.first && e.line <= sp.last {
				anyInRange = true
			}
		}
	}
	for _, i := range valid {
		name := strings.TrimPrefix(c.j.Want[i].Obligation, "claim:")
		sp := spans[name]
		var blocks []string
		for _, e := range errs {
			if e.line >= sp.first && e.line <= sp.last {
				blocks = append(blocks, leanBlock(outLines, e.at))
			}
		}
		switch {
		case importErr || (run.code != 0 && !anyInRange):
			c.set(i, Refuted, leanLast(run.out))
		case len(blocks) > 0:
			c.set(i, Refuted, strings.Join(blocks, "\n"))
		default:
			axioms, found := leanReport(run.out, name)
			switch {
			case !found:
				c.set(i, Refuted, "no axiom report for "+name+"\n"+leanLast(run.out))
			default:
				var bad []string
				for _, a := range axioms {
					if !leanAllowedAxioms[a] {
						bad = append(bad, a)
					}
				}
				if len(bad) > 0 {
					c.set(i, Refuted, name+" uses axiom "+strings.Join(bad, ", "))
				} else {
					c.set(i, Proved, "")
				}
			}
		}
	}
}

// leanErr is an error that Lean reported for the audit file: its line and its
// index in the output.
type leanErr struct{ line, at int }

// leanErrRe matches an error at a line of the audit file. Lean prints the path
// it was given, so the match is not anchored at the start of the line.
var leanErrRe = regexp.MustCompile(`OrchestraAudit\.lean:(\d+):\d+: error`)

// leanBlock is the error that starts at lines[at], up to the next error or
// axiom report.
func leanBlock(lines []string, at int) string {
	end := at + 1
	for end < len(lines) && !strings.Contains(lines[end], "OrchestraAudit.lean:") && !leanIsReport(lines[end]) {
		end++
	}
	return strings.TrimRight(strings.Join(lines[at:end], "\n"), "\n ")
}

// leanIsReport reports whether a line starts an axiom report.
func leanIsReport(line string) bool {
	return strings.Contains(line, "' depends on axioms: [") || strings.Contains(line, "' does not depend on any axioms")
}

// leanReport returns the axioms that Lean lists for name, and whether it
// listed the name at all. A list may wrap over lines, so it is read to its ].
func leanReport(out, name string) ([]string, bool) {
	if strings.Contains(out, "'"+name+"' does not depend on any axioms") {
		return nil, true
	}
	head := "'" + name + "' depends on axioms: ["
	i := strings.Index(out, head)
	if i < 0 {
		return nil, false
	}
	rest := out[i+len(head):]
	end := strings.IndexByte(rest, ']')
	if end < 0 {
		return nil, false
	}
	var axioms []string
	for _, a := range strings.Split(strings.Join(strings.Fields(rest[:end]), ""), ",") {
		if a != "" {
			axioms = append(axioms, a)
		}
	}
	return axioms, true
}

// sound checks the project for escape hatches, then replays the declarations
// of every claim's module through the kernel with leanchecker.
func (c *leanCheck) sound(idx []int) {
	words, err := c.forbidden()
	if err != nil {
		for _, i := range idx {
			c.set(i, Refuted, err.Error())
		}
		return
	}
	if len(words) > 0 {
		for _, i := range idx {
			c.set(i, Refuted, strings.Join(words, "; "))
		}
		return
	}
	var modules []string
	seen := map[string]bool{}
	for _, cl := range c.j.Check.Claims {
		if cl.Module != "" && !seen[cl.Module] {
			seen[cl.Module] = true
			modules = append(modules, cl.Module)
		}
	}
	var secs float64
	defer func() { c.results[idx[0]].Seconds = secs }()
	for _, m := range modules {
		run := c.exec("exec lake env leanchecker " + leanQuote(m))
		secs += run.seconds
		if run.notRun != "" {
			for _, i := range idx {
				c.set(i, NotRun, run.notRun)
			}
			return
		}
		if run.code != 0 {
			for _, i := range idx {
				c.set(i, Refuted, "leanchecker "+m+": "+leanLast(run.out))
			}
			return
		}
	}
	for _, i := range idx {
		c.set(i, Holds, "")
	}
}

// forbidden lists every forbidden word in the project's .lean files, outside
// comments and literals, with its file and line. The .lake directory holds
// the dependencies, which are not the project's own code.
func (c *leanCheck) forbidden() ([]string, error) {
	var found []string
	err := filepath.WalkDir(c.src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".lake" {
				return filepath.SkipDir
			}
			return nil
		}
		if filepath.Ext(p) != ".lean" {
			return nil
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(c.j.Tree, p)
		if err != nil {
			return err
		}
		leanWords(leanMask(src), func(w string, line int) {
			if leanForbidden[w] {
				found = append(found, fmt.Sprintf("%s at %s:%d", w, filepath.ToSlash(rel), line))
			}
		})
		return nil
	})
	return found, err
}

// leanRun is one lake command: its output and exit code, or why it gave no
// answer, and how long it took.
type leanRun struct {
	out     string
	code    int
	notRun  string
	seconds float64
}

// exec runs script through sh in the source directory, in a process group of
// its own, which is killed when the context ends. Output goes to a file, not a
// pipe, so that a background child cannot keep Wait from returning.
func (c *leanCheck) exec(script string) (r leanRun) {
	start := time.Now()
	defer func() { r.seconds = time.Since(start).Seconds() }()
	f, err := os.CreateTemp("", "orchestra-lean-*.log")
	if err != nil {
		r.notRun = err.Error()
		return r
	}
	defer os.Remove(f.Name())
	cmd := procx.Shell(c.ctx, script)
	cmd.Dir = c.src
	cmd.Env = c.l.Environ(os.Environ())
	procx.Detach(cmd)
	cmd.Cancel = func() error { return procx.KillGroup(cmd.Process.Pid, true) }
	cmd.WaitDelay = leanWaitDelay
	cmd.Stdout, cmd.Stderr = f, f
	if err := cmd.Start(); err != nil {
		f.Close()
		r.notRun = err.Error()
		return r
	}
	werr := cmd.Wait()
	_ = procx.KillGroup(cmd.Process.Pid, true)
	f.Close()
	out, _ := os.ReadFile(f.Name())
	r.out = string(out)
	switch {
	case c.ctx.Err() != nil:
		r.notRun = "timeout"
	case cmd.ProcessState == nil:
		r.notRun = fmt.Sprint(werr)
	default:
		r.code = cmd.ProcessState.ExitCode()
		// sh exits 127 when lake or lean cannot be found: nothing was answered.
		if r.code == 127 {
			r.notRun = leanLast(r.out)
		}
	}
	return r
}

// leanLast is the last leanNoteLines lines of output.
func leanLast(out string) string {
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) > leanNoteLines {
		lines = lines[len(lines)-leanNoteLines:]
	}
	return strings.Join(lines, "\n")
}

// leanQuote quotes s as one argument for sh.
func leanQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// leanMask returns src with comments, string and char literals, and «» names
// blanked out, newlines kept, so that a word scan sees only code.
func leanMask(src []byte) []byte {
	out := append([]byte(nil), src...)
	n := len(src)
	blank := func(from, to int) {
		for k := from; k < to; k++ {
			if out[k] != '\n' {
				out[k] = ' '
			}
		}
	}
	for i := 0; i < n; {
		c := src[i]
		next := i + 1
		switch {
		case c == '-' && i+1 < n && src[i+1] == '-':
			end := n
			if k := bytes.IndexByte(src[i:], '\n'); k >= 0 {
				end = i + k
			}
			blank(i, end)
			next = end
		case c == '/' && i+1 < n && src[i+1] == '-':
			end := leanBlockEnd(src, i)
			blank(i, end)
			next = end
		case c == '"':
			end := leanStringEnd(src, i)
			blank(i, end)
			next = end
		case c == 'r' && !leanPrevIdent(src, i):
			if end, ok := leanRawEnd(src, i); ok {
				blank(i, end)
				next = end
			}
		case c == '\'' && !leanPrevIdent(src, i):
			if end, ok := leanCharEnd(src, i); ok {
				blank(i, end)
				next = end
			}
		case c == 0xC2 && i+1 < n && src[i+1] == 0xAB:
			// «name»: a quoted name is never a keyword.
			end := n
			if k := bytes.Index(src[i+2:], []byte("»")); k >= 0 {
				end = i + 2 + k + len("»")
			}
			blank(i, end)
			next = end
		}
		i = next
	}
	return out
}

// leanBlockEnd returns the end of the block comment that starts at i. Block
// comments nest, so the first /- and -/ pairs must balance.
func leanBlockEnd(src []byte, i int) int {
	n := len(src)
	depth := 0
	for j := i; j < n; {
		switch {
		case j+1 < n && src[j] == '/' && src[j+1] == '-':
			depth++
			j += 2
		case j+1 < n && src[j] == '-' && src[j+1] == '/':
			depth--
			j += 2
			if depth == 0 {
				return j
			}
		default:
			j++
		}
	}
	return n
}

// leanStringEnd returns the end of the string literal that starts at i. A
// backslash escapes the next byte, and the string may cross lines.
func leanStringEnd(src []byte, i int) int {
	n := len(src)
	for j := i + 1; j < n; j++ {
		switch src[j] {
		case '\\':
			j++
		case '"':
			return j + 1
		}
	}
	return n
}

// leanRawEnd returns the end of the raw string r"..." or r#"..."# that starts
// at i, and whether there is one.
func leanRawEnd(src []byte, i int) (int, bool) {
	n := len(src)
	j := i + 1
	for j < n && src[j] == '#' {
		j++
	}
	if j >= n || src[j] != '"' {
		return 0, false
	}
	hashes := j - i - 1
	for k := j + 1; k < n; k++ {
		if src[k] == '"' && k+1+hashes <= n && bytes.Count(src[k+1:k+1+hashes], []byte("#")) == hashes {
			return k + 1 + hashes, true
		}
	}
	return n, true
}

// leanCharEnd returns the end of the char literal that starts at i, and
// whether there is one. A quote that never closes on its line is not a literal.
func leanCharEnd(src []byte, i int) (int, bool) {
	n := len(src)
	j := i + 1
	if j >= n || src[j] == '\n' {
		return 0, false
	}
	if src[j] == '\\' {
		j += 2
	} else {
		_, w := utf8.DecodeRune(src[j:])
		j += w
	}
	for k := j; k < n && k <= j+12 && src[k] != '\n'; k++ {
		if src[k] == '\'' {
			return k + 1, true
		}
	}
	return 0, false
}

// leanPrevIdent reports whether the byte before i continues an identifier, so
// that a quote or r after it is part of the name, not a literal.
func leanPrevIdent(src []byte, i int) bool {
	if i == 0 {
		return false
	}
	b := src[i-1]
	return b >= 0x80 || b == '_' || b == '\'' || b == '!' || b == '?' ||
		('0' <= b && b <= '9') || ('a' <= b && b <= 'z') || ('A' <= b && b <= 'Z')
}

// leanWords calls fn for each identifier in masked code, with its line.
func leanWords(masked []byte, fn func(word string, line int)) {
	line := 1
	for i := 0; i < len(masked); {
		r, w := utf8.DecodeRune(masked[i:])
		switch {
		case r == '\n':
			line++
			i += w
		case leanIdentRune(r):
			start := i
			for i < len(masked) {
				r2, w2 := utf8.DecodeRune(masked[i:])
				if !leanIdentRune(r2) {
					break
				}
				i += w2
			}
			fn(string(masked[start:i]), line)
		default:
			i += w
		}
	}
}

// leanIdentRune reports whether r can be part of a Lean identifier.
func leanIdentRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '\'' || r == '!' || r == '?'
}
