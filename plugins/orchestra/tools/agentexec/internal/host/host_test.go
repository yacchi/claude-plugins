package host

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/config"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/fsutil"
)

// The fixtures are registries the retired Python hosts wrote (recorded by a
// generator script removed at the v0.55.0 cutover; see git history): Go
// must read them and write them back byte for byte, so registries left by a
// pre-cutover run stay usable.
func TestRegistryFixturesRoundTrip(t *testing.T) {
	files, _ := filepath.Glob("testdata/registry/*.json")
	if len(files) < 5 {
		t.Fatalf("expected the registry fixtures, found %v", files)
	}
	for _, f := range files {
		want, _ := os.ReadFile(f)
		got, err := EncodeRegistry(LoadRegistryFile(f))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s: round trip differs:\n%s\nwant:\n%s", f, got, want)
		}
		// through Session too: every key survives
		data := LoadRegistryFile(f)
		for pkg, v := range data {
			rec, ok := v.(map[string]any)
			if !ok || pkg == "_warm" {
				continue
			}
			data[pkg] = SessionFromRecord("herdr", rec).Record()
		}
		if got, _ := EncodeRegistry(data); !bytes.Equal(got, want) {
			t.Errorf("%s: session round trip differs:\n%s", f, got)
		}
	}
}

// A registry Go builds from scratch is the file earlier versions wrote for
// the same sessions.
func TestRegistryWrittenByGoMatchesFixture(t *testing.T) {
	dir := t.TempDir()
	reg := &Registry{FileName: "herdr-sessions.json"}
	session := func(pkg string, extra map[string]any) *Session {
		s := &Session{Pkg: pkg, Worktree: "/repo/.claude/worktrees/pkg-" + pkg, Extra: map[string]any{
			"branch": "orchestra/abcdef12/pkg-" + pkg, "workspace": nil, "pane": nil, "repo": "/repo",
			"model": "opus", "cls": "standard", "state_dir": "herdr-start", "created": true,
			"herdr_session": "orchestra-abcdef12", "add_dirs": []string{"/repo", "herdr-start"}, "net_mark": 0,
		}}
		for k, v := range extra {
			s.Extra[k] = v
		}
		return s
	}
	a := session("a", map[string]any{"workspace": "w1", "pane": "w1:p1",
		"warm_session": "1b4e28ba-2fa1-41d2-883f-0016d3cca427", "warm_worktree": "/repo/.claude/worktrees/warm-opus"})
	a.Terminal = "p-a"
	if err := reg.Save(dir, a); err != nil {
		t.Fatal(err)
	}
	b := session("b-ünï", map[string]any{"model": "sonnet", "cls": "light", "created": false,
		"net_mark": 3, "fork_first": true})
	if err := reg.Save(dir, b); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(reg.Path(dir))
	want, _ := os.ReadFile("testdata/registry/herdr-two.json")
	if !bytes.Equal(got, want) {
		t.Errorf("go-written registry differs:\n%s\nwant:\n%s", got, want)
	}
	// floats survive a rewrite as numbers
	if err := reg.Update(dir, func(d map[string]any) bool {
		d["_warm"] = map[string]any{"x": map[string]any{"last_used": 100000.0, "created_at": 1e-05}}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	warm := config.ObjectAt(config.ObjectAt(reg.Load(dir), "_warm"), "x")
	num := func(v any) float64 { f, _ := strconv.ParseFloat(fmt.Sprint(v), 64); return f }
	if num(warm["last_used"]) != 100000 || num(warm["created_at"]) != 1e-05 {
		t.Errorf("floats not kept: %v", warm)
	}
	if err := reg.Forget(dir, "a"); err != nil {
		t.Fatal(err)
	}
	if _, ok := reg.Load(dir)["a"]; ok {
		t.Error("forget left the record")
	}
	if s, ok := ReadSession(dir, "herdr-sessions.json", "herdr", "b-ünï"); !ok || s.Str("model") != "sonnet" || s.Terminal != "" {
		t.Errorf("ReadSession = %+v %v", s, ok)
	}
}

func TestSessionRecordAccessors(t *testing.T) {
	s := SessionFromRecord("orca", map[string]any{"pkg": "A", "worktree": "/w", "terminal": nil,
		"fresh": true, "add_dirs": []any{"/a", 3, "/b"}})
	if s.Pkg != "A" || s.Worktree != "/w" || s.Terminal != "" || s.Name != "orca" {
		t.Fatalf("%+v", s)
	}
	if !reflect.DeepEqual(s.Strings("add_dirs"), []string{"/a", "/b"}) {
		t.Error(s.Strings("add_dirs"))
	}
	if !s.Pop("fresh") || s.Pop("fresh") {
		t.Error("pop")
	}
	if rec := s.Record(); rec["terminal"] != nil || rec["pkg"] != "A" {
		t.Error(rec)
	}
}

func TestNormalizeEnabled(t *testing.T) {
	for v, want := range map[any]Tri{true: TriTrue, false: TriFalse, "false": TriFalse, "Never": TriFalse,
		"required": TriTrue, "auto": TriAuto, nil: TriAuto, "maybe": TriAuto, " ON ": TriTrue} {
		if got := NormalizeEnabled(v); got != want {
			t.Errorf("%v: %v want %v", v, got, want)
		}
	}
}

func resolved(t *testing.T, js string) *config.Resolved {
	t.Helper()
	v, err := fsutil.DecodeJSON([]byte(js))
	if err != nil {
		t.Fatal(err)
	}
	return &config.Resolved{Values: config.DeepMerge(config.Defaults(), v.(map[string]any))}
}

func TestMergeConfigKeepsDefaultsUnderNullAndMergesModels(t *testing.T) {
	c := MergeConfig(resolved(t, `{"orca": {"models": {"light": "haiku"}, "task_timeout": null, "enabled": "no"}}`), "orca")
	if c.Model("light") != "haiku" || c.Model("standard") != "sonnet" || c.Model("review") != "" {
		t.Error("models", c.Model("light"), c.Model("standard"))
	}
	if c.Settings().TaskTimeout != 3600*time.Second || c.Enabled != TriFalse {
		t.Error(c.Settings(), c.Enabled)
	}
	h := MergeConfig(resolved(t, `{"herdr": {"warm": {"min_packages": 5}}}`), "herdr")
	w := h.Sub("warm")
	if v, _ := w["min_packages"]; ConfigFloat(v, 0) != 5 {
		t.Error(v)
	}
	if v, _ := w["ttl_seconds"]; ConfigFloat(v, 0) != 3000 {
		t.Error("warm defaults lost", v)
	}
	if MergeConfig(nil, "herdr").Settings().StartupTimeout != 90*time.Second {
		t.Error("defaults")
	}
}

func TestIsolationFlags(t *testing.T) {
	root := filepath.Join(t.TempDir(), "plugin")
	_ = os.MkdirAll(filepath.Join(root, ".claude-plugin"), 0o755)
	_ = os.MkdirAll(filepath.Join(root, "tools"), 0o755)
	_ = os.WriteFile(filepath.Join(root, ".claude-plugin", "plugin.json"), []byte("{}"), 0o644)
	t.Setenv("AGENT_EXEC_BOOTSTRAP", filepath.Join(root, "tools", "agent-exec"))
	c := MergeConfig(nil, "orca")
	flags, err := IsolationFlags(c, []string{"claude"})
	want := []string{"--strict-mcp-config", "--setting-sources", "project,local", "--plugin-dir", root,
		"--settings", isolateSettings, "--no-chrome"}
	if err != nil || !reflect.DeepEqual(flags, want) {
		t.Errorf("%v %v", flags, err)
	}
	flags, _ = IsolationFlags(c, []string{"claude", "--strict-mcp-config", "--setting-sources=user", "--plugin-dir", "/p", "--no-chrome"})
	if !reflect.DeepEqual(flags, []string{"--settings", isolateSettings}) {
		t.Error(flags)
	}
	inherit := MergeConfig(resolved(t, `{"orca": {"user_config": "inherit"}}`), "orca")
	if flags, _ := IsolationFlags(inherit, []string{"claude"}); !reflect.DeepEqual(flags, []string{"--settings", remoteControlOffSettings}) {
		t.Error(flags)
	}
	bad := MergeConfig(resolved(t, `{"orca": {"user_config": "mine"}}`), "orca")
	if _, err := IsolationFlags(bad, nil); AsNeed(err).Kind != KindError || !strings.Contains(err.Error(), "invalid user_config: mine") {
		t.Error(err)
	}
}

// A user --settings must set disableRemoteControl itself, in both modes; a
// valid one is kept as the only --settings.
func TestUserSettingsMustDisableRemoteControl(t *testing.T) {
	for _, mode := range []string{"isolate", "inherit"} {
		c := MergeConfig(resolved(t, `{"orca": {"user_config": "`+mode+`"}}`), "orca")
		for _, tokens := range [][]string{
			{"claude", "--settings", `{"model":"opus"}`},
			{"claude", "--settings=/path/settings.json"},
			{"claude", "--settings"},
		} {
			if _, err := IsolationFlags(c, tokens); AsNeed(err).Kind != KindError {
				t.Errorf("%s %v: %v", mode, tokens, err)
			}
		}
		flags, err := IsolationFlags(c, []string{"claude", "--settings", `{"disableRemoteControl": true}`})
		if err != nil || strings.Count(strings.Join(flags, " "), "--settings") != 0 {
			t.Errorf("%s: %v %v", mode, flags, err)
		}
	}
}

// The advisor tool is switched off for every hosted worker; `isolate` adds
// its two switches on top.
func TestHostedIsolationEnvDisablesAdvisor(t *testing.T) {
	const advisorOff = "CLAUDE_CODE_DISABLE_ADVISOR_TOOL=1"
	inherit := MergeConfig(resolved(t, `{"orca": {"user_config": "inherit"}}`), "orca")
	if env, err := IsolationEnv(inherit); err != nil || !reflect.DeepEqual(env, []string{advisorOff}) {
		t.Errorf("inherit: %v %v", env, err)
	}
	isolate := MergeConfig(resolved(t, `{"orca": {"user_config": "isolate"}}`), "orca")
	want := []string{"CLAUDE_CODE_DISABLE_BUNDLED_SKILLS=1", "CLAUDE_CODE_AUTO_CONNECT_IDE=false", advisorOff}
	if env, err := IsolationEnv(isolate); err != nil || !reflect.DeepEqual(env, want) {
		t.Errorf("isolate: %v %v", env, err)
	}
}

var orcaTrustScreen = []string{
	" Accessing workspace:",
	" Quick safety check: Is this a project you created or one you trust? (Like your own code)",
	" ❯ No, exit",
	"   Yes, I trust this folder",
	" Enter to confirm · Esc to cancel",
}

func TestScreenClassifiers(t *testing.T) {
	if !IsTrust(orcaTrustScreen) || TrustYesSelected(orcaTrustScreen) {
		t.Error("trust")
	}
	if !TrustYesSelected([]string{"  ❯ Yes, I trust this folder"}) {
		t.Error("yes selected")
	}
	if !IsTrustText("Accessing workspace\nIs this a project you created or one you trust?") ||
		!IsTrustText("  2. Yes, I TRUST this folder") || IsTrustText("login required") {
		t.Error("trust text")
	}
	if !IsLoginText("  ⎿  Not logged in · Please run /login") || !IsLoginText("Invalid API key · Run /login") ||
		IsLoginText("fix the /login route") || IsLoginText("Not logged in") {
		t.Error("login text")
	}
	if !HasPromptBox([]string{"", "❯ "}) || IsDialog([]string{"", "❯ "}) {
		t.Error("prompt box")
	}
	if !IsDialog([]string{"❯ 1. Yes", "  2. No"}) || !IsDialog([]string{"❯ No, exit"}) {
		t.Error("dialog")
	}
	for _, screen := range [][]string{{"  No matches found for pattern"}, {"● Done", "  No issues found", "❯ "},
		{"  Yes, the file exists"}, {"Cancel the build if needed"}, {"Allow list updated"}} {
		if IsDialog(screen) {
			t.Errorf("not a dialog: %q", screen)
		}
	}
	screen := []string{"● Editing", "Do you want to make this edit to a.txt?", "❯ 1. Yes", "  2. No", "Esc to cancel"}
	if got := DialogLines(screen); !reflect.DeepEqual(got, screen[1:4]) {
		t.Errorf("dialog lines %q", got)
	}
}

func TestShellSplit(t *testing.T) {
	for in, want := range map[string][]string{
		`--model opus --permission-mode auto`: {"--model", "opus", "--permission-mode", "auto"},
		`a 'b c' "d \"e\" \$f \x" g\ h`:       {"a", "b c", `d "e" $f \x`, "g h"},
		``:                                    {},
	} {
		got, err := ShellSplit(in)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	if _, err := ShellSplit(`a "b`); err == nil {
		t.Error("unclosed quote")
	}
}

func TestPromptLineAndResultOutput(t *testing.T) {
	line := PromptLine([]string{"/p/one.md", "/p/two.md"}, "/s/a.result.json")
	want := `Read the worker prompt from /p/one.md and /p/two.md and carry it out. You are a worker: do it yourself in your working tree; do not load orchestra:run, call the Workflow tool, or run agent-exec dispatch or agent-exec wave. When you are completely done, ` +
		`write /s/a.result.json containing JSON {"status": "ok"|"escalate", "summary": "<what you changed and anything a reviewer must know; no code or logs>"}. ` +
		`If you must ESCALATE, put the reason in summary.`
	if line != want {
		t.Errorf("%s", line)
	}
	s := &Session{Pkg: "a", Worktree: "/w"}
	out := ResultOutput("herdr", s, "p-a", true, map[string]any{"status": "escalate", "summary": "why",
		"network_denials": []any{map[string]any{"host": "x", "port": 443}}})
	if out["answer"] != "ESCALATE: why" || out["session_id"] != "p-a" || out["resumed"] != true ||
		out["executor"] != "herdr" || out["network_denials"] == nil {
		t.Error(out)
	}
	if out := ResultOutput("orca", s, "", false, map[string]any{"status": "ok"}); out["answer"] != "" || out["network_denials"] != nil {
		t.Error(out)
	}
}

func TestReadResult(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "r.json")
	for body, ok := range map[string]bool{`{"status": "ok"}`: true, `{"status": "escalate"}`: true,
		`{"status": "done"}`: false, `{"status": "ok"`: false, `[1]`: false} {
		_ = os.WriteFile(p, []byte(body), 0o644)
		if got := ReadResult(p) != nil; got != ok {
			t.Errorf("%s: %v", body, got)
		}
	}
	ResetResult(filepath.Join(dir, "sub", "x.json"))
	if st, err := os.Stat(filepath.Join(dir, "sub")); err != nil || !st.IsDir() {
		t.Error("ResetResult did not make the dir")
	}
}

func TestSortedDirsDropsNested(t *testing.T) {
	cases := []struct {
		name string
		in   []string
		want []string
	}{
		{"child dropped regardless of order", []string{"/a/specs/api", "/a/specs", "/a/specs/ui"}, []string{"/a/specs"}},
		{"sibling prefix is not ancestor", []string{"/a/b", "/a/bc"}, []string{"/a/b", "/a/bc"}},
		{"trailing slash cleaned then deduped", []string{"/a/b/", "/a/b"}, []string{"/a/b"}},
		{"duplicates collapse", []string{"/x", "/a", "/x"}, []string{"/a", "/x"}},
		{"root drops everything", []string{"/", "/a"}, []string{"/"}},
		{"empty", []string{}, []string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := SortedDirs(tc.in)
			// The wanted dirs are absolute as the OS spells them ("/a" is
			// "/a" on Unix, "C:\a" on Windows).
			want := []string{}
			for _, w := range tc.want {
				a, err := filepath.Abs(filepath.FromSlash(w))
				if err != nil {
					t.Fatal(err)
				}
				want = append(want, a)
			}
			if got == nil || !reflect.DeepEqual(got, want) {
				t.Errorf("SortedDirs(%q) = %q, want %q", tc.in, got, want)
			}
		})
	}
	rel := SortedDirs([]string{"rel"})
	if len(rel) != 1 || !filepath.IsAbs(rel[0]) {
		t.Errorf("relative dir not made absolute: %q", rel)
	}
}

// The screen of a pane whose claude is held by the --add-dir dialog, with
// the shell noise printed before it.
var addDirScreen = []string{
	"zsh: locking failed for ~/.zsh_history: Resource temporarily unavailable",
	"Warning: Ignoring extra certs from `/etc/ssl/cert.pem`, load failed: no such file",
	"",
	" Adding a new directory:",
	" /Users/u/.local/state/claude-orchestra/plans/hooks-view",
	"",
	" This session hasn't worked here before. Is this a directory you created or one you trust?",
	" Claude Code'll be able to read, edit, and execute files here. Your answer holds for this session.",
	"",
	" ❯ No, exit",
	"   Yes, add it",
	"",
	" Enter to confirm · Esc to cancel",
}

func TestAddDirDialogIsRecognizedAndItsDirectoryRead(t *testing.T) {
	text := strings.Join(addDirScreen, "\n")
	if !IsAddDir(addDirScreen) || !IsAddDirText(text) || IsTrust(addDirScreen) || IsTrustText(text) {
		t.Fatal("classification")
	}
	if got := AddDirPath(addDirScreen); got != "/Users/u/.local/state/claude-orchestra/plans/hooks-view" {
		t.Errorf("path %q", got)
	}
	if AddDirYesSelected(addDirScreen) || !AddDirYesSelected([]string{" ❯ Yes, add it"}) {
		t.Error("selection")
	}
	// framed, wrapped over two lines, no blank line before the prose
	framed := []string{"╭─ Adding a new directory: ─╮", "│ /very/long/pa │", "│ th/to/dir │", "│ This session hasn't worked here before. │"}
	if got := AddDirPath(framed); got != "/very/long/path/to/dir" {
		t.Errorf("framed %q", got)
	}
	if AddDirPath([]string{"Adding a new directory:", "", "Is this a directory you trust?"}) != "" || AddDirPath([]string{"❯ "}) != "" {
		t.Error("no path")
	}
	if IsAddDir([]string{"❯ ", "Claude Code"}) {
		t.Error("prompt box")
	}
	// Claude Code on Windows prints a drive path
	for _, dir := range []string{`C:\Users\u\AppData\Local\claude-orchestra\plans\p`, "d:/repo/sub"} {
		if got := AddDirPath([]string{"Adding a new directory:", dir, "", "This session hasn't worked here before."}); got != dir {
			t.Errorf("drive path %q, want %q", got, dir)
		}
	}
	if AddDirPath([]string{"Adding a new directory:", "C:relative", ""}) != "" {
		t.Error("a drive-relative path is not a path")
	}
}

func TestAddDirAllowedOnlyForDirsOrchestraPassed(t *testing.T) {
	passed := []string{"/state/plans/p", "/repo"}
	for dir, want := range map[string]bool{
		"/state/plans/p": true, "/state/plans/p/specs": true, "/repo": true, "/repo/.claude/worktrees/x": true,
		"/state/plans/p2": false, "/state": false, "/repo2": false, "/": false, "": false, "relative/dir": false,
	} {
		if got := AddDirAllowed(dir, passed...); got != want {
			t.Errorf("%q = %v, want %v", dir, got, want)
		}
	}
	if AddDirAllowed("/repo", "", "relative") {
		t.Error("relative and empty entries allow nothing")
	}

	// Windows folds case: the dialog may print the folder in another case
	was := addDirFoldCase
	t.Cleanup(func() { addDirFoldCase = was })
	addDirFoldCase = true
	if !AddDirAllowed("/Repo/Sub", "/repo") || AddDirAllowed("/Repo2", "/repo") {
		t.Error("case folding")
	}
}
