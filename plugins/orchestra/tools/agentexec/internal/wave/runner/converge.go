package runner

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/checks"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/formal"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/fsutil"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/gitx"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/integrate"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/trace"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/verify"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/plan"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/state"
)

// clsBump is the class a fix-up for a package's failure gets.
var clsBump = map[string]string{"light": "standard", "standard": "deep", "deep": "deep"}

// fixupFile is fixups.json: the convergence rounds spent, the next fix-up
// number, and the fix-up packages (kept as stored, so a rewrite keeps
// them byte for byte).
type fixupFile struct {
	rounds, next int
	packages     []fixupPkg
}

type fixupPkg struct {
	pkg plan.Package
	raw any // the decoded object as stored or built
}

func (r *runner) fixupsPath() string { return filepath.Join(r.stateDir, "fixups.json") }

// loadFixups reads fixups.json; a file that is there but cannot be read is an
// error, because its packages would drop out of the run without a word.
func loadFixups(path string) (fixupFile, error) {
	f := fixupFile{rounds: 0, next: 1}
	data, err := fsutil.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return f, nil
	}
	if err != nil {
		return f, err
	}
	doc, err := fsutil.DecodeJSON(data)
	obj, ok := doc.(map[string]any)
	if err != nil || !ok {
		return f, fmt.Errorf("%s holds the run's fix-up packages and is damaged; repair it, or start over with a new state directory", path)
	}
	if n, ok := objGet(obj, "rounds").(int64); ok && n >= 0 {
		f.rounds = int(n)
	}
	if n, ok := objGet(obj, "next").(int64); ok && n >= 1 {
		f.next = int(n)
	}
	for _, e := range asList(objGet(obj, "packages")) {
		po, ok := e.(map[string]any)
		if !ok {
			continue
		}
		id, ok := objGet(po, "id").(string)
		if !ok {
			continue
		}
		pkg := plan.Package{ID: id, Spec: str(objGet(po, "spec")), Cls: str(objGet(po, "cls"))}
		for _, d := range asList(objGet(po, "depends_on")) {
			pkg.DependsOn = append(pkg.DependsOn, str(d))
		}
		for _, g := range asList(objGet(po, "files_owned")) {
			pkg.FilesOwned = append(pkg.FilesOwned, str(g))
		}
		switch p := objGet(po, "prio").(type) {
		case int64:
			pkg.Prio = float64(p)
		case float64:
			pkg.Prio = p
		}
		f.packages = append(f.packages, fixupPkg{pkg: pkg, raw: po})
	}
	return f, nil
}

func (r *runner) saveFixups() {
	pkgs := make([]any, len(r.fixups.packages))
	for i, p := range r.fixups.packages {
		pkgs[i] = p.raw
	}
	b, err := fsutil.MarshalJSONIndent(map[string]any{
		"rounds":   r.fixups.rounds,
		"next":     r.fixups.next,
		"packages": pkgs,
	})
	if err == nil {
		err = fsutil.AtomicWriteFile(r.fixupsPath(), append(b, '\n'), 0o644)
	}
	if err != nil {
		r.fail(err)
	}
}

type failure struct{ name, excerpt string }

