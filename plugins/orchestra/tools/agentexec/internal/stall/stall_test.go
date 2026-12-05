package stall

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/config"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/fsutil"
)

var t0 = time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)

// fixture: a state dir, a subagents dir, and helpers to write transcripts
// and meta files with chosen modification times.
type fixture struct {
	t    *testing.T
	subs string
	last time.Time // the last check, which the next one ticks on from
}

func newFixture(t *testing.T) *fixture {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("ORCHESTRA_STALL_GUARD", "")
	t.Setenv("ORCHESTRA_ENFORCEMENT", "")
	subs := filepath.Join(t.TempDir(), "subagents")
	if err := os.MkdirAll(subs, 0o755); err != nil {
		t.Fatal(err)
	}
	return &fixture{t: t, subs: subs, last: t0}
}

func (f *fixture) transcript(id string, mtime time.Time) string {
	p := filepath.Join(f.subs, "agent-"+id+".jsonl")
	if err := os.WriteFile(p, []byte(`{"type":"user","cwd":"/nowhere","message":{"content":"do the work"}}`+"\n"), 0o644); err != nil {
		f.t.Fatal(err)
	}
	if err := os.Chtimes(p, mtime, mtime); err != nil {
		f.t.Fatal(err)
	}
	return p
}

func (f *fixture) meta(id, parent string) {
	p := filepath.Join(f.subs, "agent-"+id+".meta.json")
	if err := os.WriteFile(p, []byte(`{"agentType":"x","parentAgentId":"`+parent+`"}`), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) register(id, prompt string) Entry {
	e, err := Register(Spawn{Session: "s1", Agent: id, Type: "general-purpose", Description: "work " + id, Prompt: prompt, Background: true, At: t0})
	if err != nil {
		f.t.Fatal(err)
	}
	return e
}

// fixtureStep is how far apart the fixture's checks are: under suspendGap,
// so a jump in time is never a suspension, and few enough checks to stay fast.
const fixtureStep = 4 * time.Minute

// check runs the check every fixtureStep from the last one up to now (a
// longer gap is a suspension), and returns every action of those checks with
// the last one's count.
func (f *fixture) check(now time.Time, states ...AgentState) Result {
	all := Result{Actions: []Action{}}
	for at := f.last.Add(fixtureStep); at.Before(now); at = at.Add(fixtureStep) {
		all.Actions = append(all.Actions, f.checkOnce(at, states...).Actions...)
	}
	r := f.checkOnce(now, states...)
	all.Actions = append(all.Actions, r.Actions...)
	all.Watching = r.Watching
	return all
}

// checkOnce is one check at now, however long after the last one.
func (f *fixture) checkOnce(now time.Time, states ...AgentState) Result {
	res, err := Check("s1", states, DefaultSettings(), Env{
		Now:          now,
		SubagentsDir: f.subs,
		WriteHandoff: func(e Entry, _ Facts) string { return "/h/stall-" + e.Agent + ".md" },
	})
	if err != nil {
		f.t.Fatal(err)
	}
	if now.After(f.last) {
		f.last = now
	}
	return res
}

func kinds(r Result) []string {
	var out []string
	for _, a := range r.Actions {
		out = append(out, a.Kind)
	}
	return out
}

func eq(t *testing.T, got, want []string) {
	t.Helper()
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("actions = %v, want %v", got, want)
	}
}

func TestRunningAgentStallsAfterLimitOnce(t *testing.T) {
	f := newFixture(t)
	f.register("a1", "")
	f.transcript("a1", t0.Add(time.Minute))
	run := AgentState{ID: "a1", Status: "running"}
	eq(t, kinds(f.check(t0.Add(20*time.Minute), run)), nil)
	r := f.check(t0.Add(21*time.Minute), run)
	eq(t, kinds(r), []string{"stall"})
	if !strings.Contains(r.Actions[0].Prompt, "TaskStop (task_id a1)") || r.Actions[0].Handoff != "/h/stall-a1.md" {
		t.Fatalf("prompt/handoff = %q / %q", r.Actions[0].Prompt, r.Actions[0].Handoff)
	}
	eq(t, kinds(f.check(t0.Add(25*time.Minute), run)), nil)
	// no reaction for escalate_minutes after the stall: the person is told, once
	eq(t, kinds(f.check(t0.Add(36*time.Minute), run)), []string{"escalate"})
	eq(t, kinds(f.check(t0.Add(50*time.Minute), run)), nil)
}

