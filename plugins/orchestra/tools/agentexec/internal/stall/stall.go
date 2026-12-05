// Package stall keeps the ledger of the agents a session's main loop spawned
// and judges, once a minute when the hooks module asks, which of them have
// stalled: no transcript of the agent or of any of its descendants has
// changed for the configured time. A stalled agent gets a handoff file and
// the module is told what to say to the instructor and, when nobody acts, to
// the person. See docs/design-stall-watch.md.
package stall

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/config"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/fsutil"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/paths"
)

// Settings are enforcement.stall resolved.
type Settings struct {
	Off                 bool
	Stall               time.Duration // no activity in the subtree for this long is a stall
	Waiting             time.Duration // the shorter limit while the agent waits on its own background work
	Escalate            time.Duration // after the instructor was told, the person is told after this long
	NotifyAfterHandoffs int           // a replacement this many handoffs deep that stalls tells the person at once
}

// DefaultSettings are the values when enforcement.stall sets nothing.
func DefaultSettings() Settings {
	return Settings{Stall: 20 * time.Minute, Waiting: 10 * time.Minute, Escalate: 15 * time.Minute, NotifyAfterHandoffs: 2}
}

// SettingsFrom reads enforcement.stall: "off" (or false) turns the watch
// off; an object overrides minutes, waiting_minutes, escalate_minutes and
// notify_after_handoffs one by one. A value that is not a positive number
// keeps its default. ORCHESTRA_STALL_GUARD=off or ORCHESTRA_ENFORCEMENT=off
// also turns it off, as the hooks module reads them.
func SettingsFrom(cfg *config.Resolved) Settings {
	s := DefaultSettings()
	if envOff("ORCHESTRA_STALL_GUARD") || envOff("ORCHESTRA_ENFORCEMENT") {
		s.Off = true
		return s
	}
	if cfg == nil {
		return s
	}
	v, ok := cfg.Lookup("enforcement", "stall")
	if !ok {
		return s
	}
	switch x := v.(type) {
	case bool:
		s.Off = !x
	case string:
		s.Off = strings.EqualFold(strings.TrimSpace(x), "off")
	case map[string]any:
		if d, ok := minutes(x["minutes"]); ok {
			s.Stall = d
		}
		if d, ok := minutes(x["waiting_minutes"]); ok {
			s.Waiting = d
		}
		if d, ok := minutes(x["escalate_minutes"]); ok {
			s.Escalate = d
		}
		if n, ok := number(x["notify_after_handoffs"]); ok && n >= 1 {
			s.NotifyAfterHandoffs = int(n)
		}
	}
	return s
}

// envOff reads a switch exactly as the other guards do: the value off.
func envOff(name string) bool {
	return os.Getenv(name) == "off"
}

func number(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case float64:
		return n, true
	}
	return 0, false
}

// minutes is a positive number of minutes (fractions allowed) as a duration.
func minutes(v any) (time.Duration, bool) {
	n, ok := number(v)
	if !ok || n <= 0 {
		return 0, false
	}
	return time.Duration(n * float64(time.Minute)), true
}

// Entry is one agent the main loop spawned.
type Entry struct {
	Agent       string     `json:"agent"`
	Type        string     `json:"type"`
	Description string     `json:"description"`
	Background  bool       `json:"background"`
	StartedAt   time.Time  `json:"started_at"`
	Ended       bool       `json:"ended,omitempty"`
	Replaces    string     `json:"replaces,omitempty"` // the stalled agent whose handoff its prompt named
	Attempt     int        `json:"attempt,omitempty"`  // how many handoffs deep: 0 for an agent that replaces none
	StalledAt   *time.Time `json:"stalled_at,omitempty"`
	// Signaled: the stall at StalledAt was told to the instructor. A stall
	// decided but not told (the check died before it printed) is told again.
	Signaled bool `json:"signaled,omitempty"`
	// SignaledAt: when it was first told; the person is told escalate_minutes
	// after that, not after the stall was decided.
	SignaledAt  *time.Time `json:"signaled_at,omitempty"`
	Escalated   bool       `json:"escalated,omitempty"`
	Handoff     string     `json:"handoff,omitempty"`
	SnoozeUntil *time.Time `json:"snooze_until,omitempty"` // the instructor judged it busy: no stall until then
	// AwakeAt: the session was suspended (sleep, Ctrl-Z) and woke then. It
	// counts as activity, so nobody is judged stalled for the suspension.
	AwakeAt *time.Time `json:"awake_at,omitempty"`
	// What the last check saw, for a person reading the ledger.
	LastStatus   string     `json:"last_status,omitempty"`
	LastActivity *time.Time `json:"last_activity,omitempty"`
	LastCheck    *time.Time `json:"last_check,omitempty"`
}

