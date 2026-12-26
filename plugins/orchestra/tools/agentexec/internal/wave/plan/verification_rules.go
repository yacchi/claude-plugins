package plan

import (
	"fmt"
	"sort"
	"strings"
)

// ruleCodeMeans are the means that look at the code. A requirement checked
// only on the design is not checked against what gets built.
var ruleCodeMeans = map[string]bool{
	"types": true, "static": true, "tests": true, "pbt": true,
	"stateful-pbt": true, "judge": true, "replay": true,
}

// ruleFormalMeans are the means that need a formal tool to establish them.
var ruleFormalMeans = map[string]bool{"judge": true, "model-check": true, "solver": true, "proof": true}

// ruleClaimMeans are the means that state a claim for each property they check.
var ruleClaimMeans = map[string]bool{"model-check": true, "solver": true, "proof": true}

// ruleNeeds lists, for each means, the spec check fields it requires before the
// freeze, in the order the findings name them.
var ruleNeeds = map[string][]string{
	"types":        {"run"},
	"static":       {"run"},
	"tests":        {"run"},
	"pbt":          {"run", "files", "broken", "reach"},
	"stateful-pbt": {"run", "files", "broken", "reach"},
	"replay":       {"run", "files", "broken", "reach"},
	"judge":        {"run", "tool", "source", "claims", "files", "broken", "reach"},
	"model-check":  {"tool", "source", "claims", "bound", "files", "broken", "reach"},
	"solver":       {"tool", "source", "claims", "files", "broken"},
	"proof":        {"tool", "source", "claims", "files"},
}

// ruleRoles are the claim roles a judge check states about the whole check.
var ruleRoles = []string{"equivalence", "consistent", "nonvacuous"}

// ruleMeansList is the list of all means, lightest first, as the messages print it.
var ruleMeansList = strings.Join(MeansOrder, ", ")

// ruleCodeMeansList is the code means in the order the requirement message names them.
const ruleCodeMeansList = "types, static, tests, pbt, stateful-pbt, judge, replay"

// ruleCtx holds what the rules need to look up: the requirements, properties,
// spec checks, packages and tools of one plan, and the findings collected so far.
type ruleCtx struct {
	p        *Plan
	tools    []ToolInfo
	toolByID map[string]ToolInfo
	toolIDs  []string
	reqs     map[string]bool
	props    map[string]bool
	checks   map[string]bool
	listed   map[string]bool
	msgs     []string
	seen     map[string]bool
}

// CheckVerification checks the requirements, properties and spec checks of p
// against the formal tools agent-exec knows. It returns nil when they are
// consistent, and otherwise an *Error that lists every finding, joined by "; ".
// Each finding is listed once, even when more than one rule reaches it.
func CheckVerification(p *Plan, tools []ToolInfo) error {
	x := newRuleCtx(p, tools)
	x.requirements()
	x.properties()
	x.packages()
	for _, c := range p.SpecChecks {
		x.check(c)
	}
	if len(x.msgs) == 0 {
		return nil
	}
	return &Error{Msg: strings.Join(x.msgs, "; ")}
}

// newRuleCtx indexes the plan and the tools by ID. A repeated tool ID keeps
// its first entry, so that a lookup is never ambiguous.
func newRuleCtx(p *Plan, tools []ToolInfo) *ruleCtx {
	x := &ruleCtx{
		p: p, tools: tools, toolByID: map[string]ToolInfo{},
		reqs: map[string]bool{}, props: map[string]bool{}, checks: map[string]bool{},
		listed: map[string]bool{}, seen: map[string]bool{},
	}
	for _, t := range tools {
		if _, ok := x.toolByID[t.ID]; !ok {
			x.toolByID[t.ID] = t
			x.toolIDs = append(x.toolIDs, t.ID)
		}
	}
	sort.Strings(x.toolIDs)
	for _, q := range p.Requirements {
		x.reqs[q.ID] = true
	}
	for _, pr := range p.Properties {
		x.props[pr.ID] = true
	}
	for _, c := range p.SpecChecks {
		x.checks[c.ID] = true
	}
	for _, pkg := range p.Packages {
		for _, id := range pkg.Properties {
			x.listed[id] = true
		}
	}
	return x
}

// add records one finding unless the same text is already recorded.
func (x *ruleCtx) add(format string, args ...any) {
	m := fmt.Sprintf(format, args...)
	if !x.seen[m] {
		x.seen[m] = true
		x.msgs = append(x.msgs, m)
	}
}

