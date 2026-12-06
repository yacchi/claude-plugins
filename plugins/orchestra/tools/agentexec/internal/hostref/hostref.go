// Package hostref closes a hosted Claude session (herdr workspace, Orca
// terminal) from what the host recorded about it alone, so a worktree
// removal that knows nothing about hosts (isolate) can close the session
// living in the tree before the tree goes. It also asks the recorded host
// whether such a session is still open. It only shells out to the recorded
// host binary; it never imports a host package.
package hostref

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// Hosts of a Ref.
const (
	Herdr = "herdr"
	Orca  = "orca"
)

// sessionPrefix is the herdr session orchestra names its own; any other
// session (the user's own herdr) is never touched.
const sessionPrefix = "orchestra-"

// Ref is the hosted session a host started in a tree. herdr: Session,
// Home (its XDG_CONFIG_HOME), Workspace and Agent; Orca: Terminal. Binary
// is the host CLI the session was started with.
type Ref struct {
	Host      string `json:"host"`
	Binary    string `json:"binary"`
	Session   string `json:"session,omitempty"`
	Home      string `json:"home,omitempty"`
	Workspace string `json:"workspace,omitempty"`
	Agent     string `json:"agent,omitempty"`
	Terminal  string `json:"terminal,omitempty"`
}

// Liveness is what a host says about a recorded session.
type Liveness int

// The answers a Probe can give.
const (
	Unknown Liveness = iota // the host could not tell
	Alive                   // the host reports the session open
	Gone                    // the host answered, and the session is not open
)

// hungFor is how long Probe leaves a host alone after one of its probes
// timed out, so that a sweep over many trees of one hung host costs a single
// timeout.
var hungFor = 30 * time.Second

// hungMu guards hung, which maps the key of a host whose probe timed out to
// when that happened.
var (
	hungMu sync.Mutex
	hung   = map[string]time.Time{}
)