// Ledger is one session's entries, in spawn order.
type Ledger struct {
	Session string  `json:"session"`
	Entries []Entry `json:"entries"`
	// CheckedAt is the last check's time. An agent with more than suspendGap
	// since the later of it and the agent's start lived through a suspension
	// (noteCheck).
	CheckedAt *time.Time `json:"checked_at,omitempty"`
}

var idPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

// ValidID reports whether id is safe as one path element.
func ValidID(id string) bool { return idPattern.MatchString(id) }

// Dir is <state>/stall, where each session's ledger lives.
func Dir() string { return filepath.Join(paths.StateDir(), "stall") }

func ledgerPath(session string) string { return filepath.Join(Dir(), session+".json") }

// HandoffPath is where the stall handoff of an agent is written, beside the
// handoffs agents leave when they return (and expired with them).
func HandoffPath(session, agent string) string {
	return filepath.Join(paths.StateDir(), "handoffs", session, "stall-"+agent+".md")
}

// registerGrace is how long a fresh registration is kept live although the
// agent list the check was given does not show it running.
const registerGrace = 2 * time.Minute

// ledgerMaxAge is how long a session's ledger is kept after its last write,
// as long as the handoffs it names.
const ledgerMaxAge = 7 * 24 * time.Hour

// expire removes ledgers not written for ledgerMaxAge, each with its lock
// file, and temporary files as old. A lock file is judged only by its
// ledger: flock does not touch its time, so an old lock file may be in use.
// Best effort.
func expire(now time.Time) {
	entries, err := os.ReadDir(Dir())
	if err != nil {
		return
	}
	for _, de := range entries {
		// a ledger, or a temporary file a write killed half-way left behind
		tmp := strings.Contains(de.Name(), ".json.tmp-")
		if de.IsDir() || !(strings.HasSuffix(de.Name(), ".json") || tmp) {
			continue
		}
		info, err := de.Info()
		if err != nil || now.Sub(info.ModTime()) <= ledgerMaxAge {
			continue
		}
		path := filepath.Join(Dir(), de.Name())
		if tmp {
			_ = os.Remove(path)
			continue
		}
		if os.Remove(path) == nil {
			_ = os.Remove(path + ".lock")
		}
	}
}

// handoffRef finds a stall handoff file named in a prompt: the agent id it
// was written for.
var handoffRef = regexp.MustCompile(`stall-([A-Za-z0-9_.-]{1,128}?)\.md`)

// withLedger runs fn on the session's ledger under its lock and writes it
// back when fn reports a change. A missing ledger reads as empty; create
// false skips a session that has none.
func withLedger(session string, create bool, fn func(*Ledger) bool) error {
	path := ledgerPath(session)
	if !create {
		if _, err := os.Stat(path); err != nil {
			return nil
		}
	}
	if err := fsutil.EnsureDir(Dir(), 0o755); err != nil {
		return err
	}
	unlock, err := fsutil.Lock(path+".lock", fsutil.Exclusive, 10*time.Second)
	if err != nil {
		return err
	}
	defer unlock()
	l := Ledger{Session: session}
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &l)
	}
	if !fn(&l) {
		return nil
	}
	return fsutil.AtomicWriteJSON(path, l, 0o644)
}

