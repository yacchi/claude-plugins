package stall

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/fsutil"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/transcript"
)

const (
	statusLines = 40
	gitTimeout  = 10 * time.Second
	ghTimeout   = 15 * time.Second
	// ProbeBudget bounds all the disk probes of one check, every handoff
	// together: the hooks module gives the whole check 60 seconds, and a check
	// cut there prints nothing, so the stall it found would never be told.
	ProbeBudget = 30 * time.Second
)

// Runner runs one command in dir and returns its trimmed stdout, or an
// error. Tests replace it.
type Runner func(dir string, timeout time.Duration, name string, args ...string) (string, error)

// ExecRunner runs the command for real, killed at the timeout.
func ExecRunner(dir string, timeout time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Stdin = nil
	// a grandchild holding the pipe open must not outlive the timeout
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	switch {
	case err != nil && ctx.Err() != nil:
		// killed at its timeout: what it would have said is unknown
		err = errProbeTimeout
	case errors.Is(err, exec.ErrWaitDelay):
		// it answered and exited 0; only a child it left holds the pipe
		err = nil
	}
	return strings.TrimRight(string(out), "\n"), err
}

// DiskState is what the stalled agent left on disk where it last worked.
type DiskState struct {
	Cwd      string
	Repo     string // the work tree root, "" outside git
	Branch   string
	Status   string // git status --short, cut
	Upstream string // the upstream branch, "" when none
	Ahead    string // commits not pushed / behind, as "ahead N, behind M"
	PR       string // gh pr view, one line; "" when none or gh is unavailable
	Cut      bool   // a probe timed out, or the check's probe budget ran out, before every probe answered
	// Which facts are unknown for that reason: shown as unknown, not as none.
	BranchUnknown, StatusUnknown, UpstreamUnknown, AheadUnknown, PRUnknown bool
}

// ReadDiskState collects the git facts of cwd. Every probe is best effort;
// one that timed out, or was skipped or cut by the check's probe budget,
// marks the state Cut, so the handoff says unknown rather than absent.
func ReadDiskState(cwd string, run Runner) DiskState {
	return readDiskState(cwd, run, nil)
}

// toplevel is a `git rev-parse --show-toplevel` already run in a directory.
type toplevel struct {
	root    string
	ok, cut bool
}

func probeToplevel(dir string, run Runner) toplevel {
	out, err := run(dir, gitTimeout, "git", "rev-parse", "--show-toplevel")
	return toplevel{root: out, ok: err == nil, cut: errors.Is(err, errProbeBudget) || errors.Is(err, errProbeTimeout)}
}

// readDiskState is ReadDiskState reusing top when the caller already asked
// for the work tree root (nil: ask here).
func readDiskState(cwd string, run Runner, top *toplevel) DiskState {
	d := DiskState{Cwd: cwd}
	if cwd == "" {
		return d
	}
	if fi, err := os.Stat(cwd); err != nil || !fi.IsDir() {
		return d
	}
	// cut reports whether a failed probe was cut short rather than answered
	probe := func(timeout time.Duration, name string, args ...string) (out string, ok, cut bool) {
		out, err := run(cwd, timeout, name, args...)
		cut = errors.Is(err, errProbeBudget) || errors.Is(err, errProbeTimeout)
		if cut {
			d.Cut = true
		}
		return out, err == nil, cut
	}
	if top == nil {
		t := probeToplevel(cwd, run)
		top = &t
	}
	if top.cut {
		d.Cut = true
	}
	root := top.root
	if !top.ok || root == "" {
		return d
	}
	d.Repo = root
	b, ok, cut := probe(gitTimeout, "git", "branch", "--show-current")
	if ok {
		d.Branch = b
	}
	d.BranchUnknown = cut
	st, ok, cut := probe(gitTimeout, "git", "status", "--short")
	if ok {
		d.Status = cutLines(st, statusLines)
	}
	d.StatusUnknown = cut
	up, ok, cut := probe(gitTimeout, "git", "rev-parse", "--abbrev-ref", "--symbolic-full-name", "@{u}")
	d.UpstreamUnknown = cut
	if ok && up != "" {
		d.Upstream = up
		counts, ok, cut := probe(gitTimeout, "git", "rev-list", "--left-right", "--count", "@{u}...HEAD")
		if ok {
			if f := strings.Fields(counts); len(f) == 2 {
				d.Ahead = fmt.Sprintf("ahead %s, behind %s", f[1], f[0])
			}
		}
		d.AheadUnknown = cut
	}
	// with the branch unknown, so is its pull request
	d.PRUnknown = d.BranchUnknown
	if d.Branch != "" {
		pr, ok, cut := probe(ghTimeout, "gh", "pr", "view", "--json", "number,url,state,baseRefName,isDraft",
			"--template", "#{{.number}} {{.state}}{{if .isDraft}} (draft){{end}} base {{.baseRefName}} {{.url}}")
		if ok {
			d.PR = strings.TrimSpace(pr)
		}
		d.PRUnknown = cut
	}
	return d
}

