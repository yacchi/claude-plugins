package plan

import "strings"

// Requirement is one requirement of the programme, named by ID (R1) and
// stated in the user's words.
type Requirement struct{ ID, Text string }

// Evidence is one means that establishes a property, and the spec check
// that runs it.
type Evidence struct{ Means, Check string }

// Property is one property of a requirement (P1), with the evidence that
// establishes it.
type Property struct {
	ID, Requirement, Text string
	By                    []Evidence
}

// Claim is what a tool establishes about one property, for a named module
// or statement of a spec check.
type Claim struct{ Property, Role, Name, Module, Statement string }

// Runs describes the generated runs file of a spec check: how many runs,
// how many steps each, and the seed that makes the file reproducible.
type Runs struct {
	File         string
	Count, Steps int
	Seed         int64
}

// SpecCheck is one spec check of the plan: a command, a formal tool, or both,
// over the files it covers, with the claims, broken variants and reach classes
// that guard against a pass that checked nothing.
type SpecCheck struct {
	ID, Cwd, Run, Tool, Source, Bound string
	TimeoutSeconds                    int
	Files, Broken, Reach              []string
	Claims                            []Claim
	Runs                              *Runs
}

// Want is one obligation a spec check must discharge. Property is "" when
// the obligation belongs to the whole check.
type Want struct{ Obligation, Property, Means string }

// ToolInfo describes a formal tool to the plan: its ID, the means it can
// establish, and whether it can generate runs.
type ToolInfo struct {
	ID    string
	Means []string
	Runs  bool
}

// MeansOrder lists the ten means, lightest first. Messages about a property
// follow this order.
var MeansOrder = []string{"types", "static", "tests", "pbt", "stateful-pbt", "judge", "replay", "model-check", "solver", "proof"}

// SpecCheck returns the spec check of the plan with the given ID.
func (p *Plan) SpecCheck(id string) (SpecCheck, bool) {
	for _, c := range p.SpecChecks {
		if c.ID == id {
			return c, true
		}
	}
	return SpecCheck{}, false
}

// RunsFrom returns the spec check whose generated runs file lies among the
// files of c, so that c can replay the runs of that check.
func (p *Plan) RunsFrom(c SpecCheck) (SpecCheck, bool) {
	for _, d := range p.SpecChecks {
		if d.ID != c.ID && d.Runs != nil && coveredByFiles(c.Files, d.Runs.File) {
			return d, true
		}
	}
	return SpecCheck{}, false
}

// coveredByFiles reports whether file lies under one of files. An entry ending
// in "/" covers the paths below it; any other entry covers only itself. The
// comparison is literal, so "spec/" does not cover "spec2/x".
func coveredByFiles(files []string, file string) bool {
	for _, f := range files {
		if f == file || (strings.HasSuffix(f, "/") && strings.HasPrefix(file, f)) {
			return true
		}
	}
	return false
}
