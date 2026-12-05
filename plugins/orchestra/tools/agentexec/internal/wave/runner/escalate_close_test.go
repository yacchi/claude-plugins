package runner

import (
	"os"
	"testing"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/host"
)

// A worker parked on an ESCALATE need gives up its pane; the tree and its
// registry entry stay for the fresh session that follows.
func TestEscalateClosesThePaneAndKeepsTheTree(t *testing.T) {
	w := newWaveRepo(t)
	w.verifyMode = "final"
	w.plan(pkgDef{id: "A"})
	h := newFakeHost("herdr")
	h.wait = func(string) (map[string]any, error) {
		return map[string]any{"status": "escalate", "summary": "cannot decide the schema"}, nil
	}
	ex := newFake(t, map[string][]round{"A": {result(delegated, map[string]string{})}})
	_, code := w.runWithHost(ex, Deps{Host: h})
	eq(t, "exit", code, 1)
	eqJSON(t, "needs", w.needKinds(), []kindOf{{"A", "escalate"}})
	eqJSON(t, "closed", h.closed, []string{"A"})
	if _, ok := h.sessions["A"]; !ok {
		t.Error("the registry entry was removed")
	}
	if _, err := os.Stat(h.sessions["A"].Worktree); err != nil {
		t.Errorf("the tree is gone: %v", err)
	}
	closed := w.details("host-closed", "A")
	if len(closed) != 1 || closed[0]["reason"] != "escalate" {
		t.Errorf("host-closed events %v", closed)
	}
}

func TestEscalateOutsideFilesOwnedIsAScopeNeedAndClosesThePane(t *testing.T) {
	w := newWaveRepo(t)
	w.verifyMode = "final"
	w.plan(pkgDef{id: "A"})
	h := newFakeHost("herdr")
	h.wait = func(string) (map[string]any, error) {
		return map[string]any{"status": "escalate", "summary": "needs change in other/outside.go"}, nil
	}
	ex := newFake(t, map[string][]round{"A": {result(delegated, map[string]string{})}})
	_, code := w.runWithHost(ex, Deps{Host: h})
	eq(t, "exit", code, 1)
	eqJSON(t, "needs", w.needKinds(), []kindOf{{"A", "scope"}})
	eqJSON(t, "closed", h.closed, []string{"A"})
	if len(w.details("host-closed", "A")) != 1 {
		t.Errorf("no host-closed event")
	}
}

func TestNetworkEscalateClosesThePane(t *testing.T) {
	w := newWaveRepo(t)
	w.verifyMode = "final"
	w.plan(pkgDef{id: "A"})
	h := newFakeHost("herdr")
	h.wait = func(string) (map[string]any, error) {
		return map[string]any{"status": "escalate", "summary": "network x.example.com 443"}, nil
	}
	ex := newFake(t, map[string][]round{"A": {result(delegated, map[string]string{})}})
	_, code := w.runWithHost(ex, Deps{Host: h})
	eq(t, "exit", code, 1)
	eqJSON(t, "needs", w.needKinds(), []kindOf{{"A", "network"}})
	eqJSON(t, "closed", h.closed, []string{"A"})
}

// A dialog stall is resumed by --await in the same pane, so it keeps it.
func TestDialogStallKeepsThePane(t *testing.T) {
	w := newWaveRepo(t)
	w.verifyMode = "final"
	w.plan(pkgDef{id: "A"})
	h := newFakeHost("herdr")
	h.wait = func(string) (map[string]any, error) {
		return nil, &host.NeedError{Kind: host.KindStalled, Detail: "dialog:\nAllow write?\nterminal: t-A"}
	}
	ex := newFake(t, map[string][]round{"A": {result(delegated, map[string]string{})}})
	_, code := w.runWithHost(ex, Deps{Host: h})
	eq(t, "exit", code, 1)
	eqJSON(t, "needs", w.needKinds(), []kindOf{{"A", "delegate"}})
	if len(h.closed) != 0 {
		t.Errorf("closed %v, want none", h.closed)
	}
	if len(w.details("host-closed", "*")) != 0 {
		t.Errorf("host-closed events %v", w.details("host-closed", "*"))
	}
}
