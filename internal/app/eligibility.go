package app

import (
	"sort"
	"strings"

	storageeval "hostctl/internal/storage/eval"
)

type classEligibility struct {
	State           string         `json:"state"`
	Matched         int            `json:"matched"`
	Eligible        int            `json:"eligible"`
	BlockingReasons map[string]int `json:"blocking_reasons"`
}

// Count the full withheld set, never the eight-row diagnostic sample. Stable
// reason codes group path-specific detail without leaking it into metrics.
func eligibilityCounts(reports map[string]storageeval.Report) map[string]classEligibility {
	out := map[string]classEligibility{}
	for name, report := range reports {
		reasons := map[string]int{}
		seen := map[string]bool{}
		for _, c := range report.Withheld {
			if seen[c.Path] {
				continue
			}
			seen[c.Path] = true
			code, _, _ := strings.Cut(c.Reason, ":")
			if code == "" {
				code = "unspecified"
			}
			reasons[code]++
		}
		if missing := report.MatchedCandidates - report.EligibleCandidates - len(seen); missing > 0 {
			reasons["evaluation_not_completed"] += missing
		}
		// Keep the most common reasons with deterministic tie breaking. Preserve
		// the remainder's count explicitly rather than silently dropping it.
		keys := make([]string, 0, len(reasons))
		for key := range reasons {
			keys = append(keys, key)
		}
		sort.Slice(keys, func(i, j int) bool {
			if reasons[keys[i]] == reasons[keys[j]] {
				return keys[i] < keys[j]
			}
			return reasons[keys[i]] > reasons[keys[j]]
		})
		if len(keys) > 20 {
			for _, key := range keys[20:] {
				reasons["other"] += reasons[key]
				delete(reasons, key)
			}
		}
		out[name] = classEligibility{report.State, report.MatchedCandidates, report.EligibleCandidates, reasons}
	}
	return out
}
