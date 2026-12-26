package formal

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/plan"
)

// qrunsSamples is how many random runs quint draws for one reach class or
// broken variant before it stops looking for a violation.
const qrunsSamples = 20000

// qrunsReachRuns and qrunsBrokenRuns are the runs that each reach class and
// each broken variant gets, when random runs show them.
const (
	qrunsReachRuns  = 5
	qrunsBrokenRuns = 3
)

// qrunsRedraws is how many times a run equal to one already kept is drawn
// again. A model that keeps giving the same run has no more to show.
const qrunsRedraws = 40

// qrunsTraceName matches the trace files that quint writes for
// `--out-itf run_{seq}.itf.json`.
var qrunsTraceName = regexp.MustCompile(`^run_([0-9]+)\.itf\.json$`)

// qrunsReplayInit and qrunsReplayStep match the declarations that let a
// source be replayed from its start and step by step.
var (
	qrunsReplayInit = regexp.MustCompile(`\baction\s+replayInit\b`)
	qrunsReplayStep = regexp.MustCompile(`\baction\s+replayStep\b`)
)

// qrunsGen is one Generate call: the runs kept so far, the calls made, and the
// runs file being written.
type qrunsGen struct {
	ctx   context.Context
	q     quintTool
	l     Located
	src   string
	runs  *plan.Runs
	inv   []string // the claims the source does not declare temporal
	flags []string // the --init and --step flags the source asks for
	k     int64    // calls made so far; each call's seed is Seed plus k
	seen  map[string]bool
	count map[string]int // runs kept per variant, which numbers their ids
	out   bytes.Buffer
}

// qrunsOpts is one call of quint run: the module to run, how many random runs
// it draws, how many traces it writes, and the invariants a run must break.
type qrunsOpts struct {
	main       string
	samples    int
	traces     int
	invariants []string
}

// qrunsDraw is what one call made: the call, its seed, and the trace files it
// wrote, in the order of their seq.
type qrunsDraw struct {
	call   quintCall
	seed   int64
	traces [][]byte
}

// Generate returns the runs file of a spec check: the reference runs of the
// checked model, then the runs that reach each reach class, then the runs that
// violate each broken variant. It writes nothing into the tree, and equal input
// gives equal bytes.
func (q quintTool) Generate(ctx context.Context, l Located, j Job) ([]byte, error) {
	if j.Check.Runs == nil {
		return nil, fmt.Errorf("check %s asks for no runs", j.Check.ID)
	}
	src := filepath.Join(j.Tree, filepath.FromSlash(j.Check.Source))
	text, err := os.ReadFile(src)
	if err != nil {
		return nil, err
	}
	g := &qrunsGen{ctx: ctx, q: q, l: l, src: src, runs: j.Check.Runs,
		seen: map[string]bool{}, count: map[string]int{}}
	temporal := quintTemporal(string(text))
	for _, cl := range j.Check.Claims {
		if !temporal[cl.Name] {
			g.inv = append(g.inv, cl.Name)
		}
	}
	code := qrunsCode(string(text))
	if qrunsReplayInit.MatchString(code) {
		g.flags = append(g.flags, "--init", "replayInit")
	}
	if qrunsReplayStep.MatchString(code) {
		g.flags = append(g.flags, "--step", "replayStep")
	}
	if err := g.reference(); err != nil {
		return nil, err
	}
	for _, class := range j.Check.Reach {
		o := qrunsOpts{samples: qrunsSamples, invariants: []string{"not(" + class + ")"}}
		if err := g.draw("reference", class, qrunsReachRuns, o); err != nil {
			return nil, err
		}
	}
	// Without an invariant that the claims state, a broken variant has nothing
	// to violate, so it gets no runs.
	if len(g.inv) > 0 {
		for _, id := range j.Check.Broken {
			o := qrunsOpts{main: id, samples: qrunsSamples, invariants: g.inv}
			if err := g.draw(id, "", qrunsBrokenRuns, o); err != nil {
				return nil, err
			}
		}
	}
	return g.out.Bytes(), nil
}

// reference makes the one call that draws the reference runs. Every trace it
// writes is a run of the checked model, so a call that does not end cleanly is
// an error, and so is a call that writes nothing.
func (g *qrunsGen) reference() error {
	d, err := g.run(qrunsOpts{samples: g.runs.Count, traces: g.runs.Count})
	if err != nil {
		return err
	}
	if !d.call.clean() {
		return qrunsFail(d.call)
	}
	if len(d.traces) == 0 {
		return errors.New("quint run: no trace was written")
	}
	for _, raw := range d.traces {
		if _, err := g.keep("reference", "", d.seed, raw); err != nil {
			return err
		}
	}
	return nil
}

