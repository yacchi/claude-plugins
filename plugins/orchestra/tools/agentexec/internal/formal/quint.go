package formal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/procx"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/plan"
)

// quintVersion is the Quint release this adapter is written against.
const quintVersion = "0.35.1"

// quintBackend is the backend of every call that must download nothing. Only
// `quint verify` runs on TLC, and only its answer is a claim.
const quintBackend = "typescript"

// quintWaitDelay bounds the wait after quint has exited, for a helper that
// still holds the output file open.
const quintWaitDelay = 5 * time.Second

// quintCompleted is the line TLC prints when the whole state space was searched
// without an error.
const quintCompleted = "Model checking completed. No error has been found"

// quintTLCViolation matches the errors TLC prints for a violated claim.
var quintTLCViolation = regexp.MustCompile(`Error: (Invariant .* is violated|Temporal property .* was violated|Temporal properties were violated|Action property .* is violated)`)

// quintRunViolation matches the marker `quint run` prints for a violated invariant.
var quintRunViolation = regexp.MustCompile(`\[violation\]`)

// quintDistinct and quintLeft match the counts TLC prints at the end of a search.
var (
	quintDistinct = regexp.MustCompile(`([0-9][0-9,]*) distinct states found`)
	quintLeft     = regexp.MustCompile(`([0-9][0-9,]*) states left on queue`)
)

// quintTemporalDecl matches a declaration of a temporal property; the name is
// the whole identifier, so that `temporal liveness` does not declare `live`.
var quintTemporalDecl = regexp.MustCompile(`\btemporal\s+([A-Za-z0-9_]+)`)

// quintBlockComment and quintLineComment are removed before the declarations
// are read, so that a commented-out declaration does not count.
var (
	quintBlockComment = regexp.MustCompile(`(?s)/\*.*?\*/`)
	quintLineComment  = regexp.MustCompile(`//[^\n]*`)
)

func init() {
	Register(quintTool{})
}

// quintTool is the Quint adapter: model checking of a Quint source with TLC,
// and random runs for the broken variants and the reach classes.
type quintTool struct{}

// Info returns the ID, the one means, and that Quint generates runs.
func (quintTool) Info() plan.ToolInfo {
	return plan.ToolInfo{ID: "quint", Means: []string{"model-check"}, Runs: true}
}

// Version returns the pinned Quint release.
func (quintTool) Version() string { return quintVersion }

