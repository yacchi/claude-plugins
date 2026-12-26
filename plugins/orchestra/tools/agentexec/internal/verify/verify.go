// Package verify runs and judges spec checks. This file is the command part of
// a check: it runs the check's command with the verify variables set, reads the
// records the command wrote, and turns them into formal.Result values. Whether
// a pass checked anything is decided here, from the exit status and the records,
// so that a command which exits 0 without checking cannot pass.
package verify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/formal"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/fsutil"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/procx"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/plan"
)

// MinReach is how many times a reach class must be counted in the reference
// run before the check has looked at that class at all.
const MinReach = 5

// Record is one line a check's command appends to ORCHESTRA_VERIFY_OUT.
type Record struct {
	Property       string         `json:"property"`
	Outcome        string         `json:"outcome"`
	Cases          int            `json:"cases"`
	Classes        map[string]int `json:"classes"`
	Counterexample any            `json:"counterexample"`
	Note           string         `json:"note"`
}

// AppendRecord appends r as one JSON line to the file at path. An empty path
// means the check was not run with a record file, so nothing is written.
func AppendRecord(path string, r Record) error {
	if path == "" {
		return nil
	}
	// A nil map would be written as null; the reader expects an object.
	if r.Classes == nil {
		r.Classes = map[string]int{}
	}
	return fsutil.AppendJSONLine(path, r, 0o644)
}

// commandRun is what one run of a check's command left behind.
type commandRun struct {
	Exit     int
	TimedOut bool
	// Tail is the last 40 lines of stdout and stderr together.
	Tail    string
	Records []Record
	// Bad counts the non-blank lines of the record file that are no record.
	Bad int
	// Err is set when the command, or its temporary directory, could not be
	// created or started.
	Err error
}

const (
	// defaultTimeout applies to a check whose TimeoutSeconds is not positive.
	defaultTimeout = 300 * time.Second
	// waitDelay bounds how long output is still collected after the command has
	// exited; a background child that keeps the output open must not hang the run.
	waitDelay = 5 * time.Second
	// tailLines is how many lines of output a run keeps.
	tailLines = 40
	// excerptLines caps the counterexample text of each result in an Excerpt.
	excerptLines = 40
)

// timeoutSeconds is the effective timeout of a check in whole seconds.
func timeoutSeconds(c plan.SpecCheck) int {
	if c.TimeoutSeconds <= 0 {
		return int(defaultTimeout / time.Second)
	}
	return c.TimeoutSeconds
}

// runCommand runs the command of c in its directory under tree, with env as
// the base environment (os.Environ when nil) and the three verify variables
// added. The command is killed as a process group when it times out, and its
// group is killed again after it exits so that no background child survives.
// Nothing in tree is reset or cleaned.
func runCommand(tree string, c plan.SpecCheck, env []string, phase, variant string) commandRun {
	dir, err := os.MkdirTemp("", "orchestra-verify-")
	if err != nil {
		return commandRun{Err: err}
	}
	defer os.RemoveAll(dir)
	out, err := filepath.Abs(filepath.Join(dir, "records.jsonl"))
	if err != nil {
		return commandRun{Err: err}
	}
	if env == nil {
		env = os.Environ()
	}
	env = append(append([]string(nil), env...),
		"ORCHESTRA_VERIFY="+phase,
		"ORCHESTRA_VERIFY_VARIANT="+variant,
		"ORCHESTRA_VERIFY_OUT="+out,
	)

	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeoutSeconds(c))*time.Second)
	defer cancel()
	cmd := procx.Shell(ctx, c.Run)
	cmd.Dir = filepath.Join(tree, c.Cwd)
	cmd.Env = env
	procx.Detach(cmd)
	cmd.Cancel = func() error { return procx.KillGroup(cmd.Process.Pid, true) }
	cmd.WaitDelay = waitDelay
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf

	if err := cmd.Start(); err != nil {
		return commandRun{Err: err}
	}
	werr := cmd.Wait()
	_ = procx.KillGroup(cmd.Process.Pid, true)

	run := commandRun{Tail: tail(buf.String())}
	if cmd.ProcessState == nil {
		// Wait failed before the process could be observed to exit.
		run.Err = werr
	} else {
		run.Exit = cmd.ProcessState.ExitCode()
	}
	run.TimedOut = ctx.Err() == context.DeadlineExceeded
	run.Records, run.Bad = readRecords(out)
	return run
}

