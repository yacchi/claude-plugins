package herdr

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/config"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/gitx"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/host"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/hostref"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/isolate"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/sandbox"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/srt"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/transcript"
)

// maxStartLine keeps the start command under macOS MAX_CANON (1024): a pane
// whose shell line editor is not up yet reads in canonical mode and drops
// input past it, newline included, so claude never starts. The margin is
// for herdr's own quoting.
const maxStartLine = 1000

// --- registry -------------------------------------------------------------------

func (e *Executor) packageSessions(stateDir string) map[string]any {
	data := e.reg.Load(stateDir)
	delete(data, WarmKey)
	return data
}

func (e *Executor) sessionStateDir(s *host.Session) string {
	if sd := s.Str("state_dir"); sd != "" {
		return sd
	}
	return e.StateDir()
}

func (e *Executor) save(s *host.Session) {
	if s.Truthy("ephemeral") {
		return // the warm reader lives under WarmKey, not as a package
	}
	if err := e.reg.Save(e.sessionStateDir(s), s); err != nil {
		e.warnf("registry: %s", err)
	}
}

func (e *Executor) forget(s *host.Session) {
	if err := e.reg.Forget(e.sessionStateDir(s), s.Pkg); err != nil {
		e.warnf("registry: %s", err)
	}
}

// Session is the registered session of pkg. An agent herdr no longer knows
// is dropped from the session (the next prompt opens a new one on the same
// worktree); a worktree that is gone drops the whole entry.
func (e *Executor) Session(pkg, stateDir string) (*host.Session, bool) {
	stateDir = e.adoptStateDir(stateDir)
	if pkg == WarmKey || stateDir == "" {
		return nil, false
	}
	rec, ok := e.reg.Load(stateDir)[pkg].(map[string]any)
	if !ok {
		return nil, false
	}
	s := host.SessionFromRecord(e.Name(), rec)
	if s.Worktree == "" {
		return nil, false
	}
	if st, err := os.Stat(s.Worktree); err != nil || !st.IsDir() {
		s.Pkg = pkg
		s.Set("state_dir", stateDir)
		// A tree removed behind the host's back leaves its workspace and the
		// Claude in it running, and the agent name taken for the next start.
		if ws := s.Str("workspace"); ws != "" {
			_, _, _ = e.call(context.Background(), callTimeout, s.Str("herdr_session"), "workspace", "close", ws)
		}
		e.forget(s)
		return nil, false
	}
	if s.Terminal != "" {
		if _, err := e.status(context.Background(), s.Terminal, s.Str("herdr_session")); err != nil {
			s.Terminal = ""
			s.Set("workspace", nil)
			e.save(s)
		}
	}
	return s, true
}

// --- agent ------------------------------------------------------------------------

func (e *Executor) status(ctx context.Context, name, sname string) (string, error) {
	payload, _, err := e.call(ctx, callTimeout, sname, "agent", "get", name)
	if err != nil {
		return "", err
	}
	if s, ok := Find(payload, "agent_status").(string); ok {
		return s, nil
	}
	return "unknown", nil
}

// screen is the visible screen of an agent as text.
func (e *Executor) screen(ctx context.Context, name string) (string, error) {
	payload, out, err := e.call(ctx, callTimeout, "", "agent", "read", name, "--source", "visible")
	if err != nil {
		return "", err
	}
	if len(payload) > 0 {
		return strings.Join(Strings(payload), "\n"), nil
	}
	return out, nil
}

// bypassMissing is why a permission bypass is refused now, "" when the
// server runs under srt with the network allowlist enforced and the host
// filesystem sandbox applies.
func (e *Executor) bypassMissing() string {
	if !e.serverReady {
		return "the herdr server is not running yet"
	}
	if !e.sandboxed {
		return "the host filesystem sandbox does not apply (" + e.unsandboxed + ")"
	}
	if !e.netRestricted {
		return "the herdr server is not running under srt with the network allowlist enforced " +
			"(network not restricted: " + e.netReason + ")"
	}
	return ""
}

