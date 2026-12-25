package planning

import (
	"testing"
	"time"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/plan"
)

// A live integrator owns the specs, so answers must not restart the planner
// under it.
func TestNextAnswersWaitWhileIntegrating(t *testing.T) {
	cfg := nextTestConfig(0)
	planPath := nextPlanOf(t, nextGroup("s", "standard", 5, nil)...)
	nextReviewed(t, planPath, 1, "accept")
	nextReachIntegration(t, cfg, planPath)

	step, _ := nextRun(t, cfg, planPath, NextInput{Answers: "answers.md"}, nextNow.Add(2*time.Minute))
	if step.Step != "wait" {
		t.Fatalf("answers during integration = %s %v, want wait", step.Step, step.Reasons)
	}
}

// A writer stored by an older version has no packages or specs; its re-issue
// still has the current writer shape.
func TestNextOldStoredWriterReissuedWithPackages(t *testing.T) {
	cfg := nextTestConfig(8)
	planPath := nextTestPlan(t, "a")
	nextReviewed(t, planPath, 1, "accept")
	p, err := plan.LoadSkeleton(planPath)
	if err != nil {
		t.Fatal(err)
	}
	st, err := Load(planPath)
	if err != nil {
		t.Fatal(err)
	}
	st.Specs["a"] = SpecRecord{Hash: EntryHash(p, p.Packages[0]), Attempts: 1, InFlight: true, IssuedAt: nextNow.Unix(),
		Writer: &Writer{ID: "a", Model: "sonnet", Effort: "medium", Description: "spec a", Prompt: "old"}}
	if err := Save(planPath, st); err != nil {
		t.Fatal(err)
	}

	step, _ := nextRun(t, cfg, planPath, NextInput{}, nextNow.Add(time.Minute))
	if len(step.Writers) != 1 || len(step.Writers[0].Packages) != 1 || len(step.Writers[0].Specs) != 1 || step.Writers[0].Prompt != "old" {
		t.Fatalf("re-issued old writer = %+v, want one package, one spec, the stored prompt", step.Writers)
	}
}

// The integrator's return is recorded even when the call answers something
// else first, and a done plan that is integrated again is not done meanwhile.
func TestNextIntegratorReturnSurvivesAnEarlyAnswer(t *testing.T) {
	cfg := nextTestConfig(0)
	planPath := nextPlanOf(t, nextGroup("s", "standard", 5, nil)...)
	nextReviewed(t, planPath, 1, "accept")
	nextReachIntegration(t, cfg, planPath)

	step, st := nextRun(t, cfg, planPath, NextInput{Returned: []string{"@integrate"}, Answers: "answers.md"}, nextNow.Add(2*time.Minute))
	if step.Step != "skeleton" || st.Integration.InFlight || st.Done {
		t.Fatalf("step %s, integrator in flight %v, done %v", step.Step, st.Integration.InFlight, st.Done)
	}
}