// tail returns the last tailLines lines of out, without a trailing newline.
func tail(out string) string {
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) > tailLines {
		lines = lines[len(lines)-tailLines:]
	}
	return strings.Join(lines, "\n")
}

// readRecords parses the record file. A missing file holds no records. A line
// is a record only when it is a JSON object with a property and an outcome of
// no-counterexample or refuted; every other non-blank line counts as bad.
func readRecords(path string) ([]Record, int) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, 0
	}
	var records []Record
	bad := 0
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var r Record
		if err := json.Unmarshal([]byte(line), &r); err != nil || r.Property == "" ||
			(r.Outcome != formal.NoCounterexample && r.Outcome != formal.Refuted) {
			bad++
			continue
		}
		records = append(records, r)
	}
	return records, bad
}

// judgeCommand turns the run of one command into one result per want, in the
// order of want. seconds is the time the run took; it goes on the first result.
func judgeCommand(want []plan.Want, c plan.SpecCheck, r commandRun, seconds float64) []formal.Result {
	known := knownProperties(want)
	results := make([]formal.Result, 0, len(want))
	for _, w := range want {
		results = append(results, judgeWant(w, c, r, known))
	}
	if len(results) > 0 {
		results[0].Seconds = seconds
	}
	if r.Bad > 0 {
		note := fmt.Sprintf("lines of ORCHESTRA_VERIFY_OUT that are no record: %d", r.Bad)
		for i := range results {
			results[i].Note = joinNote(results[i].Note, note)
		}
	}
	return results
}

// judgeWant judges the run against one want.
func judgeWant(w plan.Want, c plan.SpecCheck, r commandRun, known map[string]bool) formal.Result {
	res := formal.Result{
		Check:      c.ID,
		Property:   w.Property,
		Means:      w.Means,
		Obligation: w.Obligation,
		Extent:     formal.Extent{Domain: domainOf(w.Means), Bound: c.Bound, Classes: map[string]int{}},
	}
	switch {
	case r.Err != nil || r.TimedOut || r.Exit == 127:
		res.Outcome = formal.NotRun
		res.Note = notRunNote(r, c)
	case strings.HasPrefix(w.Obligation, "broken:"):
		judgeBroken(&res, r, known)
	case strings.HasPrefix(w.Obligation, "reach:"):
		judgeReach(&res, w, r, known)
	case w.Obligation == "implementation" && isExistingSuite(w.Means):
		judgeExisting(&res, r)
	default:
		judgeRecords(&res, w, r)
	}
	return res
}

// domainOf names what a means looks at. The domain is part of the result, so a
// reader can tell a suite that ran from cases that were generated.
func domainOf(means string) string {
	switch means {
	case "types", "static", "tests":
		return "existing suite"
	case "replay":
		return "generated runs"
	}
	return "generated cases"
}

// isExistingSuite reports whether a means is established by the existing test
// suite and not by generated cases.
func isExistingSuite(means string) bool {
	return domainOf(means) == "existing suite"
}

// knownProperties is the set of properties the wants name. Records of any other
// property are ignored when the set is not empty.
func knownProperties(want []plan.Want) map[string]bool {
	known := map[string]bool{}
	for _, w := range want {
		if w.Property != "" {
			known[w.Property] = true
		}
	}
	return known
}

// knownRecords keeps the records of a known property. With no known property
// (a lone broken want) every record counts.
func knownRecords(records []Record, known map[string]bool) []Record {
	if len(known) == 0 {
		return records
	}
	var out []Record
	for _, r := range records {
		if known[r.Property] {
			out = append(out, r)
		}
	}
	return out
}

