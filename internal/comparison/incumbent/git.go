package incumbent

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Git-on-my-level/hostctl/internal/comparison"
)

// IDGitCountObjectsGarbage is Git's own report of the garbage in one object
// store: `git --git-dir=DIR count-objects -v` with stderr folded into stdout,
// because Git prints one diagnostic per garbage file on stderr and its
// `garbage:` total on stdout. Git is the platform authority for what in its
// object store is garbage; there is no other incumbent to compare against.
const IDGitCountObjectsGarbage = "git_count_objects_garbage"

var gitGarbageDiagnostics = []string{
	"warning: garbage found: ",
	"warning: no corresponding .idx: ",
	"warning: no corresponding .pack: ",
	"warning: no corresponding .idx or .pack: ",
}

// parseGitCountObjectsGarbage fails closed exactly as the hostctl predicate
// does: an unrecognised line, a relative path, garbage in more than one pack
// directory, or a listing that disagrees with Git's own total is an error.
// Git reports no pre-gate population, so matched and eligible are the same
// set; age and open handles are hostctl gates Git does not know about.
func parseGitCountObjectsGarbage(class string, stdout []byte) (comparison.CandidateSet, error) {
	fail := func(format string, args ...any) (comparison.CandidateSet, error) {
		return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: "+format, append([]any{IDGitCountObjectsGarbage}, args...)...)
	}
	if class == "" {
		return fail("a class is required")
	}
	text := strings.TrimSuffix(string(stdout), "\n")
	if strings.TrimSpace(text) == "" {
		return fail("empty output; Git always prints its counts")
	}
	total := -1
	pack := ""
	var paths []string
	for number, line := range strings.Split(text, "\n") {
		where := fmt.Sprintf("line %d", number+1)
		reported := ""
		for _, prefix := range gitGarbageDiagnostics {
			if rest, ok := strings.CutPrefix(line, prefix); ok {
				reported = rest
				break
			}
		}
		if reported != "" {
			if !filepath.IsAbs(reported) || filepath.Clean(reported) != reported {
				return fail("%s: garbage path %q is not absolute and canonical", where, reported)
			}
			if pack == "" {
				pack = filepath.Dir(reported)
			} else if filepath.Dir(reported) != pack {
				return fail("%s: garbage in more than one directory", where)
			}
			paths = append(paths, reported)
			continue
		}
		key, value, ok := strings.Cut(line, ": ")
		if !ok || strings.HasPrefix(line, "warning:") || strings.HasPrefix(line, "error:") || strings.HasPrefix(line, "fatal:") {
			return fail("%s: unrecognised line", where)
		}
		switch key {
		case "count", "size", "in-pack", "packs", "size-pack", "prune-packable", "size-garbage":
		case "garbage":
			n, err := strconv.Atoi(value)
			if err != nil || n < 0 || total >= 0 {
				return fail("%s: unreadable or repeated garbage total %q", where, value)
			}
			total = n
		default:
			return fail("%s: unknown count %q", where, key)
		}
	}
	if total < 0 {
		return fail("no garbage total")
	}
	if len(paths) != total {
		return fail("listed %d garbage files but reported %d", len(paths), total)
	}
	set := comparison.CandidateSet{
		Class: class, MatchedCount: total, EligibleCount: total,
		MatchedPaths:  comparison.PathPopulation{Paths: paths, Complete: true, Basis: "git count-objects garbage diagnostics"},
		EligiblePaths: comparison.PathPopulation{Paths: append([]string(nil), paths...), Complete: true, Basis: "git count-objects garbage diagnostics"},
		Notes:         []string{"Git reports garbage of every name and age; hostctl's class adds name globs, an age floor and the open-handle probe, so Git's set is the upper bound hostctl's eligible set must stay inside."},
	}
	set.Normalize()
	return set, nil
}