// finalChecks runs the full checks on the integration tree: every check
// item without `fast: true` over the files changed since the base, then
// --full, then the spec checks that are ready. ok is false when nothing is
// configured or the environment failed (the run stopped).
func (r *runner) finalChecks() ([]failure, bool) {
	c := r.checksConfig()
	items := c.itemsWhere(false)
	full := r.opts.Full
	specs := r.readySpecChecks()
	if len(items) == 0 && full == "" && len(specs) == 0 {
		return nil, false
	}
	fullLock.Lock()
	defer fullLock.Unlock()
	trace.Lock(&r.intLock, "wave integration", trace.Attrs{})
	defer r.intLock.Unlock()
	r.emit("full-start", "", map[string]any{"mode": "final"})
	started := time.Now()
	if f := r.ensureFailure(r.intPath); f != nil {
		r.need("", "environment", "full checks: ensure failed\n"+f.excerpt)
		r.emit("environment", "", map[string]any{"sha": nullable(r.intHead()), "excerpt": f.excerpt})
		r.stop("environment: ensure failed before the full checks")
		return nil, false
	}
	var failures []failure
	if len(items) > 0 {
		var files []string
		if paths, err := gitx.Paths(r.intPath, "diff", "--name-only", "--no-renames", r.base+"..HEAD"); err == nil {
			files = paths
		}
		results := checks.Run(r.intPath, items, checks.Options{
			Files: files, SlotDir: c.slotDir, MaxParallel: c.maxParallel, RunAll: true,
			RetryFailedAlone: c.retryFailedAlone,
		}).Checks
		for _, res := range results {
			if res.Status == "fail" {
				failures = append(failures, failure{res.Name, res.Excerpt})
			}
		}
	}
	if full != "" {
		res := integrate.RunVerify(r.intPath, full, r.opts.FullTimeout)
		if res.Status != "pass" && !r.fullFlaky(res) {
			failures = append(failures, failure{"full", res.Excerpt})
		}
	}
	spec := r.runSpecChecks(specs)
	failures = append(failures, spec.failures...)
	r.cleanIntegration("full")
	if spec.environment != "" {
		r.specEnvironment(spec.environment)
		return nil, false
	}
	status := "pass"
	if len(failures) > 0 {
		status = "fail"
	}
	r.emit("full-end", "", map[string]any{"status": status, "mode": "final", "seconds": roundSeconds(time.Since(started))})
	lines := make([]string, len(failures))
	for i, f := range failures {
		lines[i] = fmt.Sprintf("%s: %s", f.name, firstLine(f.excerpt))
	}
	r.event("full", "", status+"\n"+strings.Join(lines, "\n"))
	return failures, true
}

type integratedEntry struct {
	pid   string
	files []string
}

type namedCommit struct {
	subject string
	files   []string
}

// namedCommits reads `git log -z --format=%x00%s --name-only`. Every field
// ends with a NUL, so an empty one, which no path is, comes before each
// subject; git puts a newline before a commit's first path.
func namedCommits(out string) []namedCommit {
	var commits []namedCommit
	subject := false
	for _, field := range strings.Split(out, "\x00") {
		switch {
		case subject:
			commits = append(commits, namedCommit{subject: field})
			subject = false
		case field == "":
			subject = true
		case len(commits) > 0:
			c := &commits[len(commits)-1]
			if len(c.files) == 0 {
				field = strings.TrimPrefix(field, "\n")
			}
			c.files = append(c.files, field)
		}
	}
	return commits
}

// integratedFiles is (pid, files) for every integrate commit since the
// base, oldest first; a later `orchestra revert` drops the package's entry.
func (r *runner) integratedFiles() []integratedEntry {
	out, err := gitRun(r.intPath, "log", "-z", "--reverse", "--format=%x00%s", "--name-only", "--no-renames", r.base+"..HEAD")
	if err != nil {
		return nil
	}
	byTask := r.taskMap()
	var entries []integratedEntry
	for _, c := range namedCommits(out) {
		subject, files := c.subject, c.files
		if task, ok := strings.CutPrefix(subject, "orchestra integrate "); ok {
			if pid, ok := byTask[task]; ok {
				entries = append(entries, integratedEntry{pid, files})
			}
		} else if task, ok := strings.CutPrefix(subject, "orchestra revert "); ok {
			if pid, ok := byTask[task]; ok {
				kept := entries[:0]
				for _, e := range entries {
					if e.pid != pid {
						kept = append(kept, e)
					}
				}
				entries = kept
			}
		}
	}
	return entries
}

var (
	lineSuffix = regexp.MustCompile(`(:\d+)+:?$`)
	tokenSep   = regexp.MustCompile(`[\s"',()]+`)
)

// failurePaths is the repo-relative paths a failure names: its failing
// test files plus every path-like token, absolute ones inside the
// integration tree made relative. Order kept, duplicates dropped.
func (r *runner) failurePaths(excerpt string) []string {
	roots := []string{realPath(r.intPath) + "/", strings.TrimRight(r.intPath, "/") + "/"}
	var out []string
	add := func(p string) {
		p = strings.Trim(p, "`'\"()[]{}<>,;!?")
		p = strings.TrimRight(lineSuffix.ReplaceAllString(p, ""), ".:")
		if filepath.IsAbs(p) {
			found := false
			for _, root := range roots {
				if strings.HasPrefix(p, root) {
					p, found = p[len(root):], true
					break
				}
			}
			if !found {
				return
			}
		}
		p = strings.TrimPrefix(p, "./")
		if p == "" || strings.HasPrefix(p, "../") || strings.HasPrefix(p, "-") || !pathLike(p) {
			return
		}
		if !containsStr(out, p) {
			out = append(out, p)
		}
	}
	for _, p := range checks.ParseFailedFiles(excerpt) {
		add(p)
	}
	for _, tok := range tokenSep.Split(excerpt, -1) {
		add(tok)
	}
	return out
}