// quintParts is what `tools install` fetches for each platform: the Quint npm
// package, the Temurin Java runtime that TLC needs, and the Apalache jar that
// Quint uses to translate to TLA+. Platforms not listed have no build.
var quintParts = map[string][]Part{
	"darwin/arm64": {
		{Name: "quint", Kind: "npm", Source: "@informalsystems/quint@0.35.1", Bytes: 30000000},
		{Name: "java", Kind: "tgz", Source: "https://github.com/adoptium/temurin21-binaries/releases/download/jdk-21.0.13.1%2B2/OpenJDK21U-jre_aarch64_mac_hotspot_21.0.13.1_2.tar.gz", SHA256: "848feb1906c7de79de4f8391636042193fbd46eff86e26299506c4656f62c260", Bytes: 47946379, Strip: 1, Into: "jre"},
		{Name: "apalache", Kind: "tgz", Source: "https://github.com/apalache-mc/apalache/releases/download/v0.62.4/apalache.tgz", SHA256: "8ac8488422c30d552735bae11b92a2d014d8e02e8608702acc08f9a2d8a9abb2", Bytes: 192038403, Into: "home/apalache-dist-0.62.4"},
	},
	"darwin/amd64": {
		{Name: "quint", Kind: "npm", Source: "@informalsystems/quint@0.35.1", Bytes: 30000000},
		{Name: "java", Kind: "tgz", Source: "https://github.com/adoptium/temurin21-binaries/releases/download/jdk-21.0.13.1%2B2/OpenJDK21U-jre_x64_mac_hotspot_21.0.13.1_2.tar.gz", SHA256: "10cee6ba4cd83fd4613a3f0bb3ef9dddd68c68d5f3ccfcc7e456707c9e1eafe0", Bytes: 41907486, Strip: 1, Into: "jre"},
		{Name: "apalache", Kind: "tgz", Source: "https://github.com/apalache-mc/apalache/releases/download/v0.62.4/apalache.tgz", SHA256: "8ac8488422c30d552735bae11b92a2d014d8e02e8608702acc08f9a2d8a9abb2", Bytes: 192038403, Into: "home/apalache-dist-0.62.4"},
	},
	"linux/amd64": {
		{Name: "quint", Kind: "npm", Source: "@informalsystems/quint@0.35.1", Bytes: 30000000},
		{Name: "java", Kind: "tgz", Source: "https://github.com/adoptium/temurin21-binaries/releases/download/jdk-21.0.13.1%2B2/OpenJDK21U-jre_x64_linux_hotspot_21.0.13.1_2.tar.gz", SHA256: "18f44fab9065217f3ba61d0eef8a7b5f3c3713aa7293001b0d4ac10ede3850f0", Bytes: 52190567, Strip: 1, Into: "jre"},
		{Name: "apalache", Kind: "tgz", Source: "https://github.com/apalache-mc/apalache/releases/download/v0.62.4/apalache.tgz", SHA256: "8ac8488422c30d552735bae11b92a2d014d8e02e8608702acc08f9a2d8a9abb2", Bytes: 192038403, Into: "home/apalache-dist-0.62.4"},
	},
	"linux/arm64": {
		{Name: "quint", Kind: "npm", Source: "@informalsystems/quint@0.35.1", Bytes: 30000000},
		{Name: "java", Kind: "tgz", Source: "https://github.com/adoptium/temurin21-binaries/releases/download/jdk-21.0.13.1%2B2/OpenJDK21U-jre_aarch64_linux_hotspot_21.0.13.1_2.tar.gz", SHA256: "52bc58323d9266538a6361a3cf8365fc1186dd9510d7f33f623681c4aabb7e72", Bytes: 51283573, Strip: 1, Into: "jre"},
		{Name: "apalache", Kind: "tgz", Source: "https://github.com/apalache-mc/apalache/releases/download/v0.62.4/apalache.tgz", SHA256: "8ac8488422c30d552735bae11b92a2d014d8e02e8608702acc08f9a2d8a9abb2", Bytes: 192038403, Into: "home/apalache-dist-0.62.4"},
	},
	"windows/amd64": {
		{Name: "quint", Kind: "npm", Source: "@informalsystems/quint@0.35.1", Bytes: 30000000},
		{Name: "java", Kind: "zip", Source: "https://github.com/adoptium/temurin21-binaries/releases/download/jdk-21.0.13.1%2B2/OpenJDK21U-jre_x64_windows_hotspot_21.0.13.1_2.zip", SHA256: "e15ee1e54a5a3b38027a09cedfa87bc3348d7dd3ce50866dd3d9671d7fffc6c1", Bytes: 49108427, Strip: 1, Into: "jre"},
		{Name: "apalache", Kind: "tgz", Source: "https://github.com/apalache-mc/apalache/releases/download/v0.62.4/apalache.tgz", SHA256: "8ac8488422c30d552735bae11b92a2d014d8e02e8608702acc08f9a2d8a9abb2", Bytes: 192038403, Into: "home/apalache-dist-0.62.4"},
	},
}

// Parts returns the downloads for the platform, or nil when there is no build.
func (quintTool) Parts(goos, goarch string) []Part {
	return quintParts[goos+"/"+goarch]
}