// nativeArgs are the claude arguments after `agent start ... --`.
func (e *Executor) nativeArgs(s *host.Session, fork bool) ([]string, error) {
	mode := e.cfg.Str("permission_mode")
	if e.cfg.Get("permission_mode") == nil {
		mode = "acceptEdits"
	}
	template := e.cfg.Str("args")
	if !permissionModes[mode] && mode != bypassMode {
		return nil, host.Need(host.KindError, "invalid herdr.permission_mode: "+mode)
	}
	if mode == bypassMode || strings.Contains(template, bypassMode) ||
		strings.Contains(template, "--dangerously-skip-permissions") {
		if missing := e.bypassMissing(); missing != "" {
			return nil, host.Need(host.KindError, "herdr permission bypass is not allowed: "+missing)
		}
	}
	model := s.Str("model")
	if model == "" {
		model = "opus"
	}
	text := strings.ReplaceAll(template, "{model}", model)
	text = strings.ReplaceAll(text, "{permission_mode}", mode)
	args, err := host.ShellSplit(text)
	if err != nil {
		return nil, host.Need(host.KindError, "invalid herdr.args: "+err.Error())
	}
	// The prompt files and the result file live outside the worktree;
	// without --add-dir the session stops on a permission dialog.
	for _, d := range s.Strings("add_dirs") {
		args = append(args, "--add-dir", d)
	}
	if sid := s.Str("claude_session_id"); sid != "" {
		args = append(args, "--session-id", sid)
	}
	if ws := s.Str("warm_session"); fork && ws != "" {
		args = append(args, "--resume", ws, "--fork-session")
	}
	// Every start (fresh, warm reader, fork, reopen) goes through here, so
	// warm and fork share one flag set: the cache prefix includes the tools.
	flags, err := host.IsolationFlags(e.cfg, args)
	if err != nil {
		return nil, err
	}
	return append(args, flags...), nil
}

// startLine is the command line the pane receives: claude with its
// arguments shell-quoted.
func startLine(native []string) string {
	quoted := make([]string, 0, len(native))
	for _, a := range native {
		quoted = append(quoted, sandbox.ShellQuote(a))
	}
	return "claude " + strings.Join(quoted, " ")
}

// paneScreen is the visible screen of a pane as text. The pane is read, not
// the agent: a failed start may leave the agent unknown to herdr.
func (e *Executor) paneScreen(ctx context.Context, pane string) (string, error) {
	payload, out, err := e.call(ctx, callTimeout, "", "pane", "read", pane, "--source", "visible")
	if err != nil {
		return "", err
	}
	if len(payload) > 0 {
		return strings.Join(Strings(payload), "\n"), nil
	}
	return out, nil
}

// startFailure is the detail of a failed start: err, then the tail of the
// pane's screen when there is one.
func (e *Executor) startFailure(ctx context.Context, pane string, err error) string {
	screen, serr := e.paneScreen(ctx, pane)
	if serr != nil || strings.TrimSpace(screen) == "" {
		return err.Error()
	}
	return err.Error() + "\n" + host.TailText(screen)
}

func callErr(err error) *CallError {
	var ce *CallError
	if errors.As(err, &ce) {
		return ce
	}
	return nil
}

// workspaceEnv is the env of the processes of a pane on tree: the worker's
// isolation switches (host.IsolationEnv) and the config.TreeEntries of tree
// (pnpm's global virtual store, mise's trust). Each workspace gets its own, so
// a setting change applies from the next package start.
func (e *Executor) workspaceEnv(tree string) ([]string, error) {
	env, err := host.IsolationEnv(e.cfg)
	if err != nil {
		return nil, err
	}
	return append(env, config.TreeEntries(config.PnpmGVS(e.tools), tree, os.Environ())...), nil
}

