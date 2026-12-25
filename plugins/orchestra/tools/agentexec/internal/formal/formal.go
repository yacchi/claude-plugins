// Package formal is the one contract with the formal verification tools. A tool
// is one adapter that registers itself here; the rest of agent-exec (plan next,
// plan lint, the freeze, the gate, doctor) sees only the types below.
package formal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/tools"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/plan"
)

// Extent says how much a result looked at: the domain, the size, what the
// claim leaves out, and how many cases fell in each class.
type Extent struct {
	Domain  string         `json:"domain"`
	Size    int            `json:"size"`
	Bound   string         `json:"bound"`
	Classes map[string]int `json:"classes"`
}

// MarshalJSON writes a nil Classes map as {} so that the output never holds null.
func (e Extent) MarshalJSON() ([]byte, error) {
	type plain Extent
	p := plain(e)
	if p.Classes == nil {
		p.Classes = map[string]int{}
	}
	return json.Marshal(p)
}

// Result is the one shape agent-exec stores and prints for a single obligation,
// whatever the tool that answered it.
type Result struct {
	Check          string  `json:"check"`
	Property       string  `json:"property"`
	Means          string  `json:"means"`
	Obligation     string  `json:"obligation"`
	Outcome        string  `json:"outcome"`
	Extent         Extent  `json:"extent"`
	Counterexample any     `json:"counterexample"`
	Note           string  `json:"note"`
	Seconds        float64 `json:"seconds"`
}

// Outcomes a Result can carry.
const (
	Proved           = "proved"
	NoCounterexample = "no-counterexample"
	Holds            = "holds"
	Refuted          = "refuted"
	Killed           = "killed"
	Survived         = "survived"
	Reached          = "reached"
	Unreached        = "unreached"
	NotRun           = "not-run"
)

// Passed reports whether the outcome counts as a pass.
func (r Result) Passed() bool {
	switch r.Outcome {
	case Proved, NoCounterexample, Holds, Killed, Reached:
		return true
	}
	return false
}

// Tool is a formal verification tool as agent-exec sees it.
type Tool interface {
	// Info returns the ID, the means the tool can establish, and whether it can generate runs.
	Info() plan.ToolInfo
	// Version returns the pinned version.
	Version() string
	// Parts returns what `tools install` fetches for the platform; nil means no build exists for it.
	Parts(goos, goarch string) []Part
	// Locate finds the installed tool for dir. It returns a *Missing when the tool is absent,
	// and it neither runs anything nor downloads anything.
	Locate(dir string) (Located, error)
	// Check returns one Result per j.Want, in that order.
	Check(ctx context.Context, l Located, j Job) []Result
}

// Generator is a Tool that can generate the runs file of a checked model.
type Generator interface {
	// Generate returns the runs file; equal input must give equal bytes.
	Generate(ctx context.Context, l Located, j Job) ([]byte, error)
}

// Job is the work for one spec check: the tree it runs in, the check, and the
// obligations it must discharge.
type Job struct {
	// Tree is an absolute path. The context carries the check's timeout.
	Tree  string
	Check plan.SpecCheck
	Want  []plan.Want
}

// Located is an installed tool: its version, the directories that go first on
// PATH, and the environment entries it needs.
type Located struct {
	Version string
	Bin     []string
	Env     []string
}

// Environ returns base with Bin placed first on PATH and then Env applied. It
// does not modify base.
func (l Located) Environ(base []string) []string {
	env := append([]string(nil), base...)
	if len(l.Bin) > 0 {
		sep := string(os.PathListSeparator)
		value := strings.Join(l.Bin, sep)
		found := false
		for i, e := range env {
			if sameKey(envKey(e), "PATH") {
				if old := e[strings.Index(e, "=")+1:]; old != "" {
					value += sep + old
				}
				env[i] = "PATH=" + value
				found = true
				break
			}
		}
		if !found {
			env = append(env, "PATH="+value)
		}
	}
	for _, e := range l.Env {
		key := envKey(e)
		// "KEY=" removes the variable; a bare "KEY" with no "=" is taken the same way.
		remove := !strings.Contains(e, "=") || strings.HasSuffix(e, "=")
		out := env[:0:0]
		replaced := false
		for _, cur := range env {
			if !sameKey(envKey(cur), key) {
				out = append(out, cur)
				continue
			}
			if remove || replaced {
				continue
			}
			out = append(out, e)
			replaced = true
		}
		if !remove && !replaced {
			out = append(out, e)
		}
		env = out
	}
	return env
}

// envKey returns the text before the first "=" of an environment entry.
func envKey(e string) string {
	if i := strings.Index(e, "="); i >= 0 {
		return e[:i]
	}
	return e
}