// owner is the package a failing path belongs to: the latest integrated
// one whose diff changed it, else the latest one whose files_owned match.
func (r *runner) owner(path string, integrated []integratedEntry) string {
	for i := len(integrated) - 1; i >= 0; i-- {
		if containsStr(integrated[i].files, path) {
			return integrated[i].pid
		}
	}
	for i := len(integrated) - 1; i >= 0; i-- {
		for _, glob := range r.pkg(integrated[i].pid).FilesOwned {
			if plan.Owns(glob, path) {
				return integrated[i].pid
			}
		}
	}
	return ""
}

type failureGroup struct {
	owner     string // "" = the catch-all
	failures  []failure
	diffFiles []string
}

// mapFailures assigns each failure to every package one of its paths
// belongs to; a failure no package matches goes to the catch-all (last).
func (r *runner) mapFailures(failures []failure) []failureGroup {
	integrated := r.integratedFiles()
	var groups []failureGroup
	index := map[string]int{}
	for _, f := range failures {
		var owners []string
		for _, p := range r.failurePaths(f.excerpt) {
			if o := r.owner(p, integrated); o != "" && !containsStr(owners, o) {
				owners = append(owners, o)
			}
		}
		if len(owners) == 0 {
			owners = []string{""}
		}
		for _, o := range owners {
			i, ok := index[o]
			if !ok {
				i = len(groups)
				index[o] = i
				groups = append(groups, failureGroup{owner: o})
			}
			groups[i].failures = append(groups[i].failures, f)
		}
	}
	sort.SliceStable(groups, func(i, j int) bool { return groups[i].owner != "" && groups[j].owner == "" })
	files := map[string][]string{}
	for _, e := range integrated {
		files[e.pid] = e.files
	}
	for i := range groups {
		groups[i].diffFiles = files[groups[i].owner]
	}
	return groups
}

// makeFixups turns red full checks into fix-<n> packages.
func (r *runner) makeFixups(failures []failure, round int) []string {
	specDir := filepath.Join(r.stateDir, "fixups")
	_ = os.MkdirAll(specDir, 0o755)
	var created []string
	for _, g := range r.mapFailures(failures) {
		number := r.fixups.next
		for r.hasPkg(fmt.Sprintf("fix-%d", number)) {
			number++
		}
		r.fixups.next = number + 1
		fid := fmt.Sprintf("fix-%d", number)
		spec := filepath.Join(specDir, fid+".md")
		lines := []string{fmt.Sprintf("# Fix-up %s (convergence round %d)", fid, round), "",
			"Every package is integrated, but these full checks are red on the " +
				"integration tree. Make them pass; stay inside files_owned; do not commit.", ""}
		if frozen := frozenFiles(r.plan); len(frozen) > 0 {
			lines = append(lines, "Frozen files stay as they are: "+strings.Join(frozen, ", ")+
				". A wrong frozen spec is answered with ESCALATE, never by an edit.", "")
		}
		for _, f := range g.failures {
			lines = append(lines, "## "+f.name, "", checks.FailureExcerpt(f.excerpt), "")
		}
		var cls string
		var owned []string
		if g.owner == "" {
			cls, owned = "deep", []string{"**"}
			lines = append(lines, "No package's changes match these failures.")
		} else {
			original := r.pkg(g.owner)
			cls = clsBump[original.Cls]
			if cls == "" {
				cls = "deep"
			}
			owned = append([]string{}, original.FilesOwned...)
			for _, f := range g.diffFiles {
				if !containsStr(owned, f) {
					owned = append(owned, f)
				}
			}
			lines = append(lines, "The failures point at package "+g.owner+".",
				"Its original spec: "+original.Spec, "Files it changed:")
			diff := g.diffFiles
			if len(diff) == 0 {
				diff = []string{"(none)"}
			}
			for _, f := range diff {
				lines = append(lines, "- "+f)
			}
		}
		_ = os.WriteFile(spec, []byte(strings.Join(lines, "\n")+"\n"), 0o644)
		pkg := plan.Package{ID: fid, Spec: spec, Cls: cls, DependsOn: []string{}, FilesOwned: owned}
		raw := map[string]any{
			"id":          fid,
			"spec":        spec,
			"cls":         cls,
			"depends_on":  []any{},
			"files_owned": owned,
			"prio":        0,
		}
		r.plan.Packages = append(r.plan.Packages, pkg)
		r.fixups.packages = append(r.fixups.packages, fixupPkg{pkg: pkg, raw: raw})
		created = append(created, fid)
		names := make([]any, len(g.failures))
		for i, f := range g.failures {
			names[i] = f.name
		}
		r.emit("fixup", fid, map[string]any{"round": round, "for": nullable(g.owner), "cls": cls, "checks": names})
	}
	r.fixups.rounds = round
	r.saveFixups()
	for _, fid := range created {
		r.put(fid, "pending", fmt.Sprintf("convergence round %d", round), nil)
	}
	return created
}

