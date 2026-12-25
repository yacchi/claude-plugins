package plan

import (
	"reflect"
	"strings"
	"testing"
)

// parsePlan is a plan of one package whose spec is a.md, with the given
// top-level keys (each followed by a comma) before the packages key.
func parsePlan(keys string) string {
	return `{` + keys + `"packages":[{"id":"a","spec":"a.md","cls":"light"}]}`
}

// parseExample is the plan shape the spec gives, with neutral names.
const parseExample = `{
  "requirements": [{"id": "R1", "text": "one sentence"}],
  "properties": [{"id": "P1", "requirement": "R1", "text": "one sentence",
                  "by": [{"means": "model-check", "check": "model"}, {"means": "replay", "check": "replay"}]}],
  "spec_checks": [
    {"id": "model", "tool": "checker", "source": "spec/lock.model", "files": ["spec/"], "timeout_seconds": 600, "bound": "3 clients, one crash",
     "claims": [{"property": "P1", "name": "neverTwo"}], "broken": ["ignoreOwner"], "reach": ["contended"],
     "runs": {"file": "spec/runs.jsonl", "count": 40, "steps": 12, "seed": 1}},
    {"id": "replay", "cwd": "go", "run": "go test ./lock", "files": ["spec/runs.jsonl"], "broken": ["ignoreOwner"], "reach": ["contended"]}
  ],
  "packages": [{"id": "a", "spec": "a.md", "cls": "light", "properties": ["P1"], "existing_checks": "x"}]
}`

func TestParseLegacyPlanLoads(t *testing.T) {
	p, err := Load(fixture(t, parsePlan(""), "a.md"))
	if err != nil {
		t.Fatalf("plan without the new keys: %v", err)
	}
	if p.Requirements != nil || p.Properties != nil || p.SpecChecks != nil {
		t.Errorf("absent keys left fields set: %+v %+v %+v", p.Requirements, p.Properties, p.SpecChecks)
	}
	if pkg := p.Packages[0]; pkg.Properties != nil || pkg.ExistingChecks != "" {
		t.Errorf("absent package keys left fields set: %+v %q", pkg.Properties, pkg.ExistingChecks)
	}
	skel := `{"packages":[{"id":"a","spec":"a.md","cls":"light","brief":"b","risks":[],"est_seconds":5,"files_owned":["x"],"verification":"go test ./x"}]}`
	if _, err := LoadSkeleton(fixture(t, skel, "a.md")); err != nil {
		t.Fatalf("skeleton without the new keys: %v", err)
	}
}

func TestParseExampleLoads(t *testing.T) {
	p, err := Load(fixture(t, parseExample, "a.md"))
	if err != nil {
		t.Fatalf("example: %v", err)
	}
	if got := p.Properties[0].By; !reflect.DeepEqual(got, []Evidence{{"model-check", "model"}, {"replay", "replay"}}) {
		t.Errorf("by: %+v", got)
	}
	model, ok := p.SpecCheck("model")
	if !ok || model.Cwd != "." || model.TimeoutSeconds != 600 || model.Tool != "checker" {
		t.Fatalf("model check: %+v", model)
	}
	if !reflect.DeepEqual(model.Claims, []Claim{{Property: "P1", Name: "neverTwo"}}) {
		t.Errorf("claims: %+v", model.Claims)
	}
	if want := (&Runs{File: "spec/runs.jsonl", Count: 40, Steps: 12, Seed: 1}); !reflect.DeepEqual(model.Runs, want) {
		t.Errorf("runs: %+v", model.Runs)
	}
	replay, _ := p.SpecCheck("replay")
	if replay.Cwd != "go" || replay.TimeoutSeconds != 300 || replay.Runs != nil || replay.Run != "go test ./lock" {
		t.Errorf("replay check: %+v", replay)
	}
	if pkg := p.Packages[0]; !reflect.DeepEqual(pkg.Properties, []string{"P1"}) || pkg.ExistingChecks != "x" {
		t.Errorf("package keys: %+v %q", pkg.Properties, pkg.ExistingChecks)
	}
}