func cutLines(s string, n int) string {
	lines := strings.Split(strings.Trim(s, "\n"), "\n")
	if len(lines) <= n {
		return strings.Join(lines, "\n")
	}
	return strings.Join(lines[:n], "\n") + fmt.Sprintf("\n… (%d more lines)", len(lines)-n)
}

func orNone(s string) string {
	if strings.TrimSpace(s) == "" {
		return "(none)"
	}
	return s
}

// RenderHandoff is the stall handoff's markdown.
func RenderHandoff(e Entry, f Facts, h transcript.Handoff, trees []DiskState, at time.Time) string {
	head := []string{
		fmt.Sprintf("# Stall handoff: %s %s", e.Type, e.Agent),
		fmt.Sprintf("Written %s by orchestra's stall watch: this agent stopped making progress. Start a fresh agent with this file instead of resuming the stalled one: read it, check the disk state below (it is what is real; the agent's own words may be stale), then continue from the goal.", at.UTC().Format(time.RFC3339)),
	}
	stallLines := []string{
		"## Stall",
		fmt.Sprintf("- description: %s", orNone(e.Description)),
		fmt.Sprintf("- started: %s", e.StartedAt.UTC().Format(time.RFC3339)),
		fmt.Sprintf("- last transcript activity (agent and %d descendants): %s, %d min before this file", f.Descendants, f.LastActivity.UTC().Format(time.RFC3339), int(at.Sub(f.LastActivity).Minutes())),
		fmt.Sprintf("- status: %s", f.Status),
	}
	if f.AwakeAt != nil {
		stallLines = append(stallLines, fmt.Sprintf("- the session was suspended (sleep or Ctrl-Z) until %s; the limit counted only the time since", f.AwakeAt.UTC().Format(time.RFC3339)))
	}
	if f.HandedBack {
		stallLines = append(stallLines, fmt.Sprintf("- it has handed back, but these descendants are still alive and silent: %s", strings.Join(f.Live, ", ")))
	} else if f.Waiting {
		stallLines = append(stallLines, "- it ended its turn waiting on its own background work (a command or agent it started) and never reported a result; that work may be hung (a hook, a prompt, a lock)")
	}
	if e.Replaces != "" {
		stallLines = append(stallLines, fmt.Sprintf("- it was itself the replacement of %s (handoff %d)", e.Replaces, e.Attempt))
	}
	disk := []string{"## Disk state"}
	for i, d := range trees {
		if i > 0 {
			disk = append(disk, "")
		}
		disk = append(disk, renderTree(d)...)
	}
	if len(trees) == 0 {
		disk = append(disk, "- no working directory or work tree is known")
	}
	blocks := append(head, strings.Join(stallLines, "\n"), strings.Join(disk, "\n"))
	blocks = append(blocks, transcript.HandoffSections(h)...)
	return strings.Join(blocks, "\n\n") + "\n"
}

func renderTree(d DiskState) []string {
	if d.Repo == "" && d.Cut {
		return []string{fmt.Sprintf("- directory: %s (not probed: the disk probe timed out; read its git state yourself)", orNone(d.Cwd))}
	}
	if d.Repo == "" {
		return []string{fmt.Sprintf("- directory: %s (not a git work tree)", orNone(d.Cwd))}
	}
	const unknown = "unknown (the probe timed out; read it yourself)"
	or := func(isUnknown bool, s string) string {
		if isUnknown {
			return unknown
		}
		return orNone(s)
	}
	out := []string{
		fmt.Sprintf("- work tree: %s", d.Repo),
		fmt.Sprintf("- branch: %s", or(d.BranchUnknown, d.Branch)),
	}
	switch {
	case d.UpstreamUnknown:
		out = append(out, "- upstream: "+unknown)
	case d.Upstream == "":
		out = append(out, "- upstream: none (not pushed)")
	default:
		out = append(out, fmt.Sprintf("- upstream: %s (%s)", d.Upstream, or(d.AheadUnknown, d.Ahead)))
	}
	out = append(out, fmt.Sprintf("- pull request: %s", or(d.PRUnknown, d.PR)))
	if d.StatusUnknown {
		return append(out, "- git status --short: "+unknown)
	}
	return append(out, "- git status --short:\n```\n"+orNone(d.Status)+"\n```")
}

