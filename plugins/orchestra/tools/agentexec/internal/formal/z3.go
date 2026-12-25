package formal

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/procx"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/plan"
)

// z3Version is the Z3 release the adapter pins.
const z3Version = "5.5.0"

// z3KillGrace is how long a killed z3 run may still be read for its output.
const z3KillGrace = 5 * time.Second

// z3Tool is the Z3 SMT solver as a formal tool. A spec check names one SMT-LIB 2
// file. Each claim, broken variant and reach class is a labelled block that ends
// in a (check-sat), and the adapter reads the answers z3 prints for those labels.
type z3Tool struct{}

func init() { Register(z3Tool{}) }

// Info describes z3 to the plan: it establishes solver obligations and makes no runs.
func (z3Tool) Info() plan.ToolInfo {
	return plan.ToolInfo{ID: "z3", Means: []string{"solver"}, Runs: false}
}

// Version returns the pinned Z3 release.
func (z3Tool) Version() string { return z3Version }

// z3PartTable is the download of the solver per platform. Each is the PyPI wheel,
// of which only the solver binary is kept.
var z3PartTable = map[string][]Part{
	"darwin/arm64": {{
		Name: "z3", Kind: "zip",
		Source: "https://files.pythonhosted.org/packages/18/76/018e4426dde0cceb3b88bccd553aed4c5e8bf594e44d8cb37dfaebc39a79/z3_solver-5.5.0.0-py3-none-macosx_13_0_arm64.whl",
		SHA256: "e891d3a0e31f5899d3beed8345b4565787cb59d9e2bb205ec86a776674096e89",
		Bytes:  46997577, Strip: 3, Into: "bin",
		Only: []string{"z3_solver-5.5.0.0.data/data/bin/z3"},
		Exec: []string{"z3"},
	}},
	"darwin/amd64": {{
		Name: "z3", Kind: "zip",
		Source: "https://files.pythonhosted.org/packages/b3/f0/2995c99438e948678e293c97dfecc86680384e51e1d31af1fe6b34dc5d55/z3_solver-5.5.0.0-py3-none-macosx_13_0_x86_64.whl",
		SHA256: "a48f023c77cbd15a9b1a91289e72a4cf186670478a06434e1bc77c98c76b2374",
		Bytes:  50814094, Strip: 3, Into: "bin",
		Only: []string{"z3_solver-5.5.0.0.data/data/bin/z3"},
		Exec: []string{"z3"},
	}},
	"linux/amd64": {{
		Name: "z3", Kind: "zip",
		Source: "https://files.pythonhosted.org/packages/7e/46/fae38234604627a175c91baa0a02bcb4c42786e33102a0f83cd3604e5965/z3_solver-5.5.0.0-py3-none-manylinux_2_27_x86_64.whl",
		SHA256: "fd14a8733748c4e5a6f8aa458ab592753436c97ee0900a17bcfd6f618bc7d060",
		Bytes:  40323314, Strip: 3, Into: "bin",
		Only: []string{"z3_solver-5.5.0.0.data/data/bin/z3"},
		Exec: []string{"z3"},
	}},
	"linux/arm64": {{
		Name: "z3", Kind: "zip",
		Source: "https://files.pythonhosted.org/packages/d0/a2/e73af2bcc8d59f9b6b459e381fb3002d5df83342ceefc26ec24329cd8d90/z3_solver-5.5.0.0-py3-none-manylinux_2_38_aarch64.whl",
		SHA256: "c5b8e9128dc835a341ab603541e8439af2c8643ee90900f77dc37e8edd6442f4",
		Bytes:  33801869, Strip: 3, Into: "bin",
		Only: []string{"z3_solver-5.5.0.0.data/data/bin/z3"},
		Exec: []string{"z3"},
	}},
	"windows/amd64": {{
		Name: "z3", Kind: "zip",
		Source: "https://files.pythonhosted.org/packages/f5/f1/400b4895ed28085025af6b2031216af6430fa04755d5b0d008f8e9b1d5ba/z3_solver-5.5.0.0-py3-none-win_amd64.whl",
		SHA256: "da263914d924fae7893d4c85a6fcecfe5fd114a6db44919d38ed7b7ff7efef5c",
		Bytes:  17710478, Strip: 3, Into: "bin",
		Only: []string{"z3_solver-5.5.0.0.data/data/bin/z3.exe"},
	}},
}

