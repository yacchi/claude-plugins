package plan

import (
	"regexp"
	"sort"
)

// parseIDPattern is the shape of a requirement, property or spec check ID. The
// IDs end up in claim and obligation names, so they stay short and plain.
var parseIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,40}$`)

// The shape errors name the whole structure, so the author sees the expected
// form at once instead of the first field that failed.
const (
	parseRequirementsMsg = "plan requirements must be a list of {'id': <string>, 'text': <string>} objects"
	parsePropertiesMsg   = "plan properties must be a list of {'id': <string>, 'requirement': <string>, 'text': <string>, 'by': [{'means': <string>, 'check': <string>}]} objects"
	parseSpecChecksMsg   = "plan spec_checks must be a list of {'id': <string>, 'cwd': <string>, 'run': <string>, 'tool': <string>, 'source': <string>, 'bound': <string>, 'timeout_seconds': <int>, 'files': [<string>], 'broken': [<string>], 'reach': [<string>], 'claims': [{'property': <string>, 'role': <string>, 'name': <string>, 'module': <string>, 'statement': <string>}], 'runs': {'file': <string>, 'count': <int>, 'steps': <int>, 'seed': <int>}} objects"
)

// The keys each object may carry. A key outside these is refused by name.
var (
	parseRequirementKeys = []string{"id", "text"}
	parsePropertyKeys    = []string{"id", "requirement", "text", "by"}
	parseEvidenceKeys    = []string{"means", "check"}
	parseSpecCheckKeys   = []string{"id", "cwd", "run", "tool", "source", "bound", "timeout_seconds", "files", "broken", "reach", "claims", "runs"}
	parseClaimKeys       = []string{"property", "role", "name", "module", "statement"}
	parseRunsKeys        = []string{"file", "count", "steps", "seed"}
)

// wantImplementing lists the means whose check runs the implementation's own
// tests or checks, so the implementation owes that check a result.
var wantImplementing = []string{"types", "static", "tests", "pbt", "stateful-pbt", "judge", "replay"}

// parseVerification reads the top-level requirements, properties and
// spec_checks keys. An absent key leaves its field nil, so a plan written
// before these keys existed loads unchanged.
func parseVerification(raw map[string]any, p *Plan) error {
	if v, has := raw["requirements"]; has {
		reqs, err := parseRequirements(v)
		if err != nil {
			return err
		}
		p.Requirements = reqs
	}
	if v, has := raw["properties"]; has {
		props, err := parseProperties(v)
		if err != nil {
			return err
		}
		p.Properties = props
	}
	if v, has := raw["spec_checks"]; has {
		checks, err := parseSpecChecks(v)
		if err != nil {
			return err
		}
		p.SpecChecks = checks
	}
	return nil
}

// parsePackageVerification reads a package's properties and existing_checks
// keys. The properties are only named here; the plan's own properties are not
// looked up, because another check reports a property nobody establishes.
func parsePackageVerification(entry map[string]any, pkg *Package) error {
	if v, has := entry["properties"]; has {
		list, ok := stringList(v)
		if !ok {
			return errf("%s: properties must be a list of property ids", pkg.ID)
		}
		pkg.Properties = list
	}
	if v, has := entry["existing_checks"]; has {
		s, ok := v.(string)
		if !ok {
			return errf("%s: existing_checks must be a string", pkg.ID)
		}
		pkg.ExistingChecks = s
	}
	return nil
}

// parseRequirements reads the requirements: each has an ID and the user's
// words for it.
func parseRequirements(v any) ([]Requirement, error) {
	list, isList := v.([]any)
	if !isList {
		return nil, errf(parseRequirementsMsg)
	}
	out := make([]Requirement, 0, len(list))
	seen := map[string]bool{}
	for _, e := range list {
		obj, isObj := e.(map[string]any)
		if !isObj {
			return nil, errf(parseRequirementsMsg)
		}
		id, isID := obj["id"].(string)
		text, isText := obj["text"].(string)
		if !isID || !isText {
			return nil, errf(parseRequirementsMsg)
		}
		if err := parseID("requirement", id); err != nil {
			return nil, err
		}
		if k := parseUnknownKey(obj, parseRequirementKeys); k != "" {
			return nil, errf("requirement %s: unknown key %s", id, k)
		}
		if seen[id] {
			return nil, errf("duplicate requirement id: %s", id)
		}
		seen[id] = true
		out = append(out, Requirement{ID: id, Text: text})
	}
	return out, nil
}

// parseProperties reads the properties: each belongs to a requirement and may
// name the evidence that establishes it.
func parseProperties(v any) ([]Property, error) {
	list, isList := v.([]any)
	if !isList {
		return nil, errf(parsePropertiesMsg)
	}
	out := make([]Property, 0, len(list))
	seen := map[string]bool{}
	for _, e := range list {
		obj, isObj := e.(map[string]any)
		if !isObj {
			return nil, errf(parsePropertiesMsg)
		}
		id, isID := obj["id"].(string)
		requirement, isReq := obj["requirement"].(string)
		text, isText := obj["text"].(string)
		if !isID || !isReq || !isText {
			return nil, errf(parsePropertiesMsg)
		}
		if err := parseID("property", id); err != nil {
			return nil, err
		}
		if k := parseUnknownKey(obj, parsePropertyKeys); k != "" {
			return nil, errf("property %s: unknown key %s", id, k)
		}
		if seen[id] {
			return nil, errf("duplicate property id: %s", id)
		}
		seen[id] = true
		prop := Property{ID: id, Requirement: requirement, Text: text}
		if v, has := obj["by"]; has {
			by, err := parseEvidence(id, v)
			if err != nil {
				return nil, err
			}
			prop.By = by
		}
		out = append(out, prop)
	}
	return out, nil
}

// parseEvidence reads the by list of a property. A means or check that is
// missing is allowed: another check reports it, and the plan still loads.
func parseEvidence(id string, v any) ([]Evidence, error) {
	list, isList := v.([]any)
	if !isList {
		return nil, errf(parsePropertiesMsg)
	}
	out := make([]Evidence, 0, len(list))
	for _, e := range list {
		obj, isObj := e.(map[string]any)
		if !isObj {
			return nil, errf(parsePropertiesMsg)
		}
		means, okMeans := parseOptString(obj, "means")
		check, okCheck := parseOptString(obj, "check")
		if !okMeans || !okCheck {
			return nil, errf(parsePropertiesMsg)
		}
		if k := parseUnknownKey(obj, parseEvidenceKeys); k != "" {
			return nil, errf("property %s: unknown key by.%s", id, k)
		}
		out = append(out, Evidence{Means: means, Check: check})
	}
	return out, nil
}

// parseSpecChecks reads the spec checks of the plan, in plan order.
func parseSpecChecks(v any) ([]SpecCheck, error) {
	list, isList := v.([]any)
	if !isList {
		return nil, errf(parseSpecChecksMsg)
	}
	out := make([]SpecCheck, 0, len(list))
	seen := map[string]bool{}
	for _, e := range list {
		c, err := parseSpecCheck(e)
		if err != nil {
			return nil, err
		}
		if seen[c.ID] {
			return nil, errf("duplicate spec check id: %s", c.ID)
		}
		seen[c.ID] = true
		out = append(out, c)
	}
	return out, nil
}

// parseSpecCheck reads one spec check. The types are checked first, then the
// ID, then the keys, and the values last, so that a misspelt key is named even
// when the value next to it is also wrong.
func parseSpecCheck(v any) (SpecCheck, error) {
	obj, isObj := v.(map[string]any)
	if !isObj {
		return SpecCheck{}, errf(parseSpecChecksMsg)
	}
	var c SpecCheck
	id, isID := obj["id"].(string)
	if !isID {
		return SpecCheck{}, errf(parseSpecChecksMsg)
	}
	c.ID = id
	if !parseOptStrings(obj, map[string]*string{"cwd": &c.Cwd, "run": &c.Run, "tool": &c.Tool, "source": &c.Source, "bound": &c.Bound}) ||
		!parseOptLists(obj, map[string]*[]string{"files": &c.Files, "broken": &c.Broken, "reach": &c.Reach}) {
		return SpecCheck{}, errf(parseSpecChecksMsg)
	}
	timeout, okTimeout := parseOptInt(obj, "timeout_seconds", 300)
	if !okTimeout {
		return SpecCheck{}, errf(parseSpecChecksMsg)
	}
	c.TimeoutSeconds = int(timeout)

	var rawClaims []map[string]any
	if v, has := obj["claims"]; has {
		list, isList := v.([]any)
		if !isList {
			return SpecCheck{}, errf(parseSpecChecksMsg)
		}
		for _, e := range list {
			m, isMap := e.(map[string]any)
			if !isMap {
				return SpecCheck{}, errf(parseSpecChecksMsg)
			}
			cl, ok := parseClaim(m)
			if !ok {
				return SpecCheck{}, errf(parseSpecChecksMsg)
			}
			c.Claims = append(c.Claims, cl)
			rawClaims = append(rawClaims, m)
		}
	}

	var rawRuns map[string]any
	if v, has := obj["runs"]; has {
		m, isMap := v.(map[string]any)
		if !isMap {
			return SpecCheck{}, errf(parseSpecChecksMsg)
		}
		file, okFile := parseOptString(m, "file")
		count, okCount := parseOptInt(m, "count", 0)
		steps, okSteps := parseOptInt(m, "steps", 0)
		seed, okSeed := parseOptInt(m, "seed", 0)
		if !okFile || !okCount || !okSteps || !okSeed {
			return SpecCheck{}, errf(parseSpecChecksMsg)
		}
		c.Runs = &Runs{File: file, Count: int(count), Steps: int(steps), Seed: seed}
		rawRuns = m
	}

	if err := parseID("spec check", c.ID); err != nil {
		return SpecCheck{}, err
	}
	if k := parseUnknownKey(obj, parseSpecCheckKeys); k != "" {
		return SpecCheck{}, errf("spec check %s: unknown key %s", c.ID, k)
	}
	for _, m := range rawClaims {
		if k := parseUnknownKey(m, parseClaimKeys); k != "" {
			return SpecCheck{}, errf("spec check %s: unknown key claims.%s", c.ID, k)
		}
	}
	if rawRuns != nil {
		if k := parseUnknownKey(rawRuns, parseRunsKeys); k != "" {
			return SpecCheck{}, errf("spec check %s: unknown key runs.%s", c.ID, k)
		}
	}
	if timeout < 1 || timeout > 1800 {
		return SpecCheck{}, errf("spec check %s: timeout_seconds must be between 1 and 1800", c.ID)
	}
	if c.Cwd == "" {
		c.Cwd = "."
	}
	return c, nil
}

// parseClaim reads one claim; every field is an optional string.
func parseClaim(m map[string]any) (Claim, bool) {
	var cl Claim
	ok := parseOptStrings(m, map[string]*string{
		"property": &cl.Property, "role": &cl.Role, "name": &cl.Name, "module": &cl.Module, "statement": &cl.Statement,
	})
	return cl, ok
}

// parseID refuses an ID the spec does not allow. kind names what the ID is,
// as the message does.
func parseID(kind, id string) error {
	if !parseIDPattern.MatchString(id) {
		return errf("invalid %s id %q: 1 to 40 letters, digits, \"-\" or \"_\"", kind, id)
	}
	return nil
}

// parseUnknownKey returns the first key of obj that allowed does not name, in
// sorted order, or "" when there is none. A misspelt key is refused by name
// rather than dropped.
func parseUnknownKey(obj map[string]any, allowed []string) string {
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !contains(allowed, k) {
			return k
		}
	}
	return ""
}

// parseOptString reads an optional string key: absent gives "", true.
func parseOptString(obj map[string]any, key string) (string, bool) {
	v, has := obj[key]
	if !has {
		return "", true
	}
	s, ok := v.(string)
	return s, ok
}

// parseOptStrings copies each optional string key of obj into the field it
// names; a key present with another type fails the whole read.
func parseOptStrings(obj map[string]any, fields map[string]*string) bool {
	for key, dst := range fields {
		s, ok := parseOptString(obj, key)
		if !ok {
			return false
		}
		*dst = s
	}
	return true
}

// parseOptLists copies each optional list-of-strings key of obj into the field
// it names; absent leaves the field nil.
func parseOptLists(obj map[string]any, fields map[string]*[]string) bool {
	for key, dst := range fields {
		v, has := obj[key]
		if !has {
			continue
		}
		list, ok := stringList(v)
		if !ok {
			return false
		}
		*dst = list
	}
	return true
}

// parseOptInt reads an optional integer key, giving def when absent. fsutil
// decodes a JSON integer as int64; a number with a fraction or an exponent is
// a float and is refused.
func parseOptInt(obj map[string]any, key string, def int64) (int64, bool) {
	v, has := obj[key]
	if !has {
		return def, true
	}
	n, ok := v.(int64)
	return n, ok
}

// wantPair is one (property, means) pair of a spec check: the property is
// established by that means on that check.
type wantPair struct{ property, means string }

// wantPairs lists the pairs of c in property order, then By order.
func wantPairs(p *Plan, c SpecCheck) []wantPair {
	var out []wantPair
	for _, prop := range p.Properties {
		for _, ev := range prop.By {
			if ev.Check == c.ID {
				out = append(out, wantPair{property: prop.ID, means: ev.Means})
			}
		}
	}
	return out
}

// wantOwes lists the obligation groups a means owes, as the table in the spec
// gives them. A means the table does not name owes nothing.
func wantOwes(means string) []string {
	switch means {
	case "pbt", "stateful-pbt", "replay":
		return []string{"reference", "broken", "reach"}
	case "judge":
		return []string{"claim", "sound", "reference", "broken", "reach"}
	case "model-check":
		return []string{"claim", "sound", "broken", "reach", "runs"}
	case "solver":
		return []string{"claim", "sound", "broken", "reach"}
	case "proof":
		return []string{"claim", "sound"}
	}
	return nil
}

// wantOwing reports whether means, used by c, owes group. The runs group is
// owed only by a check that has a runs file to check.
func wantOwing(c SpecCheck, means, group string) bool {
	if group == "runs" && c.Runs == nil {
		return false
	}
	return contains(wantOwes(means), group)
}

// wantFirst returns the first pair of pairs that owes group on c.
func wantFirst(c SpecCheck, pairs []wantPair, group string) (wantPair, bool) {
	for _, pr := range pairs {
		if wantOwing(c, pr.means, group) {
			return pr, true
		}
	}
	return wantPair{}, false
}

// wantClaimMeans returns the means that a claim is owed by: the first claim-owing
// means of the claim's own property on c, or else the check's first claim-owing
// means when the claim names no property or its property has none here.
func wantClaimMeans(c SpecCheck, pairs []wantPair, cl Claim) string {
	if cl.Property != "" {
		for _, pr := range pairs {
			if pr.property == cl.Property && wantOwing(c, pr.means, "claim") {
				return pr.means
			}
		}
	}
	first, _ := wantFirst(c, pairs, "claim")
	return first.means
}

// Wants returns what spec check c owes before the freeze: one obligation per
// claim, sound, reference, broken variant, reach class and runs, each listed
// once. A group appears only when some pair of c owes it.
func Wants(p *Plan, c SpecCheck) []Want {
	pairs := wantPairs(p, c)
	var out []Want
	if _, owed := wantFirst(c, pairs, "claim"); owed {
		for _, cl := range c.Claims {
			out = append(out, Want{Obligation: "claim:" + cl.Name, Property: cl.Property, Means: wantClaimMeans(c, pairs, cl)})
		}
	}
	if first, owed := wantFirst(c, pairs, "sound"); owed {
		out = append(out, Want{Obligation: "sound", Means: first.means})
	}
	for _, pr := range pairs {
		if wantOwing(c, pr.means, "reference") {
			out = append(out, Want{Obligation: "reference", Property: pr.property, Means: pr.means})
		}
	}
	if first, owed := wantFirst(c, pairs, "broken"); owed {
		for _, id := range c.Broken {
			out = append(out, Want{Obligation: "broken:" + id, Means: first.means})
		}
	}
	if first, owed := wantFirst(c, pairs, "reach"); owed {
		for _, class := range c.Reach {
			out = append(out, Want{Obligation: "reach:" + class, Means: first.means})
		}
	}
	if first, owed := wantFirst(c, pairs, "runs"); owed {
		out = append(out, Want{Obligation: "runs", Means: first.means})
	}
	return wantDedupe(out)
}

// ImplementationWants returns what the implementation owes spec check c: one
// result for each property that c checks through its run, by the first such
// means.
func ImplementationWants(p *Plan, c SpecCheck) []Want {
	var out []Want
	for _, prop := range p.Properties {
		for _, ev := range prop.By {
			if ev.Check == c.ID && contains(wantImplementing, ev.Means) {
				out = append(out, Want{Obligation: "implementation", Property: prop.ID, Means: ev.Means})
				break
			}
		}
	}
	return out
}

// wantDedupe keeps the first of each (obligation, property) pair, so a means
// shared by two properties, or two broken variants of one name, owe it once.
func wantDedupe(list []Want) []Want {
	type key struct{ obligation, property string }
	seen := map[key]bool{}
	var out []Want
	for _, w := range list {
		k := key{w.Obligation, w.Property}
		if !seen[k] {
			seen[k] = true
			out = append(out, w)
		}
	}
	return out
}
