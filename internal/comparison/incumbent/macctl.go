package incumbent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"hostctl/internal/comparison"
)

// macctlPlan is the subset of `macctl cleanup plan --json` this parser reads.
//
// The live document (Host B, 2026-08-20) is a single object whose keys are
// candidate_bytes, candidate_bytes_kind, candidate_count, candidates, classes,
// container, created_at, and deferred_bytes. Candidates are objects with at
// least class, eligibility, path, reason, and root. The document covers every
// class named on argv, so Parse selects by class rather than returning the
// whole list.
//
// Extra members are ignored: macctl's schema is the authority and may grow,
// and refusing a real run because of a field this comparison does not consume
// would make the parser the bottleneck instead of the incumbent.
type macctlPlan struct {
	CandidateBytes     json.Number       `json:"candidate_bytes"`
	CandidateBytesKind string            `json:"candidate_bytes_kind"`
	CandidateCount     int               `json:"candidate_count"`
	Candidates         []macctlCandidate `json:"candidates"`
	Classes            json.RawMessage   `json:"classes"`
	Container          json.RawMessage   `json:"container"`
	CreatedAt          string            `json:"created_at"`
	DeferredBytes      json.Number       `json:"deferred_bytes"`
}

// macctlCandidate is one entry in the plan's candidates array, as observed on
// Host B: age_hours, class, eligibility, handler, identity, path, reason,
// root, size_bytes. deferred is optional; it was not in the truncated live
// sample, but a plan that names a deferred path must not be merged into the
// eligible set or the skip tally becomes unexplainable.
type macctlCandidate struct {
	AgeHours    json.Number     `json:"age_hours"`
	Class       string          `json:"class"`
	Eligibility string          `json:"eligibility"`
	Handler     string          `json:"handler"`
	Identity    json.RawMessage `json:"identity"`
	Path        string          `json:"path"`
	Reason      string          `json:"reason"`
	Root        string          `json:"root"`
	SizeBytes   json.Number     `json:"size_bytes"`
	Deferred    *bool           `json:"deferred"`
}

