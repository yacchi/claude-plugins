package planning

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/gitx"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/verify"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/plan"
)

const (
	// MaxVerifyAttempts caps the verifiers issued for one state of a check in the plan.
	MaxVerifyAttempts = 2
	// maxFreezeReviews caps the freeze reviews issued for one plan hash.
	maxFreezeReviews = 2
	// verifierPrefix starts the --returned id of a verifier; the check's id follows.
	verifierPrefix = "@verify:"
	// freezeReviewID is the --returned id that reports the freeze reviewer back.
	freezeReviewID = "@review"
	// verifyModel and verifyEffort are fixed for the verifiers and the freeze
	// reviewer: everything after the freeze rests on their work.
	verifyModel  = "opus"
	verifyEffort = "high"
	// fixPrefix starts each prompt line that says what a verifier must repair.
	fixPrefix = "Fix: "
	// formalizationFamily is the one review family a verifier can repair: the
	// property is right and its formal statement does not say it.
	formalizationFamily = "formalization"
)

// FreezeReviewPath is the verdict the freeze reviewer writes beside the plan:
// <plan stem>.freeze-review.json.
func FreezeReviewPath(planPath string) string {
	return sibling(planPath, ".freeze-review.json")
}

// quotedProperty is a property with the requirement text it comes from.
type quotedProperty struct {
	Property    plan.Property `json:"property"`
	Requirement string        `json:"requirement"`
}

// quoteProperty pairs prop with the text of its requirement.
func quoteProperty(p *plan.Plan, prop plan.Property) quotedProperty {
	q := quotedProperty{Property: prop}
	for _, r := range p.Requirements {
		if r.ID == prop.Requirement {
			q.Requirement = r.Text
			break
		}
	}
	return q
}

// verificationKey is what the package's spec quotes from the verification part
// of the plan, as JSON: its properties with their requirements' texts, the
// checks they name, and existing_checks. It is "" when the package has none.
func verificationKey(p *plan.Plan, pkg plan.Package) string {
	if len(pkg.Properties) == 0 && pkg.ExistingChecks == "" {
		return ""
	}
	key := struct {
		Properties     []quotedProperty `json:"properties"`
		Checks         []plan.SpecCheck `json:"checks"`
		ExistingChecks string           `json:"existing_checks"`
	}{ExistingChecks: pkg.ExistingChecks}
	seen := map[string]bool{}
	for _, id := range pkg.Properties {
		prop, ok := propertyByID(p, id)
		if !ok {
			continue
		}
		key.Properties = append(key.Properties, quoteProperty(p, prop))
		for _, ev := range prop.By {
			if c, ok := p.SpecCheck(ev.Check); ok && !seen[c.ID] {
				seen[c.ID] = true
				key.Checks = append(key.Checks, c)
			}
		}
	}
	data, _ := json.Marshal(key)
	return string(data)
}

// propertyByID returns the property of the plan with the given ID.
func propertyByID(p *plan.Plan, id string) (plan.Property, bool) {
	for _, prop := range p.Properties {
		if prop.ID == id {
			return prop, true
		}
	}
	return plan.Property{}, false
}