func TestParseSpecCheckDefaults(t *testing.T) {
	for _, check := range []string{`{"id":"m"}`, `{"id":"m","cwd":""}`} {
		p, err := Load(fixture(t, parsePlan(`"spec_checks":[`+check+`],`), "a.md"))
		if err != nil {
			t.Fatalf("%s: %v", check, err)
		}
		if c := p.SpecChecks[0]; c.Cwd != "." || c.TimeoutSeconds != 300 {
			t.Errorf("%s: cwd %q timeout %d, want \".\" and 300", check, c.Cwd, c.TimeoutSeconds)
		}
	}
}

func TestParseTimeoutBounds(t *testing.T) {
	for _, n := range []string{"1", "1800"} {
		if _, err := Load(fixture(t, parsePlan(`"spec_checks":[{"id":"m","timeout_seconds":`+n+`}],`), "a.md")); err != nil {
			t.Errorf("timeout %s refused: %v", n, err)
		}
	}
	for _, n := range []string{"0", "1801", "-5"} {
		msg := loadErr(t, parsePlan(`"spec_checks":[{"id":"m","timeout_seconds":`+n+`}],`), "a.md")
		if msg != "spec check m: timeout_seconds must be between 1 and 1800" {
			t.Errorf("timeout %s: %q", n, msg)
		}
	}
	const shape = "plan spec_checks must be a list of {'id': <string>, 'cwd': <string>, 'run': <string>, 'tool': <string>, 'source': <string>, 'bound': <string>, 'timeout_seconds': <int>, 'files': [<string>], 'broken': [<string>], 'reach': [<string>], 'claims': [{'property': <string>, 'role': <string>, 'name': <string>, 'module': <string>, 'statement': <string>}], 'runs': {'file': <string>, 'count': <int>, 'steps': <int>, 'seed': <int>}} objects"
	if msg := loadErr(t, parsePlan(`"spec_checks":[{"id":"m","timeout_seconds":3.0}],`), "a.md"); msg != shape {
		t.Errorf("3.0 is not an integer: %q", msg)
	}
}

func TestParseRefusesUnknownKeysByName(t *testing.T) {
	for _, c := range []struct{ keys, want string }{
		{`"spec_checks":[{"id":"model","timeout":5}],`, "spec check model: unknown key timeout"},
		{`"spec_checks":[{"id":"model","claims":[{"name":"n","statment":"x"}]}],`, "spec check model: unknown key claims.statment"},
		{`"spec_checks":[{"id":"model","runs":{"file":"r","n":3}}],`, "spec check model: unknown key runs.n"},
		{`"properties":[{"id":"P1","requirement":"R1","text":"t","by":[{"means":"replay","chek":"x"}]}],`, "property P1: unknown key by.chek"},
	} {
		if msg := loadErr(t, parsePlan(c.keys), "a.md"); msg != c.want {
			t.Errorf("got %q want %q", msg, c.want)
		}
	}
}

func TestParseMeansAndCheckMayBeMissing(t *testing.T) {
	keys := `"properties":[{"id":"P1","requirement":"R1","text":"t","by":[{"means":"model-check"},{}]}],`
	p, err := Load(fixture(t, parsePlan(keys), "a.md"))
	if err != nil {
		t.Fatalf("a missing means or check must load: %v", err)
	}
	if got := p.Properties[0].By; !reflect.DeepEqual(got, []Evidence{{Means: "model-check"}, {}}) {
		t.Errorf("by: %+v", got)
	}
}