// sameKey compares environment variable names; Windows names are case-insensitive.
func sameKey(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// Missing reports that a tool is not installed or not usable. Install is the
// command for the user; Bytes is the download it implies, at most.
type Missing struct {
	Tool, Version, Why, Install string
	Bytes                       int64
}

// Error returns a one-line description, e.g. "quint 0.35.1 is not ready: not installed".
func (m *Missing) Error() string {
	return m.Tool + " " + m.Version + " is not ready: " + m.Why
}

// Part is one download of a tool, as `tools install` fetches it.
type Part struct {
	Name, Kind, Source, SHA256 string
	// Bytes is the download size, shown to the user before anything is fetched.
	Bytes int64
	// Into is a directory below Dir; "" is Dir itself.
	Into string
	// Strip is the number of leading path elements dropped from archive members.
	Strip int
	// Only lists the archive members to keep, as named in the archive; nil keeps all.
	Only []string
	// Exec lists the files made executable, relative to Into.
	Exec []string
}

// registry holds the tools by ID.
var registry = map[string]Tool{}

// Register adds a tool to the registry. A second tool with the same ID is a
// programming error and panics.
func Register(t Tool) {
	id := t.Info().ID
	if _, ok := registry[id]; ok {
		panic("formal: tool " + id + " registered twice")
	}
	registry[id] = t
}

// Lookup returns the tool with the given ID.
func Lookup(id string) (Tool, bool) {
	t, ok := registry[id]
	return t, ok
}

// Tools returns the registered tools sorted by ID. It is never nil.
func Tools() []Tool {
	ids := make([]string, 0, len(registry))
	for id := range registry {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := []Tool{}
	for _, id := range ids {
		out = append(out, registry[id])
	}
	return out
}

// Infos returns the plan.ToolInfo of every registered tool, sorted by ID. A nil
// Means becomes an empty slice so that it renders as [] and not null.
func Infos() []plan.ToolInfo {
	out := []plan.ToolInfo{}
	for _, t := range Tools() {
		info := t.Info()
		if info.Means == nil {
			info.Means = []string{}
		}
		out = append(out, info)
	}
	return out
}

// Dir returns the directory a tool version is installed in.
func Dir(id, version string) string {
	return filepath.Join(tools.Root(), "formal", id+"-"+version)
}

// platform is one OS and architecture that the download size is taken over.
type platform struct{ goos, goarch string }

// downloadPlatforms are the platforms whose downloads count toward the size
// shown to the user, so that the figure reads the same everywhere.
var downloadPlatforms = []platform{
	{"darwin", "amd64"}, {"darwin", "arm64"}, {"linux", "amd64"}, {"linux", "arm64"}, {"windows", "amd64"},
}

// downloadMB returns the largest total download of a tool over the download
// platforms, in megabytes.
func downloadMB(t Tool) int {
	var most int64
	for _, p := range downloadPlatforms {
		var sum int64
		for _, part := range t.Parts(p.goos, p.goarch) {
			sum += part.Bytes
		}
		if sum > most {
			most = sum
		}
	}
	return int(math.Round(float64(most) / 1e6))
}

// Section returns, per registered tool ID, its version and whether it is ready
// in the current directory, with the reason and the install command when not.
func Section() map[string]any {
	wd, err := os.Getwd()
	if err != nil {
		wd = "."
	}
	out := map[string]any{}
	for _, t := range Tools() {
		entry := map[string]any{"version": t.Version(), "ready": false, "why": "", "install": "", "mb": 0}
		if t.Parts(runtime.GOOS, runtime.GOARCH) == nil {
			entry["why"] = "no build for " + runtime.GOOS + "/" + runtime.GOARCH
			entry["mb"] = downloadMB(t)
		} else if _, err := t.Locate(wd); err == nil {
			entry["ready"] = true
		} else {
			var m *Missing
			if errors.As(err, &m) {
				entry["why"] = m.Why
				entry["install"] = m.Install
				if m.Bytes != 0 {
					entry["mb"] = downloadMB(t)
				}
			} else {
				entry["why"] = err.Error()
				entry["mb"] = downloadMB(t)
			}
		}
		out[t.Info().ID] = entry
	}
	return out
}

// Text renders a Section as one line for doctor.
func Text(section map[string]any) string {
	const prefix = "formal tools (only plans whose checks name them need them): "
	if len(section) == 0 {
		return prefix + "none"
	}
	ids := make([]string, 0, len(section))
	for id := range section {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	items := make([]string, 0, len(ids))
	for _, id := range ids {
		e, _ := section[id].(map[string]any)
		version, _ := e["version"].(string)
		ready, _ := e["ready"].(bool)
		why, _ := e["why"].(string)
		install, _ := e["install"].(string)
		mb, _ := e["mb"].(int)
		switch {
		case ready:
			items = append(items, id+" "+version+" ready")
		case install != "" && mb > 0:
			items = append(items, fmt.Sprintf("%s %s not ready, %s (%d MB)", id, version, install, mb))
		case install != "":
			items = append(items, id+" "+version+" not ready, "+install)
		default:
			items = append(items, id+" "+version+" not ready, "+why)
		}
	}
	return prefix + strings.Join(items, "; ")
}