// requirements checks each requirement in file order: it needs a property, and
// some property must be checked by a means that looks at the code.
func (x *ruleCtx) requirements() {
	for _, q := range x.p.Requirements {
		n, hasKnown, hasCode := 0, false, false
		for _, pr := range x.p.Properties {
			if pr.Requirement != q.ID {
				continue
			}
			n++
			for _, e := range pr.By {
				if !ruleKnownMeans(e.Means) {
					continue
				}
				hasKnown = true
				hasCode = hasCode || ruleCodeMeans[e.Means]
			}
		}
		if n == 0 {
			x.add("requirement %s has no property", ruleQuote(q.ID))
			continue
		}
		// A requirement with no known means yet is the property's finding, not this one.
		if hasKnown && !hasCode {
			x.add("requirement %s is checked only on the design; give one of its properties a means that looks at the code: %s", ruleQuote(q.ID), ruleCodeMeansList)
		}
	}
}

// properties checks each property in file order: its requirement, its means,
// the spec checks it names, and whether a package lists it.
func (x *ruleCtx) properties() {
	for _, pr := range x.p.Properties {
		if !x.reqs[pr.Requirement] {
			x.add("property %s names unknown requirement %s", pr.ID, ruleQuote(pr.Requirement))
		}
		noMeans := len(pr.By) == 0
		for _, e := range pr.By {
			noMeans = noMeans || e.Means == ""
		}
		if noMeans {
			x.add("property %s has no means; pick the lightest that can establish it: %s", pr.ID, ruleMeansList)
		}
		for _, e := range pr.By {
			if e.Means != "" && !ruleKnownMeans(e.Means) {
				x.add("property %s has unknown means %s; use one of %s", pr.ID, e.Means, ruleMeansList)
			}
		}
		for _, e := range pr.By {
			if !x.checks[e.Check] {
				x.add("property %s names unknown spec check %s", pr.ID, ruleQuote(e.Check))
			}
		}
		if !x.listed[pr.ID] {
			x.add("property %s is listed by no package", pr.ID)
		}
	}
}

// packages checks each package: it lists either properties or a reason why the
// repo's own checks are enough, never both, and it owns no frozen spec path.
func (x *ruleCtx) packages() {
	for _, pkg := range x.p.Packages {
		hasProps := len(pkg.Properties) > 0
		hasReason := strings.TrimSpace(pkg.ExistingChecks) != ""
		switch {
		case !hasProps && !hasReason:
			x.add("package %s lists no property and gives no existing_checks reason", pkg.ID)
		case hasProps && hasReason:
			x.add("package %s has both properties and existing_checks; keep one", pkg.ID)
		}
		for _, id := range pkg.Properties {
			if !x.props[id] {
				x.add("package %s lists unknown property %s", pkg.ID, id)
			}
		}
		// A frozen file is one the spec check reads; a package that writes it could
		// change the check instead of the code, so the plan must not allow it.
		for _, c := range x.p.SpecChecks {
			for _, f := range c.Files {
				if Overlaps(pkg.FilesOwned, []string{f}) {
					x.add("package %s owns frozen path %s of spec check %s; a wrong spec comes back by ESCALATE, never by an edit", pkg.ID, f, c.ID)
				}
			}
		}
	}
}

