package verify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/config"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/formal"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/fsutil"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/plan"
)

// This file is the tool part and the run part of a spec check together: a
// want is answered by whichever part owns it, and nothing outside its owner
// is asked to answer it.

// part names the owner of an obligation within a spec check.
type part int

const (
	// partTool is answered by the formal tool's Check.
	partTool part = iota
	// partCommand is answered by running the check's command.
	partCommand
	// partRuns is answered by the tool's Generate.
	partRuns
)

// partOf says which part of c answers w. A broken variant or a reach class is
// judged by the command when the check has one, because the command is what
// runs the reference model that the variants are compared with.
func partOf(c plan.SpecCheck, w plan.Want) part {
	switch {
	case w.Obligation == "runs":
		return partRuns
	case w.Obligation == "reference" || w.Obligation == "implementation":
		return partCommand
	case strings.HasPrefix(w.Obligation, "broken:") || strings.HasPrefix(w.Obligation, "reach:"):
		if c.Run != "" {
			return partCommand
		}
	}
	return partTool
}

// Spec answers the wants of spec check c that passed does not already answer,
// and returns one result per plan.Wants(p, c), in that order. A passing result
// in passed answers the want with the same obligation and property, unchanged.
// The tool is located before anything runs, so a missing tool is returned as a
// *formal.Missing and nothing is run. tree is a scratch tree: the runs file in it
// may be rewritten.
func Spec(tree string, p *plan.Plan, c plan.SpecCheck, passed []formal.Result) ([]formal.Result, error) {
	wants := plan.Wants(p, c)
	s := &specRun{
		tree:     tree,
		check:    c,
		wants:    wants,
		out:      make([]formal.Result, len(wants)),
		answered: make([]bool, len(wants)),
	}
	anyOpen := false
	for i, w := range wants {
		if r, ok := passedResult(passed, w); ok {
			s.set(i, r)
		} else {
			anyOpen = true
		}
	}
	// Nothing open: nothing is located and nothing runs, so a check that has
	// already passed does not depend on its tool being installed.
	if !anyOpen {
		return s.out, nil
	}
	if c.Tool != "" {
		t, l, err := loadTool(tree, c)
		if err != nil {
			return nil, err
		}
		s.tool, s.loc = t, l
	}
	s.runTools()
	s.runRuns()
	s.runCommands()
	return s.out, nil
}

// specRun holds the state of one Spec call: the wants, what answers each, and
// the tool located for the check.
type specRun struct {
	tree     string
	check    plan.SpecCheck
	wants    []plan.Want
	out      []formal.Result
	answered []bool
	tool     formal.Tool
	loc      formal.Located
}

// set records r as the answer to want i.
func (s *specRun) set(i int, r formal.Result) {
	s.out[i] = r
	s.answered[i] = true
}

// base is the identity of want i: the check, property, means and obligation the
// result answers, with an empty extent that is never a nil map.
func (s *specRun) base(i int) formal.Result {
	w := s.wants[i]
	return formal.Result{
		Check:      s.check.ID,
		Property:   w.Property,
		Means:      w.Means,
		Obligation: w.Obligation,
		Extent:     formal.Extent{Domain: domainOf(w.Means), Bound: s.check.Bound, Classes: map[string]int{}},
	}
}

// notRun is the result of want i when nothing could answer it, with why.
func (s *specRun) notRun(i int, note string) formal.Result {
	r := s.base(i)
	r.Outcome = formal.NotRun
	r.Note = note
	return r
}

// notRunAt marks each open want in idx as not run, with note.
func (s *specRun) notRunAt(idx []int, note string) {
	for _, i := range idx {
		s.set(i, s.notRun(i, note))
	}
}

// carry gives the time of one command or tool call to its first answered want
// only, so that the seconds of a run are not counted twice in a report.
func (s *specRun) carry(idx []int, secs float64) {
	for k, i := range idx {
		s.out[i].Seconds = 0
		if k == 0 {
			s.out[i].Seconds = secs
		}
	}
}

