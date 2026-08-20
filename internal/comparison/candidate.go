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
	// DiscoveredCount is how many entries the implementation found before
	// applying eligibility gates; -1 when unreported.
	DiscoveredCount int `json:"discovered_count"`
	// EligibleCount is how many survived every gate; -1 when unreported.
	EligibleCount int `json:"eligible_count"`
	// Paths is the enumerated candidate set, sorted, absolute.
	Paths []string `json:"paths"`
	// PathsComplete is false when the source truncated its own enumeration.
	// A truncated list may not be compared as a set; see Truncation.
	PathsComplete bool `json:"paths_complete"`
	// Truncation says why Paths is incomplete, in the source's own terms
	// (a print cap, an action budget, a tick deadline). Empty iff complete.
	Truncation string `json:"truncation,omitempty"`
	// SkipReasons is the implementation's own breakdown of why discovered
	// entries did not become eligible, keyed by its own reason vocabulary.
	SkipReasons map[string]int `json:"skip_reasons,omitempty"`
	// Notes carries anything the parser had to assume or could not observe.
	Notes []string `json:"notes,omitempty"`
}

// Normalize sorts Paths and drops duplicates so two sets are comparable
// independent of the order their producers happened to emit.
func (set *CandidateSet) Normalize() {
	sort.Strings(set.Paths)
	deduped := set.Paths[:0]
	for index, path := range set.Paths {
		if index > 0 && path == set.Paths[index-1] {
			continue
		}
		deduped = append(deduped, path)
	}
	set.Paths = deduped
}