// openAgent opens a workspace and an agent on the session's worktree, up
// to a usable prompt. The trust dialog is a need unless auto_trust applies
// (a worktree this executor created, under a sandboxed server).
func (e *Executor) openAgent(ctx context.Context, s *host.Session, fork bool) (string, error) {
	e.mu.Lock()
	if e.repo == "" {
		e.repo = s.Str("repo")
	}
	e.mu.Unlock()
	if err := e.ensureServer(ctx); err != nil {
		return "", err
	}
	// Every claude process gets its own id (fresh, fork, reopen), so each
	// transcript is found by id; the warm reader keeps the id warm.go preset.
	if !s.Truthy("ephemeral") {
		s.Set("claude_session_id", transcript.NewSessionID())
	}
	native, err := e.nativeArgs(s, fork)
	if err != nil {
		return "", err
	}
	if line := startLine(native); len(line) > maxStartLine {
		return "", host.Need(host.KindError, fmt.Sprintf(
			"the claude start line is %d bytes, over the %d limit: a pane that is not ready reads its "+
				"input in canonical mode, and macOS MAX_CANON (1024) drops input past that, so claude never "+
				"starts; shorten it with fewer or shorter --add-dir paths (keep specs in one directory, "+
				"put the state dir on a shorter path)", len(line), maxStartLine))
	}
	name := AgentName(s.Pkg)
	e.dropStaleAgent(ctx, name)
	env, err := e.workspaceEnv(s.Worktree)
	if err != nil {
		return "", err
	}
	args := []string{"workspace", "create", "--cwd", s.Worktree, "--label", "wave " + s.Pkg, "--no-focus"}
	for _, kv := range env {
		args = append(args, "--env", kv)
	}
	payload, _, err := e.call(ctx, callTimeout, "", args...)
	if err != nil && !e.statusRunning(ctx) {
		// A parallel run's refresh may have stopped the server after
		// ensureServer: start it again and retry the create once.
		if err := e.restartServer(ctx); err != nil {
			return "", err
		}
		payload, _, err = e.call(ctx, callTimeout, "", args...)
	}
	if err != nil {
		return "", host.Need(host.KindError, err.Error())
	}
	workspace, _ := Find(payload, "workspace_id").(string)
	pane, _ := Find(payload, "pane_id").(string)
	if workspace == "" || pane == "" {
		return "", host.Need(host.KindError, "herdr workspace create returned no workspace/pane")
	}
	s.Set("workspace", workspace)
	s.Set("pane", pane)
	s.Terminal = name
	s.Set("herdr_session", e.sname)
	e.save(s)
	e.record(s, workspace, name)

	startup := e.cfg.Seconds("startup_timeout", 90)
	ms := strconv.FormatInt(startup.Milliseconds(), 10)
	timeout := startup + 30*time.Second
	ready := false
	for attempt := 0; attempt <= shellRetries; attempt++ {
		args := append([]string{"agent", "start", name, "--kind", "claude", "--pane", pane,
			"--timeout", ms, "--"}, native...)
		_, _, err := e.call(ctx, timeout, "", args...)
		if err == nil {
			ready = true
			break
		}
		// A pane created a moment ago may not have its shell up yet.
		if strings.Contains(err.Error(), "not an available shell") && attempt < shellRetries {
			if err := e.sleep(ctx, time.Second); err != nil {
				return "", host.AsNeed(err)
			}
			continue
		}
		if ce := callErr(err); ce == nil || ce.Code != "agent_not_ready" {
			return "", host.Need(host.KindError, e.startFailure(ctx, pane, err))
		}
		break
	}
	if ready {
		// herdr reports ready while an --add-dir dialog is still up: one read
		// of the screen clears it before the first prompt can reach it.
		if scr, err := e.screen(ctx, name); err == nil && host.IsAddDirText(scr) {
			if _, err := e.acceptAddDirs(ctx, s, name, scr); err != nil {
				return "", err
			}
			if err := e.awaitInput(ctx, s, name); err != nil {
				return "", err
			}
		}
		e.recordHosted(s)
		return name, nil
	}
	screen, err := e.screen(ctx, name)
	if err != nil {
		return "", host.Need(host.KindError, err.Error())
	}
	// Claude asks once per --add-dir directory, before or after the folder-trust
	// dialog; clear those first, whatever else is on the screen.
	if host.IsAddDirText(screen) {
		screen, err = e.acceptAddDirs(ctx, s, name, screen)
		if err != nil {
			return "", err
		}
		if !host.IsTrustText(screen) {
			if err := e.awaitInput(ctx, s, name); err != nil {
				return "", err
			}
			return name, nil
		}
	}
	if !host.IsTrustText(screen) {
		return "", host.Need(host.KindError, "agent not ready:\n"+host.TailText(screen))
	}
	autoTrust := e.cfg.Truthy("auto_trust")
	if !(autoTrust && s.Truthy("created") && e.sandboxed) {
		why := ""
		if autoTrust && s.Truthy("created") {
			why = " (auto_trust not applied: herdr not sandboxed: " + e.unsandboxed + ")"
		}
		return "", host.Need(host.KindTrust, s.Worktree+" needs the folder-trust dialog accepted once; "+
			"accept it with: "+e.reach(name, "<keys>")+why)
	}
	// The default option is "No, exit": move down first, then Enter.
	_, _, err = e.call(ctx, callTimeout, "", "agent", "send-keys", name, "down", "enter")
	if err == nil {
		// A bare `wait` returns at once while the dialog is still blocked
		// (launch_pending); only idle means it took the keys.
		_, _, err = e.call(ctx, timeout, "", "agent", "wait", name, "--until", "idle", "--timeout", ms)
	}
	if err != nil {
		tail := ""
		if scr, serr := e.screen(ctx, name); serr == nil {
			tail = host.TailText(scr)
		}
		return "", host.Need(host.KindStalled, "folder-trust dialog did not accept: "+err.Error()+"\n"+tail)
	}
	if err := e.awaitInput(ctx, s, name); err != nil {
		return "", err
	}
	e.emit(s.Pkg, "trust", name, nil)
	e.recordHosted(s)
	return name, nil
}