// Spawn is what the module knows of a spawn when it registers one.
type Spawn struct {
	Session, Agent, Type, Description, Prompt string
	Background                                bool
	At                                        time.Time
}

// Register records a spawn of the main loop. The same agent registered again
// (a resume) is live again and keeps its history. A prompt that names the
// stall handoff the watch wrote for a stall it told (and that nobody acked,
// resumed or saw recover since) makes this one that agent's replacement,
// one handoff deeper.
func Register(s Spawn) (Entry, error) {
	expire(s.At)
	var out Entry
	err := withLedger(s.Session, true, func(l *Ledger) bool {
		for i := range l.Entries {
			if l.Entries[i].Agent == s.Agent {
				l.Entries[i].Ended = false
				l.Entries[i].StalledAt = nil
				l.Entries[i].Signaled = false
				l.Entries[i].SignaledAt = nil
				l.Entries[i].Escalated = false
				l.Entries[i].SnoozeUntil = nil
				// resumed: its old stall is over, so its handoff links nothing
				l.Entries[i].Handoff = ""
				l.Entries[i].StartedAt = s.At
				out = l.Entries[i]
				return true
			}
		}
		e := Entry{Agent: s.Agent, Type: s.Type, Description: s.Description, Background: s.Background, StartedAt: s.At}
		// Only the handoff of a stall the watch told, and that nobody judged
		// a false alarm since, links: a prompt that merely names stall-<id>.md
		// of an agent that never stalled, recovered or was acked is no
		// replacement.
		for _, m := range handoffRef.FindAllStringSubmatch(s.Prompt, -1) {
			for _, prev := range l.Entries {
				if prev.Agent == m[1] && prev.Agent != s.Agent && prev.Handoff != "" {
					e.Replaces = prev.Agent
					e.Attempt = prev.Attempt + 1
				}
			}
		}
		l.Entries = append(l.Entries, e)
		out = e
		return true
	})
	return out, err
}

// AgentState is one entry of `$.agent.list()` as the module passes it.
type AgentState struct {
	ID       string `json:"id"`
	Status   string `json:"status"`
	ParentID string `json:"parentId,omitempty"`
	Cwd      string `json:"cwd,omitempty"` // the directory it works in (its worktree), as the engine lists it
}

func ended(status string) bool {
	return status == "completed" || status == "failed" || status == "killed"
}

// busy is a descendant that is doing something itself. A waiting one is not:
// it may be the very agent whose background work hung, and its own
// transcript time already counts.
func busy(status string) bool {
	return status == "running" || status == "pending"
}

// Action is one thing the module does after a check.
type Action struct {
	Kind        string `json:"kind"` // stall, escalate or recovered
	Agent       string `json:"agent"`
	Description string `json:"description"`
	Handoff     string `json:"handoff,omitempty"`
	Prompt      string `json:"prompt,omitempty"` // for the instructor (stall)
	Notify      string `json:"notify,omitempty"` // for the person (escalate)
	Toast       string `json:"toast"`
}

// Result is what one check prints.
type Result struct {
	Watching int      `json:"watching"`
	Actions  []Action `json:"actions"`
}

// Env is what a check reads from outside the ledger, so tests can fake it.
type Env struct {
	Now          time.Time
	SubagentsDir string // "" when the session has none yet
	// WriteHandoff writes the stall handoff of an entry and returns its path
	// ("" when it could not be written).
	WriteHandoff func(e Entry, f Facts) string
}

// Facts are what the check saw of one agent.
type Facts struct {
	Status       string
	LastActivity time.Time
	Idle         time.Duration // judged against Limit: since the wake when the session was suspended
	Silent       time.Duration // since LastActivity, the suspension included: what the messages say
	AwakeAt      *time.Time    // set when Idle counts from a wake rather than from LastActivity
	Limit        time.Duration
	Waiting      bool // waiting on its own background work, with no agent of its subtree running
	Descendants  int
	Cwd          string   // the engine's directory for the agent, "" when unknown
	HandedBack   bool     // the agent itself has ended; only descendants are alive
	Live         []string // descendants that still run, wait or are pending
}