func TestWaitingOnOwnBackgroundWorkUsesShorterLimit(t *testing.T) {
	f := newFixture(t)
	f.register("a1", "")
	f.transcript("a1", t0)
	r := f.check(t0.Add(10*time.Minute), AgentState{ID: "a1", Status: "waiting"})
	eq(t, kinds(r), []string{"stall"})
	if !strings.Contains(r.Actions[0].Prompt, "waiting on its own background work") {
		t.Fatalf("prompt = %q", r.Actions[0].Prompt)
	}
}

func TestBusyDescendantKeepsParentAlive(t *testing.T) {
	f := newFixture(t)
	f.register("p", "")
	f.transcript("p", t0)
	f.meta("c", "p")
	f.meta("g", "c")
	// the grandchild's transcript moved recently: the parent is not stalled
	// though its own transcript is an hour old
	f.transcript("c", t0)
	f.transcript("g", t0.Add(55*time.Minute))
	states := []AgentState{{ID: "p", Status: "waiting"}, {ID: "c", Status: "waiting", ParentID: "p"}, {ID: "g", Status: "running", ParentID: "c"}}
	eq(t, kinds(f.check(t0.Add(60*time.Minute), states...)), nil)
	// the busy child keeps the normal limit, not the waiting one
	eq(t, kinds(f.check(t0.Add(70*time.Minute), states...)), nil)
	eq(t, kinds(f.check(t0.Add(76*time.Minute), states...)), []string{"stall"})
}

func TestSymlinkedTranscriptUsesTargetTime(t *testing.T) {
	f := newFixture(t)
	f.register("a1", "")
	target := filepath.Join(t.TempDir(), "real.jsonl")
	if err := os.WriteFile(target, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fresh := t0.Add(30 * time.Minute)
	if err := os.Chtimes(target, fresh, fresh); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(f.subs, "agent-a1.jsonl")); err != nil {
		t.Fatal(err)
	}
	eq(t, kinds(f.check(t0.Add(40*time.Minute), AgentState{ID: "a1", Status: "running"})), nil)
}

func TestEndedOrMissingAgentIsDropped(t *testing.T) {
	f := newFixture(t)
	f.register("a1", "")
	f.register("a2", "")
	r := f.check(t0.Add(2*time.Hour), AgentState{ID: "a1", Status: "completed"})
	eq(t, kinds(r), nil)
	if r.Watching != 0 {
		t.Fatalf("watching = %d", r.Watching)
	}
	// a resume re-registers the agent: it is watched again
	f.register("a1", "")
	if r := f.check(t0.Add(time.Minute), AgentState{ID: "a1", Status: "running"}); r.Watching != 1 {
		t.Fatalf("watching after resume = %d", r.Watching)
	}
}

func TestRecoveryClearsStall(t *testing.T) {
	f := newFixture(t)
	f.register("a1", "")
	f.transcript("a1", t0)
	run := AgentState{ID: "a1", Status: "running"}
	eq(t, kinds(f.check(t0.Add(21*time.Minute), run)), []string{"stall"})
	f.transcript("a1", t0.Add(22*time.Minute))
	eq(t, kinds(f.check(t0.Add(23*time.Minute), run)), []string{"recovered"})
	eq(t, kinds(f.check(t0.Add(43*time.Minute), run)), []string{"stall"})
}

func TestReplacementChainEscalatesOnSecondFailedHandoff(t *testing.T) {
	f := newFixture(t)
	f.register("a1", "")
	f.transcript("a1", t0)
	eq(t, kinds(f.check(t0.Add(21*time.Minute), AgentState{ID: "a1", Status: "running"})), []string{"stall"})
	// the instructor stops a1 and starts a2 from its handoff
	e2 := f.register("a2", "Read /x/handoffs/s1/stall-a1.md first.")
	if e2.Replaces != "a1" || e2.Attempt != 1 {
		t.Fatalf("a2 = %+v", e2)
	}
	f.transcript("a2", t0)
	r := f.check(t0.Add(21*time.Minute), AgentState{ID: "a1", Status: "killed"}, AgentState{ID: "a2", Status: "running"})
	eq(t, kinds(r), []string{"stall"}) // first failed handoff: the instructor again
	e3 := f.register("a3", "handoff: /x/handoffs/s1/stall-a2.md")
	if e3.Attempt != 2 {
		t.Fatalf("a3 = %+v", e3)
	}
	f.transcript("a3", t0)
	r = f.check(t0.Add(21*time.Minute), AgentState{ID: "a2", Status: "killed"}, AgentState{ID: "a3", Status: "running"})
	eq(t, kinds(r), []string{"stall", "escalate"})
	if !strings.Contains(r.Actions[0].Prompt, "the person has been notified") || !strings.Contains(r.Actions[1].Notify, "after 2 handoffs") {
		t.Fatalf("notify = %q", r.Actions[1].Notify)
	}
}