// recordHosted indexes the started claude session under its run, so the
// run's usage and resume lookups can find its transcript, and saves the
// session with the id.
func (e *Executor) recordHosted(s *host.Session) {
	runID := s.Str("run_id")
	if runID == "" {
		runID = e.runID
	}
	transcript.RecordHosted(runID, s.Str("claude_session_id"))
	e.save(s)
}

// awaitInput waits until the trust dialog is gone and Claude's input box
// is drawn: `agent wait --until idle` can return earlier, and a prompt sent
// then is swallowed while herdr still reports it ok. An --add-dir dialog
// that shows up on the way (its "❯ No, exit" line looks like an input box)
// is answered by acceptAddDirs.
func (e *Executor) awaitInput(ctx context.Context, s *host.Session, name string) error {
	deadline := e.now().Add(e.cfg.Seconds("startup_timeout", 90))
	for {
		screen, err := e.screen(ctx, name)
		if err != nil {
			screen = ""
		}
		if host.IsAddDirText(screen) {
			if screen, err = e.acceptAddDirs(ctx, s, name, screen); err != nil {
				return err
			}
		}
		if !host.IsTrustText(screen) && !host.IsAddDirText(screen) && host.HasPromptBox(host.SplitLines(screen)) {
			return host.AsNeedOrNil(e.sleep(ctx, inputSettle))
		}
		if !e.now().Before(deadline) {
			return host.Need(host.KindStalled, "input box never appeared after the startup dialogs:\n"+
				host.TailText(screen))
		}
		if err := e.sleep(ctx, e.pollShort()); err != nil {
			return host.AsNeed(err)
		}
	}
}