func TestParseIDsAndDuplicates(t *testing.T) {
	long := strings.Repeat("x", 41)
	for _, c := range []struct{ keys, want string }{
		{`"requirements":[{"id":"a b","text":"t"}],`, `invalid requirement id "a b": 1 to 40 letters, digits, "-" or "_"`},
		{`"requirements":[{"id":"` + long + `","text":"t"}],`, `invalid requirement id "` + long + `": 1 to 40 letters, digits, "-" or "_"`},
		{`"requirements":[{"id":"R1","text":"t"},{"id":"R1","text":"u"}],`, "duplicate requirement id: R1"},
		{`"properties":[{"id":"P1","requirement":"R1","text":"t"},{"id":"P1","requirement":"R1","text":"u"}],`, "duplicate property id: P1"},
		{`"properties":[{"id":"P.1","requirement":"R1","text":"t"}],`, `invalid property id "P.1": 1 to 40 letters, digits, "-" or "_"`},
		{`"spec_checks":[{"id":"model"},{"id":"model"}],`, "duplicate spec check id: model"},
		{`"spec_checks":[{"id":"m/x"}],`, `invalid spec check id "m/x": 1 to 40 letters, digits, "-" or "_"`},
	} {
		if msg := loadErr(t, parsePlan(c.keys), "a.md"); msg != c.want {
			t.Errorf("got %q want %q", msg, c.want)
		}
	}
}

func TestParseShapeErrors(t *testing.T) {
	const (
		reqMsg  = "plan requirements must be a list of {'id': <string>, 'text': <string>} objects"
		propMsg = "plan properties must be a list of {'id': <string>, 'requirement': <string>, 'text': <string>, 'by': [{'means': <string>, 'check': <string>}]} objects"
	)
	for _, c := range []struct{ keys, want string }{
		{`"requirements":"x",`, reqMsg},
		{`"requirements":[{"id":"R1"}],`, reqMsg},
		{`"requirements":[{"id":"R1","text":2}],`, reqMsg},
		{`"properties":[{"id":"P1","requirement":"R1","text":"t","by":"x"}],`, propMsg},
		{`"properties":[{"id":"P1","requirement":"R1","text":"t","by":[{"means":1}]}],`, propMsg},
		{`"spec_checks":[{"id":"m","files":"x"}],`, "plan spec_checks must be a list of"},
		{`"spec_checks":[{"id":"m","claims":[{"name":1}]}],`, "plan spec_checks must be a list of"},
		{`"spec_checks":[{"id":"m","runs":{"count":1.5}}],`, "plan spec_checks must be a list of"},
		{`"spec_checks":[{"id":"m","broken":[1]}],`, "plan spec_checks must be a list of"},
	} {
		msg := loadErr(t, parsePlan(c.keys), "a.md")
		if !strings.HasPrefix(msg, c.want) {
			t.Errorf("%s: got %q want prefix %q", c.keys, msg, c.want)
		}
	}
}

func TestParsePackageKeyErrors(t *testing.T) {
	for _, c := range []struct{ entry, want string }{
		{`"properties":"P1"`, "a: properties must be a list of property ids"},
		{`"properties":[1]`, "a: properties must be a list of property ids"},
		{`"existing_checks":1`, "a: existing_checks must be a string"},
	} {
		plan := `{"packages":[{"id":"a","spec":"a.md","cls":"light",` + c.entry + `}]}`
		if msg := loadErr(t, plan, "a.md"); msg != c.want {
			t.Errorf("got %q want %q", msg, c.want)
		}
	}
}

// wantPlanOf builds the plan of the spec's examples: P1 is established by
// model-check on the model check and by replay on the replay check.
func wantPlanOf() (*Plan, SpecCheck, SpecCheck) {
	p := &Plan{Properties: []Property{{ID: "P1", By: []Evidence{{Means: "model-check", Check: "model"}, {Means: "replay", Check: "replay"}}}}}
	model := SpecCheck{
		ID:     "model",
		Claims: []Claim{{Property: "P1", Name: "neverTwo"}},
		Broken: []string{"ignoreOwner"},
		Reach:  []string{"contended"},
		Runs:   &Runs{File: "spec/runs.jsonl", Count: 40, Steps: 12, Seed: 1},
	}
	replay := SpecCheck{ID: "replay", Broken: []string{"ignoreOwner"}, Reach: []string{"contended"}}
	return p, model, replay
}