// Parts returns the download of the solver for the platform, or nil where no build exists.
func (z3Tool) Parts(goos, goarch string) []Part {
	return z3PartTable[goos+"/"+goarch]
}

// Locate finds the installed solver. dir is ignored, since the solver lives in its
// own versioned directory. It runs nothing and downloads nothing.
func (z3Tool) Locate(_ string) (Located, error) {
	bin := filepath.Join(Dir("z3", z3Version), "bin")
	if info, err := os.Stat(filepath.Join(bin, z3Exe())); err == nil && info.Mode().IsRegular() {
		return Located{Version: z3Version, Bin: []string{bin}}, nil
	}
	why := "not installed"
	if (z3Tool{}).Parts(runtime.GOOS, runtime.GOARCH) == nil {
		why = "no build for " + runtime.GOOS + "/" + runtime.GOARCH
	}
	return Located{}, &Missing{
		Tool: "z3", Version: z3Version, Why: why,
		Install: "agent-exec tools install z3",
		Bytes:   z3DownloadBytes(),
	}
}

// z3Exe is the name of the solver binary on this platform.
func z3Exe() string {
	if runtime.GOOS == "windows" {
		return "z3.exe"
	}
	return "z3"
}

// z3DownloadBytes is the largest download of the solver over the download platforms.
func z3DownloadBytes() int64 {
	var most int64
	for _, p := range downloadPlatforms {
		var sum int64
		for _, part := range (z3Tool{}).Parts(p.goos, p.goarch) {
			sum += part.Bytes
		}
		most = max(most, sum)
	}
	return most
}

// Check runs the spec check's file for its labelled blocks and, when a soundness
// want asks, once more with the goals removed. It grades every want in order. The
// tree is never written: changed copies go to a temporary directory.
func (z3Tool) Check(ctx context.Context, l Located, j Job) []Result {
	results := make([]Result, len(j.Want))
	for i, w := range j.Want {
		results[i] = Result{
			Check: j.Check.ID, Property: w.Property, Means: w.Means, Obligation: w.Obligation,
			Outcome: NotRun, Extent: Extent{Bound: j.Check.Bound, Classes: map[string]int{}},
		}
	}
	path := filepath.Join(j.Tree, filepath.FromSlash(j.Check.Source))
	raw, err := os.ReadFile(path)
	if err != nil {
		return z3NotRunAll(results, err.Error())
	}
	text := string(raw)
	cmds, err := z3Split(text)
	if err != nil {
		return z3NotRunAll(results, fmt.Sprintf("cannot read %s: %v", j.Check.Source, err))
	}
	labels, err := z3Labels(cmds)
	if err != nil {
		return z3NotRunAll(results, err.Error())
	}
	known := make(map[string]z3Label, len(labels))
	for _, lb := range labels {
		known[lb.text] = lb
	}

	asked := map[string]bool{}
	needPlain, needSound := false, false
	for _, w := range j.Want {
		switch kind, name := z3Kind(w.Obligation); kind {
		case "sound":
			needSound = true
		case "claim", "broken", "reach":
			needPlain = true
			asked[kind+" "+name] = true
		}
	}

	var plain, good z3Reading
	if needPlain {
		out, fail, secs := z3Exec(ctx, l, path, j)
		plain = z3Read(out, fail, secs, known)
	}

	// The models are read in one more run: every sat claim or broken variant that a want asks for.
	models := map[string]string{}
	if needPlain && plain.halt == "" {
		var at []int
		for _, lb := range labels {
			if asked[lb.text] && (lb.kind == "claim" || lb.kind == "broken") && plain.answers[lb.text] == "sat" {
				at = append(at, lb.check)
			}
		}
		if len(at) > 0 {
			file, cleanup, err := z3Scratch(z3WithModels(text, cmds, at))
			if err == nil {
				defer cleanup()
				out, _, _ := z3Exec(ctx, l, file, j)
				if r := z3Read(out, "", 0, known); r.halt == "" {
					models = z3Models(out, known)
				}
			}
		}
	}

	if needSound {
		file, cleanup, err := z3Scratch(z3WithoutGoals(text, cmds))
		if err != nil {
			good.halt = err.Error()
		} else {
			defer cleanup()
			out, fail, secs := z3Exec(ctx, l, file, j)
			good = z3Read(out, fail, secs, known)
		}
	}

	plainIdx, soundIdx := -1, -1
	for i, w := range j.Want {
		r := &results[i]
		kind, name := z3Kind(w.Obligation)
		switch kind {
		case "":
			r.Note = "no such label"
		case "sound":
			if soundIdx < 0 {
				soundIdx = i
			}
			outcome, note := z3Sound(text, cmds, labels, good)
			z3Set(r, outcome, note)
		default:
			if plainIdx < 0 {
				plainIdx = i
			}
			lb, ok := known[kind+" "+name]
			ans, got := plain.answers[lb.text]
			switch {
			case !ok:
				r.Note = "no such label"
			case plain.halt != "":
				r.Note = plain.halt
			case z3Outcome(kind, ans) != "":
				z3Set(r, z3Outcome(kind, ans), "")
				if m, ok := models[lb.text]; ok && ans == "sat" {
					r.Counterexample = m
				}
			case !got && plain.fail != "":
				r.Note = plain.fail
			default:
				r.Note = "the solver gave up"
			}
		}
	}
	if plainIdx >= 0 {
		results[plainIdx].Seconds = plain.seconds
	}
	if soundIdx >= 0 {
		results[soundIdx].Seconds = good.seconds
	}
	return results
}

