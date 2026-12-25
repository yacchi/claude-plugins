package plan

import (
	"strings"
	"testing"
)

// ruleTools are the formal tools of the rule tests: one that proves, one that
// solves and cannot generate runs, one that model-checks and generates runs,
// and one that judges and generates runs.
func ruleTools() []ToolInfo {
	return []ToolInfo{
		{ID: "a", Means: []string{"proof"}},
		{ID: "b", Means: []string{"solver"}},
		{ID: "c", Means: []string{"model-check", "proof"}, Runs: true},
		{ID: "d", Means: []string{"judge"}, Runs: true},
	}
}

// ruleValid is a complete plan: one requirement, one pbt property that the
// package lists, and the spec check that establishes it.
func ruleValid() *Plan {
	return &Plan{
		Requirements: []Requirement{{ID: "R1", Text: "one owner at a time"}},
		Properties: []Property{{ID: "P1", Requirement: "R1", Text: "no two owners",
			By: []Evidence{{Means: "pbt", Check: "x"}}}},
		SpecChecks: []SpecCheck{{ID: "x", Run: "go test ./x", Files: []string{"x/"},
			Broken: []string{"skip"}, Reach: []string{"contended"}}},
		Packages: []Package{{ID: "p", FilesOwned: []string{"src/a.go"}, Properties: []string{"P1"}}},
	}
}

// ruleModelCheck adds a model-check of P1 by check m, which generates runs into
// x/runs.jsonl, and a replay of those runs by check x. The plan is complete.
func ruleModelCheck(p *Plan) {
	p.Properties[0].By = []Evidence{{Means: "pbt", Check: "x"}, {Means: "replay", Check: "x"}, {Means: "model-check", Check: "m"}}
	p.SpecChecks = append(p.SpecChecks, SpecCheck{ID: "m", Tool: "c", Source: "x/lock.qnt", Bound: "3 clients",
		Files: []string{"x/"}, Broken: []string{"ignoreOwner"}, Reach: []string{"contended"},
		Claims: []Claim{{Property: "P1", Name: "neverTwo"}},
		Runs:   &Runs{File: "x/runs.jsonl", Count: 40, Steps: 12, Seed: 1}})
}

// ruleModelOnly is a model-check of P1 by check m with its tool and claim, but
// no runs and no code means: the requirement is then checked on the design only.
func ruleModelOnly(p *Plan) {
	p.Properties[0].By = []Evidence{{Means: "model-check", Check: "m"}}
	p.SpecChecks = []SpecCheck{{ID: "m", Tool: "c", Source: "x/lock.qnt", Bound: "3 clients",
		Files: []string{"x/"}, Broken: []string{"ignoreOwner"}, Reach: []string{"contended"},
		Claims: []Claim{{Property: "P1", Name: "neverTwo"}}}}
}

// ruleCase is one plan change and the findings it must produce; with no want
// the plan must be clean. tools defaults to ruleTools.
type ruleCase struct {
	name   string
	mutate func(p *Plan)
	tools  []ToolInfo
	want   []string
}