func wantAssert(t *testing.T, got, want []Want) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

func TestWantsModelCheckAndReplay(t *testing.T) {
	p, model, replay := wantPlanOf()
	wantAssert(t, Wants(p, model), []Want{
		{"claim:neverTwo", "P1", "model-check"},
		{"sound", "", "model-check"},
		{"broken:ignoreOwner", "", "model-check"},
		{"reach:contended", "", "model-check"},
		{"runs", "", "model-check"},
	})
	wantAssert(t, Wants(p, replay), []Want{
		{"reference", "P1", "replay"},
		{"broken:ignoreOwner", "", "replay"},
		{"reach:contended", "", "replay"},
	})
	wantAssert(t, ImplementationWants(p, replay), []Want{{"implementation", "P1", "replay"}})
	if got := ImplementationWants(p, model); len(got) != 0 {
		t.Errorf("model-check owes no implementation result: %+v", got)
	}
}

func TestWantsOwedOncePerName(t *testing.T) {
	p := &Plan{Properties: []Property{
		{ID: "P1", By: []Evidence{{Means: "model-check", Check: "m"}, {Means: "replay", Check: "r"}}},
		{ID: "P2", By: []Evidence{{Means: "replay", Check: "r"}, {Means: "model-check", Check: "m"}}},
	}}
	m := SpecCheck{ID: "m", Claims: []Claim{{Property: "P1", Name: "c1"}, {Property: "P2", Name: "c2"}}}
	wantAssert(t, Wants(p, m), []Want{
		{"claim:c1", "P1", "model-check"},
		{"claim:c2", "P2", "model-check"},
		{"sound", "", "model-check"},
	})
	r := SpecCheck{ID: "r", Broken: []string{"b", "b"}}
	wantAssert(t, Wants(p, r), []Want{
		{"reference", "P1", "replay"},
		{"reference", "P2", "replay"},
		{"broken:b", "", "replay"},
	})
}

func TestWantsJudgeGetsBothParts(t *testing.T) {
	p := &Plan{Properties: []Property{{ID: "P1", By: []Evidence{{Means: "judge", Check: "j"}}}}}
	j := SpecCheck{
		ID:     "j",
		Claims: []Claim{{Property: "P1", Name: "fits"}, {Role: "reviewer", Name: "role"}},
		Broken: []string{"b"},
		Reach:  []string{"r"},
		Runs:   &Runs{File: "x"},
	}
	wantAssert(t, Wants(p, j), []Want{
		{"claim:fits", "P1", "judge"},
		{"claim:role", "", "judge"},
		{"sound", "", "judge"},
		{"reference", "P1", "judge"},
		{"broken:b", "", "judge"},
		{"reach:r", "", "judge"},
	})
}

func TestWantsProofAndNothing(t *testing.T) {
	p := &Plan{Properties: []Property{
		{ID: "P1", By: []Evidence{{Means: "proof", Check: "pf"}, {Means: "types", Check: "ty"}}},
	}}
	pf := SpecCheck{ID: "pf", Claims: []Claim{{Property: "P1", Name: "lemma"}}, Broken: []string{"b"}, Reach: []string{"r"}}
	wantAssert(t, Wants(p, pf), []Want{{"claim:lemma", "P1", "proof"}, {"sound", "", "proof"}})
	ty := SpecCheck{ID: "ty", Broken: []string{"b"}}
	if got := Wants(p, ty); len(got) != 0 {
		t.Errorf("types owes nothing: %+v", got)
	}
	wantAssert(t, ImplementationWants(p, ty), []Want{{"implementation", "P1", "types"}})
}

func TestWantsRunsNeedRunsFile(t *testing.T) {
	p := &Plan{Properties: []Property{{ID: "P1", By: []Evidence{{Means: "model-check", Check: "m"}}}}}
	m := SpecCheck{ID: "m"}
	wantAssert(t, Wants(p, m), []Want{{"sound", "", "model-check"}})
}
