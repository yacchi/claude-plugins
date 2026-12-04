package approvals

import (
	"testing"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/state"
)

// The reach line a herdr dialog need ends with is not part of the dialog
// text, and the terminal is still the one named before it.
func TestDialogTextIgnoresTheReachLine(t *testing.T) {
	detail := "dialog:\nAdding a new directory:\n/x/plan\nterminal: p-a\nworktree: /w\nresult: /r.json" +
		"\nreach it: XDG_CONFIG_HOME=/h herdr --session s agent send-keys p-a <keys>"
	text, terminal, ok := dialogOf(state.Need{Kind: "stalled", Detail: detail})
	if !ok || text != "Adding a new directory:\n/x/plan" || terminal != "p-a" {
		t.Errorf("text %q terminal %v ok %v", text, terminal, ok)
	}
}