// propertyRecords keeps the records of one property.
func propertyRecords(records []Record, property string) []Record {
	var out []Record
	for _, r := range records {
		if r.Property == property {
			out = append(out, r)
		}
	}
	return out
}

// notRunNote says why a run could not be judged. The three cases are checked in
// this order by judgeWant.
func notRunNote(r commandRun, c plan.SpecCheck) string {
	switch {
	case r.Err != nil:
		return "did not start: " + r.Err.Error()
	case r.TimedOut:
		return fmt.Sprintf("timed out after %d seconds", timeoutSeconds(c))
	}
	if last := lastLine(r.Tail); last != "" {
		return "command not found (exit 127): " + last
	}
	return "command not found (exit 127)"
}

// lastLine returns the last non-empty line of s.
func lastLine(s string) string {
	lines := strings.Split(s, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.TrimSpace(lines[i]) != "" {
			return lines[i]
		}
	}
	return ""
}

// judgeExisting judges an implementation obligation of types, static or tests:
// the existing suite holds when the command exits 0.
func judgeExisting(res *formal.Result, r commandRun) {
	if r.Exit == 0 {
		res.Outcome = formal.Holds
		return
	}
	res.Outcome = formal.Refuted
	res.Note = fmt.Sprintf("the command exited %d", r.Exit)
	res.Counterexample = tailValue(r.Tail)
}

// judgeRecords judges a reference obligation, or an implementation obligation
// of a means that generates cases. It passes only when the command exits 0, no
// record of the property is refuted, and one record has at least one case.
func judgeRecords(res *formal.Result, w plan.Want, r commandRun) {
	recs := propertyRecords(r.Records, w.Property)
	res.Extent.Size, res.Extent.Classes = sumRecords(recs)

	var refuted *Record
	checked := false
	for i := range recs {
		switch recs[i].Outcome {
		case formal.Refuted:
			if refuted == nil {
				refuted = &recs[i]
			}
		case formal.NoCounterexample:
			if recs[i].Cases >= 1 {
				checked = true
			}
		}
	}
	if r.Exit == 0 && refuted == nil && checked {
		res.Outcome = formal.NoCounterexample
		res.Note = joinNotes(recs)
		return
	}

	res.Outcome = formal.Refuted
	switch {
	case refuted != nil && refuted.Note != "":
		res.Note = refuted.Note
	case r.Exit != 0:
		res.Note = fmt.Sprintf("the command exited %d", r.Exit)
	case refuted != nil:
		res.Note = "the run refuted " + w.Property + " without a note"
	default:
		res.Note = "no record with at least one case for " + w.Property
	}
	if refuted != nil {
		res.Counterexample = refuted.Counterexample
	} else {
		res.Counterexample = tailValue(r.Tail)
	}
}

// judgeBroken judges a deliberately wrong variant. It is killed only when the
// command fails and reports a counterexample; any other run lets the wrong
// variant through, and the check has not caught the mistake it was built for.
func judgeBroken(res *formal.Result, r commandRun, known map[string]bool) {
	recs := knownRecords(r.Records, known)
	for _, rec := range recs {
		res.Extent.Size += rec.Cases
	}
	var counterexample *Record
	for i := range recs {
		if recs[i].Outcome == formal.Refuted && recs[i].Counterexample != nil {
			counterexample = &recs[i]
			break
		}
	}
	if r.Exit != 0 && counterexample != nil {
		res.Outcome = formal.Killed
		res.Counterexample = counterexample.Counterexample
		return
	}

	res.Outcome = formal.Survived
	switch {
	case r.Exit == 0 && counterexample != nil:
		res.Note = "the run reported a counterexample but exited 0"
	case r.Exit == 0:
		res.Note = "the check passed with the wrong variant"
	default:
		res.Note = "the run failed without a counterexample"
		res.Counterexample = tailValue(r.Tail)
	}
}