// draw keeps up to want runs of variant that violate the invariants in o. A
// call that does not violate ends the class or variant without an error. A run
// equal to one kept is drawn again, up to qrunsRedraws times for that run.
func (g *qrunsGen) draw(variant, reach string, want int, o qrunsOpts) error {
	for kept := 0; kept < want; {
		redraws := 0
		for {
			d, err := g.run(o)
			if err != nil {
				return err
			}
			if !quintViolated(d.call, quintRunViolation) {
				if d.call.clean() {
					return nil
				}
				return qrunsFail(d.call)
			}
			if len(d.traces) == 0 {
				return errors.New("quint run: no trace was written")
			}
			ok, err := g.keep(variant, reach, d.seed, d.traces[0])
			if err != nil {
				return err
			}
			if ok {
				kept++
				break
			}
			if redraws == qrunsRedraws {
				return nil
			}
			redraws++
		}
	}
	return nil
}

// run makes one call of quint run in a new directory, which is removed
// afterwards, and reads the trace files the call wrote.
func (g *qrunsGen) run(o qrunsOpts) (qrunsDraw, error) {
	dir, err := os.MkdirTemp("", "quint-runs-")
	if err != nil {
		return qrunsDraw{}, err
	}
	defer os.RemoveAll(dir)
	d := qrunsDraw{seed: g.runs.Seed + g.k}
	g.k++
	args := []string{"run", g.src, "--backend", quintBackend}
	if o.main != "" {
		args = append(args, "--main", o.main)
	}
	args = append(args, "--mbt", "--out-itf", "run_{seq}.itf.json",
		"--max-steps", strconv.Itoa(g.runs.Steps),
		"--seed", strconv.FormatInt(d.seed, 10),
		"--max-samples", strconv.Itoa(o.samples))
	if o.traces > 0 {
		args = append(args, "--n-traces", strconv.Itoa(o.traces))
	}
	if len(o.invariants) > 0 {
		args = append(args, "--invariants")
		args = append(args, o.invariants...)
	}
	args = append(args, g.flags...)
	d.call = g.q.in(g.ctx, g.l, dir, args...)
	d.traces, err = qrunsTraces(dir)
	return d, err
}

// keep translates one trace and appends it as a run, unless an equal run of the
// same variant is already kept. It reports whether the run was kept.
func (g *qrunsGen) keep(variant, reach string, seed int64, raw []byte) (bool, error) {
	steps, err := qrunsSteps(raw)
	if err != nil {
		return false, err
	}
	text, err := qrunsMarshal(steps)
	if err != nil {
		return false, err
	}
	key := variant + "\x00" + string(text)
	if g.seen[key] {
		return false, nil
	}
	g.seen[key] = true
	g.count[variant]++
	line, err := qrunsMarshal(map[string]any{
		"id":      fmt.Sprintf("%s-%03d", variant, g.count[variant]),
		"reach":   reach,
		"seed":    seed,
		"steps":   steps,
		"variant": variant,
	})
	if err != nil {
		return false, err
	}
	g.out.Write(line)
	g.out.WriteByte('\n')
	return true, nil
}

// qrunsFail is the error of a call that did not end by itself or ended with an
// error that is not a violation: the last lines it printed, or the error.
func qrunsFail(c quintCall) error {
	if c.err != nil {
		return fmt.Errorf("quint run: %w", c.err)
	}
	return errors.New("quint run: " + quintTail(c.output))
}

// qrunsTraces returns the trace files in dir, in the numeric order of their seq.
func qrunsTraces(dir string) ([][]byte, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	type file struct {
		seq  int
		name string
	}
	var files []file
	for _, e := range entries {
		m := qrunsTraceName.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		seq, err := strconv.Atoi(m[1])
		if err != nil {
			return nil, err
		}
		files = append(files, file{seq, e.Name()})
	}
	sort.Slice(files, func(a, b int) bool { return files[a].seq < files[b].seq })
	out := make([][]byte, 0, len(files))
	for _, f := range files {
		data, err := os.ReadFile(filepath.Join(dir, f.name))
		if err != nil {
			return nil, err
		}
		out = append(out, data)
	}
	return out, nil
}

// qrunsSteps translates one Informal Trace Format file into the steps of a run.
// The first state is the init step; the others take their action from the trace.
func qrunsSteps(raw []byte) ([]any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var itf struct {
		States []map[string]any `json:"states"`
	}
	if err := dec.Decode(&itf); err != nil {
		return nil, fmt.Errorf("quint run: trace: %w", err)
	}
	if len(itf.States) == 0 {
		return nil, errors.New("quint run: trace has no states")
	}
	steps := make([]any, 0, len(itf.States))
	for i, s := range itf.States {
		action := "init"
		if i > 0 {
			action, _ = s["mbt::actionTaken"].(string)
		}
		picks, err := qrunsPicks(s["mbt::nondetPicks"])
		if err != nil {
			return nil, err
		}
		state := map[string]any{}
		for k, v := range s {
			if k == "#meta" || strings.HasPrefix(k, "mbt::") {
				continue
			}
			t, err := qrunsValue(v)
			if err != nil {
				return nil, err
			}
			state[qrunsVariable(k, s)] = t
		}
		steps = append(steps, map[string]any{"action": action, "picks": picks, "state": state})
	}
	return steps, nil
}

// qrunsVariable is a variable's own name: Quint writes one of an instance as
// `main::instance::v`, and the main module differs per broken variant. Two that
// would share a name keep their full ones.
func qrunsVariable(full string, state map[string]any) string {
	short := full[strings.LastIndex(full, ":")+1:]
	for k := range state {
		if k != full && k[strings.LastIndex(k, ":")+1:] == short {
			return full
		}
	}
	return short
}