func parseMacctlCleanupPlan(class string, stdout []byte) (comparison.CandidateSet, error) {
	if strings.TrimSpace(string(stdout)) == "" {
		return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: empty stdout; macctl cleanup plan --json always emits a document, so this is a failed invocation and not an empty result", IDMacctlCleanupPlan)
	}
	if class == "" {
		return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: class is empty; macctl's document covers every requested class and the parser must select one", IDMacctlCleanupPlan)
	}

	decoder := json.NewDecoder(bytes.NewReader(stdout))
	decoder.UseNumber()
	var plan macctlPlan
	if err := decoder.Decode(&plan); err != nil {
		return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: stdout is not a macctl cleanup plan document: %w", IDMacctlCleanupPlan, err)
	}
	if decoder.More() {
		return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: stdout has trailing data after the plan document; a concatenated capture cannot be recorded as one observation", IDMacctlCleanupPlan)
	}
	if plan.Candidates == nil {
		return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: document has no candidates array; an omitted list cannot be told from an empty one", IDMacctlCleanupPlan)
	}
	if plan.CandidateCount != len(plan.Candidates) {
		return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: candidate_count is %d but candidates has %d entries; the document is internally inconsistent and cannot be recorded", IDMacctlCleanupPlan, plan.CandidateCount, len(plan.Candidates))
	}
	if strings.TrimSpace(plan.CandidateBytesKind) == "" {
		return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: candidate_bytes_kind is empty; treating an unlabelled byte total as reclaimable would silently pick a measurement kind", IDMacctlCleanupPlan)
	}

	present, declaredCount, hasDeclaredCount, classSkips, err := macctlClassPresence(plan.Classes, class)
	if err != nil {
		return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: %w", IDMacctlCleanupPlan, err)
	}

	var (
		matchedPaths  = make([]string, 0)
		eligiblePaths = make([]string, 0)
		skips         = map[string]int{}
		arrayCount    int
		seen          bool
		eligible      int
	)
	for index, candidate := range plan.Candidates {
		if candidate.Class == "" {
			return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: candidates[%d] has no class; a document covering several classes cannot be split without one", IDMacctlCleanupPlan, index)
		}
		if candidate.Class != class {
			continue
		}
		seen = true
		arrayCount++
		if candidate.Path == "" {
			return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: candidates[%d] (class %q) has no path, so it cannot be compared as a candidate", IDMacctlCleanupPlan, index, class)
		}
		if !filepath.IsAbs(candidate.Path) {
			return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: candidates[%d] path %q is not absolute", IDMacctlCleanupPlan, index, candidate.Path)
		}
		if candidate.Eligibility == "" {
			return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: candidates[%d] path %q has no eligibility; auto and review are observed values and an omitted one cannot be inferred", IDMacctlCleanupPlan, index, candidate.Path)
		}
		path := filepath.Clean(candidate.Path)
		matchedPaths = append(matchedPaths, path)
		if deferred, skipReason := macctlCandidateSkip(candidate); deferred {
			skips[skipReason]++
			continue
		}
		if candidate.Eligibility == "auto" {
			eligible++
			eligiblePaths = append(eligiblePaths, path)
		}
	}

	if !present && !seen {
		return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: class %q is not in the document's classes and no candidate names it; that is not an empty observation, it is a document that did not look at this class", IDMacctlCleanupPlan, class)
	}

	if hasDeclaredCount && declaredCount != arrayCount {
		return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: classes[%q] declares %d candidates but the array names %d for that class; the document is internally inconsistent and cannot be recorded", IDMacctlCleanupPlan, class, declaredCount, arrayCount)
	}

	if len(classSkips) > 0 {
		if len(skips) > 0 && !skipMapsEqual(skips, classSkips) {
			return comparison.CandidateSet{}, fmt.Errorf("incumbent %s: class %q skip tally %v disagrees with per-candidate deferred reasons %v; the document is internally inconsistent and cannot be recorded", IDMacctlCleanupPlan, class, classSkips, skips)
		}
		if len(skips) == 0 {
			skips = classSkips
		}
	}

	matched := len(matchedPaths)

	var notes []string
	notes = append(notes, fmt.Sprintf("macctl candidate_bytes_kind=%q (document-wide, not a per-class total); CandidateSet has no byte field, so the kind is recorded here rather than treated as reclaimable allocated bytes", plan.CandidateBytesKind))
	if deferred, err := plan.DeferredBytes.Int64(); err == nil && deferred > 0 {
		notes = append(notes, fmt.Sprintf("macctl reports deferred_bytes=%d at document scope; those bytes are a measurement of reclaim that may not land, not a named skip path, unless a candidate itself is marked deferred", deferred))
	}
	if len(skips) == 0 && matched == eligible {
		notes = append(notes, "macctl's plan lists reclaim candidates for the requested classes; it does not publish a wider discovery walk, so MatchedCount equals EligibleCount for this class")
	}

	set := comparison.CandidateSet{
		Class: class, MatchedCount: matched, EligibleCount: eligible,
		MatchedPaths:  comparison.PathPopulation{Paths: matchedPaths, Complete: true},
		EligiblePaths: comparison.PathPopulation{Paths: eligiblePaths, Complete: true},
		SkipReasons:   skips, Notes: notes,
	}
	if len(set.SkipReasons) == 0 {
		set.SkipReasons = nil
	}
	matchedBefore, eligibleBefore := len(set.MatchedPaths.Paths), len(set.EligiblePaths.Paths)
	set.Normalize()
	if dropped := matchedBefore - len(set.MatchedPaths.Paths); dropped > 0 {
		set.Notes = append(set.Notes, fmt.Sprintf("%d duplicate matched path(s) in the candidate list were collapsed", dropped))
	}
	if dropped := eligibleBefore - len(set.EligiblePaths.Paths); dropped > 0 {
		set.Notes = append(set.Notes, fmt.Sprintf("%d duplicate eligible path(s) in the candidate list were collapsed", dropped))
	}
	return set, nil
}

func macctlCandidateSkip(candidate macctlCandidate) (bool, string) {
	if candidate.Deferred != nil && *candidate.Deferred {
		if candidate.Reason != "" {
			return true, candidate.Reason
		}
		return true, "deferred"
	}
	switch candidate.Eligibility {
	case "auto":
		return false, ""
	case "review":
		// Review is matched, not eligible. Paths must still carry the entry so
		// M1 can compare hostctl's matched set against what the incumbent listed
		// for a human. EligibleCount stays 0.
		return false, ""
	default:
		if candidate.Reason != "" {
			return true, candidate.Reason
		}
		return true, candidate.Eligibility
	}
}