// z3NotRunAll marks every result not run with the same note.
func z3NotRunAll(results []Result, note string) []Result {
	for i := range results {
		results[i].Outcome = NotRun
		results[i].Note = note
	}
	return results
}

// z3Set records an outcome. Only an answered result has a domain: a result that
// did not run says nothing about the inputs.
func z3Set(r *Result, outcome, note string) {
	r.Outcome = outcome
	r.Note = note
	if outcome != NotRun {
		r.Extent.Domain = "all inputs"
	}
}

// z3Kind splits an obligation such as "claim:a" into its kind and name. "sound"
// is a kind of its own; an obligation of any other kind has the empty kind.
func z3Kind(obligation string) (string, string) {
	if obligation == "sound" {
		return "sound", ""
	}
	kind, name, _ := strings.Cut(obligation, ":")
	switch kind {
	case "claim", "broken", "reach":
		return kind, name
	}
	return "", ""
}

// z3Outcome maps the answer to a label of the given kind to an outcome. It is ""
// for an answer that settles nothing: unknown, timeout, or no answer at all.
func z3Outcome(kind, ans string) string {
	switch {
	case kind == "claim" && ans == "unsat":
		return Proved
	case kind == "claim" && ans == "sat":
		return Refuted
	case kind == "broken" && ans == "sat":
		return Killed
	case kind == "broken" && ans == "unsat":
		return Survived
	case kind == "reach" && ans == "sat":
		return Reached
	case kind == "reach" && ans == "unsat":
		return Unreached
	}
	return ""
}

// z3Sound judges the soundness want over every claim, in file order. Each claim
// must have a goal, and its premises must still be satisfiable once the goals are
// removed. A refutation outranks a claim the solver gave up on, since a refutation
// needs no answer.
func z3Sound(text string, cmds []z3Cmd, labels []z3Label, good z3Reading) (string, string) {
	refuted, gaveUp := "", ""
	for _, lb := range labels {
		if lb.kind != "claim" {
			continue
		}
		switch {
		case !z3GoalBetween(text, cmds, lb.at, lb.check):
			if refuted == "" {
				refuted = "claim " + lb.name + " asserts no goal"
			}
		case good.halt != "":
			if gaveUp == "" {
				gaveUp = good.halt
			}
		default:
			switch good.answers[lb.text] {
			case "unsat":
				if refuted == "" {
					refuted = "the premises of claim " + lb.name + " contradict each other: anything follows from them"
				}
			case "sat":
			default:
				if gaveUp == "" {
					gaveUp = "the solver gave up"
					if good.fail != "" {
						gaveUp = good.fail
					}
				}
			}
		}
	}
	switch {
	case refuted != "":
		return Refuted, refuted
	case gaveUp != "":
		return NotRun, gaveUp
	}
	return Holds, ""
}

