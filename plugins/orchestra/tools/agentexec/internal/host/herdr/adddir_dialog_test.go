package herdr

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/host"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/sandbox"
)

// A claude that reports ready while the --add-dir dialog is still up: the
// dialog is answered before the first prompt can reach it.
func TestAReadyAgentWithAnAddDirDialogUpIsAnsweredBeforeThePrompt(t *testing.T) {
	e := newEnv(t)
	plan := filepath.Join(e.state, "plans", "p")
	e.scenario(map[string]any{"running": true, "screen": addDirScreenFor(plan),
		"after_keys": []any{addDirScreenFor(plan), "", "❯ "}}, true)
	x := e.executor("")
	s, err := e.startWithDirs(x, plan, e.repo)
	if err != nil {
		t.Fatal(err)
	}
	keys := e.callsOf("agent send-keys")
	if len(keys) != 1 || !reflect.DeepEqual(keys[0].Argv[2:], []string{"agent", "send-keys", "p-a", "down", "enter"}) {
		t.Fatalf("keys %v", keys)
	}
	if err := x.Prompt(context.Background(), s, nil, e.result, 60e9); err != nil {
		t.Fatal(err)
	}
	if !e.has("agent prompt") {
		t.Error("no prompt was sent after the dialog was accepted")
	}
}

// An --add-dir dialog that comes up while the task waits reads as idle. Under
// auto_trust it is accepted, and the prompt the dialog kept from its input
// box gets its Enter. No prompt is resent.
func TestAddDirDialogWhileWaitingIsAnsweredAndAnUnsentPromptGetsItsEnter(t *testing.T) {
	e := newEnv(t)
	plan := filepath.Join(e.state, "plans", "p")
	e.scenario(map[string]any{"running": true, "statuses": []any{"idle"}, "screen": addDirScreenFor(plan),
		"after_keys": []any{addDirScreenFor(plan), unsentScreen}}, true)
	s := e.manualSession()
	s.Set("add_dirs", []any{plan})
	_, err := e.executor("").WaitResult(context.Background(), s, e.result, 30e9)
	if n := needOf(t, err); n.Kind != host.KindTimeout {
		t.Errorf("%v", n)
	}
	keys := e.callsOf("agent send-keys")
	if len(keys) != 2 ||
		!reflect.DeepEqual(keys[0].Argv[2:], []string{"agent", "send-keys", "p-a", "down", "enter"}) ||
		!reflect.DeepEqual(keys[1].Argv[2:], []string{"agent", "send-keys", "p-a", "enter"}) {
		t.Errorf("keys %v", keys)
	}
	if e.has("agent prompt") {
		t.Error("a prompt was resent while the dialog was up")
	}
	nudged := false
	for _, ev := range e.events {
		nudged = nudged || (ev["action"] == "nudge" && ev["reason"] == "add-dir")
	}
	if !nudged {
		t.Errorf("events %v", e.events)
	}
}

// Without auto_trust the same dialog is a dialog stall: no key is sent and
// no prompt is resent, on a waiting task and on a live agent given a prompt.
func TestAddDirDialogWithoutAutoTrustIsADialogStall(t *testing.T) {
	e := newEnv(t)
	plan := filepath.Join(e.state, "plans", "p")
	cfg := `{"herdr": {"auto_trust": false}}`
	e.scenario(map[string]any{"running": true, "statuses": []any{"idle"}, "screen": addDirScreenFor(plan)}, true)
	s := e.manualSession()
	s.Set("add_dirs", []any{plan})
	x := e.executor(cfg)
	_, err := x.WaitResult(context.Background(), s, e.result, 30e9)
	n := needOf(t, err)
	if n.Kind != host.KindStalled || !strings.HasPrefix(n.Detail, "dialog:") || !strings.Contains(n.Detail, plan) ||
		e.has("agent send-keys") || e.has("agent prompt") {
		t.Errorf("%+v keys %d prompts %d", n, e.count("agent send-keys"), e.count("agent prompt"))
	}

	e = newEnv(t)
	e.scenario(map[string]any{"running": true, "statuses": []any{"idle"}, "screen": addDirScreenFor(plan)}, true)
	s = e.manualSession()
	s.Set("add_dirs", []any{plan})
	x = e.executor(cfg)
	err = x.Prompt(context.Background(), s, nil, e.result, 60e9)
	n = needOf(t, err)
	if n.Kind != host.KindStalled || !strings.HasPrefix(n.Detail, "dialog:") ||
		e.has("agent send-keys") || e.has("agent prompt") {
		t.Errorf("%+v keys %d prompts %d", n, e.count("agent send-keys"), e.count("agent prompt"))
	}
}

// The stalls that need the person name how to reach the session from
// outside: herdr's home as XDG_CONFIG_HOME, the session, and the agent.
func TestStallsNameTheCommandThatReachesTheSession(t *testing.T) {
	plan := filepath.Join(t.TempDir(), "plan")
	t.Run("dialog", func(t *testing.T) {
		e := newEnv(t)
		e.scenario(map[string]any{"running": true, "statuses": []any{"working", "blocked"}, "screen": permissionScreen}, true)
		x := e.executor("")
		x.SetSessionName("orchestra-test")
		_, err := x.WaitResult(context.Background(), e.manualSession(), e.result, 60e9)
		n := needOf(t, err)
		if err := reachIn(e, n.Detail, "p-a", "<keys>"); err != nil {
			t.Error(err, n)
		}
	})
	t.Run("idle after a nudge", func(t *testing.T) {
		e := newEnv(t)
		e.scenario(map[string]any{"running": true, "statuses": []any{"idle"}, "screen": unsentScreen}, true)
		x := idleExecutor(e)
		x.SetSessionName("orchestra-test")
		_, err := x.WaitResult(context.Background(), e.manualSession(), e.result, 3600e9)
		n := needOf(t, err)
		if err := reachIn(e, n.Detail, "p-a", "enter"); err != nil {
			t.Error(err, n)
		}
	})
	t.Run("folder trust", func(t *testing.T) {
		e := newEnv(t)
		e.scenario(map[string]any{"not_ready": true, "screen": trustScreen}, true)
		x := e.executor(`{"herdr": {"auto_trust": false}}`)
		x.SetSessionName("orchestra-test")
		_, err := e.startWithDirs(x, plan)
		n := needOf(t, err)
		if n.Kind != host.KindTrust {
			t.Fatalf("%v", n)
		}
		if err := reachIn(e, n.Detail, "p-a", "<keys>"); err != nil {
			t.Error(err, n)
		}
	})
}

// reachIn checks that detail carries the reach command of agent for the
// executor's session and home.
func reachIn(e *env, detail, agent, keys string) error {
	return containsAll(detail, "XDG_CONFIG_HOME="+sandbox.ShellQuote(e.home), " --session orchestra-test agent send-keys "+agent+" "+keys)
}