// converge (verify_mode final): once every package is integrated (or held
// by a need), run the full checks, schedule fix-ups for red ones, repeat up
// to converge_rounds times, then hand the rest over as a need.
func (r *runner) converge() {
	for !r.stopped() && !r.isUnavailable() {
		// The STOP file is only noticed when the scheduler has something to
		// start; a run whose last package finished after it was written got
		// here without noticing, and the full checks cannot be interrupted.
		if state.StopRequested(r.statePath) {
			r.stop("stop requested")
			return
		}
		failures, ok := r.finalChecks()
		if !ok {
			return
		}
		// A `wave mark` during the checks handed a package back: process it
		// and check again, without spending a round or stopping.
		if r.pickUpHandedBack() {
			continue
		}
		if len(failures) == 0 {
			r.fullGreen()
			return
		}
		if r.fixups.rounds >= r.convergeRounds {
			parts := make([]string, len(failures))
			for i, f := range failures {
				parts[i] = fmt.Sprintf("## %s\n%s", f.name, checks.FailureExcerpt(f.excerpt))
			}
			r.need("", "post-integration", fmt.Sprintf("full checks still red after %d "+
				"convergence round(s):\n%s", r.fixups.rounds, strings.Join(parts, "\n\n")))
			r.stop(fmt.Sprintf("full checks red after %d convergence round(s)", r.fixups.rounds))
			return
		}
		r.makeFixups(failures, r.fixups.rounds+1)
		r.runWaves()
	}
}

// pickUpHandedBack runs the scheduler again when the store (re-read now)
// holds a package it would act on, one a `wave mark` handed back while the
// final checks ran. True when that changed a package's status or stopped
// the run; false (fall through to the checks' result) when nothing could
// be done with it.
func (r *runner) pickUpHandedBack() bool {
	if r.stopped() || !r.hasHandedBack() {
		return false
	}
	before := r.statusView()
	r.runWaves()
	// A stop raised meanwhile ends the loop, as after any other runWaves.
	return r.stopped() || !maps.Equal(before, r.statusView())
}

// statusView is every package's stored status, read from the store now; empty
// when the state cannot be read, which ends the run.
func (r *runner) statusView() plan.Status {
	view := plan.Status{}
	st, _ := r.load()
	for id, ps := range st.Packages {
		view[id] = ps.Status
	}
	return view
}

// hasHandedBack is whether schedule() would pick up a package now, or
// integrate one that is ready. Packages in needs are not.
func (r *runner) hasHandedBack() bool {
	l, ok := r.lookAt(nil)
	return ok && (l.ready || len(plan.Select(r.plan, l.view, unboundedWidth)) > 0)
}

// --- spec checks ------------------------------------------------------------------------

// specCheckUsers is the packages that name a property the check establishes.
func (r *runner) specCheckUsers(c plan.SpecCheck) []string {
	props := map[string]bool{}
	for _, prop := range r.plan.Properties {
		for _, ev := range prop.By {
			if ev.Check == c.ID {
				props[prop.ID] = true
			}
		}
	}
	var out []string
	for _, pkg := range r.plan.Packages {
		for _, pid := range pkg.Properties {
			if props[pid] {
				out = append(out, pkg.ID)
				break
			}
		}
	}
	return out
}