// suspendGap is how long an agent may go without a check (counted from the
// later of the last check and its start) before the session is taken for
// suspended in between (a laptop's sleep, Ctrl-Z): the module checks once a
// minute, and a slow check is bounded well below this (ProbeBudget).
const suspendGap = 5 * time.Minute

// told is what a check printed for one stalled entry, recorded once the
// actions are final.
type told struct {
	agent     string
	stalledAt time.Time
	handoff   string
	escalated bool      // the person was told as well
	at        time.Time // when the check told it
}

// pendingStall is a stall decided under the lock, to be told once its
// handoff is written outside it.
type pendingStall struct {
	entry Entry
	facts Facts
}

// Check judges every live entry of the session against the agents' states
// and records what it decided. A session with no ledger is not watched.
//
// It takes the ledger's lock twice and never holds it while it writes a
// handoff (git and gh probes): first it decides and records each new stall's
// StalledAt, then writes the handoffs, then records which stalls and
// escalations it told. A stall recorded but never told (the check died in
// between) is told by the next check. When the first write fails nothing is
// told (the next check decides again); when the last one fails the actions
// are still returned with the error, and the next check tells them again.
func Check(session string, states []AgentState, s Settings, env Env) (Result, error) {
	res := Result{Actions: []Action{}}
	if s.Off {
		return res, nil
	}
	byID := map[string]AgentState{}
	for _, st := range states {
		byID[st.ID] = st
	}
	tree := readTree(env.SubagentsDir)
	for _, st := range states {
		if st.ParentID != "" {
			tree.addChild(st.ParentID, st.ID)
		}
	}
	var early []Action
	var pending []pendingStall
	var marks []told
	err := withLedger(session, false, func(l *Ledger) bool {
		early, pending, marks = nil, nil, nil
		res.Watching = 0
		now := env.Now
		noteCheck(l, now)
		for i := range l.Entries {
			e := &l.Entries[i]
			if e.Ended {
				continue
			}
			st, present := byID[e.Agent]
			// A spawn registered after the module listed the agents, or a resume
			// listed with its old state, is not judged yet: ending it now would
			// drop it from the watch for good.
			if (!present || ended(st.Status)) && env.Now.Sub(e.StartedAt) < registerGrace {
				res.Watching++
				continue
			}
			// An agent that handed back while a descendant of its still runs or
			// waits stays watched: that descendant may be the one that hung.
			// It keeps its handoff whatever it ended with: an agent the instructor
			// stopped is the one a replacement is linked to, and the engine's
			// final status (killed, completed, or gone from the list) cannot tell
			// a stop from a false alarm that finished on its own.
			if (!present || ended(st.Status)) && len(liveDescendants(e.Agent, tree, byID)) == 0 {
				e.Ended = true
				e.LastStatus = st.Status
				continue
			}
			if !present {
				st = AgentState{ID: e.Agent, Status: "gone"}
			}
			res.Watching++
			f := judge(e, st, byID, tree, s, env)
			last := f.LastActivity
			e.LastStatus, e.LastActivity, e.LastCheck = st.Status, &last, &now
			if e.SnoozeUntil != nil && env.Now.Before(*e.SnoozeUntil) {
				continue
			}
			if f.Idle < f.Limit {
				if e.StalledAt != nil {
					if e.Signaled {
						early = append(early, recoveredAction(e))
					}
					e.StalledAt = nil
					e.Handoff = ""
					e.Signaled = false
					e.SignaledAt = nil
					e.Escalated = false
				}
				continue
			}
			if e.StalledAt == nil {
				e.StalledAt = &now
				e.Signaled = false
				e.SignaledAt = nil
				e.Escalated = false
			}
			if !e.Signaled {
				pending = append(pending, pendingStall{entry: *e, facts: f})
				continue
			}
			if !e.Escalated && e.SignaledAt != nil && env.Now.Sub(*e.SignaledAt) >= s.Escalate {
				early = append(early, escalateAction(e, f, "no-response"))
				marks = append(marks, told{agent: e.Agent, stalledAt: *e.StalledAt, handoff: e.Handoff, escalated: true, at: env.Now})
			}
		}
		return true
	})
	if err != nil {
		return res, err
	}
	res.Actions = append(res.Actions, early...)
	for _, p := range pending {
		e, f := p.entry, p.facts
		e.Handoff = ""
		if env.WriteHandoff != nil {
			e.Handoff = env.WriteHandoff(e, f)
		}
		res.Actions = append(res.Actions, stallAction(session, &e, f, s))
		m := told{agent: e.Agent, stalledAt: *e.StalledAt, handoff: e.Handoff, at: env.Now}
		if e.Attempt >= s.NotifyAfterHandoffs {
			res.Actions = append(res.Actions, escalateAction(&e, f, "handoffs"))
			m.escalated = true
		}
		marks = append(marks, m)
	}
	if len(marks) == 0 {
		return res, nil
	}
	err = withLedger(session, false, func(l *Ledger) bool {
		changed := false
		for _, m := range marks {
			for i := range l.Entries {
				e := &l.Entries[i]
				// an ack, a resume or a recovery in between wins
				if e.Agent != m.agent || e.Ended || e.StalledAt == nil || !e.StalledAt.Equal(m.stalledAt) {
					continue
				}
				if !e.Signaled {
					at := m.at
					e.SignaledAt = &at
				}
				e.Signaled = true
				e.Handoff = m.handoff
				if m.escalated {
					e.Escalated = true
				}
				changed = true
			}
		}
		return changed
	})
	return res, err
}

