package app

import (
	"sort"
	"strings"

	storageeval "github.com/Git-on-my-level/hostctl/internal/storage/eval"
	storageplan "github.com/Git-on-my-level/hostctl/internal/storage/plan"
)

type classEligibility struct {
	*storageeval.EvaluationMetrics
	Roots           []storageeval.RootReport `json:"roots,omitempty"`
	State           string                   `json:"state"`
	Matched         int                      `json:"matched"`
	Eligible        int                      `json:"eligible"`
	BlockingReasons map[string]int           `json:"blocking_reasons"`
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
			code, detail, _ := strings.Cut(c.Reason, ":")
			if code == "active_claim" {
				verdict, rest, _ := strings.Cut(detail, ":")
				code = "active_claim_" + verdict
				if verdict == "indeterminate" {
					if cause, _, _ := strings.Cut(rest, ":"); strings.HasPrefix(cause, "active_claim_") {
						code = cause
					}
				}
			}
			if code == "" {
				code = "unspecified"
			}
			reasons[code]++
		}
		if missing := report.MatchedCandidates - report.EligibleCandidates - len(seen); missing > 0 {
			reasons["evaluation_not_completed"] += missing
		}
		limitBlockingReasons(reasons)
		out[name] = classEligibility{EvaluationMetrics: &report.EvaluationMetrics, State: report.State, Matched: report.MatchedCandidates, Eligible: report.EligibleCandidates, BlockingReasons: reasons, Roots: report.Roots}
	}
	return out
}

// Eligible remains the pre-plan gate result. Budget deferrals are reported
// separately from safety refusals and never relabel a passed claim gate.
func addPlanningBlockers(eligibility map[string]classEligibility, artifact storageplan.Artifact) {
	for name, counts := range artifact.ClassCounts {
		item, ok := eligibility[name]
		if !ok {
			continue
		}
		for reason, count := range counts.DeferredReasons {
			item.BlockingReasons[reason] += count
		}
		limitBlockingReasons(item.BlockingReasons)
		eligibility[name] = item
	}
}

func limitBlockingReasons(reasons map[string]int) {
	// Keep the most common reasons with deterministic tie breaking. Preserve
	// the remainder's count explicitly rather than silently dropping it.
	keys := make([]string, 0, len(reasons))
	for key := range reasons {
		if key != "other" {
			keys = append(keys, key)
		}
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
}