// ruleCases lists the findings the rules give, one per case, and the plans
// that must pass. Each case names the mistake it guards against.
func ruleCases() []ruleCase {
	const noMeans = "property P1 has no means; pick the lightest that can establish it: types, static, tests, pbt, stateful-pbt, judge, replay, model-check, solver, proof"
	const frozen = "a wrong spec comes back by ESCALATE, never by an edit"
	return []ruleCase{
		{name: "complete plan", mutate: func(p *Plan) {}},
		{name: "directory source without its slash is under its files",
			mutate: func(p *Plan) { p.SpecChecks[0].Source = "x" }},
		{name: "requirement without property", mutate: func(p *Plan) {
			p.Requirements = append(p.Requirements, Requirement{ID: "R2", Text: "t"})
		}, want: []string{"requirement R2 has no property"}},
		{name: "requirement checked only on the design", mutate: ruleModelOnly,
			want: []string{"requirement R1 is checked only on the design; give one of its properties a means that looks at the code: types, static, tests, pbt, stateful-pbt, judge, replay"}},
		{name: "requirement with design and code means", mutate: ruleModelCheck},
		{name: "property without means", mutate: func(p *Plan) { p.Properties[0].By = nil },
			want: []string{noMeans}},
		{name: "property with an empty means", mutate: func(p *Plan) {
			p.Properties[0].By = []Evidence{{Means: "", Check: "x"}}
		}, want: []string{noMeans}},
		{name: "property with unknown means", mutate: func(p *Plan) {
			p.Properties[0].By = []Evidence{{Means: "foo", Check: "x"}}
		}, want: []string{"property P1 has unknown means foo; use one of types, static, tests, pbt, stateful-pbt, judge, replay, model-check, solver, proof"}},
		{name: "property names unknown spec check", mutate: func(p *Plan) {
			p.Properties[0].By = []Evidence{{Means: "pbt", Check: "foo"}}
		}, want: []string{"property P1 names unknown spec check foo"}},
		{name: "property names unknown requirement", mutate: func(p *Plan) {
			p.Properties[0].Requirement = "R9"
		}, want: []string{"property P1 names unknown requirement R9"}},
		{name: "property listed by no package", mutate: func(p *Plan) {
			p.Packages[0].Properties = nil
			p.Packages[0].ExistingChecks = "the pbt check is written by hand"
		}, want: []string{"property P1 is listed by no package"}},
		{name: "package with neither properties nor reason", mutate: func(p *Plan) {
			p.Packages[0].Properties = nil
		}, want: []string{"package p lists no property and gives no existing_checks reason"}},
		{name: "package with blank reason", mutate: func(p *Plan) {
			p.Packages[0].Properties = nil
			p.Packages[0].ExistingChecks = "   "
		}, want: []string{"package p lists no property and gives no existing_checks reason"}},
		{name: "package with properties and reason", mutate: func(p *Plan) {
			p.Packages[0].ExistingChecks = "the repo's tests cover it"
		}, want: []string{"package p has both properties and existing_checks; keep one"}},
		{name: "package lists unknown property", mutate: func(p *Plan) {
			p.Packages[0].Properties = []string{"P1", "P9"}
		}, want: []string{"package p lists unknown property P9"}},
		{name: "package owns a frozen file", mutate: func(p *Plan) {
			p.Packages[0].FilesOwned = []string{"x/a.go"}
		}, want: []string{"package p owns frozen path x/ of spec check x; " + frozen}},
		{name: "package owns a frozen directory", mutate: func(p *Plan) {
			p.SpecChecks[0].Files = []string{"x/a.go"}
			p.Packages[0].FilesOwned = []string{"x/"}
		}, want: []string{"package p owns frozen path x/a.go of spec check x; " + frozen}},
		{name: "sibling directory is not frozen", mutate: func(p *Plan) {
			p.SpecChecks[0].Files = []string{"src/"}
			p.Packages[0].FilesOwned = []string{"src2/x"}
		}},
		{name: "check used by no property", mutate: func(p *Plan) {
			p.SpecChecks = append(p.SpecChecks, SpecCheck{ID: "y", Run: "true", Files: []string{"y/"}, Broken: []string{"b"}, Reach: []string{"r"}})
		}, want: []string{"spec check y is used by no property"}},
		{name: "pbt check with nothing", mutate: func(p *Plan) {
			p.SpecChecks[0] = SpecCheck{ID: "x"}
		}, want: []string{"spec check x (pbt) needs run, files, broken, reach"}},
		{name: "tests check with files", mutate: func(p *Plan) {
			p.Properties[0].By = []Evidence{{Means: "tests", Check: "x"}}
		}, want: []string{"spec check x (tests) has files, but nothing is checked before the freeze: leave them out"}},
		{name: "unknown tool", mutate: func(p *Plan) {
			p.SpecChecks[0].Tool = "foo"
		}, want: []string{"spec check x names unknown tool foo; agent-exec knows a, b, c, d"}},
		{name: "tool cannot do the means", mutate: func(p *Plan) {
			p.Properties[0].By = []Evidence{{Means: "solver", Check: "x"}}
			p.SpecChecks[0].Tool = "a"
		}, want: []string{"spec check x: tool a cannot do solver; use b"}},
		{name: "no tool can do the means", mutate: func(p *Plan) {
			p.Properties[0].By = []Evidence{{Means: "solver", Check: "x"}}
			p.SpecChecks[0].Tool = "a"
		}, tools: []ToolInfo{{ID: "a", Means: []string{"proof"}}}, want: []string{"spec check x: tool a cannot do solver; use another means"}},
		{name: "model check without a claim", mutate: func(p *Plan) {
			ruleModelCheck(p)
			p.SpecChecks[1].Claims = nil
		}, want: []string{"spec check m has no claim for property P1"}},
		{name: "claim names unknown property", mutate: func(p *Plan) {
			ruleModelCheck(p)
			p.SpecChecks[1].Claims = []Claim{{Property: "P1", Name: "neverTwo"}, {Property: "P9", Name: "neverTwo"}}
		}, want: []string{"spec check m: claim neverTwo names unknown property P9"}},
		{name: "judge needs every role", mutate: func(p *Plan) {
			p.Properties[0].By = []Evidence{{Means: "judge", Check: "x"}}
			p.SpecChecks[0].Tool = "d"
			p.SpecChecks[0].Source = "x/judge.go"
		}, want: []string{
			"spec check x (judge) needs a claim with role equivalence",
			"spec check x (judge) needs a claim with role consistent",
			"spec check x (judge) needs a claim with role nonvacuous",
		}},
		{name: "replay without generated runs", mutate: func(p *Plan) {
			p.Properties[0].By = []Evidence{{Means: "replay", Check: "x"}}
		}, want: []string{"spec check x (replay) has no generated runs among its files: add the runs file of a model-check"}},
		{name: "replay with the runs of a model check", mutate: ruleModelCheck},
		{name: "tool cannot generate runs", mutate: func(p *Plan) {
			p.SpecChecks[0].Tool = "b"
			p.SpecChecks[0].Runs = &Runs{File: "x/runs.jsonl", Count: 1, Steps: 1, Seed: 1}
		}, want: []string{"spec check x: tool b cannot generate runs"}},
		{name: "source not under its files", mutate: func(p *Plan) {
			p.SpecChecks[0].Source = "spec/lock.qnt"
		}, want: []string{"spec check x: source spec/lock.qnt is not under its files"}},
		{name: "runs file not under its files", mutate: func(p *Plan) {
			p.SpecChecks[0].Runs = &Runs{File: "out/runs.jsonl", Count: 1, Steps: 1, Seed: 1}
		}, want: []string{"spec check x: runs file out/runs.jsonl is not under its files"}},
	}
}