// noteCheck records a check at now. An agent that has gone more than
// suspendGap without a check since it was (re)started lived through a
// suspension of the session: it was frozen with it, so the wake counts as
// activity, and a stall already told keeps the time it was told minus the
// suspension before the person is told. The measure starts at the later of
// the last check and the agent's start, so a spawn before the first check is
// covered, and one after a pause in the checks (nothing watched, or a session
// resumed hours later) is not taken for a sleeper.
func noteCheck(l *Ledger, now time.Time) {
	for i := range l.Entries {
		e := &l.Entries[i]
		if e.Ended {
			continue
		}
		since := e.StartedAt
		if l.CheckedAt != nil && l.CheckedAt.After(since) {
			since = *l.CheckedAt
		}
		gap := now.Sub(since)
		if gap <= suspendGap {
			continue
		}
		e.AwakeAt = &now
		if e.SignaledAt != nil {
			shifted := e.SignaledAt.Add(gap)
			e.SignaledAt = &shifted
		}
	}
	l.CheckedAt = &now
}

// Touch records a check that judged nothing: the module ticks while the
// session is not watched (a -p run, or one no screen has attached to yet),
// so the time between real checks is not taken for a suspension once it is,
// and a real suspension meanwhile is noted as a check would note it.
// A session with no ledger is left alone.
func Touch(session string, now time.Time) error {
	return withLedger(session, false, func(l *Ledger) bool {
		noteCheck(l, now)
		return true
	})
}

// judge measures one live entry: the newest transcript change of the agent
// and every descendant, and the limit that applies to it now. A wake from a
// suspension counts as activity for a new stall, but not as a recovery from
// one already found: that takes a transcript that moved.
func judge(e *Entry, st AgentState, byID map[string]AgentState, tree *tree, s Settings, env Env) Facts {
	f := Facts{Status: st.Status, LastActivity: e.StartedAt, Limit: s.Stall, Cwd: st.Cwd}
	childBusy := false
	for _, id := range append([]string{e.Agent}, tree.descendants(e.Agent)...) {
		if id != e.Agent {
			f.Descendants++
			if d, ok := byID[id]; ok && busy(d.Status) {
				childBusy = true
			}
		}
		// os.Stat follows a symlink: the target's time is the activity.
		if fi, err := os.Stat(tree.transcript(env.SubagentsDir, id)); err == nil && fi.ModTime().After(f.LastActivity) {
			f.LastActivity = fi.ModTime()
		}
	}
	f.Live = liveDescendants(e.Agent, tree, byID)
	f.HandedBack = ended(st.Status) || st.Status == "gone"
	if (st.Status == "waiting" || f.HandedBack) && !childBusy {
		f.Waiting = true
		if s.Waiting < f.Limit {
			f.Limit = s.Waiting
		}
	}
	f.Silent = max(env.Now.Sub(f.LastActivity), 0)
	f.Idle = f.Silent
	if e.StalledAt == nil && e.AwakeAt != nil && e.AwakeAt.After(f.LastActivity) {
		f.AwakeAt = e.AwakeAt
		f.Idle = max(env.Now.Sub(*e.AwakeAt), 0)
	}
	return f
}