func TestNoLedgerAndOffWatchNothing(t *testing.T) {
	f := newFixture(t)
	if r := f.check(t0, AgentState{ID: "zz", Status: "running"}); r.Watching != 0 || len(r.Actions) != 0 {
		t.Fatalf("no ledger: %+v", r)
	}
	if _, err := os.Stat(ledgerPath("s1")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a check created the ledger: %v", err)
	}
	f.register("a1", "")
	s := DefaultSettings()
	s.Off = true
	if r, _ := Check("s1", []AgentState{{ID: "a1", Status: "running"}}, s, Env{Now: t0.Add(time.Hour)}); len(r.Actions) != 0 {
		t.Fatalf("off: %+v", r)
	}
}

func TestSettingsFrom(t *testing.T) {
	t.Setenv("ORCHESTRA_STALL_GUARD", "")
	t.Setenv("ORCHESTRA_ENFORCEMENT", "")
	cfg := func(v any) *config.Resolved {
		return &config.Resolved{Values: map[string]any{"enforcement": map[string]any{"stall": v}}}
	}
	if s := SettingsFrom(cfg("off")); !s.Off {
		t.Fatal("off string")
	}
	if s := SettingsFrom(cfg(false)); !s.Off {
		t.Fatal("false")
	}
	s := SettingsFrom(cfg(map[string]any{"minutes": int64(30), "waiting_minutes": 0.5, "escalate_minutes": "x", "notify_after_handoffs": int64(3)}))
	if s.Off || s.Stall != 30*time.Minute || s.Waiting != 30*time.Second || s.Escalate != 15*time.Minute || s.NotifyAfterHandoffs != 3 {
		t.Fatalf("object: %+v", s)
	}
	// read as the other guards read their switches: exactly off
	t.Setenv("ORCHESTRA_ENFORCEMENT", "OFF")
	if s := SettingsFrom(cfg(map[string]any{})); s.Off {
		t.Fatal("OFF is not off for the other guards")
	}
	t.Setenv("ORCHESTRA_ENFORCEMENT", "off")
	if s := SettingsFrom(cfg(map[string]any{})); !s.Off {
		t.Fatal("ORCHESTRA_ENFORCEMENT=off")
	}
	t.Setenv("ORCHESTRA_ENFORCEMENT", "")
	t.Setenv("ORCHESTRA_STALL_GUARD", "off")
	if s := SettingsFrom(cfg(map[string]any{})); !s.Off {
		t.Fatal("env off")
	}
}

func TestAckHoldsOffUntilSnoozeEnds(t *testing.T) {
	f := newFixture(t)
	f.register("a1", "")
	f.transcript("a1", t0)
	run := AgentState{ID: "a1", Status: "running"}
	r := f.check(t0.Add(21*time.Minute), run)
	eq(t, kinds(r), []string{"stall"})
	if !strings.Contains(r.Actions[0].Prompt, "agent-exec hook stall-ack --session s1 --agent a1") {
		t.Fatalf("prompt lacks the ack command: %q", r.Actions[0].Prompt)
	}
	if ok, err := Ack("s1", "a1", 60*time.Minute, t0.Add(22*time.Minute)); !ok || err != nil {
		t.Fatalf("ack = %v, %v", ok, err)
	}
	// no escalation while snoozed
	eq(t, kinds(f.check(t0.Add(40*time.Minute), run)), nil)
	eq(t, kinds(f.check(t0.Add(81*time.Minute), run)), nil)
	eq(t, kinds(f.check(t0.Add(83*time.Minute), run)), []string{"stall"})
	if ok, _ := Ack("s1", "nobody", time.Minute, t0); ok {
		t.Fatal("ack of an unknown agent")
	}
}

