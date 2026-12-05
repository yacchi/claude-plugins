package stall

import (
	"strings"
	"testing"
	"time"
)

// The tests of how a suspension of the session (sleep, Ctrl-Z) and the
// pauses of the checks are told apart.

func TestSuspensionDoesNotStallEveryone(t *testing.T) {
	f := newFixture(t)
	f.register("a1", "")
	f.register("a2", "")
	f.transcript("a1", t0.Add(4*time.Minute))
	f.transcript("a2", t0)
	run := []AgentState{{ID: "a1", Status: "running"}, {ID: "a2", Status: "running"}}
	eq(t, kinds(f.check(t0.Add(5*time.Minute), run...)), nil)
	// a2 stalls and is told before the laptop sleeps
	eq(t, kinds(f.check(t0.Add(21*time.Minute), run...)), []string{"stall"})
	// two hours asleep: a1, busy until the sleep, is not judged stalled, and
	// a2's stall is neither escalated for the sleep nor "recovered" by the wake
	eq(t, kinds(f.checkOnce(t0.Add(141*time.Minute), run...)), nil)
	eq(t, kinds(f.check(t0.Add(142*time.Minute), run...)), nil)
	// the escalation clock excludes the sleep: a2 was told at 21, 15 awake minutes before 156
	eq(t, kinds(f.check(t0.Add(155*time.Minute), run...)), nil)
	eq(t, kinds(f.check(t0.Add(156*time.Minute), run...)), []string{"escalate"})
	// a1 really stays silent after the wake: caught one full limit later
	eq(t, kinds(f.check(t0.Add(160*time.Minute), run...)), nil)
	r := f.check(t0.Add(161*time.Minute), run...)
	eq(t, kinds(r), []string{"stall"})
	// the message says how long it has really been silent, and why it was told only now
	if !strings.Contains(r.Actions[0].Prompt, "for 157 min (the session was suspended until 04:21Z; 20 min of it since)") {
		t.Fatalf("prompt = %q", r.Actions[0].Prompt)
	}
}

func TestSuspensionBeforeTheFirstCheckIsAGap(t *testing.T) {
	f := newFixture(t)
	f.register("a1", "")
	f.transcript("a1", t0)
	// the laptop sleeps right after the spawn, before any check ran
	eq(t, kinds(f.checkOnce(t0.Add(3*time.Hour), AgentState{ID: "a1", Status: "running"})), nil)
}

func TestASpawnAfterTheWatchWentIdleIsNoSuspension(t *testing.T) {
	f := newFixture(t)
	f.register("a1", "")
	f.transcript("a1", t0)
	f.check(t0.Add(time.Minute), AgentState{ID: "a1", Status: "running"})
	// a1 ends; the module stops checking with nothing watched
	if r := f.check(t0.Add(3*time.Minute), AgentState{ID: "a1", Status: "completed"}); r.Watching != 0 {
		t.Fatalf("watching = %d", r.Watching)
	}
	// half an hour later a new agent is spawned, and hangs at once
	at := t0.Add(33 * time.Minute)
	if _, err := Register(Spawn{Session: "s1", Agent: "a2", At: at}); err != nil {
		t.Fatal(err)
	}
	f.transcript("a2", at)
	// the spawn starts the module's checks again
	f.last = at
	r := f.check(at.Add(11*time.Minute), AgentState{ID: "a2", Status: "waiting"})
	eq(t, kinds(r), []string{"stall"})
	if strings.Contains(r.Actions[0].Prompt, "suspended") {
		t.Fatalf("a suspension that never happened: %q", r.Actions[0].Prompt)
	}
}

func TestUnwatchedTimeKeptCurrentIsNoSuspension(t *testing.T) {
	f := newFixture(t)
	f.register("a1", "")
	f.transcript("a1", t0.Add(time.Minute))
	// no screen yet: the module only touches the ledger every minute
	for at := t0.Add(time.Minute); !at.After(t0.Add(30 * time.Minute)); at = at.Add(time.Minute) {
		if err := Touch("s1", at); err != nil {
			t.Fatal(err)
		}
	}
	// a screen attaches: the first real check reports the stall at once, with no made-up suspension
	r := f.checkOnce(t0.Add(31*time.Minute), AgentState{ID: "a1", Status: "waiting"})
	eq(t, kinds(r), []string{"stall"})
	if strings.Contains(r.Actions[0].Prompt, "suspended") {
		t.Fatalf("prompt = %q", r.Actions[0].Prompt)
	}
}

func TestASuspensionWhileUnwatchedIsStillNoted(t *testing.T) {
	f := newFixture(t)
	f.register("a1", "")
	f.transcript("a1", t0.Add(time.Minute))
	// no screen yet; the laptop sleeps two hours between two touches
	for _, at := range []time.Time{t0.Add(time.Minute), t0.Add(2 * time.Hour)} {
		if err := Touch("s1", at); err != nil {
			t.Fatal(err)
		}
	}
	// a screen attaches a minute after the wake: a1, busy until the sleep, is not stalled
	eq(t, kinds(f.checkOnce(t0.Add(121*time.Minute), AgentState{ID: "a1", Status: "running"})), nil)
}

func TestASpawnInASessionResumedHoursLaterIsNoSuspension(t *testing.T) {
	f := newFixture(t)
	f.register("a1", "")
	f.transcript("a1", t0.Add(3*time.Minute))
	f.check(t0.Add(4*time.Minute), AgentState{ID: "a1", Status: "running"})
	// Claude Code exits with a1 still live in the ledger; the session is
	// resumed three hours later and a new agent hangs at once
	at := t0.Add(3 * time.Hour)
	if _, err := Register(Spawn{Session: "s1", Agent: "a2", At: at}); err != nil {
		t.Fatal(err)
	}
	f.transcript("a2", at)
	f.last = at
	r := f.check(at.Add(11*time.Minute), AgentState{ID: "a2", Status: "waiting"})
	eq(t, kinds(r), []string{"stall"})
	if strings.Contains(r.Actions[0].Prompt, "suspended") {
		t.Fatalf("a suspension that never happened: %q", r.Actions[0].Prompt)
	}
}

func TestAnAgentResumedHoursLaterIsWatchedFromTheResume(t *testing.T) {
	f := newFixture(t)
	f.register("a1", "")
	f.transcript("a1", t0)
	f.check(t0.Add(4*time.Minute), AgentState{ID: "a1", Status: "running"})
	if r := f.check(t0.Add(8*time.Minute), AgentState{ID: "a1", Status: "completed"}); r.Watching != 0 {
		t.Fatalf("watching = %d", r.Watching)
	}
	// resumed with SendMessage three hours later; the list still shows it completed at first
	at := t0.Add(3 * time.Hour)
	if _, err := Register(Spawn{Session: "s1", Agent: "a1", At: at}); err != nil {
		t.Fatal(err)
	}
	f.transcript("a1", at)
	f.last = at
	if r := f.checkOnce(at.Add(time.Minute), AgentState{ID: "a1", Status: "completed"}); r.Watching != 1 {
		t.Fatalf("the resume was dropped: watching = %d", r.Watching)
	}
	r := f.check(at.Add(11*time.Minute), AgentState{ID: "a1", Status: "waiting"})
	eq(t, kinds(r), []string{"stall"})
	if strings.Contains(r.Actions[0].Prompt, "suspended") {
		t.Fatalf("a suspension that never happened: %q", r.Actions[0].Prompt)
	}
}