// liveDescendants are the descendants of id the engine lists as running,
// waiting or pending.
func liveDescendants(id string, tree *tree, byID map[string]AgentState) []string {
	var out []string
	for _, d := range tree.descendants(id) {
		if st, ok := byID[d]; ok && (busy(st.Status) || st.Status == "waiting") {
			out = append(out, d)
		}
	}
	return out
}

// tree is the parent → children map of the session's subagents, and where
// each one's transcript lies (workflow agents nest below subagents/).
type tree struct {
	children map[string][]string
	files    map[string]string
}

func (t *tree) addChild(parent, child string) {
	for _, c := range t.children[parent] {
		if c == child {
			return
		}
	}
	t.children[parent] = append(t.children[parent], child)
}

// transcript is the agent's transcript path: the one found on disk, else
// where Claude Code writes a top-level one.
func (t *tree) transcript(dir, id string) string {
	if p, ok := t.files[id]; ok {
		return p
	}
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "agent-"+id+".jsonl")
}

func (t *tree) descendants(id string) []string {
	var out []string
	seen := map[string]bool{id: true}
	queue := []string{id}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, c := range t.children[cur] {
			if !seen[c] {
				seen[c] = true
				out = append(out, c)
				queue = append(queue, c)
			}
		}
	}
	return out
}

// readTree walks the subagents directory, nested workflow directories
// included: each agent-<id>.meta.json's parentAgentId links the agent under
// its parent, and each agent-<id>.jsonl is its transcript. The disk keeps
// agents the engine no longer lists, so a long-finished reviewer still counts.
// Symlinked directories are not entered.
func readTree(dir string) *tree {
	t := &tree{children: map[string][]string{}, files: map[string]string{}}
	if dir == "" {
		return t
	}
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		name := d.Name()
		if d.IsDir() || !strings.HasPrefix(name, "agent-") {
			return nil
		}
		switch {
		case strings.HasSuffix(name, ".jsonl"):
			t.files[strings.TrimSuffix(strings.TrimPrefix(name, "agent-"), ".jsonl")] = path
		case strings.HasSuffix(name, ".meta.json"):
			id := strings.TrimSuffix(strings.TrimPrefix(name, "agent-"), ".meta.json")
			data, err := os.ReadFile(path)
			if err != nil {
				return nil
			}
			var meta struct {
				ParentAgentID string `json:"parentAgentId"`
			}
			if json.Unmarshal(data, &meta) == nil && meta.ParentAgentID != "" {
				t.addChild(meta.ParentAgentID, id)
			}
		}
		return nil
	})
	return t
}

// Ack records that the instructor judged a stalled agent busy: no stall and
// no notification for it until the snooze ends. ok is false when the agent
// is not a live entry of the session.
func Ack(session, agent string, snooze time.Duration, now time.Time) (bool, error) {
	found := false
	err := withLedger(session, false, func(l *Ledger) bool {
		for i := range l.Entries {
			e := &l.Entries[i]
			if e.Agent == agent && !e.Ended {
				until := now.Add(snooze)
				e.SnoozeUntil = &until
				e.StalledAt = nil
				e.Handoff = ""
				e.Signaled = false
				e.SignaledAt = nil
				e.Escalated = false
				found = true
				return true
			}
		}
		return false
	})
	return found, err
}