func TestNestedWorkflowTranscriptCountsAsActivity(t *testing.T) {
	f := newFixture(t)
	f.register("p", "")
	f.transcript("p", t0)
	nested := filepath.Join(f.subs, "workflows", "wf_1")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nested, "agent-w.meta.json"), []byte(`{"parentAgentId":"p"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	wf := filepath.Join(nested, "agent-w.jsonl")
	if err := os.WriteFile(wf, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fresh := t0.Add(50 * time.Minute)
	if err := os.Chtimes(wf, fresh, fresh); err != nil {
		t.Fatal(err)
	}
	eq(t, kinds(f.check(t0.Add(55*time.Minute), AgentState{ID: "p", Status: "waiting"})), nil)
}

func TestRegisterExpiresOldLedgers(t *testing.T) {
	f := newFixture(t)
	f.register("a1", "")
	old := ledgerPath("s1")
	week := t0.Add(-8 * 24 * time.Hour)
	if err := os.Chtimes(old, week, week); err != nil {
		t.Fatal(err)
	}
	if _, err := Register(Spawn{Session: "s2", Agent: "b1", At: t0}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old ledger kept: %v", err)
	}
	if _, err := os.Stat(ledgerPath("s2")); err != nil {
		t.Fatalf("new ledger: %v", err)
	}
}

func TestPromptNamesThePluginLauncher(t *testing.T) {
	t.Setenv("ORCHESTRA_AGENT_EXEC", "/p/bin/agent-exec")
	a := stallAction("s1", &Entry{Agent: "a1"}, Facts{Limit: time.Minute}, DefaultSettings())
	if !strings.Contains(a.Prompt, "`/p/bin/agent-exec hook stall-ack --session s1 --agent a1") {
		t.Fatalf("prompt = %q", a.Prompt)
	}
}

func TestWaitingChildDoesNotKeepParentOnLongLimit(t *testing.T) {
	f := newFixture(t)
	f.register("p", "")
	f.transcript("p", t0)
	f.meta("c", "p")
	f.transcript("c", t0)
	// the child itself waits on a hung background command: the parent gets the short limit
	states := []AgentState{{ID: "p", Status: "waiting"}, {ID: "c", Status: "waiting", ParentID: "p"}}
	eq(t, kinds(f.check(t0.Add(10*time.Minute), states...)), []string{"stall"})
}

func TestHandedBackParentWithStuckChildStaysWatched(t *testing.T) {
	f := newFixture(t)
	f.register("p", "")
	f.transcript("p", t0)
	f.meta("c", "p")
	f.transcript("c", t0)
	states := []AgentState{{ID: "p", Status: "completed"}, {ID: "c", Status: "waiting", ParentID: "p"}}
	if r := f.check(t0.Add(5*time.Minute), states...); r.Watching != 1 {
		t.Fatalf("watching = %d", r.Watching)
	}
	r := f.check(t0.Add(10*time.Minute), states...)
	eq(t, kinds(r), []string{"stall"})
	if !strings.Contains(r.Actions[0].Prompt, "TaskStop (task_id c)") || !strings.Contains(r.Actions[0].Prompt, "handed back") {
		t.Fatalf("prompt = %q", r.Actions[0].Prompt)
	}
	// once the child is gone too, the entry ends
	if r := f.check(t0.Add(11*time.Minute), AgentState{ID: "p", Status: "completed"}); r.Watching != 0 {
		t.Fatalf("watching after the child ended = %d", r.Watching)
	}
}

func TestFreshRegistrationMissingFromStatesIsKept(t *testing.T) {
	f := newFixture(t)
	f.register("a1", "")
	// the list was taken before the spawn registered
	if r := f.check(t0.Add(30 * time.Second)); r.Watching != 1 {
		t.Fatalf("watching = %d", r.Watching)
	}
	if r := f.check(t0.Add(time.Minute), AgentState{ID: "a1", Status: "running"}); r.Watching != 1 {
		t.Fatalf("watching once listed = %d", r.Watching)
	}
	// past the grace an absent agent ends
	if r := f.check(t0.Add(3 * time.Minute)); r.Watching != 0 {
		t.Fatalf("watching after grace = %d", r.Watching)
	}
}

func TestExpireKeepsTheLockOfALiveLedger(t *testing.T) {
	f := newFixture(t)
	f.register("a1", "")
	lock := ledgerPath("s1") + ".lock"
	week := t0.Add(-8 * 24 * time.Hour)
	// flock never touches the lock file's time
	if err := os.Chtimes(lock, week, week); err != nil {
		t.Fatal(err)
	}
	expire(t0)
	if _, err := os.Stat(lock); err != nil {
		t.Fatalf("the lock of a live ledger was removed: %v", err)
	}
	if err := os.Chtimes(ledgerPath("s1"), week, week); err != nil {
		t.Fatal(err)
	}
	expire(t0)
	if _, err := os.Stat(lock); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the lock of an expired ledger was kept: %v", err)
	}
}