// qrunsPicks returns the choices a step made, by name. A choice that is None
// was not made and is left out.
func qrunsPicks(v any) (map[string]any, error) {
	picks := map[string]any{}
	named, _ := v.(map[string]any)
	for name, o := range named {
		opt, ok := o.(map[string]any)
		if !ok || opt["tag"] != "Some" {
			continue
		}
		t, err := qrunsValue(opt["value"])
		if err != nil {
			return nil, err
		}
		picks[name] = t
	}
	return picks, nil
}

// qrunsValue translates one value of the trace into plain JSON: sets become
// sorted lists, maps with string keys become objects, and sums without payload
// become their tag.
func qrunsValue(v any) (any, error) {
	switch x := v.(type) {
	case []any:
		return qrunsEach(x)
	case map[string]any:
		if len(x) == 1 {
			if b, ok := x["#bigint"]; ok {
				return qrunsBigint(b)
			}
			if a, ok := x["#set"]; ok {
				items, err := qrunsList(a)
				if err != nil {
					return nil, err
				}
				return qrunsSorted(items)
			}
			if a, ok := x["#tup"]; ok {
				return qrunsList(a)
			}
			if a, ok := x["#map"]; ok {
				return qrunsMap(a)
			}
		}
		if len(x) == 2 {
			tag, isTag := x["tag"].(string)
			payload, hasValue := x["value"]
			if isTag && hasValue {
				if qrunsIsEmptyTuple(payload) {
					return tag, nil
				}
				t, err := qrunsValue(payload)
				if err != nil {
					return nil, err
				}
				return map[string]any{"tag": tag, "value": t}, nil
			}
		}
		out := make(map[string]any, len(x))
		for k, e := range x {
			t, err := qrunsValue(e)
			if err != nil {
				return nil, err
			}
			out[k] = t
		}
		return out, nil
	default:
		return v, nil
	}
}

// qrunsEach translates each element of a list, keeping their order.
func qrunsEach(items []any) ([]any, error) {
	out := make([]any, len(items))
	for i, e := range items {
		t, err := qrunsValue(e)
		if err != nil {
			return nil, err
		}
		out[i] = t
	}
	return out, nil
}

// qrunsList translates the list that a marker such as #set or #tup holds.
func qrunsList(v any) ([]any, error) {
	a, ok := v.([]any)
	if !ok {
		return nil, errors.New("quint run: trace value is not a list")
	}
	return qrunsEach(a)
}

// qrunsIsEmptyTuple reports whether v is {"#tup":[]}, the payload of a sum
// value without a payload.
func qrunsIsEmptyTuple(v any) bool {
	m, ok := v.(map[string]any)
	if !ok || len(m) != 1 {
		return false
	}
	tup, ok := m["#tup"].([]any)
	return ok && len(tup) == 0
}

// qrunsBigint translates a big integer as a number when it fits in int64, and
// keeps it as a string when it does not.
func qrunsBigint(v any) (any, error) {
	s, ok := v.(string)
	if !ok {
		return nil, errors.New("quint run: #bigint is not a string")
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return s, nil
	}
	return json.Number(strconv.FormatInt(n, 10)), nil
}

// qrunsMap translates a map: an object when every key is a string, otherwise a
// list of [key, value] pairs, so that keys of any type stay as they are.
func qrunsMap(v any) (any, error) {
	pairs, err := qrunsList(v)
	if err != nil {
		return nil, err
	}
	allStrings := true
	for _, p := range pairs {
		kv, ok := p.([]any)
		if !ok || len(kv) != 2 {
			return nil, errors.New("quint run: map entry is not a [key, value] pair")
		}
		if _, ok := kv[0].(string); !ok {
			allStrings = false
		}
	}
	if !allStrings {
		return qrunsSorted(pairs)
	}
	out := make(map[string]any, len(pairs))
	for _, p := range pairs {
		kv := p.([]any)
		out[kv[0].(string)] = kv[1]
	}
	return out, nil
}

// qrunsSorted sorts translated values by their JSON text, so that a set has the
// same order whatever order the trace wrote it in.
func qrunsSorted(items []any) ([]any, error) {
	type keyed struct {
		text string
		v    any
	}
	ks := make([]keyed, len(items))
	for i, v := range items {
		t, err := qrunsMarshal(v)
		if err != nil {
			return nil, err
		}
		ks[i] = keyed{string(t), v}
	}
	sort.SliceStable(ks, func(a, b int) bool { return ks[a].text < ks[b].text })
	out := make([]any, len(ks))
	for i := range ks {
		out[i] = ks[i].v
	}
	return out, nil
}

// qrunsMarshal encodes v as JSON without spaces, HTML escaping, or the final
// newline. Map keys come out sorted.
func qrunsMarshal(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// qrunsCode returns the source with its comments removed, so that a commented
// declaration does not count.
func qrunsCode(text string) string {
	text = quintBlockComment.ReplaceAllString(text, " ")
	return quintLineComment.ReplaceAllString(text, "")
}