// dropStaleAgent closes the workspace of an agent already named name in this
// herdr session. openAgent runs only when the package has no live agent of
// its own, so one found here is a leftover (its tree removed while it ran, a
// crashed run) and would make `agent start` fail on the taken name.
func (e *Executor) dropStaleAgent(ctx context.Context, name string) {
	payload, _, err := e.call(ctx, callTimeout, "", "agent", "get", name)
	if err != nil {
		return
	}
	if ws, _ := Find(payload, "workspace_id").(string); ws != "" {
		if _, _, err := e.call(ctx, callTimeout, "", "workspace", "close", ws); err != nil {
			e.warnf("could not close the leftover agent %s: %s", name, err)
		}
	}
}

// record writes the workspace opened on the session's tree into the tree,
// where every removal of it finds and closes it.
func (e *Executor) record(s *host.Session, workspace, agent string) {
	home, err := e.homeFor(e.sname)
	if err == nil {
		err = isolate.WriteHostSession(s.Worktree, hostref.Ref{Host: hostref.Herdr, Binary: e.binary(),
			Session: e.sname, Home: home, Workspace: workspace, Agent: agent})
	}
	if err != nil {
		e.warnf("could not record the workspace in %s: %s", s.Worktree, err)
	}
}

// addDirResend is how long an answered --add-dir dialog may stay on screen
// before its keys are sent again: a screen read right after the keys can
// still show the old frame, and keys sent twice would answer the NEXT dialog
// without its directory being checked.
const addDirResend = 5 * time.Second

// addDirNeed is nil when the --add-dir dialog for dir may be accepted
// without a person, else the trust need. The conditions: auto_trust is on
// and dir is a directory orchestra itself passed (the plan, state and spec
// dirs, the request's repo root) or inside one. Unlike the folder-trust
// dialog, accepting it does not depend on the server being sandboxed or on
// who created the tree: the answer holds for this session only and the
// directories are orchestra's own.
func (e *Executor) addDirNeed(s *host.Session, dir, screen string) *host.NeedError {
	where := "accept it with: " + e.reach(s.Terminal, "<keys>")
	switch {
	case dir == "":
		return host.Need(host.KindTrust, s.Worktree+" is held by Claude's --add-dir trust dialog, but the "+
			"directory could not be read from the screen; "+where+":\n"+host.TailText(screen))
	case !e.cfg.Truthy("auto_trust"):
		return host.Need(host.KindTrust, dir+" needs Claude's --add-dir trust dialog accepted (auto_trust is off); "+where)
	case !host.AddDirAllowed(dir, append(s.Strings("add_dirs"), s.Str("repo"))...):
		return host.Need(host.KindTrust, dir+" needs Claude's --add-dir trust dialog accepted: orchestra did not "+
			"pass that directory with --add-dir, so auto_trust does not apply; "+where)
	}
	return nil
}

// acceptAddDirs answers the --add-dir trust dialogs on screen, one per
// directory, and returns the first screen without one. A dialog that may not
// be accepted is the trust need (naming its directory).
func (e *Executor) acceptAddDirs(ctx context.Context, s *host.Session, name, screen string) (string, error) {
	deadline := e.now().Add(e.cfg.Seconds("startup_timeout", 90))
	sent := map[string]int{}
	var lastDir string
	var lastSent time.Time
	for host.IsAddDirText(screen) {
		lines := host.SplitLines(screen)
		dir := host.AddDirPath(lines)
		if need := e.addDirNeed(s, dir, screen); need != nil {
			return "", need
		}
		if !e.now().Before(deadline) || sent[dir] >= 3 {
			return "", host.Need(host.KindStalled, "--add-dir trust dialog for "+dir+" did not accept:\n"+
				host.TailText(screen))
		}
		if dir != lastDir || e.now().Sub(lastSent) >= addDirResend {
			// The default option is "No, exit": move down first, then Enter.
			keys := []string{"down", "enter"}
			if host.AddDirYesSelected(lines) {
				keys = []string{"enter"}
			}
			if _, _, err := e.call(ctx, callTimeout, "", append([]string{"agent", "send-keys", name}, keys...)...); err != nil {
				return "", host.Need(host.KindError, err.Error())
			}
			if sent[dir] == 0 {
				e.emit(s.Pkg, "trust", name, map[string]any{"dir": dir})
			}
			sent[dir]++
			lastDir, lastSent = dir, e.now()
		}
		if err := e.sleep(ctx, e.pollShort()); err != nil {
			return "", host.AsNeed(err)
		}
		next, err := e.screen(ctx, name)
		if err != nil {
			return "", host.Need(host.KindError, err.Error())
		}
		screen = next
	}
	return screen, nil
}