// check reports the findings of one spec check, in the order of the rules: its
// use, what its means need, its tool, its claims, its runs and its files.
func (x *ruleCtx) check(c SpecCheck) {
	means := map[string]bool{}
	used := false
	for _, pr := range x.p.Properties {
		for _, e := range pr.By {
			if e.Check != c.ID {
				continue
			}
			used = true
			if ruleKnownMeans(e.Means) {
				means[e.Means] = true
			}
		}
	}
	if !used {
		x.add("spec check %s is used by no property", c.ID)
	}
	var ms []string
	for _, m := range MeansOrder {
		if means[m] {
			ms = append(ms, m)
		}
	}

	for _, m := range ms {
		var missing []string
		for _, f := range ruleNeeds[m] {
			if ruleMissing(c, f) {
				missing = append(missing, f)
			}
		}
		if len(missing) > 0 {
			x.add("spec check %s (%s) needs %s", c.ID, m, strings.Join(missing, ", "))
		}
	}
	if len(c.Files) > 0 && len(ms) > 0 && ruleOnlyTypeChecks(ms) {
		x.add("spec check %s (%s) has files, but nothing is checked before the freeze: leave them out", c.ID, ms[0])
	}

	if c.Tool != "" {
		t, ok := x.toolByID[c.Tool]
		if !ok {
			x.add("spec check %s names unknown tool %s; agent-exec knows %s", c.ID, c.Tool, strings.Join(x.toolIDs, ", "))
		} else {
			for _, m := range ms {
				if ruleFormalMeans[m] && !ruleHas(t.Means, m) {
					x.add("spec check %s: tool %s cannot do %s; use %s", c.ID, c.Tool, m, x.capable(m))
				}
			}
		}
	}

	for _, pr := range x.p.Properties {
		if !ruleClaimsProperty(pr, c.ID) {
			continue
		}
		claimed := false
		for _, cl := range c.Claims {
			claimed = claimed || cl.Property == pr.ID
		}
		if !claimed {
			x.add("spec check %s has no claim for property %s", c.ID, pr.ID)
		}
	}
	for _, cl := range c.Claims {
		if cl.Property != "" && !x.props[cl.Property] {
			x.add("spec check %s: claim %s names unknown property %s", c.ID, cl.Name, cl.Property)
		}
	}
	if means["judge"] {
		for _, role := range ruleRoles {
			if !ruleHasRole(c.Claims, role) {
				x.add("spec check %s (judge) needs a claim with role %s", c.ID, role)
			}
		}
	}

	if means["replay"] {
		if _, ok := x.p.RunsFrom(c); !ok {
			x.add("spec check %s (replay) has no generated runs among its files: add the runs file of a model-check", c.ID)
		}
	}
	if c.Runs != nil {
		if t, ok := x.toolByID[c.Tool]; ok && c.Tool != "" && !t.Runs {
			x.add("spec check %s: tool %s cannot generate runs", c.ID, c.Tool)
		}
	}

	// A directory source may be written with or without its trailing slash.
	if c.Source != "" && !coveredByFiles(c.Files, c.Source) && !coveredByFiles(c.Files, strings.TrimSuffix(c.Source, "/")+"/") {
		x.add("spec check %s: source %s is not under its files", c.ID, c.Source)
	}
	if c.Runs != nil && !coveredByFiles(c.Files, c.Runs.File) {
		x.add("spec check %s: runs file %s is not under its files", c.ID, c.Runs.File)
	}
}

// capable lists the IDs of the tools that can establish the means, in the order
// they were given, or says that no tool can.
func (x *ruleCtx) capable(m string) string {
	var ids []string
	for _, t := range x.tools {
		if ruleHas(t.Means, m) {
			ids = append(ids, t.ID)
		}
	}
	if len(ids) == 0 {
		return "another means"
	}
	return strings.Join(ids, ", ")
}

// ruleKnownMeans reports whether m is one of the ten means.
func ruleKnownMeans(m string) bool {
	return ruleHas(MeansOrder, m)
}

// ruleHas reports whether list contains s.
func ruleHas(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// ruleHasRole reports whether a claim with the given role is among claims.
func ruleHasRole(claims []Claim, role string) bool {
	for _, cl := range claims {
		if cl.Role == role {
			return true
		}
	}
	return false
}

// ruleClaimsProperty reports whether pr is checked by a claiming means of the check id.
func ruleClaimsProperty(pr Property, id string) bool {
	for _, e := range pr.By {
		if e.Check == id && ruleClaimMeans[e.Means] {
			return true
		}
	}
	return false
}

// ruleOnlyTypeChecks reports whether every means is one that runs after integration
// and so checks nothing before the freeze.
func ruleOnlyTypeChecks(ms []string) bool {
	for _, m := range ms {
		if m != "types" && m != "static" && m != "tests" {
			return false
		}
	}
	return true
}

// ruleMissing reports whether a spec check lacks the field named in ruleNeeds.
func ruleMissing(c SpecCheck, field string) bool {
	switch field {
	case "run":
		return c.Run == ""
	case "tool":
		return c.Tool == ""
	case "source":
		return c.Source == ""
	case "claims":
		return len(c.Claims) == 0
	case "bound":
		return strings.TrimSpace(c.Bound) == ""
	case "files":
		return len(c.Files) == 0
	case "broken":
		return len(c.Broken) == 0
	case "reach":
		return len(c.Reach) == 0
	}
	return false
}

// ruleQuote shows an empty ID as "" so that the finding does not read as missing text.
func ruleQuote(s string) string {
	if s == "" {
		return `""`
	}
	return s
}