// z3GoalBetween reports whether a command holding the goal lies strictly between two commands.
func z3GoalBetween(text string, cmds []z3Cmd, from, to int) bool {
	for k := from + 1; k < to; k++ {
		if z3HasGoal(text[cmds[k].start:cmds[k].end]) {
			return true
		}
	}
	return false
}

// z3Read reads one run: the answer that follows each label line, the first error
// line, and the reason for no answer. An error line makes the whole run unusable,
// since a shifted answer would land on the wrong label.
type z3Reading struct {
	answers map[string]string
	halt    string
	fail    string
	seconds float64
}

// z3Read reads the output of a run that gave the given fail note and took secs.
func z3Read(out, fail string, secs float64, known map[string]z3Label) z3Reading {
	r := z3Reading{answers: map[string]string{}, seconds: secs}
	pending := ""
	for _, line := range strings.Split(out, "\n") {
		t := strings.TrimSpace(line)
		if r.halt == "" && strings.HasPrefix(t, "(error") {
			r.halt = t
		}
		if _, ok := known[t]; ok {
			pending = t
			continue
		}
		if pending != "" && z3IsAnswer(t) {
			r.answers[pending] = t
			pending = ""
		}
	}
	// A run that answered nothing and failed is reported by why it failed.
	if len(r.answers) == 0 {
		r.fail = fail
	}
	return r
}

// z3IsAnswer reports whether a line is an answer z3 gives to a label.
func z3IsAnswer(line string) bool {
	switch line {
	case "sat", "unsat", "unknown", "timeout":
		return true
	}
	return false
}

// z3Models reads the model that z3 prints after each sat answer: the text between
// a label's sat line and the next label line, trimmed. A label with an empty
// model has no entry.
func z3Models(out string, known map[string]z3Label) map[string]string {
	models := map[string]string{}
	waiting, current := "", ""
	var body []string
	flush := func() {
		if current != "" {
			if m := strings.TrimSpace(strings.Join(body, "\n")); m != "" {
				models[current] = m
			}
		}
		current, body = "", nil
	}
	for _, line := range strings.Split(out, "\n") {
		t := strings.TrimSpace(line)
		if _, ok := known[t]; ok {
			flush()
			waiting = t
			continue
		}
		switch {
		case waiting != "" && z3IsAnswer(t):
			if t == "sat" {
				current = waiting
			}
			waiting = ""
		case current != "":
			body = append(body, line)
		}
	}
	flush()
	return models
}

// z3Exec runs the solver on file and returns its output, the reason it gave no
// answer when it did not start or exited non-zero, and the seconds it took. The
// solver runs directly, not through a shell, in its own process group, so that a
// timeout kills all of it.
func z3Exec(ctx context.Context, l Located, file string, j Job) (string, string, float64) {
	if len(l.Bin) == 0 {
		return "", "z3 is not located", 0
	}
	args := []string{"-smt2", "-T:" + strconv.Itoa(z3Seconds(ctx, j.Check.TimeoutSeconds)), file}
	cmd := exec.CommandContext(ctx, filepath.Join(l.Bin[0], z3Exe()), args...)
	cmd.Env = l.Environ(os.Environ())
	procx.Detach(cmd)
	cmd.Cancel = func() error { return procx.KillGroup(cmd.Process.Pid, true) }
	cmd.WaitDelay = z3KillGrace
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	start := time.Now()
	err := cmd.Run()
	secs := time.Since(start).Seconds()
	var fail string
	var exit *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exit):
		fail = fmt.Sprintf("z3 exited %d: %s", exit.ExitCode(), z3Tail(out.String()))
	default:
		fail = err.Error()
	}
	return out.String(), fail, secs
}

// z3Seconds is the solver's time limit: the seconds left before the context's
// deadline, rounded up, or the check's own limit (300 when it has none).
func z3Seconds(ctx context.Context, timeout int) int {
	if deadline, ok := ctx.Deadline(); ok {
		return max(int(math.Ceil(time.Until(deadline).Seconds())), 1)
	}
	if timeout > 0 {
		return timeout
	}
	return 300
}