// answerAddDir answers an --add-dir dialog that comes up while a task is
// running: accepted under addDirNeed as at startup, else a dialog stall for
// the person. A prompt left unsent in the input box by the dialog gets its
// Enter. The screen after the dialog is returned.
func (e *Executor) answerAddDir(ctx context.Context, s *host.Session, name, resultPath, screen string) (string, error) {
	dir := host.AddDirPath(host.SplitLines(screen))
	if e.addDirNeed(s, dir, screen) != nil {
		return "", e.dialogNeed(s, name, resultPath, screen)
	}
	next, err := e.acceptAddDirs(ctx, s, name, screen)
	if err != nil {
		if host.AsNeed(err).Kind == host.KindTrust {
			return "", e.dialogNeed(s, name, resultPath, screen)
		}
		return "", err
	}
	return next, e.enterPending(ctx, s, name, next)
}

// enterPending sends Enter when prompt text sits unsent in Claude's input
// box: the keys of a prompt typed while an --add-dir dialog was up went to
// the dialog, so the prompt is only submitted by this Enter.
func (e *Executor) enterPending(ctx context.Context, s *host.Session, name, screen string) error {
	if text, ok := host.PendingInput(host.SplitLines(screen)); !ok || text == "" {
		return nil
	}
	if _, _, err := e.call(ctx, callTimeout, "", "agent", "send-keys", name, "enter"); err != nil {
		return host.Need(host.KindError, err.Error())
	}
	e.emit(s.Pkg, "nudge", name, map[string]any{"how": "enter", "reason": "add-dir"})
	return nil
}

// reach is the command that answers the agent from outside orchestra. The
// herdr home is the XDG_CONFIG_HOME of the session.
func (e *Executor) reach(agent, keys string) string {
	home, _ := e.homeFor(e.sname)
	return "XDG_CONFIG_HOME=" + sandbox.ShellQuote(home) + " " + sandbox.ShellQuote(e.binary()) +
		" --session " + e.sname + " agent send-keys " + agent + " " + keys
}

func (e *Executor) closeAgent(s *host.Session) {
	workspace := s.Str("workspace")
	if workspace == "" {
		s.Terminal = ""
		return
	}
	handle := s.Terminal
	if _, _, err := e.call(context.Background(), callTimeout, s.Str("herdr_session"), "workspace", "close", workspace); err != nil {
		e.warnf("%s", err)
	} else if err := isolate.ClearHostSession(s.Worktree); err != nil && isDir(s.Worktree) {
		e.warnf("could not clear the hosted session record of %s: %s", s.Worktree, err)
	}
	s.Terminal = ""
	s.Set("workspace", nil)
	s.Set("pane", nil)
	e.save(s)
	e.emit(s.Pkg, "close", handle, nil)
}

// --- the contract ---------------------------------------------------------------------