func macctlClassPresence(raw json.RawMessage, class string) (present bool, declaredCount int, hasDeclaredCount bool, skips map[string]int, err error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return false, 0, false, nil, nil
	}
	var names []string
	if err := json.Unmarshal(raw, &names); err == nil {
		for _, name := range names {
			if name == class {
				return true, 0, false, nil, nil
			}
		}
		return false, 0, false, nil, nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		return false, 0, false, nil, fmt.Errorf("classes is neither a list of class names nor an object keyed by class: %w", err)
	}
	entry, ok := object[class]
	if !ok {
		return false, 0, false, nil, nil
	}
	count, hasCount, classSkips, err := macctlClassEntry(entry)
	if err != nil {
		return false, 0, false, nil, fmt.Errorf("classes[%q]: %w", class, err)
	}
	return true, count, hasCount, classSkips, nil
}

func macctlClassEntry(raw json.RawMessage) (count int, hasCount bool, skips map[string]int, err error) {
	var number json.Number
	if err := json.Unmarshal(raw, &number); err == nil {
		n, convErr := number.Int64()
		if convErr != nil {
			return 0, false, nil, fmt.Errorf("class count %q is not an integer: %w", number, convErr)
		}
		if n < 0 {
			return 0, false, nil, fmt.Errorf("class count %d is negative", n)
		}
		return int(n), true, nil, nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		return 0, false, nil, fmt.Errorf("class entry is neither a count nor an object: %w", err)
	}
	if field, ok := object["candidate_count"]; ok {
		var n json.Number
		if err := json.Unmarshal(field, &n); err != nil {
			return 0, false, nil, fmt.Errorf("candidate_count is not a number: %w", err)
		}
		value, convErr := n.Int64()
		if convErr != nil {
			return 0, false, nil, fmt.Errorf("candidate_count %q is not an integer: %w", n, convErr)
		}
		if value < 0 {
			return 0, false, nil, fmt.Errorf("candidate_count %d is negative", value)
		}
		count, hasCount = int(value), true
	}
	for _, key := range []string{"skip_reasons", "skipped", "skips"} {
		field, ok := object[key]
		if !ok {
			continue
		}
		parsed, parseErr := macctlSkipMap(field)
		if parseErr != nil {
			return 0, false, nil, fmt.Errorf("%s: %w", key, parseErr)
		}
		skips = parsed
		break
	}
	return count, hasCount, skips, nil
}

func macctlSkipMap(raw json.RawMessage) (map[string]int, error) {
	var object map[string]json.Number
	if err := json.Unmarshal(raw, &object); err != nil {
		return nil, fmt.Errorf("not an object of reason=count: %w", err)
	}
	skips := make(map[string]int, len(object))
	for reason, number := range object {
		count, err := number.Int64()
		if err != nil {
			return nil, fmt.Errorf("reason %q count %q is not an integer: %w", reason, number, err)
		}
		if count < 0 {
			return nil, fmt.Errorf("reason %q count %d is negative", reason, count)
		}
		skips[reason] = int(count)
	}
	return skips, nil
}

func skipMapsEqual(a, b map[string]int) bool {
	if len(a) != len(b) {
		return false
	}
	for reason, count := range a {
		if b[reason] != count {
			return false
		}
	}
	return true
}

func parseMacctlStatusFreeBytes(stdout []byte) (int64, error) {
	decoder := json.NewDecoder(bytes.NewReader(stdout))
	decoder.UseNumber()
	var document struct {
		FreeBytes *json.Number `json:"free_bytes"`
	}
	if err := decoder.Decode(&document); err != nil {
		return 0, fmt.Errorf("incumbent: macctl cleanup status --json could not be read as a free-space document: %w", err)
	}
	if document.FreeBytes == nil {
		return 0, fmt.Errorf("incumbent: macctl cleanup status --json has no free_bytes member, so this is not a free-space reading")
	}
	free, err := document.FreeBytes.Int64()
	if err != nil {
		return 0, fmt.Errorf("incumbent: macctl free_bytes %q is not an integer byte count: %w", document.FreeBytes.String(), err)
	}
	if free < 0 {
		return 0, fmt.Errorf("incumbent: macctl free_bytes is negative (%d)", free)
	}
	return free, nil
}