// readySpecChecks is the plan's spec checks that run now: those with a command
// and a package using them, once every package using them is integrated. A
// check that is not ready is recorded as a verify-skip event, each time.
func (r *runner) readySpecChecks() []plan.SpecCheck {
	view := r.statusView()
	var ready []plan.SpecCheck
	for _, c := range r.plan.SpecChecks {
		if c.Run == "" {
			continue
		}
		users := r.specCheckUsers(c)
		if len(users) == 0 {
			continue
		}
		var waiting []string
		for _, pid := range users {
			if view[pid] != "integrated" {
				waiting = append(waiting, pid)
			}
		}
		if len(waiting) > 0 {
			r.event("verify-skip", "", "spec check "+c.ID+" not run: not integrated: "+strings.Join(waiting, ", "))
			continue
		}
		ready = append(ready, c)
	}
	return ready
}

// allIntegrated is whether every package of the plan is integrated now.
func (r *runner) allIntegrated() bool {
	view := r.statusView()
	for _, pkg := range r.plan.Packages {
		if view[pkg.ID] != "integrated" {
			return false
		}
	}
	return true
}

// specRound is what one run of the spec checks found: the checks that did
// not pass, and the excerpt of those that could not run at all ("" if none).
type specRound struct {
	failures    []failure
	environment string
}

// runSpecChecks runs the checks in plan order in the integration tree and
// records every result as a verify event. A check with a result that did not
// pass is one failure named verify:<id>. Called with fullLock and intLock held.
func (r *runner) runSpecChecks(checks []plan.SpecCheck) specRound {
	var out specRound
	var environment []string
	for _, c := range checks {
		results := verify.Implementation(r.intPath, r.plan, c)
		var failed, notRun bool
		for _, res := range results {
			if line, err := fsutil.MarshalJSON(res); err == nil {
				r.event("verify", "", string(line))
			}
			failed = failed || !res.Passed()
			notRun = notRun || res.Outcome == formal.NotRun
		}
		if failed {
			out.failures = append(out.failures, failure{"verify:" + c.ID, verify.Excerpt(results)})
		}
		if notRun {
			environment = append(environment, verify.Excerpt(results))
		}
	}
	out.environment = strings.Join(environment, "\n")
	return out
}

// specEnvironment ends the run because a spec check could not run. That is
// the environment's failure, not a defect a fix-up package could repair.
func (r *runner) specEnvironment(excerpt string) {
	r.need("", "environment", "spec checks: could not run\n"+excerpt)
	r.emit("environment", "", map[string]any{"sha": nullable(r.intHead()), "excerpt": excerpt})
	r.stop("environment: spec checks could not run")
}

// gatedSpecChecks runs the ready spec checks once the gated loop is through,
// when every package is integrated. A red check is a need for the instructor
// and stops the run.
func (r *runner) gatedSpecChecks() {
	ready := r.readySpecChecks()
	if len(ready) == 0 || r.stopped() || r.isUnavailable() || !r.allIntegrated() {
		return
	}
	if state.StopRequested(r.statePath) {
		r.stop("stop requested")
		return
	}
	fullLock.Lock()
	defer fullLock.Unlock()
	trace.Lock(&r.intLock, "wave integration", trace.Attrs{})
	defer r.intLock.Unlock()
	if f := r.ensureFailure(r.intPath); f != nil {
		r.need("", "environment", "spec checks: ensure failed\n"+f.excerpt)
		r.emit("environment", "", map[string]any{"sha": nullable(r.intHead()), "excerpt": f.excerpt})
		r.stop("environment: ensure failed before the spec checks")
		return
	}
	round := r.runSpecChecks(ready)
	r.cleanIntegration("spec-checks")
	if round.environment != "" {
		r.specEnvironment(round.environment)
		return
	}
	if len(round.failures) == 0 {
		return
	}
	parts := make([]string, len(round.failures))
	for i, f := range round.failures {
		parts[i] = fmt.Sprintf("## %s\n%s", f.name, f.excerpt)
	}
	r.need("", "post-integration", "spec checks red:\n"+strings.Join(parts, "\n\n"))
	r.stop("spec checks red")
}

// frozenFiles is every frozen file of the plan's spec checks, in plan order.
func frozenFiles(p *plan.Plan) []string {
	var out []string
	for _, c := range p.SpecChecks {
		out = append(out, c.Files...)
	}
	return out
}
