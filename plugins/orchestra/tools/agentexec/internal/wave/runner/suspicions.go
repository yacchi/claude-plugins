package runner

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/state"
)

var (
	suspicionsHead = regexp.MustCompile(`(?i)^[\s#*]*suspicions(?:[\s*]*:[\s*]*(.*)|[\s*]*)$`)
	replyField     = regexp.MustCompile(`^[A-Za-z_ ]+:(\s|$)`)
)

// splitSuspicions takes the `Suspicions:` section out of a worker's reply: the
// reply without it, and its lines. The section ends at the next field of the
// reply (`not_verified: ...`).
func splitSuspicions(answer string) (string, []string) {
	var rest, found []string
	inside := false
	for _, line := range splitLines(answer) {
		text := strings.TrimSpace(line)
		head := suspicionsHead.FindStringSubmatch(line)
		switch {
		case head != nil:
			inside, text = true, head[1]
		case inside && !strings.Contains(text, "|") && replyField.MatchString(text):
			inside = false
		}
		if !inside {
			rest = append(rest, line)
			continue
		}
		switch strings.ToLower(strings.Trim(text, "-*().` ")) {
		case "", "none":
		default:
			found = append(found, text)
		}
	}
	return strings.Join(rest, "\n"), found
}

// fileSuspicions moves the suspicions of a worker's reply into the package's
// carry file, where the end report finds them: nobody reads the reply of a
// package that is through, and a sandboxed worker cannot write the file. It
// returns the reply without them, or the whole reply when they could not be
// stored. A line the file already has is not added again.
func (r *runner) fileSuspicions(pid, answer string) string {
	rest, found := splitSuspicions(answer)
	if len(found) == 0 {
		return answer
	}
	path := state.CarryPath(r.statePath, pid)
	old, _ := os.ReadFile(path)
	known := map[string]bool{}
	for _, line := range splitLines(string(old)) {
		known[strings.TrimSpace(line)] = true
	}
	text := ""
	if len(old) > 0 && old[len(old)-1] != '\n' {
		text = "\n"
	}
	for _, line := range found {
		if !known[line] {
			known[line] = true
			text += line + "\n"
		}
	}
	if strings.TrimSpace(text) == "" {
		return rest
	}
	if os.MkdirAll(filepath.Dir(path), 0o755) != nil {
		return answer
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return answer
	}
	_, err = f.WriteString(text)
	if closeErr := f.Close(); err != nil || closeErr != nil {
		return answer
	}
	return rest
}

// isSuspicion reports whether line has the form the worker is asked for:
// `<place> | <how it breaks> | <how to check> | open or confirmed`. Its place
// is not a file the package needs.
func isSuspicion(line string) bool {
	fields := strings.Split(line, "|")
	last := strings.ToLower(strings.Trim(fields[len(fields)-1], " `*"))
	return len(fields) >= 4 && (strings.HasPrefix(last, "open") || strings.HasPrefix(last, "confirmed"))
}
