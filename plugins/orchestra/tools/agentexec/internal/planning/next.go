package planning

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/config"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/formal"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/gitx"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/plan"
)

const (
	MaxSkeletonSteps = 3
	MaxRevisions     = 2
	MaxSpecAttempts  = 2
	WriterTimeout    = 60 * time.Minute
	// bundleCapacity is the weight one spec writer takes: a deep package
	// weighs 2, every other class 1.
	bundleCapacity = 4
	// integratorModel is fixed: the integrator reconciles every spec, so it
	// is never cheaper than Opus.
	integratorModel = "opus"
	// integrateID is the --returned id that reports the integrator back.
	integrateID = "@integrate"
	// integratingReason is the wait reason while the integrator is still running.
	integratingReason = "the spec integrator is still running"
)

type NextInput struct {
	ID, Repo, Title string   // stored in the state when non-empty (Repo made absolute)
	Returned        []string // spec writer ids (a bundle's first package id) and @integrate, once returned
	Answers         string   // file holding the user's answers to the planner's open questions
}

// Writer is one spec writer: the packages it writes specs for in one run.
type Writer struct {
	ID          string   `json:"id"`       // the first package's id
	Packages    []string `json:"packages"` // package ids in the order they were bundled
	Model       string   `json:"model"`
	Effort      string   `json:"effort"`
	Specs       []string `json:"specs"`       // absolute spec paths, parallel to Packages
	Description string   `json:"description"` // "spec <id>", or "spec <id> +<n-1>" for n packages
	Prompt      string   `json:"prompt"`      // "Plan: <abs plan>" + "\nPackage: <id>\nSpec: <abs spec>" per package, each followed by its "\nFix: <reason>" lines
}

type Step struct {
	Step        string   `json:"step"`             // skeleton | specs | integrate | verify | install | review | wait | done | stuck
	Plan        string   `json:"plan"`             // absolute
	Agent       string   `json:"agent,omitempty"`  // skeleton: PlannerAgent; specs: WriterAgent; integrate: IntegratorAgent
	Model       string   `json:"model,omitempty"`  // skeleton; integrate
	Effort      string   `json:"effort,omitempty"` // skeleton; integrate
	Round       int      `json:"round,omitempty"`  // skeleton
	Note        string   `json:"note,omitempty"`   // skeleton: the instructor appends it verbatim to the planner prompt
	Prompt      string   `json:"prompt,omitempty"` // integrate: the integrator's prompt
	Writers     []Writer `json:"writers,omitempty"`
	Reasons     []string `json:"reasons"`            // never null; integrate: why this effort
	Packages    int      `json:"packages,omitempty"` // specs, integrate, wait, done
	EstTotal    int      `json:"est_total,omitempty"`
	EstCritical int      `json:"est_critical,omitempty"`
	Warnings    []string `json:"warnings,omitempty"` // done: plan.Lint messages as "<pkg>: <msg>" or "<msg>"
	Install     []string `json:"install,omitempty"`  // install: the commands the user runs
}

