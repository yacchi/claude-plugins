package planning

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/config"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/formal"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/fsutil"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/gitx"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/isolate"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/verify"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/plan"
)

// Statuses of a verify record and of a check in a VerifyReport.
const (
	verifyPass        = "pass"
	verifyFail        = "fail"
	verifyToolMissing = "tool-missing"
)

// verifyLockWait bounds the wait for the record lock, which is held only for a
// read or a read-modify-write of the record file.
const verifyLockWait = 30 * time.Second

// verifyCheckWait bounds the wait for a check's own lock. A check may run for
// as long as its timeout, so another call waits for it rather than failing.
const verifyCheckWait = 2 * time.Hour

// VerifyPath is the record beside the plan: <plan stem>.verify.json.
func VerifyPath(planPath string) string {
	return sibling(planPath, ".verify.json")
}

// VerifyRecord is what the last run of one spec check left: the hash of the
// check it ran against, the digest of the code its command ran on ("" when it
// runs none), its status, its results, the install commands it needed and the
// digest of the runs file in force after the run. Tool is the tool that ran, with
// its version; StartTool is the version that the code without the frozen files
// resolves to, which is what a later look can compare. Without names the checks
// whose frozen files were left out because their verifiers were not through.
type VerifyRecord struct {
	Hash    string   `json:"hash"`
	Code    string   `json:"code,omitempty"`
	Without []string `json:"without,omitempty"`
	Tool    string   `json:"tool,omitempty"`

	StartTool string `json:"start_tool,omitempty"`

	Status  string          `json:"status"`
	Results []formal.Result `json:"results"`
	Install []string        `json:"install"`
	Runs    string          `json:"runs"`
}

// verifyFile is the on-disk form of the record.
type verifyFile struct {
	Version int                     `json:"version"`
	Checks  map[string]VerifyRecord `json:"checks"`
}

// LoadVerify reads the records of planPath. A missing file is an empty map.
func LoadVerify(planPath string) (map[string]VerifyRecord, error) {
	file := VerifyPath(planPath)
	var f verifyFile
	err := fsutil.ReadJSONFile(file, &f)
	switch {
	case os.IsNotExist(err):
		return map[string]VerifyRecord{}, nil
	case err != nil:
		return nil, fmt.Errorf("read verify record %s: %w", file, err)
	}
	if f.Checks == nil {
		f.Checks = map[string]VerifyRecord{}
	}
	return f.Checks, nil
}

// loadVerifyLocked is LoadVerify under the record lock, so that it never reads
// a file that another call is halfway through writing.
func loadVerifyLocked(planPath string) (map[string]VerifyRecord, error) {
	unlock, err := fsutil.Lock(VerifyPath(planPath)+".lock", fsutil.Shared, verifyLockWait)
	if err != nil {
		return nil, err
	}
	defer unlock()
	return LoadVerify(planPath)
}

// updateVerify applies update to the records of planPath and writes them back.
// The read and the write happen under one record lock, so two checks that
// finish at the same time both keep their records.
func updateVerify(planPath string, update func(map[string]VerifyRecord)) error {
	unlock, err := fsutil.Lock(VerifyPath(planPath)+".lock", fsutil.Exclusive, verifyLockWait)
	if err != nil {
		return err
	}
	defer unlock()
	recs, err := LoadVerify(planPath)
	if err != nil {
		return err
	}
	update(recs)
	for id, r := range recs {
		// The record is read by other tools, which must see [] and never null.
		if r.Results == nil {
			r.Results = []formal.Result{}
		}
		if r.Install == nil {
			r.Install = []string{}
		}
		recs[id] = r
	}
	return fsutil.AtomicWriteJSON(VerifyPath(planPath), verifyFile{Version: 1, Checks: recs}, 0o644)
}

