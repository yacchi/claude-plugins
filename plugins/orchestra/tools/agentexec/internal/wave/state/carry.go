package state

import (
	"os"
	"path/filepath"
	"strings"
)

// CarryNote is a package that left notes for whoever runs the wave, and the
// file they are in.
type CarryNote struct {
	Pkg  string `json:"pkg"`
	Path string `json:"path"`
}

// carryHandled is the line that whoever dealt with a carry file appends to it.
// It lives in the file itself, so it needs no command and no state, and what a
// worker writes after it counts as new.
const carryHandled = "TRIAGED"

const carrySuffix = ".carry.md"

// CarryPath is the file in which pkg leaves its notes.
func CarryPath(statePath, pkg string) string {
	abs, err := filepath.Abs(statePath)
	if err != nil {
		abs = statePath
	}
	return filepath.Join(filepath.Dir(abs), "carry", pkg+carrySuffix)
}

// OpenCarry is the part of a carry file nobody has dealt with yet: what
// follows its last TRIAGED line. "" when there is nothing but blank lines.
func OpenCarry(text string) string {
	lines := strings.Split(text, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.TrimSpace(lines[i]) == carryHandled {
			text = strings.Join(lines[i+1:], "\n")
			break
		}
	}
	if strings.TrimSpace(text) == "" {
		return ""
	}
	return text
}

// OpenCarryNotes lists the packages whose carry file holds notes nobody has
// dealt with, by name. It goes by the files, not by the plan: a package that
// left the plan still said what it said. A file that cannot be read is listed,
// since nobody can say that it is empty.
func OpenCarryNotes(statePath string) []CarryNote {
	entries, _ := os.ReadDir(filepath.Dir(CarryPath(statePath, "")))
	var out []CarryNote
	for _, e := range entries {
		pkg, ok := strings.CutSuffix(e.Name(), carrySuffix)
		if !ok || pkg == "" || e.IsDir() {
			continue
		}
		path := CarryPath(statePath, pkg)
		if data, err := os.ReadFile(path); err == nil && OpenCarry(string(data)) == "" {
			continue
		}
		out = append(out, CarryNote{pkg, path})
	}
	return out
}

// CarryLine names the packages of notes in one line; "" without any.
func CarryLine(notes []CarryNote) string {
	if len(notes) == 0 {
		return ""
	}
	ids := make([]string, len(notes))
	for i, n := range notes {
		ids[i] = n.Pkg
	}
	return "notes to triage: " + strings.Join(ids, ", ") + " (carry/<id>" + carrySuffix +
		"; append a line " + carryHandled + " to each one you dealt with)"
}