// Close closes ref's session within timeout (all calls together) and, for
// herdr, stops the session's server once no workspace is left in it. It
// returns "" when the session is closed or already gone, else why it could
// not be closed; it never fails otherwise.
func Close(ref Ref, timeout time.Duration) string {
	if ref.Binary == "" {
		return "no " + ref.Host + " binary recorded for the hosted session; left open"
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	switch ref.Host {
	case Herdr:
		return closeHerdr(ctx, ref)
	case Orca:
		return closeOrca(ctx, ref)
	}
	return "unknown host " + ref.Host + " recorded for the hosted session; left open"
}

// Probe asks ref's host whether its session is still open, within timeout.
// It never writes anything and never fails otherwise: whatever the host
// cannot answer clearly is Unknown, so a caller never mistakes a session it
// could not reach for a gone one.
func Probe(ref Ref, timeout time.Duration) Liveness {
	var key string
	var probe func(context.Context, Ref) (Liveness, bool)
	switch ref.Host {
	case Herdr:
		if ref.Binary == "" || !strings.HasPrefix(ref.Session, sessionPrefix) || ref.Home == "" || ref.Workspace == "" {
			return Unknown
		}
		key = "herdr\x00" + ref.Binary + "\x00" + ref.Home + "\x00" + ref.Session
		probe = probeHerdr
	case Orca:
		if ref.Binary == "" || ref.Terminal == "" {
			return Unknown
		}
		key = "orca\x00" + ref.Binary
		probe = probeOrca
	default:
		return Unknown
	}

	hungMu.Lock()
	if since, ok := hung[key]; ok {
		if time.Since(since) < hungFor {
			hungMu.Unlock()
			return Unknown
		}
		delete(hung, key)
	}
	hungMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	liveness, timedOut := probe(ctx, ref)
	if timedOut {
		hungMu.Lock()
		hung[key] = time.Now()
		hungMu.Unlock()
	}
	return liveness
}

// probeHerdr asks herdr whether ref's workspace is listed in its session.
// timedOut reports a probe that ran out of time.
func probeHerdr(ctx context.Context, ref Ref) (l Liveness, timedOut bool) {
	out, err := run(ctx, herdrEnv(ref.Home), ref.Binary, "--session", ref.Session, "workspace", "list")
	if errors.Is(err, errTimedOut) {
		return Unknown, true
	}
	if err != nil {
		if strings.Contains(err.Error(), "not running") {
			return Gone, false
		}
		return Unknown, false
	}
	open, err := parseWorkspaces(out)
	if err != nil {
		return Unknown, false
	}
	if contains(open, ref.Workspace) {
		return Alive, false
	}
	return Gone, false
}

// probeOrca asks Orca whether ref's terminal exists. Orca exits 1 and prints
// {"ok":false} for a terminal it does not have, so the JSON answer decides,
// whatever the exit code. timedOut reports a probe that ran out of time.
func probeOrca(ctx context.Context, ref Ref) (l Liveness, timedOut bool) {
	out, err := run(ctx, os.Environ(), ref.Binary, "terminal", "read", "--terminal", ref.Terminal, "--screen", "--json")
	if errors.Is(err, errTimedOut) {
		return Unknown, true
	}
	var payload struct {
		OK *bool `json:"ok"`
	}
	if json.Unmarshal([]byte(out), &payload) != nil || payload.OK == nil {
		return Unknown, false
	}
	if *payload.OK {
		return Alive, false
	}
	return Gone, false
}

func closeHerdr(ctx context.Context, ref Ref) string {
	if !strings.HasPrefix(ref.Session, sessionPrefix) || ref.Home == "" || ref.Workspace == "" {
		return fmt.Sprintf("herdr session %q is not an orchestra session with a recorded home and workspace; left open",
			ref.Session)
	}
	env := herdrEnv(ref.Home)
	call := func(args ...string) (string, error) {
		return run(ctx, env, ref.Binary, append([]string{"--session", ref.Session}, args...)...)
	}
	_, closeErr := call("workspace", "close", ref.Workspace)
	open, listErr := workspaces(call)
	switch {
	case closeErr != nil && listErr != nil:
		// A server that is gone took the workspace with it.
		if strings.Contains(closeErr.Error(), "not running") {
			return ""
		}
		return fmt.Sprintf("could not close herdr workspace %s of %s: %s", ref.Workspace, ref.Session, closeErr)
	case closeErr != nil && contains(open, ref.Workspace):
		return fmt.Sprintf("could not close herdr workspace %s of %s: %s", ref.Workspace, ref.Session, closeErr)
	case listErr != nil:
		return "" // closed; whether the server is idle is unknown, so it keeps running
	}
	if len(open) == 0 {
		if _, err := call("server", "stop"); err != nil {
			return fmt.Sprintf("closed herdr workspace %s, but could not stop the idle server of %s: %s",
				ref.Workspace, ref.Session, err)
		}
	}
	return ""
}

// workspaces is the workspace ids `workspace list` reports.
func workspaces(call func(args ...string) (string, error)) ([]string, error) {
	out, err := call("workspace", "list")
	if err != nil {
		return nil, err
	}
	return parseWorkspaces(out)
}

// parseWorkspaces is the workspace ids in the output of `workspace list`.
func parseWorkspaces(out string) ([]string, error) {
	var payload struct {
		Result struct {
			Workspaces []struct {
				ID string `json:"workspace_id"`
			} `json:"workspaces"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(out), &payload); err != nil || payload.Result.Workspaces == nil {
		return nil, errors.New("unreadable herdr workspace list")
	}
	ids := make([]string, 0, len(payload.Result.Workspaces))
	for _, w := range payload.Result.Workspaces {
		ids = append(ids, w.ID)
	}
	return ids, nil
}

// closeOrca closes ref's Orca terminal. A terminal that the close fails on
// but that a probe finds gone is already closed; anything else is reported.
func closeOrca(ctx context.Context, ref Ref) string {
	if ref.Terminal == "" {
		return "no Orca terminal recorded for the hosted session; left open"
	}
	out, err := run(ctx, os.Environ(), ref.Binary, "terminal", "close", "--terminal", ref.Terminal, "--tab", "--json")
	if err == nil {
		var payload struct {
			OK bool `json:"ok"`
		}
		if json.Unmarshal([]byte(out), &payload) != nil || !payload.OK {
			err = errors.New("orca did not report ok")
		}
	}
	if err != nil {
		if liveness, _ := probeOrca(ctx, ref); liveness == Gone {
			return ""
		}
		return fmt.Sprintf("could not close Orca terminal %s: %s", ref.Terminal, err)
	}
	return ""
}

// herdrEnv is the process env pointed at orchestra's herdr home, with
// nothing of the user's own herdr.
func herdrEnv(home string) []string {
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if k == "XDG_CONFIG_HOME" || strings.HasPrefix(k, "HERDR_") {
			continue
		}
		env = append(env, kv)
	}
	return append(env, "XDG_CONFIG_HOME="+home)
}

// errTimedOut is what a host call returns when its context ran out.
var errTimedOut = errors.New("timed out")

// run is one host call: its stdout, or an error carrying its stderr. The
// stdout is returned with a failed call too, since a host can report a
// failure in it (Orca's {"ok":false}).
func run(ctx context.Context, env []string, bin string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = env
	cmd.WaitDelay = time.Second
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	if ctx.Err() != nil {
		return "", errTimedOut
	}
	if err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = err.Error()
		}
		return out.String(), errors.New(msg)
	}
	return out.String(), nil
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
