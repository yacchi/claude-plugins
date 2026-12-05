package stall

import (
	"fmt"
	"os"
	"strings"
)

// launcher is the agent-exec the instructor should run: the plugin's own
// launcher the hooks module ran this check through (ORCHESTRA_AGENT_EXEC),
// not whichever copy is first on PATH.
func launcher() string {
	if p := os.Getenv("ORCHESTRA_AGENT_EXEC"); p != "" && !strings.ContainsAny(p, " '\"$`") {
		return p
	}
	return "agent-exec"
}

func label(e *Entry) string {
	d := strings.TrimSpace(e.Description)
	if d == "" {
		d = e.Type
	}
	return fmt.Sprintf("%q (%s, %s)", d, e.Type, e.Agent)
}

func mins(f Facts) int { return int(f.Silent.Minutes()) }

// silence says how long the agent has been silent, and how much of it
// counted after a suspension of the session.
func silence(f Facts) string {
	if f.AwakeAt == nil {
		return fmt.Sprintf("%d min", mins(f))
	}
	return fmt.Sprintf("%d min (the session was suspended until %s; %d min of it since)", mins(f), f.AwakeAt.UTC().Format("15:04Z"), int(f.Idle.Minutes()))
}

func why(f Facts) string {
	if f.HandedBack {
		return fmt.Sprintf("it has handed back, but its descendants %s are still alive and nothing they started reported", strings.Join(f.Live, ", "))
	}
	if f.Waiting {
		return "it ended its turn waiting on its own background work and has not reported a result"
	}
	return fmt.Sprintf("status %s", f.Status)
}

// stallAction is what the instructor reads: what stopped, where the handoff
// is, and the two moves it has. It never asks the instructor to resume the
// stalled agent: a fresh agent starts from the handoff.
func stallAction(session string, e *Entry, f Facts, s Settings) Action {
	var b strings.Builder
	fmt.Fprintf(&b, "orchestra stall watch: the agent %s has shown no transcript activity, its descendants' included, for %s (limit %d min; %s).", label(e), silence(f), int(f.Limit.Minutes()), why(f))
	if e.Replaces != "" {
		fmt.Fprintf(&b, " It replaced the stalled agent %s (handoff %d).", e.Replaces, e.Attempt)
	}
	if e.Handoff != "" {
		fmt.Fprintf(&b, "\nHandoff file (its goal, its last words, the failed commands, its worktree's git status, branch, push state and PR): %s", e.Handoff)
	}
	b.WriteString("\nDecide now, do not wait for its completion notice:")
	if f.HandedBack {
		fmt.Fprintf(&b, "\n1. Stuck: stop the leftover descendants with TaskStop (task_id %s), then decide from the agent's report and the handoff whether a fresh agent with an explicit model must redo what they were doing.", strings.Join(f.Live, ", task_id "))
	} else {
		fmt.Fprintf(&b, "\n1. Stuck: stop it with TaskStop (task_id %s), then spawn a fresh agent with an explicit model whose prompt names the handoff file above and the exact next step. Do not resume the stalled agent.", e.Agent)
	}
	fmt.Fprintf(&b, "\n2. Legitimately busy (a long silent command you expect): leave it and run `%s hook stall-ack --session %s --agent %s --minutes <how long it may stay silent>` so the watch holds off.", launcher(), session, e.Agent)
	if e.Attempt >= s.NotifyAfterHandoffs {
		b.WriteString("\nThe handoffs keep stalling, so the person has been notified as well.")
	} else {
		fmt.Fprintf(&b, "\nWith neither, the person is notified in %d min.", int(s.Escalate.Minutes()))
	}
	return Action{
		Kind:        "stall",
		Agent:       e.Agent,
		Description: e.Description,
		Handoff:     e.Handoff,
		Prompt:      b.String(),
		Toast:       fmt.Sprintf("%s stalled for %d min", short(e), mins(f)),
	}
}

// escalateAction is the person's notification: the instructor did not act
// in time ("no-response") or the handoff chain failed again ("handoffs").
func escalateAction(e *Entry, f Facts, reason string) Action {
	var text string
	switch reason {
	case "handoffs":
		text = fmt.Sprintf("Agent %s stalled again after %d handoffs (%d min without activity). Automatic recovery is not working; please look.", short(e), e.Attempt, mins(f))
	default:
		text = fmt.Sprintf("Agent %s has been stalled for %d min and the instructor has not acted. Please look.", short(e), mins(f))
	}
	if e.Handoff != "" {
		text += " Handoff: " + e.Handoff
	}
	return Action{Kind: "escalate", Agent: e.Agent, Description: e.Description, Handoff: e.Handoff, Notify: text, Toast: text}
}

func recoveredAction(e *Entry) Action {
	return Action{Kind: "recovered", Agent: e.Agent, Description: e.Description, Toast: fmt.Sprintf("%s is active again", short(e))}
}

func short(e *Entry) string {
	d := strings.TrimSpace(e.Description)
	if d == "" {
		return e.Agent
	}
	return fmt.Sprintf("%q", d)
}