// maxTrees caps how many work trees one handoff probes.
const maxTrees = 4

// Trees are the work trees the agent touched: its working directory's first,
// then the trees of the files it changed, in first-changed order. A worker
// that makes its own worktrees and runs each command there keeps the
// session's directory, so the changed files are what finds its trees.
func Trees(cwd string, changed []string, run Runner) []DiskState {
	var out []DiskState
	seen := map[string]bool{}
	var hung []string // directories whose root probe timed out
	add := func(dir string) {
		if len(out) >= maxTrees || dir == "" || seen[dir] {
			return
		}
		seen[dir] = true
		// below a directory where git hung, git hangs too: one timeout is enough
		for _, h := range hung {
			if strings.HasPrefix(dir, h+string(filepath.Separator)) {
				return
			}
		}
		// The root is read first, once, and reused: a tree already read is not
		// probed again, as its full probe (gh included) would spend the budget
		// the other stalled agents' handoffs share.
		var top *toplevel
		if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
			t := probeToplevel(dir, run)
			if t.ok && seen["repo:"+t.root] {
				return
			}
			if t.cut {
				hung = append(hung, dir)
			}
			top = &t
		}
		d := readDiskState(dir, run, top)
		if d.Repo != "" {
			if seen["repo:"+d.Repo] {
				return
			}
			seen["repo:"+d.Repo] = true
		}
		out = append(out, d)
	}
	add(cwd)
	for _, f := range changed {
		dir := filepath.Dir(f)
		// the nearest existing ancestor: a changed file may be gone
		for dir != "" && dir != "/" && dir != "." {
			if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
				break
			}
			dir = filepath.Dir(dir)
		}
		if dir == "/" || dir == "." {
			continue
		}
		add(dir)
	}
	return out
}

// errProbeBudget is a probe skipped or cut because the check's budget is
// spent; errProbeTimeout is one killed at its own timeout. Either way the
// handoff says unknown, not absent: a stalled agent's git or gh is often
// the very thing that hangs.
var (
	errProbeBudget  = errors.New("the check's probe budget is spent")
	errProbeTimeout = errors.New("the probe timed out")
)

// bounded cuts every probe of run at deadline, and skips those that would
// start after it: the handoffs written then carry what the transcript says
// and as much of the disk state as was read in time.
func bounded(run Runner, deadline time.Time) Runner {
	return func(dir string, timeout time.Duration, name string, args ...string) (string, error) {
		left := time.Until(deadline)
		if left <= 0 {
			return "", errProbeBudget
		}
		out, err := run(dir, min(timeout, left), name, args...)
		if err != nil && !time.Now().Before(deadline) {
			return out, errProbeBudget
		}
		return out, err
	}
}

// FileHandoffWriter writes stall handoffs for a session from its subagent
// transcripts, probing the disk with run until deadline (all handoffs of one
// check share it).
func FileHandoffWriter(session, subagentsDir string, run Runner, now, deadline time.Time) func(Entry, Facts) string {
	run = bounded(run, deadline)
	return func(e Entry, f Facts) string {
		h := transcript.Handoff{}
		cwd := ""
		if subagentsDir != "" {
			path := filepath.Join(subagentsDir, "agent-"+e.Agent+".jsonl")
			if got, ok := transcript.ReadHandoff(path); ok {
				h = got
			}
			cwd = transcript.LastCwd(path)
		}
		if f.Cwd != "" {
			cwd = f.Cwd
		}
		file := HandoffPath(session, e.Agent)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			return ""
		}
		text := RenderHandoff(e, f, h, Trees(cwd, h.Changed, run), now)
		if err := fsutil.AtomicWriteFile(file, []byte(text), 0o644); err != nil {
			return ""
		}
		return file
	}
}