func TestPromptNamingAHandoffOfAnAgentThatNeverStalledDoesNotLink(t *testing.T) {
	f := newFixture(t)
	f.register("a1", "")
	if e := f.register("r1", "review /x/handoffs/s1/stall-a1.md"); e.Replaces != "" || e.Attempt != 0 {
		t.Fatalf("r1 = %+v", e)
	}
}

func readLedger(t *testing.T) Ledger {
	t.Helper()
	data, err := os.ReadFile(ledgerPath("s1"))
	if err != nil {
		t.Fatal(err)
	}
	var l Ledger
	if err := json.Unmarshal(data, &l); err != nil {
		t.Fatal(err)
	}
	return l
}

func TestHandoffIsWrittenOutsideTheLockAfterTheStallIsRecorded(t *testing.T) {
	f := newFixture(t)
	f.register("a1", "")
	f.transcript("a1", t0)
	f.check(t0.Add(19*time.Minute), AgentState{ID: "a1", Status: "running"})
	probed := false
	res, err := Check("s1", []AgentState{{ID: "a1", Status: "running"}}, DefaultSettings(), Env{
		Now:          t0.Add(21 * time.Minute),
		SubagentsDir: f.subs,
		WriteHandoff: func(e Entry, _ Facts) string {
			probed = true
			// a slow probe here must not hold the ledger: a spawn registers meanwhile
			unlock, err := fsutil.Lock(ledgerPath("s1")+".lock", fsutil.Exclusive, 0)
			if err != nil {
				t.Errorf("the ledger is locked while the handoff is written: %v", err)
			} else {
				_ = unlock()
			}
			// and the stall is already on disk, should the check die here
			if l := readLedger(t); l.Entries[0].StalledAt == nil {
				t.Error("StalledAt is not recorded before the handoff is written")
			}
			return "/h/stall-a1.md"
		},
	})
	if err != nil || !probed {
		t.Fatalf("err %v, probed %v", err, probed)
	}
	eq(t, kinds(res), []string{"stall"})
	if e := readLedger(t).Entries[0]; !e.Signaled || e.Handoff != "/h/stall-a1.md" {
		t.Fatalf("after the check: %+v", e)
	}
}

func TestStallIsToldWithoutAHandoff(t *testing.T) {
	f := newFixture(t)
	f.register("a1", "")
	f.transcript("a1", t0)
	f.check(t0.Add(19*time.Minute), AgentState{ID: "a1", Status: "running"})
	res, err := Check("s1", []AgentState{{ID: "a1", Status: "running"}}, DefaultSettings(), Env{
		Now:          t0.Add(21 * time.Minute),
		SubagentsDir: f.subs,
		WriteHandoff: func(Entry, Facts) string { return "" },
	})
	if err != nil {
		t.Fatal(err)
	}
	eq(t, kinds(res), []string{"stall"})
	if res.Actions[0].Handoff != "" || strings.Contains(res.Actions[0].Prompt, "Handoff file") {
		t.Fatalf("action = %+v", res.Actions[0])
	}
}

func TestStallRecordedButNotToldIsToldAgain(t *testing.T) {
	f := newFixture(t)
	f.register("a1", "")
	f.transcript("a1", t0)
	f.check(t0.Add(19*time.Minute), AgentState{ID: "a1", Status: "running"})
	// the check dies while it writes the handoff: nothing was printed
	stalledAt := t0.Add(21 * time.Minute)
	if err := withLedger("s1", false, func(l *Ledger) bool {
		l.Entries[0].StalledAt = &stalledAt
		return true
	}); err != nil {
		t.Fatal(err)
	}
	eq(t, kinds(f.check(t0.Add(22*time.Minute), AgentState{ID: "a1", Status: "running"})), []string{"stall"})
	eq(t, kinds(f.check(t0.Add(23*time.Minute), AgentState{ID: "a1", Status: "running"})), nil)
}