// judgeReach judges whether the reference run counted a class often enough. The
// exit status does not matter: the class was counted or it was not.
func judgeReach(res *formal.Result, w plan.Want, r commandRun, known map[string]bool) {
	class := strings.TrimPrefix(w.Obligation, "reach:")
	n := 0
	for _, rec := range knownRecords(r.Records, known) {
		n += rec.Classes[class]
	}
	res.Extent.Size = n
	res.Extent.Classes = map[string]int{class: n}
	if n >= MinReach {
		res.Outcome = formal.Reached
		return
	}
	res.Outcome = formal.Unreached
	res.Note = fmt.Sprintf("counted %d times, %d are needed", n, MinReach)
}

// sumRecords adds up the cases and the class counts of records. The class map is
// never nil.
func sumRecords(recs []Record) (int, map[string]int) {
	size := 0
	classes := map[string]int{}
	for _, rec := range recs {
		size += rec.Cases
		for k, v := range rec.Classes {
			classes[k] += v
		}
	}
	return size, classes
}

// joinNotes joins the non-empty notes of records with "; ".
func joinNotes(recs []Record) string {
	var notes []string
	for _, rec := range recs {
		if rec.Note != "" {
			notes = append(notes, rec.Note)
		}
	}
	return strings.Join(notes, "; ")
}

// joinNote appends b to a, separated by "; ", when a is not empty.
func joinNote(a, b string) string {
	if a == "" {
		return b
	}
	return a + "; " + b
}

// tailValue is the output tail as a counterexample, or nil when there is none.
func tailValue(tail string) any {
	if tail == "" {
		return nil
	}
	return tail
}

// Line renders one result as one line for a person. A result with no property
// is named by its check.
func Line(r formal.Result) string {
	name := r.Property
	if name == "" {
		name = r.Check
	}
	s := name + " " + r.Means + " " + r.Obligation + ": " + phrase(r)
	if r.Extent.Bound != "" {
		s += ", bound: " + r.Extent.Bound
	}
	if !r.Passed() && r.Note != "" {
		s += ": " + r.Note
	}
	return s
}

// phrase says what a result established, in words that differ for each outcome.
func phrase(r formal.Result) string {
	d := r.Extent.Domain
	switch r.Outcome {
	case formal.Proved:
		return "proved for " + d
	case formal.NoCounterexample:
		if d == "generated cases" || d == "generated runs" {
			return fmt.Sprintf("no counterexample in %d %s", r.Extent.Size, d)
		}
		if r.Extent.Size == 0 {
			return "no counterexample in " + d
		}
		return fmt.Sprintf("no counterexample in %s (%d)", d, r.Extent.Size)
	case formal.Holds:
		switch {
		case d == "":
			return "holds"
		case r.Extent.Size == 0:
			return "holds (" + d + ")"
		}
		return fmt.Sprintf("holds (%d %s)", r.Extent.Size, d)
	case formal.NotRun:
		return "not run"
	}
	return r.Outcome
}

// Excerpt renders the results that did not pass: each one's line, then its
// counterexample, cut to 40 lines. It is "" when everything passed.
func Excerpt(rs []formal.Result) string {
	var parts []string
	for _, r := range rs {
		if r.Passed() {
			continue
		}
		parts = append(parts, Line(r))
		if r.Counterexample != nil {
			if text := cutLines(counterexampleText(r.Counterexample), excerptLines); text != "" {
				parts = append(parts, text)
			}
		}
	}
	return strings.Join(parts, "\n")
}

// counterexampleText is a string counterexample as it is, anything else as
// indented JSON.
func counterexampleText(v any) string {
	if s, ok := v.(string); ok {
		return strings.TrimRight(s, "\n")
	}
	b, err := fsutil.MarshalJSONIndent(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

// cutLines keeps at most n lines of s.
func cutLines(s string, n int) string {
	lines := strings.Split(s, "\n")
	if len(lines) > n {
		lines = lines[:n]
	}
	return strings.Join(lines, "\n")
}