// runTools answers the open wants the tool owns in one Check call, so that the
// tool judges the claims and sound together as it does for the whole check.
func (s *specRun) runTools() {
	var idx []int
	for i, w := range s.wants {
		if !s.answered[i] && partOf(s.check, w) == partTool {
			idx = append(idx, i)
		}
	}
	if len(idx) == 0 {
		return
	}
	if s.tool == nil {
		s.notRunAt(idx, "the check names no tool")
		return
	}
	ctx, cancel := checkContext(s.check)
	defer cancel()
	start := time.Now()
	got := s.tool.Check(ctx, s.loc, formal.Job{Tree: s.tree, Check: s.check, Want: wantsAt(s.wants, idx)})
	secs := time.Since(start).Seconds()
	for k, i := range idx {
		if k >= len(got) {
			s.set(i, s.notRun(i, "the tool gave no answer"))
			continue
		}
		r := got[k]
		w := s.wants[i]
		r.Check, r.Property, r.Means, r.Obligation = s.check.ID, w.Property, w.Means, w.Obligation
		s.set(i, r)
	}
	s.carry(idx, secs)
}

// runRuns answers an open runs want by generating the runs file.
func (s *specRun) runRuns() {
	for i, w := range s.wants {
		if !s.answered[i] && partOf(s.check, w) == partRuns {
			s.set(i, s.generate(i))
		}
	}
}

// generate writes the generated runs over the check's runs file and judges
// them: they hold when some line is a run of the reference design.
func (s *specRun) generate(i int) formal.Result {
	if s.tool == nil {
		return s.notRun(i, "the check names no tool")
	}
	g, ok := s.tool.(formal.Generator)
	if !ok {
		return s.notRun(i, s.tool.Info().ID+" cannot generate runs")
	}
	if s.check.Runs == nil {
		return s.notRun(i, "the check has no runs file")
	}
	if !filepath.IsLocal(s.check.Runs.File) {
		return s.notRun(i, "the runs file is not a local path: "+s.check.Runs.File)
	}
	ctx, cancel := checkContext(s.check)
	defer cancel()
	start := time.Now()
	data, err := g.Generate(ctx, s.loc, formal.Job{Tree: s.tree, Check: s.check, Want: []plan.Want{s.wants[i]}})
	secs := time.Since(start).Seconds()
	if err != nil {
		r := s.notRun(i, err.Error())
		r.Seconds = secs
		return r
	}
	path := filepath.Join(s.tree, s.check.Runs.File)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		r := s.notRun(i, err.Error())
		r.Seconds = secs
		return r
	}
	if err := fsutil.AtomicWriteFile(path, data, 0o644); err != nil {
		r := s.notRun(i, err.Error())
		r.Seconds = secs
		return r
	}
	lines, reference := scanRuns(data)
	r := s.base(i)
	r.Extent.Domain = "generated runs"
	r.Extent.Size = lines
	r.Outcome = formal.Holds
	if !reference {
		r.Outcome = formal.Refuted
		r.Note = "the generated runs hold no run of the design"
	}
	r.Seconds = secs
	return r
}

// scanRuns counts the non-blank lines of a runs file and reports whether one of
// them is a run of the reference design. A runs file without one checks no
// design at all, however many runs it holds.
func scanRuns(data []byte) (lines int, reference bool) {
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		lines++
		var v struct {
			Variant string `json:"variant"`
		}
		if json.Unmarshal([]byte(line), &v) == nil && v.Variant == "reference" {
			reference = true
		}
	}
	return lines, reference
}

// runCommands answers the open wants the command owns. The reference run is
// needed again whenever a reference or reach want is open, and a red reference
// never stops the broken variants from running.
func (s *specRun) runCommands() {
	var cmd []int
	for i, w := range s.wants {
		if !s.answered[i] && partOf(s.check, w) == partCommand {
			cmd = append(cmd, i)
		}
	}
	if len(cmd) == 0 {
		return
	}
	if s.check.Run == "" {
		s.notRunAt(cmd, "the check names no command")
		return
	}
	s.runReference()
	s.runBroken()
}