// Locate finds the installed Quint and its Java and Apalache. It runs nothing:
// the check of the files is enough to tell that the tool is not installed, and
// a node on PATH is needed to run the installed one.
func (quintTool) Locate(string) (Located, error) {
	d := Dir("quint", quintVersion)
	quintExe, javaExe := "quint", "java"
	if runtime.GOOS == "windows" {
		quintExe, javaExe = "quint.cmd", "java.exe"
	}
	java := filepath.Join(d, "jre")
	if runtime.GOOS == "darwin" {
		java = filepath.Join(d, "jre", "Contents", "Home")
	}
	bin := filepath.Join(d, "node_modules", ".bin")
	files := []string{
		filepath.Join(bin, quintExe),
		filepath.Join(java, "bin", javaExe),
		filepath.Join(d, "home", "apalache-dist-0.62.4", "apalache", "lib", "apalache.jar"),
	}
	for _, f := range files {
		if _, err := os.Stat(f); err != nil {
			return Located{}, quintMissing("not installed")
		}
	}
	if _, err := exec.LookPath("node"); err != nil {
		return Located{}, quintMissing("no node on PATH")
	}
	return Located{
		Version: quintVersion,
		Bin:     []string{bin, filepath.Join(java, "bin")},
		Env:     []string{"QUINT_HOME=" + filepath.Join(d, "home"), "JAVA_HOME=" + java},
	}, nil
}

// quintMissing is the *Missing for an installation that cannot be used.
func quintMissing(why string) *Missing {
	return &Missing{
		Tool:    "quint",
		Version: quintVersion,
		Why:     why,
		Install: "agent-exec tools install quint",
		Bytes:   quintDownloadBytes(),
	}
}

// quintDownloadBytes is the largest total download over the platforms, which
// is what the user is told before anything is fetched.
func quintDownloadBytes() int64 {
	var most int64
	for _, parts := range quintParts {
		var sum int64
		for _, p := range parts {
			sum += p.Bytes
		}
		most = max(most, sum)
	}
	return most
}

// Check answers each obligation of the spec check, in order. The claims and
// sound come from one exhaustive run; the broken variants and the reach
// classes each get their own random run.
func (q quintTool) Check(ctx context.Context, l Located, j Job) []Result {
	results := make([]Result, len(j.Want))
	src := filepath.Join(j.Tree, filepath.FromSlash(j.Check.Source))
	text, err := os.ReadFile(src)
	if err != nil {
		for i, w := range j.Want {
			results[i] = quintResult(j, w)
			results[i].Note = err.Error()
		}
		return results
	}
	c := &quintCheck{ctx: ctx, q: q, l: l, job: j, src: src, claims: map[string]bool{}}
	temporal := quintTemporal(string(text))
	for _, cl := range j.Check.Claims {
		c.claims[cl.Name] = true
		if temporal[cl.Name] {
			c.temp = append(c.temp, cl.Name)
		} else {
			c.inv = append(c.inv, cl.Name)
		}
	}
	for i, w := range j.Want {
		results[i] = c.answer(w)
	}
	return results
}

// quintCheck is one Check call: the source, its claims, and the exhaustive run
// that answers the claims and sound, which runs at most once.
type quintCheck struct {
	ctx    context.Context
	q      quintTool
	l      Located
	job    Job
	src    string
	claims map[string]bool // every claim of the check
	temp   []string        // the claims the source declares temporal, in claim order
	inv    []string        // the other claims, in claim order
	comb   quintCall
	ran    bool // comb has run
	// charged is set once comb's time has been given to a result.
	charged bool
}

// quintResult is the not-run result of one obligation, before it is answered.
func quintResult(j Job, w plan.Want) Result {
	return Result{
		Check:      j.Check.ID,
		Property:   w.Property,
		Means:      w.Means,
		Obligation: w.Obligation,
		Outcome:    NotRun,
		Extent:     Extent{Classes: map[string]int{}},
	}
}

// answer returns the result of one obligation.
func (c *quintCheck) answer(w plan.Want) Result {
	r := quintResult(c.job, w)
	kind, name, found := strings.Cut(w.Obligation, ":")
	switch {
	case w.Obligation == "sound":
		return c.sound(r)
	case found && kind == "claim":
		return c.claim(r, name)
	case found && kind == "broken":
		return c.broken(r, name)
	case found && kind == "reach":
		return c.reach(r, name)
	}
	r.Note = "quint does not answer " + w.Obligation
	return r
}

// combined returns the answer of the exhaustive run over all claims.
func (c *quintCheck) combined() quintCall {
	if !c.ran {
		c.comb = c.q.verify(c.ctx, c.l, c.src, "", c.temp, c.inv)
		c.ran = true
	}
	return c.comb
}