func revParseCommit(repo, ref string) string {
	out, err := gitx.Run(repo, "rev-parse", "--verify", ref+"^{commit}")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// Start creates the orchestra worktree for `pkg-<id>` on baseRef, opens a
// workspace and a Claude agent there and waits for it to be usable. With a
// usable warm reader of the model the agent forks from it.
func (e *Executor) Start(ctx context.Context, pkgID, repo, baseRef, cls, model, runID, stateDir string, addDirs []string) (*host.Session, error) {
	if unsupportedOS != "" {
		return nil, host.Need(host.KindError, unsupportedOS)
	}
	stateDir = e.adoptStateDir(stateDir)
	e.mu.Lock()
	e.runID = runID
	if e.sname == "" {
		e.sname = SessionName(runID, e.Env)
	}
	if e.sname == "" {
		e.sname = "orchestra-" + sha8(absPath(stateDir))
	}
	e.mu.Unlock()
	baseSHA := revParseCommit(repo, baseRef)
	if baseSHA == "" {
		return nil, host.Need(host.KindError, "could not resolve "+baseRef+" to a commit")
	}
	dirs := host.SortedDirs(addDirs)
	warm := e.warmFor(ctx, pkgID, repo, baseRef, model, runID, stateDir, dirs)
	created, err := isolate.Create(repo, "pkg-"+pkgID, isolate.CreateOptions{
		Backend: isolate.BackendGit, Onto: baseSHA, Parent: isolate.IntegrationTreeFor(repo, baseRef), Carry: true,
		CarryExtra: e.isolation("carry_extra"), CarryFiles: e.carryFiles(),
	})
	if err != nil || (created.Status != "created" && created.Status != "exists") || !isDir(created.Path) {
		reason := created.Reason
		if err != nil {
			reason = err.Error()
		}
		return nil, host.Need(host.KindError, "could not create the worktree for "+pkgID+": "+orUnknown(reason))
	}
	s := &host.Session{Pkg: pkgID, Name: e.Name(), Worktree: created.Path, Extra: map[string]any{
		"branch": created.Branch, "workspace": nil, "pane": nil, "repo": repo,
		"model": model, "cls": cls, "state_dir": stateDir, "created": created.Status == "created",
		"herdr_session": e.sname, "add_dirs": dirs, "net_mark": e.netMark(), "run_id": runID,
	}}
	if warm != nil {
		s.Set("warm_session", warm.str("session_id"))
		s.Set("warm_worktree", warm.str("worktree"))
	}
	e.save(s)
	if len(created.Carried) > 0 || len(created.CarriedFiles) > 0 {
		method := created.CarryMethod
		if method == "" {
			method = "none"
		}
		e.emit(pkgID, "carry", "", map[string]any{"method": method, "files": len(created.CarriedFiles)})
	}
	name, err := e.openAgent(ctx, s, warm != nil)
	if err != nil && warm != nil {
		need := host.AsNeed(err)
		if need.Kind == host.KindError {
			// The fork could not start (e.g. the warm transcript is gone):
			// warm never fails a package, so start it fresh instead.
			e.warmMu.Lock()
			e.warmFailed[model] = true
			e.warmMu.Unlock()
			e.emit(pkgID, "warm-failed", "", map[string]any{"model": model, "reason": need.Detail})
			e.closeAgent(s)
			s.Delete("warm_session")
			s.Delete("warm_worktree")
			warm = nil
			name, err = e.openAgent(ctx, s, false)
		}
	}
	if err != nil {
		_ = e.Close(s, true)
		return nil, host.AsNeed(err)
	}
	var extra map[string]any
	if warm != nil {
		extra = map[string]any{"warm": warm.str("session_id")}
	}
	e.emit(pkgID, "start", name, extra)
	s.Set("fresh", true) // the first prompt is not a resume
	if warm != nil {
		s.Set("fork_first", true)
	}
	return s, nil
}

func (e *Executor) netMark() int {
	mark := 0
	e.withRun(func(r *srt.Run) { mark = r.Mark() })
	return mark
}

func (e *Executor) isolation(key string) []string {
	v, ok := e.tools.Lookup("isolation", key)
	if !ok {
		return nil
	}
	return toStrings(v)
}

func (e *Executor) carryFiles() []string {
	v, ok := e.tools.Lookup("isolation", "carry_files")
	if !ok || v == nil {
		return nil
	}
	out := toStrings(v)
	if out == nil {
		out = []string{}
	}
	return out
}

func toStrings(v any) []string {
	list, _ := v.([]any)
	var out []string
	for _, e := range list {
		if s, ok := e.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}

func isDir(p string) bool {
	st, err := os.Stat(p)
	return p != "" && err == nil && st.IsDir()
}