// TestRulesFindings runs each case of ruleCases: a clean plan must give nil, and
// a broken one must give every finding it names.
func TestRulesFindings(t *testing.T) {
	for _, c := range ruleCases() {
		t.Run(c.name, func(t *testing.T) {
			p := ruleValid()
			c.mutate(p)
			tools := c.tools
			if tools == nil {
				tools = ruleTools()
			}
			err := CheckVerification(p, tools)
			if len(c.want) == 0 {
				if err != nil {
					t.Fatalf("want no finding, got %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("want findings %q, got nil", c.want)
			}
			for _, w := range c.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("finding %q missing from %q", w, err.Error())
				}
			}
		})
	}
}

// TestRulesCollectsEveryFinding checks that a plan with several problems lists
// all of them, joined by "; ", as an *Error.
func TestRulesCollectsEveryFinding(t *testing.T) {
	p := ruleValid()
	p.Requirements = append(p.Requirements, Requirement{ID: "R2", Text: "t"})
	p.Packages[0].Properties = nil
	err := CheckVerification(p, ruleTools())
	if _, ok := err.(*Error); !ok {
		t.Fatalf("want *Error, got %T (%v)", err, err)
	}
	got := strings.Split(err.Error(), "; ")
	if len(got) != 3 {
		t.Fatalf("want 3 findings, got %d: %q", len(got), got)
	}
	if got[0] != "requirement R2 has no property" {
		t.Errorf("first finding = %q, want the requirement finding", got[0])
	}
}