// runReference runs the reference once and judges all the reference and reach
// wants of the check together, then keeps only the open ones. The run judges
// the wants together because a reach class is counted in the same records as
// the reference properties.
func (s *specRun) runReference() {
	var all []int
	open := false
	for i, w := range s.wants {
		if w.Obligation == "reference" || strings.HasPrefix(w.Obligation, "reach:") {
			all = append(all, i)
			if !s.answered[i] {
				open = true
			}
		}
	}
	if !open {
		return
	}
	start := time.Now()
	run := runCommand(s.tree, s.check, s.env(), "spec", "reference")
	secs := time.Since(start).Seconds()
	res := judgeCommand(wantsAt(s.wants, all), s.check, run, 0)
	var answered []int
	for k, i := range all {
		if !s.answered[i] {
			s.set(i, res[k])
			answered = append(answered, i)
		}
	}
	s.carry(answered, secs)
}

// runBroken runs each distinct broken variant once. Records of properties the
// reference does not judge are dropped first: a broken variant is judged only
// against the properties of the reference, so a failure of another property
// cannot kill it.
func (s *specRun) runBroken() {
	refProps := map[string]bool{}
	for _, w := range s.wants {
		if w.Obligation == "reference" && w.Property != "" {
			refProps[w.Property] = true
		}
	}
	var ids []string
	byID := map[string][]int{}
	for i, w := range s.wants {
		if s.answered[i] || !strings.HasPrefix(w.Obligation, "broken:") {
			continue
		}
		id := strings.TrimPrefix(w.Obligation, "broken:")
		if _, ok := byID[id]; !ok {
			ids = append(ids, id)
		}
		byID[id] = append(byID[id], i)
	}
	for _, id := range ids {
		idx := byID[id]
		start := time.Now()
		run := runCommand(s.tree, s.check, s.env(), "spec", id)
		secs := time.Since(start).Seconds()
		run.Records = keepRecords(run.Records, refProps)
		res := judgeCommand(wantsAt(s.wants, idx), s.check, run, 0)
		for k, i := range idx {
			s.set(i, res[k])
		}
		s.carry(idx, secs)
	}
}

// env is the environment of a command of the check: the tree's own, with the
// tool's environment on top when the check names a tool.
func (s *specRun) env() []string {
	return commandEnv(s.tree, s.check, s.loc)
}

// Implementation answers what the implementation owes spec check c: one result
// per property the check establishes through its run. The check's tool is
// located first, and when it cannot be, every want is not run with the reason.
// The tool's Check and Generate are never called here.
func Implementation(tree string, p *plan.Plan, c plan.SpecCheck) []formal.Result {
	wants := plan.ImplementationWants(p, c)
	if len(wants) == 0 {
		return nil
	}
	var loc formal.Located
	if c.Tool != "" {
		_, l, err := loadTool(tree, c)
		if err != nil {
			return notRunAll(c, wants, missingNote(err))
		}
		loc = l
	}
	if c.Run == "" {
		return notRunAll(c, wants, "the check names no command")
	}
	start := time.Now()
	run := runCommand(tree, c, commandEnv(tree, c, loc), "impl", "implementation")
	return judgeCommand(wants, c, run, time.Since(start).Seconds())
}

// notRunAll gives every want of c the same not-run result, with note.
func notRunAll(c plan.SpecCheck, wants []plan.Want, note string) []formal.Result {
	out := make([]formal.Result, 0, len(wants))
	for _, w := range wants {
		out = append(out, formal.Result{
			Check:      c.ID,
			Property:   w.Property,
			Means:      w.Means,
			Obligation: w.Obligation,
			Outcome:    formal.NotRun,
			Note:       note,
			Extent:     formal.Extent{Domain: domainOf(w.Means), Bound: c.Bound, Classes: map[string]int{}},
		})
	}
	return out
}

