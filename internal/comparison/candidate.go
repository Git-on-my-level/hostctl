// Package comparison records milestone comparison bundles: the evidence
// PLAN.md's acceptance criteria are actually stated in terms of.
//
// It is deliberately not reachable from cmd/hostctl. PLAN.md M1 says "only the
// external harness writes comparison bundles or plan files", and
// TestHostctlBinaryDoesNotLinkTheHarness in this package holds the binary to
// that: the tool that is compared must not be the tool that records the
// comparison.
package comparison

import "sort"

// CandidateSet is one implementation's normalized observation about one storage
// class in one window. Both hostctl and an incumbent reaper reduce to this
// shape, which is what makes the two comparable at all.
//
// The counted fields use -1, not 0, for "this implementation does not report
// it". A missing count that reads as zero is the 2-of-76 failure in miniature:
// nothing found and nothing to find must not look alike.
type CandidateSet struct {
	// Class is the storage class this observation is about.
	Class string `json:"class"`
	// MatchedCount is how many entries matched the class before eligibility
	// gates; -1 when unreported. Entries outside the class's declared scope are
	// not matched entries, even when an incumbent registry happens to see them.
	MatchedCount int `json:"matched_count"`
	// MatchedCountBasis explains any source normalization that changes the raw
	// incumbent tally before it is compared (for example, excluding registry
	// entries explicitly outside the configured root population).
	MatchedCountBasis string `json:"matched_count_basis,omitempty"`
	// EligibleCount is how many survived every gate; -1 when unreported.
	EligibleCount int `json:"eligible_count"`
	// MatchedPaths is the pre-eligibility population. It measures discovery
	// coverage and must never be compared with an eligible mutation population.
	MatchedPaths PathPopulation `json:"matched_paths"`
	// EligiblePaths is the population the implementation would mutate. This is
	// the only population used for target-parity and hostctl-only acceptance.
	EligiblePaths PathPopulation `json:"eligible_paths"`
	// SkipReasons is the implementation's own breakdown of why discovered
	// entries did not become eligible, keyed by its own reason vocabulary.
	SkipReasons map[string]int `json:"skip_reasons,omitempty"`
	// Notes carries anything the parser had to assume or could not observe.
	Notes []string `json:"notes,omitempty"`
}

// PathPopulation is one explicitly named path population. Complete is false
// when the source did not enumerate every member. Truncation states why and
// may describe a source that only prints eligible entries rather than a cap.
type PathPopulation struct {
	Paths      []string `json:"paths"`
	Complete   bool     `json:"complete"`
	Truncation string   `json:"truncation,omitempty"`
	Basis      string   `json:"basis,omitempty"`
}

// Normalize sorts both populations and drops duplicates so two sets are
// comparable independent of producer order.
func (set *CandidateSet) Normalize() {
	normalizePopulation(&set.MatchedPaths)
	normalizePopulation(&set.EligiblePaths)
}

func normalizePopulation(population *PathPopulation) {
	sort.Strings(population.Paths)
	deduped := population.Paths[:0]
	for index, path := range population.Paths {
		if index > 0 && path == population.Paths[index-1] {
			continue
		}
		deduped = append(deduped, path)
	}
	population.Paths = deduped
}