// z3Tail is the end of a run's output, for a note.
func z3Tail(out string) string {
	t := strings.TrimSpace(out)
	if len(t) > 200 {
		t = t[len(t)-200:]
	}
	return t
}

// z3Scratch writes content to a new temporary file. The returned function removes it.
func z3Scratch(content string) (string, func(), error) {
	dir, err := os.MkdirTemp("", "formal-z3-")
	if err != nil {
		return "", nil, err
	}
	path := filepath.Join(dir, "check.smt2")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		_ = os.RemoveAll(dir)
		return "", nil, err
	}
	return path, func() { _ = os.RemoveAll(dir) }, nil
}

// z3WithModels copies the text with (get-model) after each of the given (check-sat) commands.
// at holds command indexes in file order.
func z3WithModels(text string, cmds []z3Cmd, at []int) string {
	var b strings.Builder
	pos := 0
	for _, i := range at {
		b.WriteString(text[pos:cmds[i].end])
		b.WriteString("\n(get-model)")
		pos = cmds[i].end
	}
	b.WriteString(text[pos:])
	return b.String()
}

// z3WithoutGoals copies the text with every command that holds the goal removed.
// The commands between them are kept, so that a removed goal never takes a neighbour with it.
func z3WithoutGoals(text string, cmds []z3Cmd) string {
	var b strings.Builder
	pos := 0
	for _, c := range cmds {
		if !z3HasGoal(text[c.start:c.end]) {
			continue
		}
		b.WriteString(text[pos:c.start])
		pos = c.end
	}
	b.WriteString(text[pos:])
	return b.String()
}

// z3Cmd is one top-level command of an SMT-LIB file. The offsets are the byte
// range of the command in the file. head is the command's name, or the atom itself
// for a bare atom. label is the label the command echoes, or "".
type z3Cmd struct {
	start, end int
	head       string
	label      string
}

// z3Label is a labelled block: its label text ("claim a"), its kind and name, and
// the indexes of its label command and its (check-sat) in the command list. check
// is -1 until the block has its (check-sat).
type z3Label struct {
	text, kind, name string
	at, check        int
}

var (
	errZ3Unbalanced   = errors.New("unbalanced parentheses")
	errZ3Unterminated = errors.New("unterminated string or symbol")
)

// z3Split splits the file into its top-level commands. Parentheses nest; strings,
// |symbols| and ; comments hide parentheses and semicolons from the split.
func z3Split(text string) ([]z3Cmd, error) {
	var cmds []z3Cmd
	depth, open := 0, 0
	for i := 0; i < len(text); {
		c := text[i]
		switch {
		case c == ';':
			for i < len(text) && text[i] != '\n' {
				i++
			}
		case strings.IndexByte(" \t\r\n", c) >= 0:
			i++
		case c == '(':
			if depth == 0 {
				open = i
			}
			depth++
			i++
		case c == ')':
			if depth == 0 {
				return nil, errZ3Unbalanced
			}
			depth--
			i++
			if depth == 0 {
				cmds = append(cmds, z3NewCmd(text, open, i))
			}
		default:
			end, err := z3TokenEnd(text, i)
			if err != nil {
				return nil, err
			}
			if depth == 0 {
				cmds = append(cmds, z3NewCmd(text, i, end))
			}
			i = end
		}
	}
	if depth != 0 {
		return nil, errZ3Unbalanced
	}
	return cmds, nil
}

// z3TokenEnd returns the end of the string, |symbol| or atom that starts at i.
func z3TokenEnd(text string, i int) (int, error) {
	switch text[i] {
	case '"':
		for j := i + 1; j < len(text); j++ {
			if text[j] == '"' {
				if j+1 < len(text) && text[j+1] == '"' {
					j++
					continue
				}
				return j + 1, nil
			}
		}
		return 0, errZ3Unterminated
	case '|':
		if k := strings.IndexByte(text[i+1:], '|'); k >= 0 {
			return i + 1 + k + 1, nil
		}
		return 0, errZ3Unterminated
	}
	j := i
	for j < len(text) && !z3Delim(text[j]) {
		j++
	}
	return j, nil
}