// MissingTools lists the install commands for the formal tools that the checks
// need and that are not ready, with one reason per command. It locates only and
// runs nothing. checks nil means every check of the plan. Two checks of one tool
// give one command, so the user runs each install once.
func MissingTools(root string, p *plan.Plan, checks []plan.SpecCheck) (install, reasons []string) {
	if checks == nil && p != nil {
		checks = p.SpecChecks
	}
	seen := map[string]bool{}
	for _, c := range checks {
		if c.Tool == "" {
			continue
		}
		t, ok := formal.Lookup(c.Tool)
		if !ok {
			continue
		}
		_, err := t.Locate(locateDir(root, c))
		var m *formal.Missing
		if !errors.As(err, &m) || seen[m.Install] {
			continue
		}
		seen[m.Install] = true
		install = append(install, m.Install)
		reasons = append(reasons, missingReason(c, t, m))
	}
	return install, reasons
}

// missingReason says why a check's tool is not ready, with its size to download
// when the download is known.
func missingReason(c plan.SpecCheck, t formal.Tool, m *formal.Missing) string {
	s := fmt.Sprintf("spec check %s needs %s %s, which is not ready: %s", c.ID, t.Info().ID, t.Version(), m.Why)
	if m.Bytes != 0 {
		s += fmt.Sprintf(" (%d MB to download)", int(math.Round(float64(m.Bytes)/1e6)))
	}
	return s
}

// loadTool finds the tool of c and locates it under base. An unknown tool is a
// *formal.Missing as well, so that a caller handles one case for both.
func loadTool(base string, c plan.SpecCheck) (formal.Tool, formal.Located, error) {
	t, ok := formal.Lookup(c.Tool)
	if !ok {
		return nil, formal.Located{}, &formal.Missing{Tool: c.Tool, Why: "agent-exec does not know this tool"}
	}
	l, err := t.Locate(locateDir(base, c))
	if err != nil {
		return nil, formal.Located{}, err
	}
	return t, l, nil
}

// locateDir is the directory a tool is located from: the check's source under
// base, or its parent when that is not an existing directory. An empty source
// is base itself.
func locateDir(base string, c plan.SpecCheck) string {
	if c.Source == "" {
		return base
	}
	dir := filepath.Join(base, c.Source)
	if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
		return dir
	}
	return filepath.Dir(dir)
}

// missingNote is the note of a want that could not run for lack of its tool: the
// missing error, and the install command after it when there is one.
func missingNote(err error) string {
	var m *formal.Missing
	if !errors.As(err, &m) {
		return err.Error()
	}
	if m.Install == "" {
		return m.Error()
	}
	return m.Error() + ": " + m.Install
}

// commandEnv is the environment of a command of c under tree: the tree's own
// environment, with the located tool's environment on top when c names a tool.
func commandEnv(tree string, c plan.SpecCheck, l formal.Located) []string {
	env := config.TreeEnv(tree)
	if env == nil {
		env = os.Environ()
	}
	if c.Tool != "" {
		env = l.Environ(env)
	}
	return env
}

// checkContext is the context of one tool call or generation, bounded by the
// check's timeout.
func checkContext(c plan.SpecCheck) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), time.Duration(timeoutSeconds(c))*time.Second)
}

// passedResult returns the passing result in passed that answers w: the same
// obligation and the same property.
func passedResult(passed []formal.Result, w plan.Want) (formal.Result, bool) {
	for _, r := range passed {
		if r.Passed() && r.Obligation == w.Obligation && r.Property == w.Property {
			return r, true
		}
	}
	return formal.Result{}, false
}

// keepRecords keeps the records whose property is one of props.
func keepRecords(records []Record, props map[string]bool) []Record {
	var out []Record
	for _, r := range records {
		if props[r.Property] {
			out = append(out, r)
		}
	}
	return out
}

// wantsAt returns the wants at the indices idx, in that order.
func wantsAt(wants []plan.Want, idx []int) []plan.Want {
	out := make([]plan.Want, 0, len(idx))
	for _, i := range idx {
		out = append(out, wants[i])
	}
	return out
}
