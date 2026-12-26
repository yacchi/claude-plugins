package state

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestOpenCarryNotes(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.json")
	if got := OpenCarryNotes(statePath); got != nil {
		t.Fatalf("no carry directory: %v", got)
	}
	for id, text := range map[string]string{
		"open":     "a.go: rename x\n",
		"empty":    "",
		"blank":    "\n  \n",
		"handled":  "a.go: rename x\nTRIAGED\n",
		"crlf":     "a.go: rename x\r\nTRIAGED\r\n",
		"again":    "a.go: rename x\nTRIAGED\n\nb.go: a second round found this\n",
		"mentions": "is this TRIAGED already?\n",
	} {
		path := CarryPath(statePath, id)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// The Workflow scheduler's triage step keeps this one beside them.
	if err := os.WriteFile(filepath.Join(filepath.Dir(statePath), "carry", "unowned.md"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	var want []CarryNote
	for _, id := range []string{"again", "mentions", "open"} {
		want = append(want, CarryNote{id, CarryPath(statePath, id)})
	}
	if got := OpenCarryNotes(statePath); !reflect.DeepEqual(got, want) {
		t.Fatalf("notes = %v, want %v", got, want)
	}
	if got := OpenCarry("old/a.go\nTRIAGED\nnew/b.go\n"); got != "new/b.go\n" {
		t.Fatalf("open part = %q", got)
	}
}