// EntryHash is the sha256 of everything a spec writer works from, so a spec
// written for an older entry (or an older interface file) is rewritten.
func EntryHash(p *plan.Plan, pkg plan.Package) string {
	type ifaceText struct {
		ID   string `json:"id"`
		Text string `json:"text"`
	}
	ifaces := make([]ifaceText, 0, len(pkg.Interfaces))
	for _, id := range pkg.Interfaces {
		var text string
		if iface, ok := p.Interface(id); ok {
			// An unreadable file hashes as empty; LoadSkeleton has checked it exists.
			raw, _ := os.ReadFile(iface.Path)
			text = string(raw)
		}
		ifaces = append(ifaces, ifaceText{id, text})
	}
	entry := struct {
		Cls              string      `json:"cls"`
		DependsOn        []string    `json:"depends_on"`
		FilesOwned       []string    `json:"files_owned"`
		EstSeconds       float64     `json:"est_seconds"`
		Verification     string      `json:"verification"`
		Brief            string      `json:"brief"`
		Risks            []string    `json:"risks"`
		Interfaces       []ifaceText `json:"interfaces"`
		SpecVerification string      `json:"spec_verification,omitempty"`
	}{pkg.Cls, pkg.DependsOn, pkg.FilesOwned, pkg.EstSeconds, pkg.Verification, pkg.Brief, pkg.Risks, ifaces, verificationKey(p, pkg)}
	data, _ := json.Marshal(entry)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// integrationHash is the sha256 over every package id and its EntryHash in
// plan order: the integrator reads all the specs, so any entry change reruns it.
func integrationHash(p *plan.Plan) string {
	h := sha256.New()
	for _, pkg := range p.Packages {
		fmt.Fprintf(h, "%s\x00%s\x00", pkg.ID, EntryHash(p, pkg))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Next decides the one next planning step from the files beside planPath and
// records what it issued in the planning state.
func Next(cfg *config.Resolved, planPath string, in NextInput, now time.Time) (Step, State, error) {
	var step Step
	var st State
	err := Locked(planPath, func() error {
		var err error
		st, err = Load(planPath)
		if err != nil {
			return err
		}
		step, err = nextDecide(cfg, planPath, in, now, &st)
		if err != nil {
			return err
		}
		// A missing tool is reported early; an install step already names it.
		if p, perr := plan.LoadSkeleton(planPath); perr == nil && step.Step != "install" {
			root, _ := gitx.RepoRoot(st.Repo)
			step = withInstall(step, p, root)
		}
		return Save(planPath, st)
	})
	if err != nil {
		return Step{}, State{}, err
	}
	return step, st, nil
}

func nextDecide(cfg *config.Resolved, planPath string, in NextInput, now time.Time, st *State) (Step, error) {
	abs, err := filepath.Abs(planPath)
	if err != nil {
		return Step{}, err
	}
	if in.ID != "" {
		st.ID = in.ID
	}
	if in.Title != "" {
		st.Title = in.Title
	}
	if in.Repo != "" {
		repo, err := filepath.Abs(in.Repo)
		if err != nil {
			return Step{}, err
		}
		st.Repo = repo
	}
	// Recorded before any early answer, so a returned integrator never stays live.
	if st.Integration != nil && slices.Contains(in.Returned, integrateID) {
		st.Integration.InFlight = false
	}
	verifyReturned(st, in.Returned)
	for _, id := range in.Returned {
		for pkgID, rec := range st.Specs {
			if writerKey(pkgID, rec) == id {
				rec.InFlight = false
				st.Specs[pkgID] = rec
			}
		}
	}
	P := config.Planning(cfg)

	var answersNote string
	if in.Answers != "" {
		answers, err := filepath.Abs(in.Answers)
		if err != nil {
			return Step{}, err
		}
		answersNote = "The user answered your open questions in " + answers + "; read it first. Continue the skeleton at " +
			abs + " in place, then run agent-exec plan review."
	}

	if st.Round == 0 {
		st.Round, st.Model, st.Effort, st.SkeletonSteps = 1, P.Skeleton.Model, P.Skeleton.Effort, 1
		return nextSkeleton(abs, st, []string{}, answersNote), nil
	}
	continueNote := fmt.Sprintf("Continue the round-%d skeleton at %s in place: fix what reasons lists, then finish with agent-exec plan review.",
		st.Round, abs)
	if in.Answers != "" {
		// A live integrator owns the specs; answers wait for its report.
		if integratorLive(st, now) {
			step := Step{Step: "wait", Plan: abs, Reasons: []string{integratingReason}}
			if p, err := plan.LoadSkeleton(planPath); err == nil {
				step.Packages = len(p.Packages)
				step.EstTotal, step.EstCritical = plan.Estimate(p)
			}
			return step, nil
		}
		// The answers may change the split, so the round is reviewed again.
		if st.Review != nil && st.Review.Round == st.Round {
			st.Review = nil
		}
		return nextContinueSkeleton(abs, st, "the user answered the open questions", answersNote), nil
	}

	p, err := plan.LoadSkeleton(planPath)
	if err != nil {
		return nextContinueSkeleton(abs, st, err.Error(), continueNote), nil
	}
	if err := plan.CheckVerification(p, formal.Infos()); err != nil && !st.Done {
		return nextContinueSkeleton(abs, st, err.Error(), continueNote), nil
	}
	normalizeWriters(p, st, abs, P.Writer)

	review := st.Review
	if review == nil || review.Round != st.Round || review.Status == "running" {
		return nextContinueSkeleton(abs, st, fmt.Sprintf("the round-%d skeleton has not been reviewed", st.Round), continueNote), nil
	}
	if review.Decision == "redo" && st.Round == 1 {
		st.Round, st.Model, st.Effort, st.SkeletonSteps = 2, P.Redo.Model, P.Redo.Effort, 1
		note := fmt.Sprintf("Round 2 at %s/%s: the round-1 skeleton tripped the redo gate (see reasons). Rework the skeleton at %s in place; "+
			"the round-1 review is %s. Then run agent-exec plan review again; this round is not redone.",
			st.Model, st.Effort, abs, ReviewPath(abs))
		return nextSkeleton(abs, st, append([]string{}, review.Reasons...), note), nil
	}
	if !review.Resolved {
		return nextContinueSkeleton(abs, st, fmt.Sprintf("the round-%d review findings are not resolved", st.Round), continueNote), nil
	}

	total, critical := plan.Estimate(p)
	// Writers and the integrator past WriterTimeout are taken as returned.
	inFlight := map[string]bool{}
	for pkgID, rec := range st.Specs {
		if !rec.InFlight {
			continue
		}
		if now.Sub(time.Unix(rec.IssuedAt, 0)) < WriterTimeout {
			inFlight[pkgID] = true
		} else {
			rec.InFlight = false
			st.Specs[pkgID] = rec
		}
	}
	integrating := integratorLive(st, now)
	if st.Integration != nil && st.Integration.InFlight && !integrating {
		st.Integration.InFlight = false
	}

	// Live writers by id, in plan order. A bare call re-issues each of them
	// exactly as issued, so a caller that lost their answer gets the prompts
	// back instead of a wait.
	bare := len(in.Returned) == 0
	var running []string
	var reissue []Writer
	seen := map[string]bool{}
	for _, pkg := range p.Packages {
		if !inFlight[pkg.ID] {
			continue
		}
		rec := st.Specs[pkg.ID]
		key := writerKey(pkg.ID, rec)
		if seen[key] {
			continue
		}
		seen[key] = true
		running = append(running, key)
		if !bare {
			continue
		}
		if rec.Writer != nil {
			reissue = append(reissue, *rec.Writer)
		} else {
			reissue = append(reissue, nextWriter(abs, P.Writer, []writerPkg{{pkg: pkg}}))
		}
	}
	var integReissue *Step
	if integrating && bare {
		step := integrateStep(abs, st.Integration, len(p.Packages), total, critical)
		integReissue = &step
	}

	live := len(running) + verifyLive(st, now)
	if integrating {
		live++
	}
	if step, ok, err := nextEscalations(abs, p, st, live, reissue, integReissue); ok || err != nil {
		return step, err
	}

	if integrating {
		if integReissue != nil {
			return *integReissue, nil
		}
		return Step{Step: "wait", Plan: abs, Reasons: []string{integratingReason},
			Packages: len(p.Packages), EstTotal: total, EstCritical: critical}, nil
	}

	// Every spec is written and the integrator has returned: judge its report
	// and its specs, without the spec loop, which would re-issue writers.
	hash := integrationHash(p)
	if st.Integration != nil && st.Integration.Hash == hash {
		problems := integrationProblems(p, abs)
		if len(problems) == 0 {
			return closePlan(abs, planPath, p, st, in, P.WritersConcurrent, now, continueNote)
		}
		rec := st.Integration
		if rec.Attempts >= MaxSpecAttempts {
			reasons := make([]string, 0, len(problems))
			for _, problem := range problems {
				reasons = append(reasons, "integration: "+problem)
			}
			return Step{Step: "stuck", Plan: abs, Reasons: reasons}, nil
		}
		rec.Attempts++
		rec.InFlight = true
		rec.IssuedAt = now.Unix()
		rec.Prompt = integratorPrompt(abs, problems)
		if err := removeIntegrationReport(abs); err != nil {
			return Step{}, err
		}
		return integrateStep(abs, rec, len(p.Packages), total, critical), nil
	}

	var needs []specNeed
	stuck := []string{}
	for _, pkg := range p.Packages {
		if inFlight[pkg.ID] {
			continue
		}
		h := EntryHash(p, pkg)
		rec, ok := st.Specs[pkg.ID]
		n := specNeed{pkg: pkg, hash: h, reasons: []string{}}
		switch {
		case !ok:
		case rec.Hash != h:
			n.reasons = []string{"the package changed since its spec was written"}
		default:
			n.attempts = rec.Attempts
			if _, err := os.Stat(pkg.Spec); err != nil {
				n.reasons = []string{"spec not written"}
			} else if warnings := plan.SpecWarnings(p, pkg); len(warnings) > 0 {
				for _, w := range warnings {
					n.reasons = append(n.reasons, w.Message)
				}
			} else {
				continue
			}
		}
		if n.attempts >= MaxSpecAttempts {
			stuck = append(stuck, fmt.Sprintf("%s: %s after %d attempts", pkg.ID, strings.Join(n.reasons, "; "), n.attempts))
			continue
		}
		needs = append(needs, n)
	}
	if len(stuck) > 0 {
		return Step{Step: "stuck", Plan: abs, Reasons: stuck}, nil
	}

	bundles := bundleNeeds(needs)
	limit := len(bundles)
	if P.WritersConcurrent > 0 {
		limit = min(limit, max(0, P.WritersConcurrent-len(running)))
	}
	writers := reissue
	if limit > 0 {
		st.Done = false
	}
	for _, bundle := range bundles[:limit] {
		members := make([]writerPkg, 0, len(bundle))
		for _, n := range bundle {
			members = append(members, writerPkg{pkg: n.pkg, reasons: n.reasons})
		}
		w := nextWriter(abs, P.Writer, members)
		for _, n := range bundle {
			issued := w
			st.Specs[n.pkg.ID] = SpecRecord{Hash: n.hash, Attempts: n.attempts + 1, InFlight: true, IssuedAt: now.Unix(), Writer: &issued}
		}
		writers = append(writers, w)
	}
	if len(writers) > 0 {
		return Step{Step: "specs", Plan: abs, Agent: WriterAgent, Writers: writers, Reasons: []string{},
			Packages: len(p.Packages), EstTotal: total, EstCritical: critical}, nil
	}
	if len(running) > 0 {
		return Step{Step: "wait", Plan: abs,
			Reasons:  []string{fmt.Sprintf("%d spec writers still running: %s", len(running), strings.Join(running, ", "))},
			Packages: len(p.Packages), EstTotal: total, EstCritical: critical}, nil
	}

	// One writer that wrote every spec leaves nothing to reconcile, and a
	// leftover plan an older version marked done stays done.
	if (st.Done && st.Integration == nil) || singleWriter(p, st) {
		return closePlan(abs, planPath, p, st, in, P.WritersConcurrent, now, continueNote)
	}
	st.Done = false
	effort, reasons := integratorEffort(p, st)
	st.Integration = &IntegrationRecord{Hash: hash, Attempts: 1, InFlight: true, IssuedAt: now.Unix(),
		Model: integratorModel, Effort: effort, Reasons: reasons, Prompt: integratorPrompt(abs, nil)}
	if err := removeIntegrationReport(abs); err != nil {
		return Step{}, err
	}
	return integrateStep(abs, st.Integration, len(p.Packages), total, critical), nil
}

// writerKey is the spec writer a record belongs to: its bundle's id, or the
// package itself for a record that has no writer (written before bundles).
func writerKey(pkgID string, rec SpecRecord) string {
	if rec.Writer != nil {
		return rec.Writer.ID
	}
	return pkgID
}

// integratorLive reports whether the integrator is still running; one that has
// passed WriterTimeout counts as returned.
func integratorLive(st *State, now time.Time) bool {
	return st.Integration != nil && st.Integration.InFlight &&
		now.Sub(time.Unix(st.Integration.IssuedAt, 0)) < WriterTimeout
}

// normalizeWriters gives every package record a writer in the current shape. A
// stored writer from an older version has no packages or specs, and a record
// with no writer was written one package at a time; both become one-package
// writers. A stored prompt is kept as it was.
func normalizeWriters(p *plan.Plan, st *State, abs string, tier config.PlanningTier) {
	for _, pkg := range p.Packages {
		rec, ok := st.Specs[pkg.ID]
		if !ok {
			continue
		}
		switch {
		case rec.Writer == nil:
			w := nextWriter(abs, tier, []writerPkg{{pkg: pkg}})
			rec.Writer = &w
		case len(rec.Writer.Packages) == 0:
			w := *rec.Writer
			w.Packages = []string{pkg.ID}
			w.Specs = []string{pkg.Spec}
			rec.Writer = &w
		default:
			continue
		}
		st.Specs[pkg.ID] = rec
	}
}

// writerPkg is one package a spec writer is given, with the Fix lines it carries.
type writerPkg struct {
	pkg     plan.Package
	reasons []string
}

// nextWriter builds the writer plan next issues for members, in bundle order.
func nextWriter(abs string, tier config.PlanningTier, members []writerPkg) Writer {
	w := Writer{ID: members[0].pkg.ID, Packages: []string{}, Specs: []string{}, Model: tier.Model, Effort: tier.Effort}
	prompt := "Plan: " + abs
	for _, m := range members {
		prompt += "\nPackage: " + m.pkg.ID + "\nSpec: " + m.pkg.Spec
		for _, r := range m.reasons {
			prompt += "\nFix: " + r
		}
		w.Packages = append(w.Packages, m.pkg.ID)
		w.Specs = append(w.Specs, m.pkg.Spec)
	}
	w.Description = "spec " + w.ID
	if n := len(members); n > 1 {
		w.Description += fmt.Sprintf(" +%d", n-1)
	}
	w.Prompt = prompt
	return w
}

// specNeed is a package that needs its spec written in this call.
type specNeed struct {
	pkg      plan.Package
	hash     string
	attempts int
	reasons  []string
}

func (n specNeed) weight() int {
	if n.pkg.Cls == "deep" {
		return 2
	}
	return 1
}

// bundleNeeds groups needs into writers. Each bundle starts with the first
// unbundled need in plan order, then takes the fitting need with the highest
// affinity to it, ties going to plan order.
func bundleNeeds(needs []specNeed) [][]specNeed {
	var bundles [][]specNeed
	rest := slices.Clone(needs)
	for len(rest) > 0 {
		bundle := []specNeed{rest[0]}
		weight := rest[0].weight()
		rest = rest[1:]
		for {
			best, bestScore := -1, -1
			for i, c := range rest {
				if weight+c.weight() > bundleCapacity {
					continue
				}
				if score := affinity(bundle, c); score > bestScore {
					best, bestScore = i, score
				}
			}
			if best < 0 {
				break
			}
			weight += rest[best].weight()
			bundle = append(bundle, rest[best])
			rest = slices.Delete(rest, best, best+1)
		}
		bundles = append(bundles, bundle)
	}
	return bundles
}

// affinity scores how well candidate c fits the bundle: per member, one for
// each shared interface, one for a direct dependency either way, one for files
// in a common directory.
func affinity(bundle []specNeed, c specNeed) int {
	score := 0
	for _, m := range bundle {
		for _, id := range m.pkg.Interfaces {
			if slices.Contains(c.pkg.Interfaces, id) {
				score++
			}
		}
		if slices.Contains(m.pkg.DependsOn, c.pkg.ID) || slices.Contains(c.pkg.DependsOn, m.pkg.ID) {
			score++
		}
		if sharesOwnedDir(m.pkg.FilesOwned, c.pkg.FilesOwned) {
			score++
		}
	}
	return score
}

func sharesOwnedDir(a, b []string) bool {
	for _, x := range a {
		for _, y := range b {
			if ownedDir(x) == ownedDir(y) {
				return true
			}
		}
	}
	return false
}

// ownedDir is the directory a files_owned entry sits in; an entry ending in
// "/" names a directory, which is its own directory.
func ownedDir(entry string) string {
	if strings.HasSuffix(entry, "/") {
		return strings.TrimSuffix(entry, "/")
	}
	return path.Dir(entry)
}

// singleWriter reports whether one writer wrote every package's spec.
func singleWriter(p *plan.Plan, st *State) bool {
	var first *Writer
	for _, pkg := range p.Packages {
		rec, ok := st.Specs[pkg.ID]
		if !ok || rec.Writer == nil {
			return false
		}
		if first == nil {
			first = rec.Writer
		} else if rec.Writer.ID != first.ID {
			return false
		}
	}
	if first == nil {
		return false
	}
	for _, pkg := range p.Packages {
		if !slices.Contains(first.Packages, pkg.ID) {
			return false
		}
	}
	return true
}

// integratorEffort is one point per difficulty signal: 0 is medium, 1 or 2
// high, 3 or more xhigh. Each point source names its reason once.
func integratorEffort(p *plan.Plan, st *State) (string, []string) {
	points := 0
	reasons := []string{}
	if deep := countDeep(p); deep >= 1 {
		points++
		if deep >= 3 {
			points++
		}
		reasons = append(reasons, fmt.Sprintf("deep packages: %d", deep))
	}
	if n := len(p.Packages); n >= 16 {
		points++
		if n >= 31 {
			points++
		}
		reasons = append(reasons, fmt.Sprintf("packages: %d", n))
	}
	users := map[string]int{}
	for _, pkg := range p.Packages {
		for _, id := range pkg.Interfaces {
			users[id]++
		}
	}
	mostID, most := "", 0
	for _, iface := range p.Interfaces {
		if n := users[iface.ID]; n > most {
			mostID, most = iface.ID, n
		}
	}
	if most >= 5 {
		points++
		reasons = append(reasons, fmt.Sprintf("interface %s used by %d packages", mostID, most))
	}
	if st.Round == 2 {
		points++
		reasons = append(reasons, "skeleton was redone")
	}
	if st.Revisions >= 1 {
		points++
		reasons = append(reasons, fmt.Sprintf("escalation revisions: %d", st.Revisions))
	}
	switch {
	case points == 0:
		return "medium", []string{"no difficulty signal"}
	case points <= 2:
		return "high", reasons
	default:
		return "xhigh", reasons
	}
}

func countDeep(p *plan.Plan) int {
	n := 0
	for _, pkg := range p.Packages {
		if pkg.Cls == "deep" {
			n++
		}
	}
	return n
}

// integratorPrompt is the integrator's prompt; fixes are the Fix lines of a
// re-issue.
func integratorPrompt(abs string, fixes []string) string {
	prompt := "Plan: " + abs + "\nReport: " + IntegrationPath(abs)
	for _, f := range fixes {
		prompt += "\nFix: " + f
	}
	return prompt
}

func integrateStep(abs string, rec *IntegrationRecord, packages, total, critical int) Step {
	return Step{Step: "integrate", Plan: abs, Agent: IntegratorAgent, Model: rec.Model, Effort: rec.Effort,
		Prompt: rec.Prompt, Reasons: append([]string{}, rec.Reasons...),
		Packages: packages, EstTotal: total, EstCritical: critical}
}

// removeIntegrationReport clears the report a previous integrator left, so a
// missing one means the integrator has not written it yet.
func removeIntegrationReport(abs string) error {
	if err := os.Remove(IntegrationPath(abs)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// integrationProblems are what the integrator still owes: the report, and each
// spec that is missing or fails its lint.
func integrationProblems(p *plan.Plan, abs string) []string {
	problems := []string{}
	if _, err := os.Stat(IntegrationPath(abs)); err != nil {
		problems = append(problems, "integration report not written")
	}
	for _, pkg := range p.Packages {
		if _, err := os.Stat(pkg.Spec); err != nil {
			problems = append(problems, pkg.ID+": spec not written")
			continue
		}
		for _, w := range plan.SpecWarnings(p, pkg) {
			problems = append(problems, pkg.ID+": "+w.Message)
		}
	}
	return problems
}

// closePlan runs stage 5, then the closing checks; a plan an older version marked done (no manifest) skips the stage.
func closePlan(abs, planPath string, p *plan.Plan, st *State, in NextInput, limit int, now time.Time, continueNote string) (Step, error) {
	frozen, _ := plan.LoadFreeze(planPath)
	if !st.Done || st.Integration != nil || frozen != nil {
		if step, ok, err := nextVerify(planPath, abs, p, st, in, limit, now); ok || err != nil {
			st.Done = false
			return step, err
		}
	}
	return nextFinal(abs, planPath, st, continueNote)
}

// nextFinal runs the checks that close a plan and reports it done.
func nextFinal(abs, planPath string, st *State, continueNote string) (Step, error) {
	full, err := plan.Load(planPath)
	if err != nil {
		return Step{Step: "stuck", Plan: abs, Reasons: []string{err.Error()}}, nil
	}
	// The repo is the one the plan was made for (st.Repo; "" is the working directory).
	repoRoot, _ := gitx.RepoRoot(st.Repo)
	if err := plan.CheckTsJest(full, repoRoot, false); err != nil {
		return nextContinueSkeleton(abs, st, err.Error(), continueNote), nil
	}
	var warnings []string
	for _, w := range plan.Lint(full, "") {
		if w.Pkg != nil {
			warnings = append(warnings, *w.Pkg+": "+w.Message)
		} else {
			warnings = append(warnings, w.Message)
		}
	}
	st.Done = true
	total, critical := plan.Estimate(full)
	return Step{Step: "done", Plan: abs, Reasons: []string{}, Warnings: warnings,
		Packages: len(full.Packages), EstTotal: total, EstCritical: critical}, nil
}

// nextEscalations handles <spec stem>.escalate.md files left by spec writers
// or the integrator; ok is false when there are none. live counts the writers
// and the integrator still running; reissue and integReissue are the bare
// call's re-issues of them.
func nextEscalations(abs string, p *plan.Plan, st *State, live int, reissue []Writer, integReissue *Step) (Step, bool, error) {
	type escalation struct{ id, path, stem string }
	var found []escalation
	for _, pkg := range p.Packages {
		stem := strings.TrimSuffix(pkg.Spec, ".md")
		escPath := stem + ".escalate.md"
		if _, err := os.Stat(escPath); err == nil {
			found = append(found, escalation{pkg.ID, escPath, stem})
		}
	}
	if len(found) == 0 {
		return Step{}, false, nil
	}
	if live > 0 && len(reissue) > 0 {
		// No new writer while escalations wait: the revision changes the skeleton.
		total, critical := plan.Estimate(p)
		return Step{Step: "specs", Plan: abs, Agent: WriterAgent, Writers: reissue, Reasons: []string{},
			Packages: len(p.Packages), EstTotal: total, EstCritical: critical}, true, nil
	}
	if live > 0 && integReissue != nil {
		return *integReissue, true, nil
	}
	if live > 0 {
		return Step{Step: "wait", Plan: abs,
			Reasons: []string{fmt.Sprintf("waiting for %d spec writers before revising for escalations", live)}}, true, nil
	}
	if st.Revisions >= MaxRevisions {
		reasons := make([]string, 0, len(found))
		for _, e := range found {
			reasons = append(reasons, e.id+": escalated again: "+e.path)
		}
		return Step{Step: "stuck", Plan: abs, Reasons: reasons}, true, nil
	}
	st.Revisions++
	st.Integration = nil
	reasons := make([]string, 0, len(found))
	for _, e := range found {
		renamed := fmt.Sprintf("%s.escalated-%d.md", e.stem, st.Revisions)
		if err := os.Rename(e.path, renamed); err != nil {
			return Step{}, true, err
		}
		reasons = append(reasons, e.id+": "+renamed)
	}
	note := "Spec writers, the integrator or a verifier escalated the packages in reasons; each file says why. Revise the skeleton at " + abs +
		" in place for them. Do not run agent-exec plan review again."
	return nextSkeleton(abs, st, reasons, note), true, nil
}

// nextContinueSkeleton reissues the planner within the round, at most
// MaxSkeletonSteps times.
func nextContinueSkeleton(abs string, st *State, reason, note string) Step {
	if st.SkeletonSteps >= MaxSkeletonSteps {
		return Step{Step: "stuck", Plan: abs, Reasons: []string{fmt.Sprintf(
			"the round-%d skeleton is still unfinished after %d planner runs: %s", st.Round, st.SkeletonSteps, reason)}}
	}
	st.SkeletonSteps++
	return nextSkeleton(abs, st, []string{reason}, note)
}

func nextSkeleton(abs string, st *State, reasons []string, note string) Step {
	return Step{Step: "skeleton", Plan: abs, Agent: PlannerAgent, Model: st.Model, Effort: st.Effort,
		Round: st.Round, Note: note, Reasons: reasons}
}
