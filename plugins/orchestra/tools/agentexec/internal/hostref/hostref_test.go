package hostref

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// fakeBin writes a POSIX shell host named name in its own temp dir. Each
// call logs its arguments to log, then runs body.
func fakeBin(t *testing.T, name, body string) (bin, log string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake host scripts need a POSIX shell")
	}
	dir := t.TempDir()
	bin = filepath.Join(dir, name)
	log = filepath.Join(dir, name+".log")
	script := "#!/bin/sh\necho \"$*\" >> '" + log + "'\n" + body + "\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, log
}

// logLines is the calls a fake host logged; none when it never ran.
func logLines(t *testing.T, log string) []string {
	t.Helper()
	data, err := os.ReadFile(log)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func TestProbeHerdr(t *testing.T) {
	tests := []struct {
		name string
		body string
		want Liveness
	}{
		{"listed", `printf '%s' '{"result":{"workspaces":[{"workspace_id":"w1"},{"workspace_id":"w2"}]}}'`, Alive},
		{"not listed", `printf '%s' '{"result":{"workspaces":[{"workspace_id":"w2"}]}}'`, Gone},
		{"empty list", `printf '%s' '{"result":{"workspaces":[]}}'`, Gone},
		{"server not running", `echo 'herdr server not running' >&2; exit 1`, Gone},
		{"other failure", `echo boom >&2; exit 1`, Unknown},
		{"empty output", `exit 0`, Unknown},
		{"unreadable list", `printf '%s' '{"result":{}}'`, Unknown},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bin, _ := fakeBin(t, "herdr", tt.body)
			ref := Ref{Host: Herdr, Binary: bin, Session: "orchestra-abcdef12", Home: t.TempDir(), Workspace: "w1"}
			if got := Probe(ref, 2*time.Second); got != tt.want {
				t.Errorf("Probe = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestProbeHerdrCallAndHome(t *testing.T) {
	bin, log := fakeBin(t, "herdr", `echo "home=$XDG_CONFIG_HOME" >> "$(dirname "$0")/home.log"
printf '%s' '{"result":{"workspaces":[{"workspace_id":"w1"}]}}'`)
	home := t.TempDir()
	ref := Ref{Host: Herdr, Binary: bin, Session: "orchestra-abcdef12", Home: home, Workspace: "w1"}
	if got := Probe(ref, 2*time.Second); got != Alive {
		t.Fatalf("Probe = %v, want Alive", got)
	}
	lines := logLines(t, log)
	if len(lines) != 1 || lines[0] != "--session orchestra-abcdef12 workspace list" {
		t.Errorf("call log = %q, want the workspace list call", lines)
	}
	homeLog, err := os.ReadFile(filepath.Join(filepath.Dir(bin), "home.log"))
	if err != nil {
		t.Fatal(err)
	}
	if want := "home=" + home + "\n"; string(homeLog) != want {
		t.Errorf("herdr saw %q, want %q", homeLog, want)
	}
}

func TestProbeHerdrPreconditionsMakeNoCall(t *testing.T) {
	bin, log := fakeBin(t, "herdr", `printf '%s' '{"result":{"workspaces":[{"workspace_id":"w1"}]}}'`)
	home := t.TempDir()
	valid := Ref{Host: Herdr, Binary: bin, Session: "orchestra-abcdef12", Home: home, Workspace: "w1"}
	tests := []struct {
		name string
		ref  Ref
	}{
		{"user session", Ref{Host: Herdr, Binary: bin, Session: "user-main", Home: home, Workspace: "w1"}},
		{"no home", Ref{Host: Herdr, Binary: bin, Session: valid.Session, Workspace: "w1"}},
		{"no workspace", Ref{Host: Herdr, Binary: bin, Session: valid.Session, Home: home}},
		{"no binary", Ref{Host: Herdr, Session: valid.Session, Home: home, Workspace: "w1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Probe(tt.ref, 2*time.Second); got != Unknown {
				t.Errorf("Probe = %v, want Unknown", got)
			}
			if lines := logLines(t, log); len(lines) != 0 {
				t.Errorf("host was run: %q", lines)
			}
		})
	}
}

func TestProbeMissingBinaryIsUnknown(t *testing.T) {
	ref := Ref{Host: Herdr, Binary: "/nonexistent/herdr", Session: "orchestra-abcdef12", Home: t.TempDir(), Workspace: "w1"}
	if got := Probe(ref, 2*time.Second); got != Unknown {
		t.Errorf("Probe = %v, want Unknown", got)
	}
}

func TestProbeOrca(t *testing.T) {
	tests := []struct {
		name string
		body string
		want Liveness
	}{
		{"ok true", `printf '%s' '{"ok":true,"result":{}}'`, Alive},
		{"ok false, exit 1", `printf '%s' '{"ok":false,"error":{"message":"terminal not found"}}'; exit 1`, Gone},
		{"ok false, exit 0", `printf '%s' '{"ok":false,"error":{"message":"terminal not found"}}'`, Gone},
		{"not json", `echo 'not json'`, Unknown},
		{"empty, exit 1", `exit 1`, Unknown},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bin, log := fakeBin(t, "orca", tt.body)
			ref := Ref{Host: Orca, Binary: bin, Terminal: "t1"}
			if got := Probe(ref, 2*time.Second); got != tt.want {
				t.Errorf("Probe = %v, want %v", got, tt.want)
			}
			if lines := logLines(t, log); len(lines) != 1 || lines[0] != "terminal read --terminal t1 --screen --json" {
				t.Errorf("call log = %q, want the terminal read call", lines)
			}
		})
	}
}

func TestProbeWithoutRecordedHostMakesNoCall(t *testing.T) {
	bin, log := fakeBin(t, "orca", `printf '%s' '{"ok":true}'`)
	tests := []struct {
		name string
		ref  Ref
	}{
		{"no terminal", Ref{Host: Orca, Binary: bin}},
		{"other host", Ref{Host: "tmux", Binary: bin, Terminal: "t1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Probe(tt.ref, 2*time.Second); got != Unknown {
				t.Errorf("Probe = %v, want Unknown", got)
			}
			if lines := logLines(t, log); len(lines) != 0 {
				t.Errorf("host was run: %q", lines)
			}
		})
	}
}