func TestSlowProbesStillTellTheStallAndRecordIt(t *testing.T) {
	f := newFixture(t)
	f.register("a1", "")
	f.transcript("a1", t0)
	f.check(t0.Add(19*time.Minute), AgentState{ID: "a1", Status: "running"})
	slow := func(_ string, timeout time.Duration, _ string, _ ...string) (string, error) {
		time.Sleep(timeout)
		return "", errors.New("killed")
	}
	begin := time.Now()
	res, err := Check("s1", []AgentState{{ID: "a1", Status: "running", Cwd: t.TempDir()}}, DefaultSettings(), Env{
		Now:          t0.Add(21 * time.Minute),
		SubagentsDir: f.subs,
		WriteHandoff: FileHandoffWriter("s1", f.subs, slow, t0.Add(21*time.Minute), begin.Add(300*time.Millisecond)),
	})
	if took := time.Since(begin); took > 5*time.Second {
		t.Fatalf("the check took %v past a 300ms probe budget", took)
	}
	if err != nil {
		t.Fatal(err)
	}
	eq(t, kinds(res), []string{"stall"})
	if e := readLedger(t).Entries[0]; e.StalledAt == nil || !e.Signaled || e.Handoff == "" {
		t.Fatalf("ledger after a slow check: %+v", e)
	}
}

func TestAStallNeverToldEndsWithoutARecoveredToast(t *testing.T) {
	f := newFixture(t)
	f.register("a1", "")
	f.transcript("a1", t0)
	f.check(t0.Add(19*time.Minute), AgentState{ID: "a1", Status: "running"})
	stalledAt := t0.Add(21 * time.Minute)
	if err := withLedger("s1", false, func(l *Ledger) bool {
		l.Entries[0].StalledAt = &stalledAt
		return true
	}); err != nil {
		t.Fatal(err)
	}
	f.transcript("a1", t0.Add(21*time.Minute))
	eq(t, kinds(f.checkOnce(t0.Add(22*time.Minute), AgentState{ID: "a1", Status: "running"})), nil)
}

func TestAckedStallHandoffDoesNotLink(t *testing.T) {
	f := newFixture(t)
	f.register("a1", "")
	f.transcript("a1", t0)
	eq(t, kinds(f.check(t0.Add(21*time.Minute), AgentState{ID: "a1", Status: "running"})), []string{"stall"})
	if ok, err := Ack("s1", "a1", time.Hour, t0.Add(22*time.Minute)); !ok || err != nil {
		t.Fatalf("ack = %v, %v", ok, err)
	}
	// the instructor judged it a false alarm: an agent shown its handoff is no replacement
	if e := f.register("r1", "see /x/handoffs/s1/stall-a1.md"); e.Replaces != "" {
		t.Fatalf("r1 = %+v", e)
	}
}

func TestUnwrittenLedgerTellsNothing(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes a read-only directory")
	}
	f := newFixture(t)
	f.register("a1", "")
	f.transcript("a1", t0)
	f.check(t0.Add(19*time.Minute), AgentState{ID: "a1", Status: "running"})
	if err := os.Chmod(Dir(), 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(Dir(), 0o755) })
	res, err := Check("s1", []AgentState{{ID: "a1", Status: "running"}}, DefaultSettings(), Env{
		Now:          t0.Add(21 * time.Minute),
		SubagentsDir: f.subs,
		WriteHandoff: func(Entry, Facts) string { return "/h/stall-a1.md" },
	})
	// the stall could not be recorded: telling it now would tell it every minute
	if err == nil || len(res.Actions) != 0 {
		t.Fatalf("err %v, actions %v", err, kinds(res))
	}
	if err := os.Chmod(Dir(), 0o755); err != nil {
		t.Fatal(err)
	}
	eq(t, kinds(f.checkOnce(t0.Add(22*time.Minute), AgentState{ID: "a1", Status: "running"})), []string{"stall"})
}

func TestResumedOrRecoveredStallHandoffDoesNotLink(t *testing.T) {
	for _, how := range []string{"resume", "recover"} {
		t.Run(how, func(t *testing.T) {
			f := newFixture(t)
			f.register("a1", "")
			f.transcript("a1", t0)
			eq(t, kinds(f.check(t0.Add(21*time.Minute), AgentState{ID: "a1", Status: "running"})), []string{"stall"})
			if how == "resume" {
				f.register("a1", "") // the instructor resumed it with SendMessage
			} else {
				f.transcript("a1", t0.Add(22*time.Minute))
				eq(t, kinds(f.check(t0.Add(23*time.Minute), AgentState{ID: "a1", Status: "running"})), []string{"recovered"})
			}
			if e := f.register("r1", "see /x/handoffs/s1/stall-a1.md"); e.Replaces != "" {
				t.Fatalf("r1 = %+v", e)
			}
		})
	}
}

func TestStallIsToldWhenItsRecordFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes a read-only directory")
	}
	f := newFixture(t)
	f.register("a1", "")
	f.transcript("a1", t0)
	f.check(t0.Add(19*time.Minute), AgentState{ID: "a1", Status: "running"})
	t.Cleanup(func() { _ = os.Chmod(Dir(), 0o755) })
	res, err := Check("s1", []AgentState{{ID: "a1", Status: "running"}}, DefaultSettings(), Env{
		Now:          t0.Add(21 * time.Minute),
		SubagentsDir: f.subs,
		WriteHandoff: func(Entry, Facts) string {
			// the ledger turns unwritable after the stall was recorded
			if err := os.Chmod(Dir(), 0o555); err != nil {
				t.Fatal(err)
			}
			return "/h/stall-a1.md"
		},
	})
	// told with the reason: a stall told twice beats one never told
	if err == nil {
		t.Fatal("no error for the failed record")
	}
	eq(t, kinds(res), []string{"stall"})
	if err := os.Chmod(Dir(), 0o755); err != nil {
		t.Fatal(err)
	}
	eq(t, kinds(f.checkOnce(t0.Add(22*time.Minute), AgentState{ID: "a1", Status: "running"})), []string{"stall"})
}

func TestAnAckWhileTheHandoffIsWrittenWins(t *testing.T) {
	f := newFixture(t)
	f.register("a1", "")
	f.transcript("a1", t0)
	f.check(t0.Add(19*time.Minute), AgentState{ID: "a1", Status: "running"})
	_, err := Check("s1", []AgentState{{ID: "a1", Status: "running"}}, DefaultSettings(), Env{
		Now:          t0.Add(21 * time.Minute),
		SubagentsDir: f.subs,
		WriteHandoff: func(Entry, Facts) string {
			// the instructor acks it between the two locks
			if ok, err := Ack("s1", "a1", time.Hour, t0.Add(21*time.Minute)); !ok || err != nil {
				t.Errorf("ack = %v, %v", ok, err)
			}
			return "/h/stall-a1.md"
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if e := readLedger(t).Entries[0]; e.Signaled || e.Handoff != "" || e.StalledAt != nil {
		t.Fatalf("the check wrote over the ack: %+v", e)
	}
	if e := f.register("r1", "see /x/handoffs/s1/stall-a1.md"); e.Replaces != "" {
		t.Fatalf("r1 = %+v", e)
	}
}

func TestAStallDecidedAgainWhileTheHandoffIsWrittenIsNotMarkedTold(t *testing.T) {
	f := newFixture(t)
	f.register("a1", "")
	f.transcript("a1", t0)
	f.check(t0.Add(19*time.Minute), AgentState{ID: "a1", Status: "running"})
	other := t0.Add(30 * time.Minute)
	_, err := Check("s1", []AgentState{{ID: "a1", Status: "running"}}, DefaultSettings(), Env{
		Now:          t0.Add(21 * time.Minute),
		SubagentsDir: f.subs,
		WriteHandoff: func(Entry, Facts) string {
			// between the two locks the entry's stall became another one
			if err := withLedger("s1", false, func(l *Ledger) bool {
				l.Entries[0].StalledAt = &other
				return true
			}); err != nil {
				t.Error(err)
			}
			return "/h/stall-a1.md"
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	// what was told was the old stall: the new one is still to be told
	if e := readLedger(t).Entries[0]; e.Signaled || e.Handoff != "" {
		t.Fatalf("the check marked a stall it did not tell: %+v", e)
	}
}

func TestAStoppedAgentKeepsItsHandoffForTheReplacement(t *testing.T) {
	// whatever final status the engine lists for an agent TaskStop ended
	for _, final := range []string{"killed", "completed", ""} {
		t.Run("status "+final, func(t *testing.T) {
			f := newFixture(t)
			f.register("b1", "")
			f.transcript("b1", t0)
			eq(t, kinds(f.check(t0.Add(21*time.Minute), AgentState{ID: "b1", Status: "running"})), []string{"stall"})
			var states []AgentState
			if final != "" {
				states = append(states, AgentState{ID: "b1", Status: final})
			}
			if r := f.check(t0.Add(22*time.Minute), states...); r.Watching != 0 {
				t.Fatalf("the stopped agent is still watched: %d", r.Watching)
			}
			if e := f.register("b2", "see /x/handoffs/s1/stall-b1.md"); e.Replaces != "b1" || e.Attempt != 1 {
				t.Fatalf("b2 = %+v", e)
			}
		})
	}
}

func TestAHandedBackAgentWhoseLeftoversWereStoppedKeepsItsHandoff(t *testing.T) {
	f := newFixture(t)
	f.register("p", "")
	f.transcript("p", t0)
	f.meta("c", "p")
	f.transcript("c", t0)
	// p handed back; its child c hangs waiting and is the real stall
	r := f.check(t0.Add(10*time.Minute), AgentState{ID: "p", Status: "completed"}, AgentState{ID: "c", Status: "waiting", ParentID: "p"})
	eq(t, kinds(r), []string{"stall"})
	// the instructor stops c, as the prompt says; p ends
	f.check(t0.Add(11*time.Minute), AgentState{ID: "p", Status: "completed"}, AgentState{ID: "c", Status: "killed", ParentID: "p"})
	if e := f.register("r1", "see /x/handoffs/s1/stall-p.md"); e.Replaces != "p" || e.Attempt != 1 {
		t.Fatalf("r1 = %+v", e)
	}
}

func TestThePersonIsToldEscalateMinutesAfterTheInstructorWasTold(t *testing.T) {
	f := newFixture(t)
	f.register("a1", "")
	f.transcript("a1", t0)
	f.check(t0.Add(19*time.Minute), AgentState{ID: "a1", Status: "running"})
	// decided at 21, but the checks die before they print until 38
	stalledAt := t0.Add(21 * time.Minute)
	lastCheck := t0.Add(37 * time.Minute) // a dying check still records its time
	if err := withLedger("s1", false, func(l *Ledger) bool {
		l.Entries[0].StalledAt = &stalledAt
		l.CheckedAt = &lastCheck
		return true
	}); err != nil {
		t.Fatal(err)
	}
	f.last = lastCheck
	eq(t, kinds(f.checkOnce(t0.Add(38*time.Minute), AgentState{ID: "a1", Status: "running"})), []string{"stall"})
	// "the person is notified in 15 min": from 38, not from 21
	eq(t, kinds(f.check(t0.Add(52*time.Minute), AgentState{ID: "a1", Status: "running"})), nil)
	eq(t, kinds(f.check(t0.Add(53*time.Minute), AgentState{ID: "a1", Status: "running"})), []string{"escalate"})
}

func TestExpireRemovesStaleTemporaryFiles(t *testing.T) {
	f := newFixture(t)
	f.register("a1", "")
	tmp := filepath.Join(Dir(), ".s9.json.tmp-123")
	if err := os.WriteFile(tmp, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	week := t0.Add(-8 * 24 * time.Hour)
	if err := os.Chtimes(tmp, week, week); err != nil {
		t.Fatal(err)
	}
	expire(t0)
	if _, err := os.Stat(tmp); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a stale temporary file was kept: %v", err)
	}
	if _, err := os.Stat(ledgerPath("s1") + ".lock"); err != nil {
		t.Fatalf("the live ledger's lock: %v", err)
	}
}

func TestAnEscalationIsNotToldWhenTheLedgerCannotBeWritten(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes a read-only directory")
	}
	f := newFixture(t)
	f.register("a1", "")
	f.transcript("a1", t0)
	f.check(t0.Add(19*time.Minute), AgentState{ID: "a1", Status: "running"})
	eq(t, kinds(f.checkOnce(t0.Add(21*time.Minute), AgentState{ID: "a1", Status: "running"})), []string{"stall"})
	eq(t, kinds(f.check(t0.Add(35*time.Minute), AgentState{ID: "a1", Status: "running"})), nil)
	if err := os.Chmod(Dir(), 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(Dir(), 0o755) })
	// the escalation is due, but recording it fails: told now, it would be told every minute
	res, err := Check("s1", []AgentState{{ID: "a1", Status: "running"}}, DefaultSettings(), Env{Now: t0.Add(36 * time.Minute), SubagentsDir: f.subs})
	if err == nil || len(res.Actions) != 0 {
		t.Fatalf("err %v, actions %v", err, kinds(res))
	}
}
