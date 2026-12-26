package runner

import (
	"flag"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/checks"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/verify"
	"github.com/yacchi/claude-plugins/plugins/orchestra/tools/agentexec/internal/wave/plan"
)

// ownsPath says whether a files_owned entry owns a path, the slow and plain
// way: everything below an entry that ends in "/", else the checks' glob.
func ownsPath(entry, path string) bool {
	entry = strings.TrimPrefix(entry, "./")
	if strings.HasSuffix(entry, "/") {
		return strings.HasPrefix(path, entry)
	}
	return checks.GlobMatch(entry, path)
}

// overlapWrong are overlap rules somebody could have written; the property
// must reject each.
var overlapWrong = map[string]func(a, b []string) bool{
	"equalOnly": func(a, b []string) bool {
		return slices.ContainsFunc(a, func(x string) bool { return slices.Contains(b, x) })
	},
	"literalOnly": func(a, b []string) bool {
		return slices.ContainsFunc(a, func(x string) bool {
			return slices.ContainsFunc(b, func(y string) bool {
				return x == y || strings.HasPrefix(x, y+"/") || strings.HasPrefix(y, x+"/")
			})
		})
	},
	"firstEntryOnly": func(a, b []string) bool { return plan.Overlaps(a[:1], b[:1]) },
}

// drawPath draws a path of one to four parts from few names, so that paths
// share directories often.
func drawPath(t *rapid.T, label string) []string {
	return rapid.SliceOfN(rapid.SampledFrom([]string{"a", "b", "ab", "a.go"}), 1, 4).Draw(t, label)
}

// drawEntry draws a files_owned entry that owns path: the path itself, a
// directory above it in either spelling, or the path with a wildcard in one part.
func drawEntry(t *rapid.T, path []string, label string) string {
	parts := slices.Clone(path)
	at := rapid.IntRange(0, len(parts)-1).Draw(t, label+" at")
	switch rapid.SampledFrom([]string{"path", "tree", "tree", "directory", "star", "prefix", "one"}).Draw(t, label+" form") {
	case "tree":
		parts = append(parts[:at:at], "**")
	case "directory":
		if at > 0 {
			parts = append(parts[:at:at], "")
		}
	case "star":
		parts[at] = "*"
	case "prefix":
		parts[at] = parts[at][:1] + "*"
	case "one":
		parts[at] = "?" + parts[at][1:]
	}
	return rapid.SampledFrom([]string{"", "", "", "./"}).Draw(t, label+" prefix") + strings.Join(parts, "/")
}

// TestOverlapCoversEveryCommonPath: whenever a path belongs to two packages,
// the scheduler treats them as overlapping. The other direction does not hold
// and need not: holding back a package too many is safe.
func TestOverlapCoversEveryCommonPath(t *testing.T) {
	// A failure is reported with its values; rapid's own file would land in the tree.
	if err := flag.Set("rapid.nofailfile", "true"); err != nil {
		t.Fatal(err)
	}
	variant, _ := schedVariant()
	overlaps := plan.Overlaps
	if variant != "reference" {
		if overlaps = overlapWrong[variant]; overlaps == nil {
			t.Fatalf("unknown variant %q", variant)
		}
	}
	classes, cases := map[string]int{}, 0
	var example map[string]any
	prop := func(rt *rapid.T) {
		// Both packages own path through one of their entries, wherever it stands in the list.
		path := drawPath(rt, "path")
		owned := func(label string) (entries []string, mine string) {
			mine = drawEntry(rt, path, label)
			for range rapid.IntRange(0, 2).Draw(rt, label+" others") {
				entries = append(entries, "other-"+label+"/"+strings.Join(drawPath(rt, label+" other"), "/"))
			}
			return slices.Insert(entries, rapid.IntRange(0, len(entries)).Draw(rt, label+" place"), mine), mine
		}
		a, x := owned("a")
		b, y := owned("b")
		file := strings.Join(path, "/")
		if !ownsPath(x, file) || !ownsPath(y, file) {
			rt.Fatalf("the generator is wrong: %q or %q does not own %q", x, y, file)
		}
		cases++
		sx, sy := plan.Stem(x), plan.Stem(y)
		for class, in := range map[string]bool{
			"wildcard":  strings.ContainsAny(x+y, "*?"),
			"directory": strings.HasSuffix(x, "/") || strings.HasSuffix(y, "/"),
			"nested":    sx != sy && sx != "" && sy != "",
			"several":   len(a) > 1 && a[0] != x || len(b) > 1 && b[0] != y,
		} {
			if in {
				classes[class]++
			}
		}
		if !overlaps(a, b) {
			example = map[string]any{"a": a, "b": b, "path": file}
			rt.Fatalf("%q and %q both own %q, but do not overlap", a, b, file)
		}
	}
	rec := verify.Record{Property: "P3", Outcome: "no-counterexample"}
	defer func() {
		rec.Cases, rec.Classes = cases, classes
		if example != nil {
			rec.Outcome, rec.Counterexample = "refuted", example
		}
		schedRecord(t, rec)
	}()
	for range 20 { // 20 x rapid's 100 draws
		rapid.Check(t, prop)
	}
}