// z3Delim reports whether a byte ends an atom.
func z3Delim(c byte) bool {
	return strings.IndexByte(" \t\r\n()\";|", c) >= 0
}

// z3NewCmd describes the command at the given byte range.
func z3NewCmd(text string, start, end int) z3Cmd {
	body := text[start:end]
	if body[0] != '(' {
		return z3Cmd{start: start, end: end, head: body}
	}
	return z3Cmd{start: start, end: end, head: z3Head(body), label: z3LabelOf(body)}
}

// z3Head returns the name of a parenthesized command, such as "check-sat".
func z3Head(group string) string {
	inner := strings.TrimLeft(group[1:], " \t\r\n")
	if i := strings.IndexAny(inner, " \t\r\n()"); i >= 0 {
		return inner[:i]
	}
	return inner
}

// z3EchoLabel matches a command that is only an echo of one string.
var z3EchoLabel = regexp.MustCompile(`(?s)^\(\s*echo\s+"((?:[^"]|"")*)"\s*\)$`)

// z3LabelOf returns the label text of an echo that starts a block ("claim a",
// "broken b" or "reach c"), or "" for any other command.
func z3LabelOf(group string) string {
	m := z3EchoLabel.FindStringSubmatch(group)
	if m == nil {
		return ""
	}
	text := strings.ReplaceAll(m[1], `""`, `"`)
	kind, _, _ := strings.Cut(text, " ")
	switch kind {
	case "claim", "broken", "reach":
		return text
	}
	return ""
}

// z3Labels pairs each label with its (check-sat). A label without exactly one
// (check-sat), a label given twice, and a (check-sat) outside a label are errors
// that fail the whole check, since the answers could no longer be matched to labels.
func z3Labels(cmds []z3Cmd) ([]z3Label, error) {
	var labels []z3Label
	seen := map[string]bool{}
	for i, c := range cmds {
		switch {
		case c.label != "":
			if n := len(labels); n > 0 && labels[n-1].check < 0 {
				return nil, fmt.Errorf(`label "%s" has no (check-sat)`, labels[n-1].text)
			}
			if seen[c.label] {
				return nil, fmt.Errorf(`label "%s" appears twice`, c.label)
			}
			seen[c.label] = true
			kind, name, _ := strings.Cut(c.label, " ")
			labels = append(labels, z3Label{text: c.label, kind: kind, name: name, at: i, check: -1})
		case c.head == "check-sat-assuming", c.head == "check-sat" && len(labels) == 0:
			return nil, errors.New("(check-sat) without a label")
		case c.head == "check-sat":
			last := &labels[len(labels)-1]
			if last.check >= 0 {
				return nil, fmt.Errorf(`label "%s" has two (check-sat)`, last.text)
			}
			last.check = i
		}
	}
	if n := len(labels); n > 0 && labels[n-1].check < 0 {
		return nil, fmt.Errorf(`label "%s" has no (check-sat)`, labels[n-1].text)
	}
	return labels, nil
}

// z3HasGoal reports whether a command holds `:named goal`, outside strings,
// |symbols| and comments, with goal as a whole symbol.
func z3HasGoal(command string) bool {
	atoms := z3Atoms(command)
	for i := 0; i+1 < len(atoms); i++ {
		if atoms[i] == ":named" && atoms[i+1] == "goal" {
			return true
		}
	}
	return false
}

// z3Atoms returns the atoms of a command, leaving out strings, |symbols| and comments.
func z3Atoms(command string) []string {
	var atoms []string
	for i := 0; i < len(command); {
		c := command[i]
		switch {
		case c == ';':
			for i < len(command) && command[i] != '\n' {
				i++
			}
		case c == '"' || c == '|':
			end, err := z3TokenEnd(command, i)
			if err != nil {
				return atoms
			}
			i = end
		case strings.IndexByte(" \t\r\n()", c) >= 0:
			i++
		default:
			j := i
			for j < len(command) && !z3Delim(command[j]) {
				j++
			}
			atoms = append(atoms, command[i:j])
			i = j
		}
	}
	return atoms
}