// verifyRunsRel is the repository-relative path of c's runs file, "" when c has
// none. A path that leaves the repository is refused before anything is read.
func verifyRunsRel(c plan.SpecCheck) (string, error) {
	if c.Runs == nil || c.Runs.File == "" {
		return "", nil
	}
	rel := path.Clean(c.Runs.File)
	if path.IsAbs(c.Runs.File) || rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
		return "", fmt.Errorf("%q is not a path inside the repository", c.Runs.File)
	}
	return rel, nil
}

// runsInForce returns the runs file of c as it is in force: the overlay's copy
// when there is one, else the checkout's. found is false when neither exists.
func runsInForce(planPath, repoRoot string, c plan.SpecCheck) (data []byte, found bool, err error) {
	rel, err := verifyRunsRel(c)
	if err != nil || rel == "" {
		return nil, false, err
	}
	for _, base := range []string{plan.FrozenDir(planPath), repoRoot} {
		data, err := os.ReadFile(filepath.Join(base, filepath.FromSlash(rel)))
		switch {
		case err == nil:
			return data, true, nil
		case !os.IsNotExist(err):
			return nil, false, err
		}
	}
	return nil, false, nil
}

// runsDigest is the lowercase hex SHA-256 of the runs file in force, "" when
// c has no runs file or neither side has one.
func runsDigest(planPath, repoRoot string, c plan.SpecCheck) (string, error) {
	data, found, err := runsInForce(planPath, repoRoot, c)
	if err != nil || !found {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// adoptRuns puts the runs file that a check generated in tree into the overlay,
// but only when it differs from the one in force: a copy equal to the checkout's
// would make the overlay hold a file nobody changed.
func adoptRuns(planPath, repoRoot, tree string, c plan.SpecCheck) error {
	rel, err := verifyRunsRel(c)
	if err != nil || rel == "" {
		return err
	}
	data, err := os.ReadFile(filepath.Join(tree, filepath.FromSlash(rel)))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	old, found, err := runsInForce(planPath, repoRoot, c)
	if err != nil {
		return err
	}
	if found && bytes.Equal(old, data) {
		return nil
	}
	return plan.PutOverlay(planPath, rel, data)
}

// Verified reports whether check c needs no run: it owes nothing, or its record
// passed against the current hash, the code its command runs as it is now, the
// version of its tool and, for a check with runs, the runs file in force. A
// record of anything older is not reused.
func Verified(planPath, repoRoot string, at plan.Start, p *plan.Plan, c plan.SpecCheck, recs map[string]VerifyRecord) bool {
	return len(plan.Wants(p, c)) == 0 || passStands(planPath, repoRoot, at, p, c, p.SpecChecks, recs)
}

// passStands is Verified for a check that owes something, with the frozen files
// of c and of the checks in with only.
func passStands(planPath, repoRoot string, at plan.Start, p *plan.Plan, c plan.SpecCheck, with []plan.SpecCheck, recs map[string]VerifyRecord) bool {
	if !specVerified(planPath, repoRoot, p, c, recs) || recs[c.ID].StartTool != toolVersion(at.Dir, c) {
		return false
	}
	code, err := plan.CodeHashWith(planPath, repoRoot, at, p, c, with)
	return err == nil && recs[c.ID].Code == code
}

// settled reports whether the frozen files of check c are finished: it passed on
// them, or it owes nothing and so nobody writes them.
func settled(planPath, repoRoot string, p *plan.Plan, c plan.SpecCheck, recs map[string]VerifyRecord) bool {
	return len(plan.Wants(p, c)) == 0 || specVerified(planPath, repoRoot, p, c, recs)
}

// frozenWith splits the other checks of p into those whose frozen files a run of
// c sees and the ids of those it does not. While verifiers are at work, a file
// of a check that has not passed may be half written, and c must not fail over
// it. A pass without some check's files does not stand for the freeze: c runs
// again once all are through.
func frozenWith(planPath, repoRoot string, p *plan.Plan, c plan.SpecCheck, st State, recs map[string]VerifyRecord) (with []plan.SpecCheck, without []string) {
	if c.Run == "" || len(st.Verifiers) == 0 {
		return p.SpecChecks, nil
	}
	for _, o := range p.SpecChecks {
		switch {
		case o.ID == c.ID:
		case settled(planPath, repoRoot, p, o, recs):
			with = append(with, o)
		case len(o.Files) > 0:
			without = append(without, o.ID)
		}
	}
	return with, without
}

// specVerified is Verified without the code and the tool: check c passed on its
// spec as it is now, but perhaps on other code or with another version.
func specVerified(planPath, repoRoot string, p *plan.Plan, c plan.SpecCheck, recs map[string]VerifyRecord) bool {
	rec, ok := recs[c.ID]
	if !ok || rec.Status != verifyPass {
		return false
	}
	hash, err := plan.CheckHash(planPath, repoRoot, p, c)
	if err != nil || rec.Hash != hash {
		return false
	}
	if c.Runs == nil {
		return true
	}
	runs, err := runsDigest(planPath, repoRoot, c)
	return err == nil && rec.Runs == runs
}

// VerifyOptions selects what RunVerify runs. Repo is the repository (""
// takes the planning state's, else the working directory); Checks names the
// checks, and none means all of them.
type VerifyOptions struct {
	Repo   string
	Checks []string
}

// VerifyCheck is the outcome of one check that owed something in this run.
type VerifyCheck struct {
	ID      string          `json:"id"`
	Status  string          `json:"status"`
	Results []formal.Result `json:"results"`
}

// VerifyReport is what `agent-exec plan verify` prints. Status is over the
// checks: tool-missing, then fail, then pass; nothing when no check owed
// anything.
type VerifyReport struct {
	Status   string        `json:"status"`
	Checks   []VerifyCheck `json:"checks"`
	Problems []string      `json:"problems"`
	Install  []string      `json:"install"`
}

// RunVerify runs what the checks of planPath owe before the freeze and records
// each outcome beside the plan. It takes as long as the checks take. Two calls
// at once take turns per check.
func RunVerify(cfg *config.Resolved, planPath string, o VerifyOptions) (VerifyReport, error) {
	p, err := plan.LoadSkeleton(planPath)
	if err != nil {
		return VerifyReport{}, err
	}
	st, err := Load(planPath)
	if err != nil {
		return VerifyReport{}, err
	}
	repo, err := reviewRepo(o.Repo, st.Repo)
	if err != nil {
		return VerifyReport{}, err
	}
	root, ok := gitx.RepoRoot(repo)
	if !ok {
		return VerifyReport{}, fmt.Errorf("not a git repository: %s", repo)
	}
	chosen, err := verifyChosen(p, o.Checks)
	if err != nil {
		return VerifyReport{}, err
	}

	rep := VerifyReport{Checks: []VerifyCheck{}, Problems: []string{}, Install: []string{}}
	seenInstall := map[string]bool{}
	for _, c := range verifyOrder(p, chosen) {
		if len(plan.Wants(p, c)) == 0 {
			continue
		}
		vc, problems, install, err := verifyCheck(cfg, planPath, root, p, c)
		if err != nil {
			return rep, err
		}
		rep.Checks = append(rep.Checks, vc)
		rep.Problems = append(rep.Problems, problems...)
		for _, cmd := range install {
			if !seenInstall[cmd] {
				seenInstall[cmd] = true
				rep.Install = append(rep.Install, cmd)
			}
		}
	}
	rep.Status = verifyStatus(rep.Checks)
	return rep, nil
}

// verifyStatus is the status of a report over its checks.
func verifyStatus(checks []VerifyCheck) string {
	missing, failed := false, false
	for _, c := range checks {
		switch c.Status {
		case verifyToolMissing:
			missing = true
		case verifyFail:
			failed = true
		}
	}
	switch {
	case missing:
		return verifyToolMissing
	case failed:
		return verifyFail
	case len(checks) == 0:
		return "nothing"
	}
	return verifyPass
}

// verifyChosen is the set of checks to run: those named, or all of them. A
// name the plan lacks is refused before anything runs.
func verifyChosen(p *plan.Plan, ids []string) (map[string]bool, error) {
	chosen := map[string]bool{}
	if len(ids) == 0 {
		for _, c := range p.SpecChecks {
			chosen[c.ID] = true
		}
		return chosen, nil
	}
	for _, id := range ids {
		if _, ok := p.SpecCheck(id); !ok {
			return nil, fmt.Errorf("unknown spec check %s", id)
		}
		chosen[id] = true
	}
	return chosen, nil
}

// verifyOrder is the chosen checks in plan order, except that the checks that
// make runs go first, each after the maker of what it reads itself. A replay
// reads what the model wrote, and any command runs on a repository that holds
// the runs: a pass from before they were made would not count.
func verifyOrder(p *plan.Plan, chosen map[string]bool) []plan.SpecCheck {
	var out []plan.SpecCheck
	placed := map[string]bool{}
	var place func(c plan.SpecCheck)
	place = func(c plan.SpecCheck) {
		if placed[c.ID] {
			return
		}
		placed[c.ID] = true
		if d, ok := p.RunsFrom(c); ok && chosen[d.ID] {
			place(d)
		}
		out = append(out, c)
	}
	for _, makers := range []bool{true, false} {
		for _, c := range p.SpecChecks {
			if chosen[c.ID] && (c.Runs != nil) == makers {
				place(c)
			}
		}
	}
	return out
}

// verifyTaskStem starts the scratch tree names of planPath's checks. It is keyed
// by the plan's absolute path, so two plans never share one.
func verifyTaskStem(planPath string) string {
	abs, err := filepath.Abs(planPath)
	if err != nil {
		abs = planPath
	}
	sum := sha256.Sum256([]byte(abs))
	return "plan-verify-" + hex.EncodeToString(sum[:])[:8] + "-"
}

// verifyRunLen is the length of the part of a scratch tree's name that differs
// for each run.
const verifyRunLen = 8

// verifyTask names a new scratch tree of check id. The name is new each time, so
// that nothing a killed run left (a tree, its branch, its directory) can be
// taken for this run's tree or stand in its way.
func verifyTask(planPath, id string) string {
	b := make([]byte, verifyRunLen/2)
	_, _ = rand.Read(b) // never fails
	return verifyTaskStem(planPath) + hex.EncodeToString(b) + "-" + id
}

// removeLeftScratch deletes the scratch trees that killed runs of check id left,
// in any session. The caller holds the check's lock, so none is in use. One that
// cannot be deleted only costs space.
func removeLeftScratch(planPath, root, id string) {
	trees, err := isolate.List(root, "")
	if err != nil {
		return
	}
	for _, e := range trees {
		rest, ok := strings.CutPrefix(e.Task, verifyTaskStem(planPath))
		if ok && len(rest) > verifyRunLen && rest[verifyRunLen:] == "-"+id {
			_, _ = isolate.Remove(root, e.Task, true, string(e.Session))
		}
	}
}

// verifyCheck runs check c, which owes something, and records the outcome. It
// returns the check's report line and its problem and install lines. The check's
// lock is held from reading its record to saving it.
func verifyCheck(cfg *config.Resolved, planPath, root string, p *plan.Plan, c plan.SpecCheck) (VerifyCheck, []string, []string, error) {
	unlock, err := fsutil.Lock(VerifyPath(planPath)+"."+c.ID+".lock", fsutil.Exclusive, verifyCheckWait)
	if err != nil {
		return VerifyCheck{}, nil, nil, err
	}
	defer unlock()

	recs, err := loadVerifyLocked(planPath)
	if err != nil {
		return VerifyCheck{}, nil, nil, err
	}
	st, err := Load(planPath)
	if err != nil {
		return VerifyCheck{}, nil, nil, err
	}
	at, err := codeStart(root, st.Into)
	if err != nil {
		return VerifyCheck{}, nil, nil, err
	}
	// The runs depend on the maker's files, not on the code.
	if maker, ok := p.RunsFrom(c); ok && !settled(planPath, root, p, maker, recs) {
		// Nothing is recorded for this: the check did not run, so a stale record
		// of it must not be taken for its outcome.
		msg := fmt.Sprintf("%s: needs the runs of %s: agent-exec plan verify --check %s comes first", c.ID, maker.ID, maker.ID)
		return VerifyCheck{ID: c.ID, Status: verifyFail, Results: []formal.Result{}}, []string{msg}, nil, nil
	}

	with, without := frozenWith(planPath, root, p, c, st, recs)
	if passStands(planPath, root, at, p, c, with, recs) || Verified(planPath, root, at, p, c, recs) {
		return VerifyCheck{ID: c.ID, Status: verifyPass, Results: recs[c.ID].Results}, nil, nil, nil
	}

	// Each run gets a tree of its own. What an earlier run left there, ignored
	// build output included, cannot be shown to match the repository of now.
	removeLeftScratch(planPath, root, c.ID)
	task := verifyTask(planPath, c.ID)
	defer func() { _, _ = isolate.Remove(root, task, true, "") }()
	onto := at.Commit
	if onto == "" {
		onto = "HEAD" // fillScratch adds what differs from it
	}
	created, err := isolate.Create(root, task, isolate.CreateOptions{
		Backend:    isolate.BackendGit,
		Onto:       onto,
		Carry:      true,
		CarryExtra: cfg.StringList("isolation", "carry_extra"),
	})
	if err != nil {
		return VerifyCheck{}, nil, nil, err
	}
	if created.Status != "created" || created.Path == "" {
		return VerifyCheck{}, nil, nil, fmt.Errorf("scratch tree for %s: %s", c.ID, created.Reason)
	}
	tree := created.Path

	hash, code, err := fillScratch(planPath, root, at, p, c, with, tree)
	if err != nil {
		return saveFailedFiles(planPath, c.ID, err)
	}
	runsBefore, err := runsDigest(planPath, root, c)
	if err != nil {
		return saveFailedFiles(planPath, c.ID, err)
	}

	rec := VerifyRecord{Hash: hash, Code: code, Without: without, Tool: toolVersion(tree, c), StartTool: toolVersion(at.Dir, c)}
	old, same := recs[c.ID]
	same = same && old.Hash == hash && old.Code == code && old.Tool == rec.Tool
	var passed []formal.Result
	if same {
		passed = old.Results
		if c.Runs != nil && old.Runs != runsBefore {
			passed = withoutObligation(passed, "runs")
		}
	}
	results, err := verify.Spec(tree, p, c, passed)
	var missing *formal.Missing
	if errors.As(err, &missing) {
		rec.Status, rec.Results, rec.Install = verifyToolMissing, []formal.Result{}, []string{}
		if same {
			rec.Results = passingResults(old.Results)
			rec.Runs = old.Runs
		}
		if missing.Install != "" {
			rec.Install = []string{missing.Install}
		}
		if err := saveVerifyRecord(planPath, c.ID, rec); err != nil {
			return VerifyCheck{}, nil, nil, err
		}
		problems := []string{c.ID + ": " + missing.Error()}
		return VerifyCheck{ID: c.ID, Status: verifyToolMissing, Results: rec.Results}, problems, rec.Install, nil
	}
	if err != nil {
		return VerifyCheck{}, nil, nil, err
	}

	if c.Runs != nil {
		if err := adoptRuns(planPath, root, tree, c); err != nil {
			return VerifyCheck{}, nil, nil, err
		}
	}
	runs, err := runsDigest(planPath, root, c)
	if err != nil {
		return VerifyCheck{}, nil, nil, err
	}
	status := verifyPass
	for _, r := range results {
		if !r.Passed() {
			status = verifyFail
			break
		}
	}
	if status == verifyFail && c.Run != "" {
		var notes []string
		if len(without) > 0 {
			notes = append(notes, "ran without the frozen files of "+strings.Join(without, ", ")+", whose verifiers are not through")
		}
		if note := untrackedNote(planPath, root, at, p); note != "" {
			notes = append(notes, note)
		}
		noteFailure(results, notes)
	}
	rec.Status, rec.Results, rec.Install, rec.Runs = status, results, []string{}, runs
	if err := saveVerifyRecord(planPath, c.ID, rec); err != nil {
		return VerifyCheck{}, nil, nil, err
	}
	return VerifyCheck{ID: c.ID, Status: status, Results: results}, verifyProblems(c.ID, results), nil, nil
}

// fillAttempts bounds how often fillScratch starts over because something was
// edited while it copied.
const fillAttempts = 3

// fillScratch makes tree hold what check c is judged on and returns the hash of
// the check and the digest of its code. Both are read again after the copy: a
// record must name the state that the check ran on, not one from just before an
// edit.
func fillScratch(planPath, root string, at plan.Start, p *plan.Plan, c plan.SpecCheck, with []plan.SpecCheck, tree string) (hash, code string, err error) {
	for attempt := 0; attempt < fillAttempts; attempt++ {
		before, err := plan.CheckHash(planPath, root, p, c)
		if err != nil {
			return "", "", err
		}
		copied, err := plan.MaterializeCode(planPath, root, at, p, c, with, tree)
		if err != nil {
			return "", "", err
		}
		if hash, err = plan.CheckHash(planPath, root, p, c); err != nil {
			return "", "", err
		}
		if code, err = plan.CodeHashWith(planPath, root, at, p, c, with); err != nil {
			return "", "", err
		}
		if hash == before && code == copied {
			return hash, code, nil
		}
	}
	return "", "", fmt.Errorf("the repository or the frozen files kept changing while the scratch tree was made; run agent-exec plan verify --check %s again once nothing edits them", c.ID)
}

// noteFailure adds notes to the first result that did not pass.
func noteFailure(results []formal.Result, notes []string) {
	for i := range results {
		if !results[i].Passed() {
			if results[i].Note != "" {
				notes = append([]string{results[i].Note}, notes...)
			}
			results[i].Note = strings.Join(notes, "; ")
			return
		}
	}
}

// saveFailedFiles records check id as failed because its frozen files could not
// be read or written: nothing ran, and the record holds no hash to reuse.
func saveFailedFiles(planPath, id string, err error) (VerifyCheck, []string, []string, error) {
	results := []formal.Result{{
		Check:      id,
		Obligation: "files",
		Outcome:    formal.NotRun,
		Note:       err.Error(),
		Extent:     formal.Extent{Classes: map[string]int{}},
	}}
	rec := VerifyRecord{Status: verifyFail, Results: results, Install: []string{}}
	if serr := saveVerifyRecord(planPath, id, rec); serr != nil {
		return VerifyCheck{}, nil, nil, serr
	}
	return VerifyCheck{ID: id, Status: verifyFail, Results: results}, verifyProblems(id, results), nil, nil
}

// saveVerifyRecord stores rec as the record of check id.
func saveVerifyRecord(planPath, id string, rec VerifyRecord) error {
	return updateVerify(planPath, func(recs map[string]VerifyRecord) {
		recs[id] = rec
	})
}

// passingResults keeps the results that passed.
func passingResults(rs []formal.Result) []formal.Result {
	out := []formal.Result{}
	for _, r := range rs {
		if r.Passed() {
			out = append(out, r)
		}
	}
	return out
}

// withoutObligation drops the results of one obligation.
func withoutObligation(rs []formal.Result, obligation string) []formal.Result {
	out := []formal.Result{}
	for _, r := range rs {
		if r.Obligation != obligation {
			out = append(out, r)
		}
	}
	return out
}

// verifyProblems is one line per result that did not pass, naming the check,
// the obligation and the outcome, and the note when there is one.
func verifyProblems(check string, rs []formal.Result) []string {
	out := []string{}
	for _, r := range rs {
		if r.Passed() {
			continue
		}
		line := check + ": " + r.Obligation + " " + r.Outcome
		if r.Note != "" {
			line += ": " + r.Note
		}
		out = append(out, line)
	}
	return out
}
