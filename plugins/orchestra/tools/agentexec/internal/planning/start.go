package planning

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/formal"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/isolate"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/plan"
)

// This file decides which code the spec checks run on, and whether that is the
// code a wave starts from. There is one rule for both: what the request has
// settled (its integration tree, else its assembly), and before that what git
// tracks in the checkout. Whether uncommitted work comes along is chosen after
// the checks ran, so WaveProblem compares the choice with what they ran on.

// startNamesShown bounds the files a refusal names.
const startNamesShown = 5

// codeStart is the code that a wave of the calling session's request starts from
// as far as it is settled. into is the integration tree the last `wave run` of
// the plan named, "" before the first.
func codeStart(root, into string) (plan.Start, error) {
	tree, commit, err := isolate.StartCommit(root, into)
	if err != nil {
		return plan.Start{}, err
	}
	if commit == "" {
		return plan.Start{Dir: root}, nil
	}
	return plan.Start{Dir: tree, Commit: commit}, nil
}

// toolVersion is the tool of c and the version that the code in dir resolves it
// to, "" when c names none. A tool that is not installed still has the version
// it would have, so a pass does not depend on the tool staying installed.
func toolVersion(dir string, c plan.SpecCheck) string {
	t, ok := formal.Lookup(c.Tool)
	if !ok {
		return ""
	}
	version := t.Version()
	l, err := t.Locate(filepath.Join(dir, filepath.FromSlash(c.Source)))
	var missing *formal.Missing
	switch {
	case err == nil && l.Version != "":
		version = l.Version
	case errors.As(err, &missing) && missing.Version != "":
		version = missing.Version
	}
	return c.Tool + " " + version
}

// freezeTools is plan.Freeze.Tools of the plan as it is now.
func freezeTools(at plan.Start, p *plan.Plan) map[string]string {
	var out map[string]string
	for _, c := range p.SpecChecks {
		if v := toolVersion(at.Dir, c); v != "" && len(c.Files) > 0 && len(plan.Wants(p, c)) > 0 {
			if out == nil {
				out = map[string]string{}
			}
			out[c.ID] = v
		}
	}
	return out
}

// freezeProblem is plan.FreezeProblem and the versions of the tools.
func freezeProblem(planPath, root string, at plan.Start, p *plan.Plan) string {
	if why := plan.FreezeProblem(planPath, root, at, p); why != "" || !plan.HasFrozen(p) {
		return why
	}
	f, err := plan.LoadFreeze(planPath)
	if err != nil {
		return err.Error()
	}
	now := freezeTools(at, p)
	for _, c := range p.SpecChecks {
		if now[c.ID] == f.Tools[c.ID] {
			continue
		}
		was := f.Tools[c.ID]
		if was == "" {
			was = "an unrecorded version"
		}
		return fmt.Sprintf("spec check %s was verified with %s and its tool is now %s: run agent-exec plan next until it answers done", c.ID, was, now[c.ID])
	}
	return ""
}

// WaveProblem says why `wave run` may not start plan p into the integration tree
// into with the choice uncommitted, or "" when it may: the frozen spec must have
// passed on exactly the code that the wave starts from. It creates no tree. It
// records into beside the plan, so that `plan next` verifies that same start.
func WaveProblem(planPath, root, into, uncommitted string, p *plan.Plan) (string, error) {
	if !plan.HasFrozen(p) {
		return "", nil
	}
	if err := recordInto(planPath, into); err != nil {
		return "", err
	}
	verified, err := codeStart(root, into)
	if err != nil {
		return "", err
	}
	start := verified
	if verified.Commit == "" {
		switch uncommitted {
		case isolate.UncommittedIgnore:
			start.Commit = isolate.RevParseCommit(root, "HEAD")
		case isolate.UncommittedInclude:
			files, err := isolate.UntrackedWork(root)
			if err != nil {
				return "", err
			}
			if start.Extra, err = plan.CodeOnly(planPath, root, p, files); err != nil {
				return "", err
			}
		}
	}
	why := freezeProblem(planPath, root, start, p)
	if why == "" || (start.Commit == verified.Commit && len(start.Extra) == 0) || plan.SpecProblem(planPath, root, p) != "" {
		return why, nil
	}
	// Running plan next alone would verify the checkout again, not this choice.
	settle := fmt.Sprintf("run agent-exec isolate request start --repo %s --uncommitted %s, then agent-exec plan next until it answers done, then this command again", root, uncommitted)
	if len(start.Extra) > 0 {
		return fmt.Sprintf("--uncommitted include starts the wave with files that git does not track, so no spec check ran with them (%s): %s; "+
			"or, for files that the code does not need, list them in .git/info/exclude, which leaves the passes valid", startNames(start.Extra), settle), nil
	}
	a, aerr := plan.CodeBase(planPath, root, start, p)
	b, berr := plan.CodeBase(planPath, root, verified, p)
	if aerr == nil && berr == nil && a == b {
		return why, nil // the choice changes nothing; the code itself moved
	}
	return "--uncommitted ignore starts the wave from HEAD, but the spec checks ran on the checkout with your uncommitted changes: " + settle, nil
}

// recordInto keeps the integration tree that a wave of the plan was asked for.
func recordInto(planPath, into string) error {
	return Locked(planPath, func() error {
		st, err := Load(planPath)
		if err != nil || st.Into == into {
			return err
		}
		st.Into = into
		return Save(planPath, st)
	})
}

// untrackedNote names the untracked files of the checkout that a failed check of
// p ran without, "" when there are none.
func untrackedNote(planPath, root string, at plan.Start, p *plan.Plan) string {
	if at.Commit != "" {
		return ""
	}
	files, err := isolate.UntrackedWork(root)
	if err != nil {
		return ""
	}
	if files, err = plan.CodeOnly(planPath, root, p, files); err != nil || len(files) == 0 {
		return ""
	}
	return "ran without the files that git does not track (" + startNames(files) + "): git add those that the code needs"
}

// startNames lists the first names and counts the rest.
func startNames(names []string) string {
	shown := strings.Join(names[:min(len(names), startNamesShown)], ", ")
	if extra := len(names) - startNamesShown; extra > 0 {
		shown += fmt.Sprintf(" and %d more", extra)
	}
	return shown
}