// charge returns the seconds of the exhaustive run for the first result that
// uses it; the other results it answers take none.
func (c *quintCheck) charge() float64 {
	if c.charged {
		return 0
	}
	c.charged = true
	return c.comb.seconds
}

// extent is the extent of an exhaustive answer.
func (c *quintCheck) extent(size int) Extent {
	return Extent{Domain: "every reachable state", Size: size, Bound: c.job.Check.Bound, Classes: map[string]int{}}
}

// claim answers one claim. When the combined run refutes several claims, the
// claim is checked alone, so that only the claims that fail are named.
func (c *quintCheck) claim(r Result, name string) Result {
	if !c.claims[name] {
		r.Note = "no claim " + name + " in the spec check"
		return r
	}
	comb := c.combined()
	if quintViolated(comb, quintTLCViolation) && len(c.job.Check.Claims) > 1 {
		var temp, inv []string
		if slices.Contains(c.temp, name) {
			temp = []string{name}
		} else {
			inv = []string{name}
		}
		one := c.q.verify(c.ctx, c.l, c.src, "", temp, inv)
		r = c.claimFrom(r, one)
		r.Seconds = one.seconds
		return r
	}
	r = c.claimFrom(r, comb)
	r.Seconds = c.charge()
	return r
}

// claimFrom fills in a claim's result from the run that checked it.
func (c *quintCheck) claimFrom(r Result, call quintCall) Result {
	switch {
	case call.clean():
		n, _ := quintLastInt(call.output, quintDistinct)
		r.Outcome = NoCounterexample
		r.Extent = c.extent(n)
	case quintViolated(call, quintTLCViolation):
		r.Outcome = Refuted
		r.Counterexample = quintTrace(call.output)
	default:
		r.Note = call.note()
	}
	return r
}

// sound holds only when the search finished without an error over at least
// two distinct states and left nothing on the queue. Anything less is refuted,
// so that a check which searched nothing cannot pass.
func (c *quintCheck) sound(r Result) Result {
	comb := c.combined()
	r.Seconds = c.charge()
	violated := quintViolated(comb, quintTLCViolation)
	if !comb.clean() && !violated {
		r.Note = comb.note()
		return r
	}
	var missing []string
	if violated {
		missing = append(missing, "a violation was found")
		r.Counterexample = quintTrace(comb.output)
	}
	if !strings.Contains(comb.output, quintCompleted) {
		missing = append(missing, "the search did not finish without an error")
	}
	if left, ok := quintLastInt(comb.output, quintLeft); !ok {
		missing = append(missing, "no states left on queue count")
	} else if left != 0 {
		missing = append(missing, fmt.Sprintf("%d states left on queue", left))
	}
	n, _ := quintLastInt(comb.output, quintDistinct)
	if n < 2 {
		missing = append(missing, fmt.Sprintf("%d distinct state(s), need 2 or more", n))
	}
	if len(missing) > 0 {
		r.Outcome = Refuted
		r.Note = strings.Join(missing, "; ")
		return r
	}
	r.Outcome = Holds
	r.Extent = c.extent(n)
	return r
}

// broken answers one broken variant. A random run that shows the violation
// kills it. Otherwise the module is checked exhaustively with every claim: a
// violation kills it, a clean search means the claims missed the broken rule.
func (c *quintCheck) broken(r Result, id string) Result {
	if len(c.inv) > 0 {
		dir, err := os.MkdirTemp("", "quint-")
		if err != nil {
			r.Note = err.Error()
			return r
		}
		defer os.RemoveAll(dir)
		args := []string{"run", c.src, "--backend", quintBackend, "--main", id,
			"--max-samples", "20000", "--max-steps", "40", "--seed", "1",
			"--mbt", "--out-itf", "violation.itf.json", "--invariants"}
		args = append(args, c.inv...)
		run := c.q.in(c.ctx, c.l, dir, args...)
		switch {
		case quintViolated(run, quintRunViolation):
			r.Outcome = Killed
			r.Extent = Extent{Domain: "generated runs", Classes: map[string]int{}}
			r.Counterexample = quintITF(dir, run.output)
			r.Seconds = run.seconds
			return r
		case !run.clean():
			r.Note = run.note()
			r.Seconds = run.seconds
			return r
		}
	}
	v := c.q.verify(c.ctx, c.l, c.src, id, c.temp, c.inv)
	r.Seconds = v.seconds
	switch {
	case quintViolated(v, quintTLCViolation):
		r.Outcome = Killed
		r.Counterexample = quintTrace(v.output)
	case v.clean():
		n, _ := quintLastInt(v.output, quintDistinct)
		r.Outcome = Survived
		r.Extent = c.extent(n)
	default:
		r.Note = v.note()
	}
	return r
}