func TestProbeHungHostIsRememberedPerKey(t *testing.T) {
	// Long enough for the shell to start and log its call even when the
	// whole suite loads the machine, short enough that the sleeping host
	// is cut off well before it ends.
	const hungTimeout = 2 * time.Second
	bin, log := fakeBin(t, "hung", "exec sleep 10")
	home := t.TempDir()
	ref := Ref{Host: Herdr, Binary: bin, Session: "orchestra-abcdef12", Home: home, Workspace: "w1"}

	start := time.Now()
	if got := Probe(ref, hungTimeout); got != Unknown {
		t.Fatalf("first Probe = %v, want Unknown", got)
	}
	if d := time.Since(start); d > 3*hungTimeout {
		t.Errorf("Probe took %v for a %v timeout", d, hungTimeout)
	}
	if got := Probe(ref, hungTimeout); got != Unknown {
		t.Errorf("second Probe = %v, want Unknown", got)
	}
	if lines := logLines(t, log); len(lines) != 1 {
		t.Errorf("host ran %d times, want 1 (the memoized hung session must not run it again)", len(lines))
	}

	other := ref
	other.Session = "orchestra-other"
	if got := Probe(other, hungTimeout); got != Unknown {
		t.Errorf("Probe of another session = %v, want Unknown", got)
	}
	if lines := logLines(t, log); len(lines) != 2 {
		t.Errorf("host ran %d times, want 2 (another session of the same binary must still be probed)", len(lines))
	}
}

func TestCloseOrcaWhenTerminalAlreadyGone(t *testing.T) {
	// The fake fails `terminal close` and answers `terminal read` as given.
	tests := []struct {
		name string
		read string
		want string
	}{
		{"gone", `printf '%s' '{"ok":false,"error":{}}'; exit 1`, ""},
		{"alive", `printf '%s' '{"ok":true}'`, "could not close Orca terminal t1: boom"},
		{"unknown", `exit 0`, "could not close Orca terminal t1: boom"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := "case \"$2\" in\nclose) echo boom >&2; exit 1 ;;\nread) " + tt.read + " ;;\nesac"
			bin, _ := fakeBin(t, "orca", body)
			ref := Ref{Host: Orca, Binary: bin, Terminal: "t1"}
			if got := Close(ref, 2*time.Second); got != tt.want {
				t.Errorf("Close = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestCloseOrcaReportsSuccessfulClose(t *testing.T) {
	bin, log := fakeBin(t, "orca", `printf '%s' '{"ok":true}'`)
	ref := Ref{Host: Orca, Binary: bin, Terminal: "t1"}
	if got := Close(ref, 2*time.Second); got != "" {
		t.Errorf("Close = %q, want empty", got)
	}
	for _, line := range logLines(t, log) {
		if strings.Contains(line, "read") {
			t.Errorf("probe ran after a successful close: %q", line)
		}
	}
}