// verifierKey is the digest that the attempts of a check count against. It
// covers plan data only: the verifier edits the files, so a key over their
// contents would reset the count each time and a failing check would loop.
func verifierKey(p *plan.Plan, c plan.SpecCheck) string {
	key := struct {
		Check      plan.SpecCheck   `json:"check"`
		Properties []quotedProperty `json:"properties"`
	}{Check: c}
	for _, prop := range p.Properties {
		if establishedBy(prop, c.ID) {
			key.Properties = append(key.Properties, quoteProperty(p, prop))
		}
	}
	data, _ := json.Marshal(key)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// issueKey is what the attempts of c count against: verifierKey and the version
// of its tool, and for a check with a command also the code without the frozen
// files, the other checks whose files are finished, and last the code with all
// frozen files.
func (s *verifyStage) issueKey(c plan.SpecCheck, recs map[string]VerifyRecord) string {
	key, tool := verifierKey(s.p, c), toolVersion(s.at.Dir, c)
	if c.Run == "" {
		return strings.Join([]string{key, tool, "", "", ""}, "@")
	}
	// Code that cannot be read gives "": the attempts count on.
	base, _ := plan.CodeBase(s.planPath, s.root, s.at, s.p)
	code, _ := plan.CodeHash(s.planPath, s.root, s.at, s.p, c)
	done := []string{}
	for _, o := range s.p.SpecChecks {
		if o.ID != c.ID && settled(s.planPath, s.root, s.p, o, recs) {
			done = append(done, o.ID)
		}
	}
	return strings.Join([]string{key, tool, base, strings.Join(done, ","), code}, "@")
}

// establishedBy reports whether check id is among the evidence of prop.
func establishedBy(prop plan.Property, id string) bool {
	return slices.ContainsFunc(prop.By, func(ev plan.Evidence) bool { return ev.Check == id })
}

// withInstall adds the install commands of every tool the plan names that is
// not ready, so that the user can install them while the specs are written.
func withInstall(step Step, p *plan.Plan, root string) Step {
	switch step.Step {
	case "skeleton", "done", "stuck":
		return step
	}
	install, reasons := verify.MissingTools(root, p, nil)
	step.Install = addNew(step.Install, install)
	step.Reasons = addNew(step.Reasons, reasons)
	return step
}

// addNew returns a copy of list with the non-empty items it lacks appended.
func addNew(list, items []string) []string {
	out := slices.Clone(list)
	for _, item := range items {
		if item != "" && !slices.Contains(out, item) {
			out = append(out, item)
		}
	}
	return out
}

// verifyReturned records the verifiers and the freeze reviewer that returned
// names. Other ids belong to the spec writers and the integrator.
func verifyReturned(st *State, returned []string) {
	for _, id := range returned {
		if id == freezeReviewID {
			if st.FreezeReview != nil {
				st.FreezeReview.InFlight = false
			}
			continue
		}
		check, ok := strings.CutPrefix(id, verifierPrefix)
		if !ok {
			continue
		}
		if rec, ok := st.Verifiers[check]; ok {
			rec.InFlight = false
			st.Verifiers[check] = rec
		}
	}
}

// verifyLive counts the verifiers and the freeze reviewer still running; one
// that has passed WriterTimeout counts as returned.
func verifyLive(st *State, now time.Time) int {
	n := 0
	for _, rec := range st.Verifiers {
		if stageLive(rec.InFlight, rec.IssuedAt, now) {
			n++
		}
	}
	if r := st.FreezeReview; r != nil && stageLive(r.InFlight, r.IssuedAt, now) {
		n++
	}
	return n
}

// stageLive reports whether an agent issued at issuedAt is still running.
func stageLive(inFlight bool, issuedAt int64, now time.Time) bool {
	return inFlight && now.Sub(time.Unix(issuedAt, 0)) < WriterTimeout
}

// verifyStage is one call's view of stage 5.
type verifyStage struct {
	planPath, abs, root string
	at                  plan.Start // the code the checks run on
	p                   *plan.Plan
	st                  *State
	checks              []plan.SpecCheck // those with files
	bare                bool             // no --returned: what is in flight is re-issued
	limit               int              // verifiers at once; 0 = no cap
	now                 time.Time
}

// nextVerify decides the next step of stage 5 "verify, review, freeze". ok is
// false when the spec is frozen or there is nothing to freeze. limit is
// planning.writers_concurrent.
func nextVerify(planPath, abs string, p *plan.Plan, st *State, in NextInput, limit int, now time.Time) (Step, bool, error) {
	s := &verifyStage{planPath: planPath, abs: abs, p: p, st: st, bare: len(in.Returned) == 0, limit: limit, now: now}
	for _, c := range p.SpecChecks {
		if len(c.Files) > 0 {
			s.checks = append(s.checks, c)
		}
	}
	if len(s.checks) == 0 || (st.Done && len(st.Verifiers) == 0 && st.FreezeReview == nil) {
		return Step{}, false, nil
	}
	repo, err := reviewRepo("", st.Repo)
	if err != nil {
		return Step{}, false, err
	}
	s.root = repo
	if root, ok := gitx.RepoRoot(repo); ok {
		s.root = root
	}
	if s.at, err = codeStart(s.root, st.Into); err != nil {
		return Step{}, false, err
	}
	if freezeProblem(planPath, s.root, s.at, p) == "" {
		return Step{}, false, nil
	}
	step, ok, err := s.next()
	if ok && err == nil {
		st.Done = false
	}
	return step, ok, err
}

// next runs the stage on a spec that is not frozen.
func (s *verifyStage) next() (Step, bool, error) {
	s.expire()
	if r := s.st.FreezeReview; r != nil && r.InFlight {
		if s.bare {
			return s.reviewStep(), true, nil
		}
		return s.step("wait", "the freeze review is still running"), true, nil
	}
	for {
		step, ok, err := s.verifyChecks()
		if ok || err != nil {
			return step, ok, err
		}
		step, ok, again, err := s.review()
		if !again {
			return step, ok, err
		}
	}
}

// expire takes whatever has run for WriterTimeout as returned.
func (s *verifyStage) expire() {
	for id, rec := range s.st.Verifiers {
		rec.InFlight = stageLive(rec.InFlight, rec.IssuedAt, s.now)
		s.st.Verifiers[id] = rec
	}
	if r := s.st.FreezeReview; r != nil {
		r.InFlight = stageLive(r.InFlight, r.IssuedAt, s.now)
	}
}

// step is a step of this stage that carries the plan's size.
func (s *verifyStage) step(name string, reasons ...string) Step {
	total, critical := plan.Estimate(s.p)
	return Step{Step: name, Plan: s.abs, Reasons: append([]string{}, reasons...),
		Packages: len(s.p.Packages), EstTotal: total, EstCritical: critical}
}

// stuck is the step that hands reasons to the user.
func (s *verifyStage) stuck(reasons []string) Step {
	return Step{Step: "stuck", Plan: s.abs, Reasons: reasons}
}

// verifyChecks issues verifiers until every check with files is verified and
// none is in flight; ok is false then.
func (s *verifyStage) verifyChecks() (Step, bool, error) {
	recs, err := loadVerifyLocked(s.planPath)
	if err != nil {
		return Step{}, false, err
	}
	var pending []plan.SpecCheck
	current := map[string]bool{}
	for _, c := range s.checks {
		current[c.ID] = true
		if s.st.Verifiers[c.ID].InFlight {
			continue
		}
		if Verified(s.planPath, s.root, s.at, s.p, c, recs) {
			// A later change to the check starts with fresh attempts.
			delete(s.st.Verifiers, c.ID)
			continue
		}
		pending = append(pending, c)
	}
	for id := range s.st.Verifiers {
		if !current[id] {
			// The plan no longer has the check, so nobody waits for its verifier.
			delete(s.st.Verifiers, id)
		}
	}
	if len(pending) > 0 {
		if step, ok := s.install(pending, recs); ok {
			return step, true, nil
		}
	}

	// spent are the pending checks without attempts left.
	spent := map[string]bool{}
	for _, c := range pending {
		spent[c.ID] = s.attempts(c, specVerified(s.planPath, s.root, s.p, c, recs), recs) >= MaxVerifyAttempts
	}
	// again are the checks whose spec passed and stands, on other code or with
	// another tool. They run once every other verifier is through: each of those
	// edits frozen files, which are part of that code, so an earlier run would only
	// be repeated.
	var ready, again []plan.SpecCheck
	var waiting, stuck []string
	for _, c := range pending {
		if src, ok := s.p.RunsFrom(c); ok && !settled(s.planPath, s.root, s.p, src, recs) {
			waiting = append(waiting, fmt.Sprintf("%s: waits for the runs of %s", c.ID, src.ID))
			continue
		}
		codeOnly := specVerified(s.planPath, s.root, s.p, c, recs)
		if spent[c.ID] {
			if missed := s.stillOpen(recs[c.ID].Without, spent, recs); len(missed) > 0 {
				waiting = append(waiting, fmt.Sprintf("%s: failed without the frozen files of %s, and waits for them", c.ID, strings.Join(missed, ", ")))
				continue
			}
			problems := s.fixes(c, recs)
			for i, line := range problems {
				problems[i] = strings.TrimPrefix(line, c.ID+": ")
			}
			stuck = append(stuck, fmt.Sprintf("%s: %s after %d attempts", c.ID, strings.Join(problems, "; "), s.st.Verifiers[c.ID].Attempts))
			continue
		}
		if codeOnly {
			again = append(again, c)
			continue
		}
		ready = append(ready, c)
	}
	if len(stuck) > 0 {
		return s.stuck(stuck), true, nil
	}

	var writers []Writer
	running := 0
	for _, c := range s.checks {
		rec := s.st.Verifiers[c.ID]
		if !rec.InFlight {
			continue
		}
		running++
		if s.bare && rec.Writer != nil {
			writers = append(writers, *rec.Writer)
		}
	}
	rerun := len(ready) == 0 && running == 0
	if rerun {
		ready = again
	}
	for _, c := range ready {
		if s.limit > 0 && running >= s.limit {
			break
		}
		if !rerun && s.sharesFiles(c) {
			continue // two verifiers would write one file
		}
		w := s.writer(c, s.fixes(c, recs))
		s.setVerifier(c.ID, VerifierRecord{Hash: s.issueKey(c, recs), Attempts: s.attempts(c, rerun, recs) + 1,
			InFlight: true, IssuedAt: s.now.Unix(), Writer: &w})
		writers = append(writers, w)
		running++
	}
	switch {
	case len(writers) > 0:
		step := s.step("verify")
		step.Agent, step.Writers = VerifierAgent, writers
		return step, true, nil
	case running > 0:
		return s.step("wait", fmt.Sprintf("waiting for %d verifiers", running)), true, nil
	case len(waiting) > 0:
		return s.stuck(waiting), true, nil
	}
	return Step{}, false, nil
}

// stillOpen are the checks in ids that a verifier may yet finish.
func (s *verifyStage) stillOpen(ids []string, spent map[string]bool, recs map[string]VerifyRecord) []string {
	var out []string
	for _, id := range ids {
		if o, ok := s.p.SpecCheck(id); ok && !spent[id] && !settled(s.planPath, s.root, s.p, o, recs) {
			out = append(out, id)
		}
	}
	return out
}

// sharesFiles reports whether a verifier in flight writes a file of c. A runs
// file does not count: plan verify writes it, and in one piece.
func (s *verifyStage) sharesFiles(c plan.SpecCheck) bool {
	return slices.ContainsFunc(s.checks, func(o plan.SpecCheck) bool {
		return o.ID != c.ID && s.st.Verifiers[o.ID].InFlight && plan.ShareFiles(s.p, c, o)
	})
}

// install is the step that asks the user for the tools the pending checks lack.
// It drops those checks' returned verifiers, so a missing tool costs no attempt
// and an old tool-missing record does not ask again after the install.
func (s *verifyStage) install(pending []plan.SpecCheck, recs map[string]VerifyRecord) (Step, bool) {
	install, reasons := verify.MissingTools(s.root, s.p, pending)
	for _, c := range pending {
		returned := s.st.Verifiers[c.ID].Attempts > 0
		_, missing := verify.MissingTools(s.root, s.p, []plan.SpecCheck{c})
		if len(missing) == 0 {
			rec := recs[c.ID]
			if !returned || rec.Status != verifyToolMissing {
				continue
			}
			install = append(install, rec.Install...)
			command := strings.Join(rec.Install, " && ")
			if command == "" {
				command = "no install command is known"
			}
			reasons = append(reasons, fmt.Sprintf("spec check %s found its tool not ready: %s", c.ID, command))
		}
		if returned {
			delete(s.st.Verifiers, c.ID)
		}
	}
	if len(reasons) == 0 {
		return Step{}, false
	}
	step := s.step("install", reasons...)
	step.Install = addNew(nil, install)
	return step, true
}

// setVerifier stores rec; a state from before this stage has no map yet.
func (s *verifyStage) setVerifier(id string, rec VerifierRecord) {
	if s.st.Verifiers == nil {
		s.st.Verifiers = map[string]VerifierRecord{}
	}
	s.st.Verifiers[id] = rec
}

// attempts is how many verifiers were issued for c as the plan and the code are
// now. The frozen files themselves count only when codeOnly is true, the spec of
// c passed on other code: then another check's verifier moved them. While c
// itself fails, its own edits must not start the count again, nor those of a
// check that is not through; one that got through does, once, because c was
// judged without its files until then.
func (s *verifyStage) attempts(c plan.SpecCheck, codeOnly bool, recs map[string]VerifyRecord) int {
	rec, ok := s.st.Verifiers[c.ID]
	if !ok {
		return 0
	}
	issued, now := strings.Split(rec.Hash, "@"), strings.Split(s.issueKey(c, recs), "@")
	if !codeOnly && len(issued) == len(now) {
		issued, now = issued[:len(now)-1], now[:len(now)-1]
	}
	if !slices.Equal(issued, now) {
		return 0
	}
	return rec.Attempts
}

// fixes are the problems the next verifier of c must repair: the findings that
// sent the check back, else what its last run left, else what the previous
// verifier was given. A check that is new or changed in the plan has none.
func (s *verifyStage) fixes(c plan.SpecCheck, recs map[string]VerifyRecord) []string {
	if specVerified(s.planPath, s.root, s.p, c, recs) {
		return []string{c.ID + ": passed, but the code, its tool or another check's frozen files changed since; " +
			"run plan verify again, and edit a frozen file only if it fails"}
	}
	rec, ok := s.st.Verifiers[c.ID]
	if key, _, _ := strings.Cut(rec.Hash, "@"); !ok || key != verifierKey(s.p, c) {
		return nil
	}
	if rec.Attempts == 0 && rec.Writer != nil {
		return writerFixes(rec.Writer)
	}
	if problems := verifyProblems(c.ID, recs[c.ID].Results); len(problems) > 0 {
		return problems
	}
	if previous := writerFixes(rec.Writer); len(previous) > 0 {
		return previous
	}
	return []string{c.ID + ": no passing plan verify record"}
}

// writerFixes reads the Fix lines back from the prompt of w.
func writerFixes(w *Writer) []string {
	if w == nil {
		return nil
	}
	var out []string
	for _, line := range strings.Split(w.Prompt, "\n") {
		if fix, ok := strings.CutPrefix(line, fixPrefix); ok {
			out = append(out, fix)
		}
	}
	return out
}

// writer is the verifier issued for c.
func (s *verifyStage) writer(c plan.SpecCheck, fixes []string) Writer {
	tool := c.Tool
	if tool == "" {
		tool = "none"
	}
	frozen := plan.FrozenDir(s.abs)
	lines := []string{"Plan: " + s.abs, "Check: " + c.ID, "Tool: " + tool, "Frozen: " + frozen, "Repo: " + s.root}
	for _, fix := range fixes {
		lines = append(lines, fixPrefix+oneLine(fix))
	}
	return Writer{ID: verifierPrefix + c.ID, Packages: []string{}, Model: verifyModel, Effort: verifyEffort,
		Specs: []string{frozen}, Description: "verify " + c.ID, Prompt: strings.Join(lines, "\n")}
}

// oneLine joins the lines of text: a Fix is one prompt line, and a note or a
// finding may span several.
func oneLine(text string) string {
	return strings.Join(strings.FieldsFunc(text, func(r rune) bool { return r == '\n' || r == '\r' }), " ")
}

// freezeFinding is one finding of the freeze review.
type freezeFinding struct {
	Family   string `json:"family"`
	Case     string `json:"case"`
	Expected string `json:"expected"`
	Actual   string `json:"actual"`
	Cites    string `json:"cites"`
	Property string `json:"property"`
}

// reason is the finding as a reason line.
func (f freezeFinding) reason() string {
	subject := f.Property
	if subject == "" {
		subject = f.Family
	}
	return fmt.Sprintf("%s: %s: expected %s, got %s (%s)", subject, f.Case, f.Expected, f.Actual, f.Cites)
}

// freezeVerdict is the part of the freeze reviewer's verdict that decides.
type freezeVerdict struct {
	Pass              *bool           `json:"pass"`
	Feedback          []freezeFinding `json:"feedback"`
	MissingProperties []struct {
		Requirement string `json:"requirement"`
		Statement   string `json:"statement"`
	} `json:"missing_properties"`
}

// reasons lists the findings and the missing properties as reason lines.
func (v freezeVerdict) reasons() []string {
	out := []string{}
	for _, f := range v.Feedback {
		out = append(out, f.reason())
	}
	for _, m := range v.MissingProperties {
		out = append(out, fmt.Sprintf("missing property for %s: %s", m.Requirement, m.Statement))
	}
	return out
}

// loadFreezeVerdict reads the verdict; ok is false when it decides nothing: no
// file, not JSON, no pass, or a rejection that names no reason.
func loadFreezeVerdict(file string) (v freezeVerdict, ok bool) {
	data, err := os.ReadFile(file)
	if err != nil || json.Unmarshal(data, &v) != nil || v.Pass == nil {
		return freezeVerdict{}, false
	}
	return v, *v.Pass || len(v.Feedback)+len(v.MissingProperties) > 0
}

// review runs the freeze review on a spec whose checks are all verified. ok is
// false once the spec is frozen; again asks for the checks to be looked at
// again, because the review sent some of them back to a verifier.
func (s *verifyStage) review() (step Step, ok, again bool, err error) {
	hash, err := plan.PlanHash(s.planPath, s.root, s.p)
	if err != nil {
		return Step{}, false, false, err
	}
	rec := s.st.FreezeReview
	if rec == nil || rec.Hash != hash {
		step, err := s.issueReview(hash, 1)
		return step, true, false, err
	}
	file := FreezeReviewPath(s.abs)
	verdict, readable := loadFreezeVerdict(file)
	if !readable {
		if rec.Attempts < maxFreezeReviews {
			step, err := s.issueReview(hash, rec.Attempts+1)
			return step, true, false, err
		}
		return s.stuck([]string{fmt.Sprintf("freeze review: no readable verdict at %s after %d attempts", file, rec.Attempts)}), true, false, nil
	}
	if *verdict.Pass && len(verdict.MissingProperties) == 0 {
		return s.freeze(hash)
	}
	reasons := verdict.reasons()
	if rec.Attempts >= maxFreezeReviews {
		return s.stuck(reasons), true, false, nil
	}
	if back := s.sentBack(verdict); len(back) > 0 {
		return Step{}, false, true, s.verifyAgain(back)
	}
	if s.st.Revisions >= MaxRevisions {
		return s.stuck(reasons), true, false, nil
	}
	if err := removeFreezeVerdict(file); err != nil {
		return Step{}, false, false, err
	}
	s.st.Revisions++
	s.st.Integration = nil
	note := "The freeze review rejected the plan; each reason says why. Revise the skeleton at " + s.abs +
		" in place for them. Do not run agent-exec plan review again."
	return nextSkeleton(s.abs, s.st, reasons, note), true, false, nil
}

// freeze writes the manifest of the reviewed hash. The manifest is read from the
// files at that moment, so an edit since the checks were looked at would be
// frozen without a pass: then it is taken back and again asks for another look.
func (s *verifyStage) freeze(hash string) (step Step, ok, again bool, err error) {
	f, err := plan.WriteFreeze(s.planPath, s.root, s.at, s.p, freezeTools(s.at, s.p))
	if err != nil {
		return Step{}, false, false, err
	}
	recs, err := loadVerifyLocked(s.planPath)
	if err != nil {
		return Step{}, false, false, err
	}
	stands := f.Hash == hash
	for id, code := range f.Code {
		stands = stands && recs[id].Code == code
	}
	for id, tool := range f.Tools {
		stands = stands && recs[id].StartTool == tool
	}
	if stands {
		return Step{}, false, false, nil
	}
	return Step{}, false, true, os.Remove(plan.FreezePath(s.planPath))
}

// issueReview issues the freeze review of hash. The old verdict goes first, so
// that it is never taken for the new one.
func (s *verifyStage) issueReview(hash string, attempts int) (Step, error) {
	file := FreezeReviewPath(s.abs)
	if err := removeFreezeVerdict(file); err != nil {
		return Step{}, err
	}
	prompt := strings.Join([]string{"Mode: freeze", "Plan: " + s.abs, "Results: " + VerifyPath(s.abs),
		"Frozen: " + plan.FrozenDir(s.abs), "Repo: " + s.root, "Verdict: " + file}, "\n")
	s.st.FreezeReview = &FreezeReviewRecord{Hash: hash, Attempts: attempts, InFlight: true, IssuedAt: s.now.Unix(), Prompt: prompt}
	return s.reviewStep(), nil
}

// reviewStep is the review step of the stored record.
func (s *verifyStage) reviewStep() Step {
	step := s.step("review")
	step.Agent, step.Model, step.Effort, step.Prompt = ReviewAgent, verifyModel, verifyEffort, s.st.FreezeReview.Prompt
	return step
}

// removeFreezeVerdict deletes the verdict file; a missing one is fine.
func removeFreezeVerdict(file string) error {
	if err := os.Remove(file); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// sentBack maps each check that verifiers can repair to the findings on its
// properties. It is empty when the planner must act: a property is missing, or
// some finding is not a formalization that a check with files can correct. A
// check that owes nothing never gets a verifier, so it corrects nothing.
func (s *verifyStage) sentBack(v freezeVerdict) map[string][]string {
	if len(v.MissingProperties) > 0 {
		return nil
	}
	back := map[string][]string{}
	for _, f := range v.Feedback {
		if f.Family != formalizationFamily {
			return nil
		}
		prop, _ := propertyByID(s.p, f.Property)
		found := false
		for _, c := range s.checks {
			if establishedBy(prop, c.ID) && len(plan.Wants(s.p, c)) > 0 {
				found = true
				back[c.ID] = append(back[c.ID], f.reason())
			}
		}
		if !found {
			return nil
		}
	}
	return back
}

// verifyAgain drops the pass of each check in back and leaves its findings for
// the next verifier, which may be issued only by a later call.
func (s *verifyStage) verifyAgain(back map[string][]string) error {
	if err := updateVerify(s.planPath, func(recs map[string]VerifyRecord) {
		for id := range back {
			delete(recs, id)
		}
	}); err != nil {
		return err
	}
	recs, err := loadVerifyLocked(s.planPath)
	if err != nil {
		return err
	}
	for _, c := range s.checks {
		if fixes, ok := back[c.ID]; ok {
			w := s.writer(c, fixes)
			s.setVerifier(c.ID, VerifierRecord{Hash: s.issueKey(c, recs), Writer: &w})
		}
	}
	return removeFreezeVerdict(FreezeReviewPath(s.abs))
}