// reach answers one reach class: a random run that holds the class reaches it.
// A random run never makes a claim, so it never passes a claim or sound.
func (c *quintCheck) reach(r Result, class string) Result {
	call := c.q.call(c.ctx, c.l, "run", c.src, "--backend", quintBackend,
		"--max-samples", "20000", "--max-steps", "40", "--seed", "1", "--observation", class)
	r.Seconds = call.seconds
	r.Extent = Extent{Domain: "generated runs", Classes: map[string]int{}}
	switch {
	case call.clean():
		r.Outcome = Reached
	case call.err != nil || call.exit == 127:
		r.Note = call.note()
	default:
		r.Outcome = Unreached
		r.Note = call.note()
	}
	return r
}

// quintCall is one run of quint: what it printed, how it ended, and how long
// it took. A call that did not end by itself has exit -1 and err set.
type quintCall struct {
	output  string
	exit    int
	err     error
	seconds float64
}

// clean reports whether quint ended by itself with status 0.
func (c quintCall) clean() bool { return c.err == nil && c.exit == 0 }

// note says why a call gave no answer: the timeout, the error, or the last
// lines it printed.
func (c quintCall) note() string {
	if errors.Is(c.err, context.DeadlineExceeded) {
		return "timeout"
	}
	if c.err != nil {
		return c.err.Error()
	}
	if t := quintTail(c.output); t != "" {
		return t
	}
	return fmt.Sprintf("exit %d", c.exit)
}

// quintViolated reports whether the call ended with a violation marker.
func quintViolated(c quintCall, marker *regexp.Regexp) bool {
	return c.err == nil && c.exit != 0 && marker.MatchString(c.output)
}

// quintTrace is the output from the first error line on, or the whole output
// when there is no error line.
func quintTrace(out string) string {
	for _, m := range []string{"Error:", "[violation]"} {
		if i := strings.Index(out, m); i >= 0 {
			return out[i:]
		}
	}
	return strings.TrimSpace(out)
}

// quintTail returns the last 40 lines of the output.
func quintTail(out string) string {
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) > 40 {
		lines = lines[len(lines)-40:]
	}
	return strings.Join(lines, "\n")
}

// quintLastInt returns the number in the last match of re, with its commas
// removed, and whether there was a match.
func quintLastInt(out string, re *regexp.Regexp) (int, bool) {
	all := re.FindAllStringSubmatch(out, -1)
	if len(all) == 0 {
		return 0, false
	}
	n, err := strconv.Atoi(strings.ReplaceAll(all[len(all)-1][1], ",", ""))
	return n, err == nil
}

// quintITF returns the actions and the last state of the violation trace that
// the run wrote into dir. When the file cannot be read, it returns the last
// lines of the run's output.
func quintITF(dir, output string) any {
	data, err := os.ReadFile(filepath.Join(dir, "violation.itf.json"))
	if err != nil {
		return quintTail(output)
	}
	var itf struct {
		States []map[string]any `json:"states"`
	}
	if json.Unmarshal(data, &itf) != nil || len(itf.States) == 0 {
		return quintTail(output)
	}
	actions := make([]any, 0, len(itf.States))
	for _, s := range itf.States {
		actions = append(actions, s["mbt::actionTaken"])
	}
	last := map[string]any{}
	for k, v := range itf.States[len(itf.States)-1] {
		if k == "#meta" || strings.HasPrefix(k, "mbt::") {
			continue
		}
		last[k] = v
	}
	return map[string]any{"actions": actions, "state": last}
}

// quintTemporal returns the names the source declares temporal, after its
// comments are removed.
func quintTemporal(src string) map[string]bool {
	src = quintBlockComment.ReplaceAllString(src, " ")
	src = quintLineComment.ReplaceAllString(src, "")
	out := map[string]bool{}
	for _, m := range quintTemporalDecl.FindAllStringSubmatch(src, -1) {
		out[m[1]] = true
	}
	return out
}

// verify runs `quint verify` on src with TLC. mainID names the module to check;
// empty means the module named like the file. temporal and inv are the claims
// to check; an empty list leaves its flag out. Each call gets a port of its own,
// so that two checks, or a server of the user's, never meet.
func (q quintTool) verify(ctx context.Context, l Located, src, mainID string, temporal, inv []string) quintCall {
	port, err := quintFreePort()
	if err != nil {
		return quintCall{exit: -1, err: err}
	}
	args := []string{"verify", src}
	if mainID != "" {
		args = append(args, "--main", mainID)
	}
	args = append(args, "--backend", "tlc", "--verbosity", "3", "--server-endpoint", "localhost:"+strconv.Itoa(port))
	if len(temporal) > 0 {
		args = append(args, "--temporal", strings.Join(temporal, ","))
	}
	if len(inv) > 0 {
		args = append(args, "--invariants")
		args = append(args, inv...)
	}
	return q.call(ctx, l, args...)
}

// call runs quint in a new empty directory, which is removed afterwards.
func (q quintTool) call(ctx context.Context, l Located, args ...string) quintCall {
	dir, err := os.MkdirTemp("", "quint-")
	if err != nil {
		return quintCall{exit: -1, err: err}
	}
	defer os.RemoveAll(dir)
	return q.in(ctx, l, dir, args...)
}

// in runs quint in dir and times it.
func (q quintTool) in(ctx context.Context, l Located, dir string, args ...string) quintCall {
	start := time.Now()
	out, exit, err := q.run(ctx, l, dir, args...)
	return quintCall{output: out, exit: exit, err: err, seconds: time.Since(start).Seconds()}
}

// run executes `quint <args...>` in dir, with dir as its TMPDIR, and returns
// what it printed and its exit status. The error is set only when quint did not
// end by itself: it could not start, was signalled, or ctx ended.
func (q quintTool) run(ctx context.Context, l Located, dir string, args ...string) (output string, exit int, err error) {
	out, err := os.CreateTemp("", "quint-out-")
	if err != nil {
		return "", -1, err
	}
	defer os.Remove(out.Name())
	defer out.Close()

	script := "exec quint"
	for _, a := range args {
		script += " " + quintQuote(a)
	}
	cmd := procx.Shell(ctx, script)
	cmd.Env = quintEnv(l.Environ(os.Environ()), dir)
	cmd.Dir = dir
	cmd.Stdout, cmd.Stderr = out, out
	procx.Detach(cmd)
	cmd.Cancel = func() error { return procx.KillGroup(cmd.Process.Pid, true) }
	cmd.WaitDelay = quintWaitDelay
	if err := cmd.Start(); err != nil {
		return "", -1, err
	}
	waitErr := cmd.Wait()
	// quint starts a helper server that can outlive it; the group goes whether
	// or not quint ended, so that nothing of the call survives it.
	_ = procx.KillGroup(cmd.Process.Pid, true)

	text, _ := os.ReadFile(out.Name())
	output = string(text)
	if ps := cmd.ProcessState; ps != nil && ps.Exited() {
		return output, ps.ExitCode(), nil
	}
	if ctx.Err() != nil {
		return output, -1, ctx.Err()
	}
	if waitErr == nil {
		waitErr = errors.New("quint did not end by itself")
	}
	return output, -1, waitErr
}

// quintQuote quotes one argument for /bin/sh.
func quintQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// quintEnv returns env with TMPDIR set to dir in place of any other value.
func quintEnv(env []string, dir string) []string {
	out := make([]string, 0, len(env)+1)
	for _, e := range env {
		if !sameKey(envKey(e), "TMPDIR") {
			out = append(out, e)
		}
	}
	return append(out, "TMPDIR="+dir)
}

// quintFreePort returns a local TCP port that is free at the time of the call.
func quintFreePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port, nil
}
