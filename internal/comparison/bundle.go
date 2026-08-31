package comparison

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// BundleSchemaVersion and BundleSchemaID identify the normative shape in
// internal/schema/json/comparison-bundle.schema.json. Bundles this package
// emits are validated against it by scripts/check-bundle and by
// TestRecordedBundleValidatesAgainstSchema.
const (
	BundleSchemaVersion = "1.0"
	BundleSchemaID      = "hostctl/comparison-bundle/1.0"
)

// PathValueCap bounds how many paths a single comparison value carries.
//
// A path list is evidence, but an unbounded one turns the bundle into a
// filesystem dump nobody reads. When a value is capped the bundle says so twice:
// in the entry's evidence prose and as a redactions entry with method
// "truncated". Silent capping would be the same failure the path-population
// rule exists to prevent -- an omission that reads as agreement.
const PathValueCap = 50

// MissingPathEvidenceCap bounds how many missing paths the
// incumbent eligible-path coverage evidence names before falling back to a count.
const MissingPathEvidenceCap = 20

// Finding is the per-field finding code from the bundle schema.
type Finding string

const (
	// FindingEqual and FindingWithinTolerance are the only agreeing outcomes.
	FindingEqual           Finding = "equal"
	FindingWithinTolerance Finding = "within_tolerance"
	FindingUnequal         Finding = "unequal"
	// FindingHostctlOnly marks a target hostctl would act on that the
	// incumbent's complete enumeration did not contain. PLAN.md M1: any
	// hostctl-only target blocks acceptance.
	FindingHostctlOnly          Finding = "hostctl_only"
	FindingIncumbentOnly        Finding = "incumbent_only"
	FindingUnavailableHostctl   Finding = "unavailable_hostctl"
	FindingUnavailableIncumbent Finding = "unavailable_incumbent"
	// FindingNotCompared is the honest outcome when neither side can be held
	// to the other -- most often because one of them truncated its own
	// enumeration. It is not a pass.
	FindingNotCompared Finding = "not_compared"
	// FindingIndeterminate is the outcome when the observation itself moved
	// under the harness, so no verdict is available in either direction.
	FindingIndeterminate Finding = "indeterminate"
)

// Interval is the UTC window an observation covers.
type Interval struct {
	StartedAt string `json:"started_at"`
	EndedAt   string `json:"ended_at"`
}

// Stamp formats a time the way the bundle schema requires: RFC 3339, UTC, with
// the trailing Z the schema's pattern asserts. Seconds precision is deliberate;
// nanoseconds would suggest the harness resolves the window more finely than
// process start-up does.
func Stamp(at time.Time) string { return at.UTC().Format(time.RFC3339) }

// HostctlIdentity says which hostctl produced the run. The binary digest is
// required because a version string alone does not identify a build.
type HostctlIdentity struct {
	Version      string `json:"version"`
	BinaryDigest string `json:"binary_digest"`
}

// AdapterIdentity is the storage adapter that answered.
type AdapterIdentity struct {
	ID      string `json:"id"`
	Version string `json:"version"`
}

// ConfigIdentity is the prescription in force during the window.
type ConfigIdentity struct {
	Path          string  `json:"path"`
	Commit        *string `json:"commit"`
	ContentDigest string  `json:"content_digest"`
	State         string  `json:"state"`
}

// Actor is which implementation ran a recorded command.
type Actor string

const (
	ActorHostctl   Actor = "hostctl"
	ActorIncumbent Actor = "incumbent"
)

// Command is one recorded command line the bundle rests on. Raw output is
// digested rather than embedded; the recorder writes the raw bytes to a sidecar
// directory named in the bundle notes so a reviewer can re-derive the digests.
type Command struct {
	Actor        Actor    `json:"actor"`
	Argv         []string `json:"argv"`
	ExitCode     int      `json:"exit_code"`
	StdoutDigest string   `json:"stdout_digest"`
	StderrDigest string   `json:"stderr_digest"`
	Interval     Interval `json:"interval"`
}

// Tolerance is a tolerance fixed BEFORE the run, and its basis.
type Tolerance struct {
	Value          any    `json:"value"`
	Basis          string `json:"basis"`
	FixedBeforeRun bool   `json:"fixed_before_run"`
}

// Field is one compared field. Omission is not agreement: a field that could
// not be compared appears here with a finding code saying why.
type Field struct {
	Field          string     `json:"field"`
	Finding        Finding    `json:"finding"`
	HostctlValue   any        `json:"hostctl_value"`
	IncumbentValue any        `json:"incumbent_value"`
	Tolerance      *Tolerance `json:"tolerance,omitempty"`
	Evidence       string     `json:"evidence"`
}

// Validate enforces the one invariant the schema states twice: within_tolerance
// is only sayable with the tolerance attached, and a tolerance that is not
// marked fixed_before_run is not a tolerance this harness may claim.
//
// It is enforced in code as well as in the schema because a bundle that fails
// schema validation has already cost a window on a real host; this fails at the
// moment the field is built.
func (f Field) Validate() error {
	if strings.TrimSpace(f.Field) == "" {
		return fmt.Errorf("comparison entry has no field name")
	}
	if strings.TrimSpace(f.Evidence) == "" {
		return fmt.Errorf("comparison entry %q has no evidence", f.Field)
	}
	if f.Finding == FindingWithinTolerance && f.Tolerance == nil {
		return fmt.Errorf("comparison entry %q is within_tolerance without a tolerance object", f.Field)
	}
	if f.Tolerance != nil && !f.Tolerance.FixedBeforeRun {
		return fmt.Errorf("comparison entry %q carries a tolerance not marked fixed_before_run", f.Field)
	}
	if f.Tolerance != nil && strings.TrimSpace(f.Tolerance.Basis) == "" {
		return fmt.Errorf("comparison entry %q carries a tolerance with no basis", f.Field)
	}
	return nil
}

// EvidenceItem is one before-or-after host observation.
type EvidenceItem struct {
	Kind        EvidenceKind `json:"kind"`
	Description string       `json:"description"`
	Path        *string      `json:"path"`
	Digest      string       `json:"digest"`
	CapturedAt  string       `json:"captured_at"`
}

// EvidenceWindow brackets the run. Equal before and after digests are what make
// an "unchanged" claim checkable.
type EvidenceWindow struct {
	Before []EvidenceItem `json:"before"`
	After  []EvidenceItem `json:"after"`
}

// RedactionMethod is how something absent from the bundle went absent.
type RedactionMethod string

const (
	RedactionOmitted    RedactionMethod = "omitted"
	RedactionDigestOnly RedactionMethod = "digest_only"
	RedactionMasked     RedactionMethod = "masked"
	RedactionTruncated  RedactionMethod = "truncated"
)

// Redaction is an explicit statement of what this bundle does not contain.
type Redaction struct {
	Field  string          `json:"field"`
	Reason string          `json:"reason"`
	Method RedactionMethod `json:"method"`
}

// Bundle is the recorded evidence a milestone is accepted on.
type Bundle struct {
	SchemaVersion string          `json:"schema_version"`
	Milestone     string          `json:"milestone"`
	HostID        string          `json:"host_id"`
	Interval      Interval        `json:"interval"`
	Hostctl       HostctlIdentity `json:"hostctl"`
	Adapter       AdapterIdentity `json:"adapter"`
	Config        ConfigIdentity  `json:"config"`
	Commands      []Command       `json:"commands"`
	Comparison    []Field         `json:"comparison"`
	Evidence      EvidenceWindow  `json:"evidence"`
	Redactions    []Redaction     `json:"redactions"`
	Complete      bool            `json:"complete"`
	Notes         []string        `json:"notes,omitempty"`
}

// MarshalJSON refuses to serialize a bundle that breaks the within_tolerance
// invariant.
//
// Putting the check here rather than in a Validate a caller may forget makes it
// unreachable to emit an agreeing tolerance finding without stating the
// tolerance: there is no path from a Bundle to bytes that skips it.
func (b Bundle) MarshalJSON() ([]byte, error) {
	for _, field := range b.Comparison {
		if err := field.Validate(); err != nil {
			return nil, err
		}
	}
	type alias Bundle
	return json.Marshal(alias(b))
}

// classFieldOrder is the order comparison entries are emitted in for a class.
// candidate_set_stable comes first because it gates every entry after it: when
// the class moved between plan A and plan B, the remaining entries are all
// indeterminate, and a reader should meet the reason before the consequences.
const (
	fieldCandidateSetStable            = "candidate_set_stable"
	fieldMatchedCount                  = "matched_count"
	fieldMatchedPaths                  = "matched_paths"
	fieldEligibleCount                 = "eligible_count"
	fieldEligiblePaths                 = "eligible_paths"
	fieldIncumbentEligiblePathsCovered = "incumbent_eligible_paths_covered"
	fieldHostctlOnlyEligiblePaths      = "hostctl_only_eligible_paths"
	// freeBytesField is the free_space step's entry name. It is a constant
	// because the recipe loader has to know which names are already taken
	// before it accepts a status field that might collide with one.
	freeBytesField = "free_bytes"
)

// classFieldOrder returns the entries every compared class emits, in order.
func classFieldOrder() []string {
	return []string{
		fieldCandidateSetStable,
		fieldMatchedCount,
		fieldMatchedPaths,
		fieldEligibleCount,
		fieldEligiblePaths,
		fieldIncumbentEligiblePathsCovered,
		fieldHostctlOnlyEligiblePaths,
	}
}

// ClassObservation is everything one class contributed to the window.
//
// HostctlA and HostctlB are the same `storage plan --class` run before and
// after the incumbent's dry run. They are the stability check that replaces a
// whole-host quiescence claim, which is unachievable on a machine whose TMPDIR
// is the class under test.
type ClassObservation struct {
	Class string

	HostctlA          CandidateSet
	HostctlB          CandidateSet
	HostctlAvailable  bool
	HostctlUnavailure string

	Incumbent           CandidateSet
	IncumbentAvailable  bool
	IncumbentUnavailure string
}

// CompareClass reduces one class to its comparison entries and the redactions
// those entries incur.
//
// The returned entries are exhaustive for the class: every field name in
// classFieldOrder appears exactly once, whatever happened. A field that could
// not be compared appears with not_compared, unavailable_*, or indeterminate --
// never absent, because absence would read as agreement.
func CompareClass(observation ClassObservation) ([]Field, []Redaction) {
	class := observation.Class
	name := func(field string) string { return class + "." + field }
	order := classFieldOrder()

	if !observation.HostctlAvailable {
		reason := observation.HostctlUnavailure
		if strings.TrimSpace(reason) == "" {
			reason = "hostctl did not produce a plan for this class"
		}
		fields := make([]Field, 0, len(order))
		for _, field := range order {
			fields = append(fields, Field{
				Field:          name(field),
				Finding:        FindingUnavailableHostctl,
				HostctlValue:   nil,
				IncumbentValue: nil,
				Evidence:       "hostctl produced no comparable observation for this class: " + reason,
			})
		}
		return fields, nil
	}

	hostctl := observation.HostctlA
	hostctl.Normalize()
	after := observation.HostctlB
	after.Normalize()

	if drift := describeDrift(hostctl, after); drift != "" {
		fields := make([]Field, 0, len(order))
		for _, field := range order {
			finding := FindingIndeterminate
			hostctlValue := any(nil)
			incumbentValue := any(nil)
			if field == fieldCandidateSetStable {
				hostctlValue = summarize(hostctl)
				incumbentValue = summarize(after)
			}
			fields = append(fields, Field{
				Field:          name(field),
				Finding:        finding,
				HostctlValue:   hostctlValue,
				IncumbentValue: incumbentValue,
				Evidence: "hostctl's candidate set for this class moved between plan A and plan B, " +
					"so no verdict is available in either direction: " + drift,
			})
		}
		return fields, nil
	}

	stable := Field{
		Field:          name(fieldCandidateSetStable),
		Finding:        FindingEqual,
		HostctlValue:   summarize(hostctl),
		IncumbentValue: summarize(after),
		Evidence: "plan A and plan B, taken before and after the incumbent dry run, produced the same " +
			"normalized candidate set for this class; the incumbent_value here is plan B, not the incumbent reaper",
	}

	if !observation.IncumbentAvailable {
		reason := observation.IncumbentUnavailure
		if strings.TrimSpace(reason) == "" {
			reason = "the incumbent reaper produced no parsable observation"
		}
		fields := []Field{stable}
		for _, field := range order[1:] {
			fields = append(fields, Field{
				Field:          name(field),
				Finding:        FindingUnavailableIncumbent,
				HostctlValue:   hostctlValueFor(field, hostctl),
				IncumbentValue: nil,
				Evidence:       "no incumbent observation to compare against: " + reason,
			})
		}
		return fields, nil
	}

	incumbent := observation.Incumbent
	incumbent.Normalize()

	fields := []Field{stable}
	matchedField, matchedRedactions := compareExactPaths(name(fieldMatchedPaths), "matched discovery", hostctl.MatchedPaths, incumbent.MatchedPaths)
	pathFields, eligibleRedactions := compareEligiblePaths(name, hostctl.EligiblePaths, incumbent.EligiblePaths)
	fields = append(fields,
		compareCount(name(fieldMatchedCount), "matched", hostctl.MatchedCount, incumbent.MatchedCount, hostctl.MatchedCountBasis, incumbent.MatchedCountBasis),
		matchedField,
		compareCount(name(fieldEligibleCount), "eligible", hostctl.EligibleCount, incumbent.EligibleCount, "", ""),
	)
	fields = append(fields, pathFields...)
	return fields, append(matchedRedactions, eligibleRedactions...)
}

// hostctlValueFor keeps an unavailable-incumbent entry honest: hostctl's side
// is still a real observation and is recorded, so the entry says "hostctl saw
// this, the incumbent said nothing" rather than "nothing is known".
func hostctlValueFor(field string, set CandidateSet) any {
	switch field {
	case fieldMatchedCount:
		return countValue(set.MatchedCount)
	case fieldEligibleCount:
		return countValue(set.EligibleCount)
	case fieldMatchedPaths:
		value, _, _ := capPaths(set.MatchedPaths.Paths)
		return value
	case fieldEligiblePaths, fieldHostctlOnlyEligiblePaths:
		value, _, _ := capPaths(set.EligiblePaths.Paths)
		return value
	case fieldIncumbentEligiblePathsCovered:
		return len(set.EligiblePaths.Paths)
	default:
		return nil
	}
}

// countValue renders a count, mapping the -1 sentinel to JSON null so that
// "not reported" and "zero" cannot be read as the same number.
func countValue(count int) any {
	if count < 0 {
		return nil
	}
	return count
}

func compareCount(field, label string, hostctl, incumbent int, hostctlBasis, incumbentBasis string) Field {
	basis := describeBasis(hostctlBasis, incumbentBasis)
	switch {
	case hostctl < 0 && incumbent < 0:
		return Field{
			Field: field, Finding: FindingNotCompared,
			HostctlValue: nil, IncumbentValue: nil,
			Evidence: "neither implementation reports a " + label + " count" + basis,
		}
	case hostctl < 0:
		return Field{
			Field: field, Finding: FindingUnavailableHostctl,
			HostctlValue: nil, IncumbentValue: incumbent,
			Evidence: "hostctl reported no " + label + " count for this class; recorded rather than read as zero" + basis,
		}
	case incumbent < 0:
		return Field{
			Field: field, Finding: FindingUnavailableIncumbent,
			HostctlValue: hostctl, IncumbentValue: nil,
			Evidence: "the incumbent does not report a " + label + " count; omission recorded rather than treated as agreement" + basis,
		}
	case hostctl == incumbent:
		return Field{
			Field: field, Finding: FindingEqual,
			HostctlValue: hostctl, IncumbentValue: incumbent,
			Evidence: fmt.Sprintf("both implementations report %d %s entries", hostctl, label) + basis,
		}
	default:
		return Field{
			Field: field, Finding: FindingUnequal,
			HostctlValue: hostctl, IncumbentValue: incumbent,
			Evidence: fmt.Sprintf("hostctl reports %d %s entries, the incumbent reports %d (difference %d)",
				hostctl, label, incumbent, hostctl-incumbent) + basis,
		}
	}
}

func describeBasis(hostctl, incumbent string) string {
	var parts []string
	if strings.TrimSpace(hostctl) != "" {
		parts = append(parts, "hostctl basis: "+hostctl)
	}
	if strings.TrimSpace(incumbent) != "" {
		parts = append(parts, "incumbent basis: "+incumbent)
	}
	if len(parts) == 0 {
		return ""
	}
	return ". " + strings.Join(parts, "; ")
}

// compareExactPaths compares one explicitly named population. Matched paths
// answer discovery coverage; eligible paths answer mutation-target parity.
// Conflating those populations produced a false 139-path hostctl-only result
// for a run where both implementations had zero eligible targets.
func compareExactPaths(field, label string, hostctl, incumbent PathPopulation) (Field, []Redaction) {
	var redactions []Redaction
	note := func(capped bool, total int) {
		if !capped {
			return
		}
		redactions = append(redactions, Redaction{
			Field:  "comparison[" + field + "]",
			Reason: fmt.Sprintf("path list capped at %d of %d entries to keep the bundle reviewable", PathValueCap, total),
			Method: RedactionTruncated,
		})
	}

	hostctlPaths, hostctlCapped, hostctlNote := capPaths(hostctl.Paths)
	incumbentPaths, incumbentCapped, incumbentNote := capPaths(incumbent.Paths)
	completeness := describePopulationCompleteness(hostctl, incumbent)
	basis := describeBasis(hostctl.Basis, incumbent.Basis)
	var result Field
	switch {
	case !hostctl.Complete || !incumbent.Complete:
		result = Field{
			Field: field, Finding: FindingNotCompared,
			HostctlValue: hostctlPaths, IncumbentValue: incumbentPaths,
			Evidence: label + " set equality is not askable when either enumeration is incomplete. " + completeness +
				". The values recorded here are the partial enumerations as produced, not a compared set" +
				hostctlNote + incumbentNote + basis,
		}
	default:
		missing, extra := setDifference(incumbent.Paths, hostctl.Paths)
		if len(missing) == 0 && len(extra) == 0 {
			result = Field{
				Field: field, Finding: FindingEqual,
				HostctlValue: hostctlPaths, IncumbentValue: incumbentPaths,
				Evidence: fmt.Sprintf("both %s enumerations are complete and name the same %d paths", label, len(hostctl.Paths)) +
					hostctlNote + incumbentNote + basis,
			}
		} else {
			result = Field{
				Field: field, Finding: FindingUnequal,
				HostctlValue: hostctlPaths, IncumbentValue: incumbentPaths,
				Evidence: fmt.Sprintf("both %s enumerations are complete and differ: %d path(s) only the incumbent named, %d only hostctl named. %s%s%s", label,
					len(missing), len(extra), namePaths("incumbent-only", missing), namePaths("hostctl-only", extra), hostctlNote+incumbentNote+basis),
			}
		}
	}
	note(hostctlCapped || incumbentCapped, len(hostctl.Paths)+len(incumbent.Paths))
	return result, redactions
}

// compareEligiblePaths emits exact mutation parity plus the two directional
// acceptance checks. These fields consume only eligible paths.
func compareEligiblePaths(name func(string) string, hostctl, incumbent PathPopulation) ([]Field, []Redaction) {
	exact, redactions := compareExactPaths(name(fieldEligiblePaths), "eligible mutation-target", hostctl, incumbent)
	completeness := describePopulationCompleteness(hostctl, incumbent)

	var coveredField Field
	switch {
	case len(incumbent.Paths) == 0:
		coveredField = Field{
			Field: name(fieldIncumbentEligiblePathsCovered), Finding: FindingNotCompared,
			HostctlValue: len(hostctl.Paths), IncumbentValue: 0,
			Evidence: "the incumbent enumerated no eligible mutation targets, so there is nothing to check hostctl's coverage against. " + completeness,
		}
	default:
		missing, _ := setDifference(incumbent.Paths, hostctl.Paths)
		covered := len(incumbent.Paths) - len(missing)
		if len(missing) > 0 && !hostctl.Complete {
			coveredField = Field{
				Field: name(fieldIncumbentEligiblePathsCovered), Finding: FindingNotCompared,
				HostctlValue: covered, IncumbentValue: len(incumbent.Paths),
				Evidence: fmt.Sprintf("hostctl's incomplete eligible enumeration does not contain %d of the %d incumbent paths, but absence from an incomplete list is not a coverage failure. %s. %s",
					len(missing), len(incumbent.Paths), namePaths("not present in partial hostctl enumeration", missing), completeness),
			}
		} else if len(missing) == 0 {
			coveredField = Field{
				Field: name(fieldIncumbentEligiblePathsCovered), Finding: FindingEqual,
				HostctlValue: covered, IncumbentValue: len(incumbent.Paths),
				Evidence: fmt.Sprintf("every one of the %d eligible paths the incumbent enumerated is present in hostctl's eligible enumeration. %s",
					len(incumbent.Paths), completeness),
			}
		} else {
			coveredField = Field{
				Field: name(fieldIncumbentEligiblePathsCovered), Finding: FindingUnequal,
				HostctlValue: covered, IncumbentValue: len(incumbent.Paths),
				Evidence: fmt.Sprintf("hostctl did not enumerate %d of the %d eligible paths the incumbent named. %s. %s",
					len(missing), len(incumbent.Paths), namePaths("absent from hostctl", missing), completeness),
			}
		}
	}

	var onlyField Field
	switch {
	case !hostctl.Complete || !incumbent.Complete:
		hostctlPaths, hostctlCapped, hostctlNote := capPaths(hostctl.Paths)
		incumbentPaths, incumbentCapped, incumbentNote := capPaths(incumbent.Paths)
		onlyField = Field{
			Field: name(fieldHostctlOnlyEligiblePaths), Finding: FindingNotCompared,
			HostctlValue: hostctlPaths, IncumbentValue: incumbentPaths,
			Evidence: "a hostctl-only eligible path cannot be decided when either implementation's eligible enumeration is incomplete. " + completeness +
				hostctlNote + incumbentNote,
		}
		if hostctlCapped || incumbentCapped {
			redactions = append(redactions, Redaction{Field: "comparison[" + name(fieldHostctlOnlyEligiblePaths) + "]", Reason: fmt.Sprintf("path list capped at %d of %d entries to keep the bundle reviewable", PathValueCap, len(hostctl.Paths)+len(incumbent.Paths)), Method: RedactionTruncated})
		}
	default:
		_, extra := setDifference(incumbent.Paths, hostctl.Paths)
		extraValue, extraCapped, extraNote := capPaths(extra)
		if len(extra) == 0 {
			onlyField = Field{
				Field: name(fieldHostctlOnlyEligiblePaths), Finding: FindingEqual,
				HostctlValue: []string{}, IncumbentValue: []string{},
				Evidence: fmt.Sprintf("hostctl named no eligible mutation target outside the incumbent's complete enumeration of %d eligible paths", len(incumbent.Paths)),
			}
		} else {
			onlyField = Field{
				Field: name(fieldHostctlOnlyEligiblePaths), Finding: FindingHostctlOnly,
				HostctlValue: extraValue, IncumbentValue: []string{},
				Evidence: fmt.Sprintf("hostctl named %d eligible mutation target(s) absent from the incumbent's complete eligible enumeration of %d; PLAN.md M1 makes any hostctl-only target blocking. %s%s",
					len(extra), len(incumbent.Paths), namePaths("hostctl-only", extra), extraNote),
			}
			if extraCapped {
				redactions = append(redactions, Redaction{Field: "comparison[" + name(fieldHostctlOnlyEligiblePaths) + "]", Reason: fmt.Sprintf("path list capped at %d of %d entries to keep the bundle reviewable", PathValueCap, len(extra)), Method: RedactionTruncated})
			}
		}
	}

	return []Field{exact, coveredField, onlyField}, redactions
}

// describeCompleteness names both sides' caps concretely. It is required prose
// for every not_compared path entry: "could not compare" without saying what
// stopped each side is the same omission the rule exists to forbid.
func describePopulationCompleteness(hostctl, incumbent PathPopulation) string {
	describe := func(who string, population PathPopulation) string {
		if population.Complete {
			return fmt.Sprintf("%s enumeration complete (%d paths)", who, len(population.Paths))
		}
		reason := population.Truncation
		if strings.TrimSpace(reason) == "" {
			reason = "truncated for an unstated reason"
		}
		return fmt.Sprintf("%s incomplete: %s (%d paths enumerated)", who, reason, len(population.Paths))
	}
	return describe("hostctl", hostctl) + "; " + describe("incumbent", incumbent)
}

// namePaths renders up to MissingPathEvidenceCap paths plus a count of the
// rest, so evidence stays actionable without becoming a dump.
func namePaths(label string, paths []string) string {
	if len(paths) == 0 {
		return ""
	}
	shown := paths
	suffix := ""
	if len(shown) > MissingPathEvidenceCap {
		shown = shown[:MissingPathEvidenceCap]
		suffix = fmt.Sprintf(" and %d more", len(paths)-MissingPathEvidenceCap)
	}
	return fmt.Sprintf("%s: %s%s", label, strings.Join(shown, ", "), suffix)
}

// capPaths returns the value to record, whether it was capped, and the prose
// note to append to the entry's evidence.
func capPaths(paths []string) (any, bool, string) {
	if paths == nil {
		paths = []string{}
	}
	if len(paths) <= PathValueCap {
		return paths, false, ""
	}
	return paths[:PathValueCap], true, fmt.Sprintf(" (value capped: %d of %d paths recorded)", PathValueCap, len(paths))
}

// setDifference returns the members of left absent from right, and the members
// of right absent from left. Both inputs must be sorted and deduplicated, which
// CandidateSet.Normalize guarantees.
func setDifference(left, right []string) (leftOnly, rightOnly []string) {
	inRight := make(map[string]bool, len(right))
	for _, path := range right {
		inRight[path] = true
	}
	inLeft := make(map[string]bool, len(left))
	for _, path := range left {
		inLeft[path] = true
		if !inRight[path] {
			leftOnly = append(leftOnly, path)
		}
	}
	for _, path := range right {
		if !inLeft[path] {
			rightOnly = append(rightOnly, path)
		}
	}
	sort.Strings(leftOnly)
	sort.Strings(rightOnly)
	return leftOnly, rightOnly
}

// summarize renders a candidate set as the compact object recorded for the
// stability entry: the values actually compared, never prose.
func summarize(set CandidateSet) map[string]any {
	return map[string]any{
		"matched_count":           countValue(set.MatchedCount),
		"eligible_count":          countValue(set.EligibleCount),
		"matched_path_count":      len(set.MatchedPaths.Paths),
		"matched_paths_complete":  set.MatchedPaths.Complete,
		"eligible_path_count":     len(set.EligiblePaths.Paths),
		"eligible_paths_complete": set.EligiblePaths.Complete,
	}
}

// describeDrift returns "" when plan A and plan B agree, and otherwise names
// what moved. Naming it is the point: an indeterminate finding whose evidence
// says only "unstable" cannot be acted on.
func describeDrift(a, b CandidateSet) string {
	var parts []string
	if a.MatchedCount != b.MatchedCount {
		parts = append(parts, fmt.Sprintf("matched_count %d -> %d", a.MatchedCount, b.MatchedCount))
	}
	if a.EligibleCount != b.EligibleCount {
		parts = append(parts, fmt.Sprintf("eligible_count %d -> %d", a.EligibleCount, b.EligibleCount))
	}
	if a.MatchedPaths.Complete != b.MatchedPaths.Complete {
		parts = append(parts, fmt.Sprintf("matched_paths.complete %t -> %t", a.MatchedPaths.Complete, b.MatchedPaths.Complete))
	}
	if a.EligiblePaths.Complete != b.EligiblePaths.Complete {
		parts = append(parts, fmt.Sprintf("eligible_paths.complete %t -> %t", a.EligiblePaths.Complete, b.EligiblePaths.Complete))
	}
	goneA, newB := setDifference(a.MatchedPaths.Paths, b.MatchedPaths.Paths)
	if len(goneA) != 0 {
		parts = append(parts, namePaths("matched in observation A only", goneA))
	}
	if len(newB) != 0 {
		parts = append(parts, namePaths("matched in observation B only", newB))
	}
	goneEligibleA, newEligibleB := setDifference(a.EligiblePaths.Paths, b.EligiblePaths.Paths)
	if len(goneEligibleA) != 0 {
		parts = append(parts, namePaths("eligible in observation A only", goneEligibleA))
	}
	if len(newEligibleB) != 0 {
		parts = append(parts, namePaths("eligible in observation B only", newEligibleB))
	}
	return strings.Join(parts, "; ")
}

// CompareFreeBytes compares hostctl's inventory capacity against the
// incumbent's own free-space reporter.
//
// tolerance is the recipe's, fixed before the run; it is only attached to the
// emitted entry when the finding is within_tolerance, because a tolerance
// stated next to an exact match invites reading the match as approximate.
func CompareFreeBytes(hostctl, incumbent int64, incumbentAvailable bool, toleranceBytes int64, toleranceBasis, unavailableReason string) Field {
	const field = freeBytesField
	if !incumbentAvailable || incumbent < 0 {
		reason := unavailableReason
		if strings.TrimSpace(reason) == "" {
			reason = "the incumbent free-space reporter returned no usable value"
		}
		return Field{
			Field: field, Finding: FindingUnavailableIncumbent,
			HostctlValue: hostctl, IncumbentValue: nil,
			Evidence: "no incumbent free-bytes reading to compare against: " + reason,
		}
	}
	difference := hostctl - incumbent
	if difference < 0 {
		difference = -difference
	}
	switch {
	case difference == 0:
		return Field{
			Field: field, Finding: FindingEqual,
			HostctlValue: hostctl, IncumbentValue: incumbent,
			Evidence: "both implementations read the same free-byte count",
		}
	case difference <= toleranceBytes:
		return Field{
			Field: field, Finding: FindingWithinTolerance,
			HostctlValue: hostctl, IncumbentValue: incumbent,
			Tolerance: &Tolerance{
				Value:          toleranceBytes,
				Basis:          toleranceBasis,
				FixedBeforeRun: true,
			},
			Evidence: fmt.Sprintf("readings differ by %d bytes, at or under the %d-byte tolerance fixed in the recipe before the run",
				difference, toleranceBytes),
		}
	default:
		return Field{
			Field: field, Finding: FindingUnequal,
			HostctlValue: hostctl, IncumbentValue: incumbent,
			Evidence: fmt.Sprintf("readings differ by %d bytes, beyond the %d-byte tolerance fixed in the recipe before the run",
				difference, toleranceBytes),
		}
	}
}

// CompareStatusField reduces one declared status field to its comparison entry.
//
// It is a pure function of the recipe's declaration and the two decoded
// documents, so the whole status comparison is testable without running
// anything -- which matters more here than for the class comparison, because the
// incumbent whose status this is held against takes long enough that no test
// could afford to run it.
//
// The entry is always emitted, whatever happened. A pointer that did not
// resolve produces an unavailable_* finding naming that pointer; a value of the
// wrong type for the declared kind produces indeterminate saying so. Nothing is
// coerced: a string where a number was declared is a disagreement about what the
// other tool reports, and silently parsing it would hide exactly that.
func CompareStatusField(spec StatusField, hostctlDocument, incumbentDocument any) Field {
	hostctlValue, hostctlPresent, hostctlErr := ReadPointer(hostctlDocument, spec.HostctlPointer)
	incumbentValue, incumbentPresent, incumbentErr := ReadPointer(incumbentDocument, spec.IncumbentPointer)

	// A pointer that cannot be resolved at all is reported the same way as one
	// that resolved to nothing -- the side has no value -- but the error text is
	// carried into the evidence, because "hostctl reports no such member" and
	// "the recipe pointed into a scalar" are different bugs.
	hostctlDetail := describePointer("hostctl", spec.HostctlPointer, hostctlPresent, hostctlErr)
	incumbentDetail := describePointer("the incumbent", spec.IncumbentPointer, incumbentPresent, incumbentErr)
	hostctlOK := hostctlPresent && hostctlErr == nil
	incumbentOK := incumbentPresent && incumbentErr == nil

	switch {
	case !hostctlOK && !incumbentOK:
		return Field{
			Field: spec.Field, Finding: FindingNotCompared,
			HostctlValue: nil, IncumbentValue: nil,
			Evidence: "neither side produced a value for this field: " + hostctlDetail + "; " + incumbentDetail,
		}
	case !hostctlOK:
		return Field{
			Field: spec.Field, Finding: FindingUnavailableHostctl,
			HostctlValue: nil, IncumbentValue: incumbentValue,
			Evidence: "no hostctl value to compare: " + hostctlDetail +
				". The incumbent's reading is recorded so the omission is visible rather than read as agreement",
		}
	case !incumbentOK:
		return Field{
			Field: spec.Field, Finding: FindingUnavailableIncumbent,
			HostctlValue: hostctlValue, IncumbentValue: nil,
			Evidence: "no incumbent value to compare against: " + incumbentDetail +
				". hostctl's reading is recorded so the omission is visible rather than read as agreement",
		}
	}

	switch spec.Kind {
	case StatusExact:
		return compareExact(spec, hostctlValue, incumbentValue)
	case StatusNumeric:
		return compareNumeric(spec, hostctlValue, incumbentValue)
	case StatusCount:
		return compareMemberCount(spec, hostctlValue, incumbentValue)
	default:
		// Unreachable through LoadRecipe, which rejects unknown kinds before
		// anything runs. Recorded rather than panicked so a caller that built a
		// StatusField by hand gets a bundle entry rather than a crashed run.
		return Field{
			Field: spec.Field, Finding: FindingIndeterminate,
			HostctlValue: hostctlValue, IncumbentValue: incumbentValue,
			Evidence: fmt.Sprintf("kind %q is not a comparison this harness knows how to make", spec.Kind),
		}
	}
}

// StatusFieldsUnavailable emits the whole status comparison as unavailable on
// one side, for the case where the side's output could not be obtained or
// decoded at all.
//
// The entries are emitted rather than omitted for the reason the schema states
// once and this package repeats: omission is not agreement. A run whose
// incumbent printed unparsable bytes must show every field it meant to compare.
func StatusFieldsUnavailable(fields []StatusField, finding Finding, reason string) []Field {
	entries := make([]Field, 0, len(fields))
	for _, spec := range fields {
		side := "hostctl"
		pointer := spec.HostctlPointer
		if finding == FindingUnavailableIncumbent {
			side = "the incumbent"
			pointer = spec.IncumbentPointer
		}
		entries = append(entries, Field{
			Field: spec.Field, Finding: finding,
			HostctlValue: nil, IncumbentValue: nil,
			Evidence: fmt.Sprintf("%s produced no document to read %s from: %s", side, pointer, reason),
		})
	}
	return entries
}

// describePointer renders one side's pointer outcome for evidence prose. Every
// unavailable finding names the pointer that did not resolve, so the reader is
// never told only that something was missing.
func describePointer(who, pointer string, present bool, err error) string {
	switch {
	case err != nil:
		return fmt.Sprintf("%s pointer %s could not be resolved: %v", who, pointer, err)
	case !present:
		return fmt.Sprintf("%s reports no member at %s", who, pointer)
	default:
		return fmt.Sprintf("%s reports a value at %s", who, pointer)
	}
}

func compareExact(spec StatusField, hostctlValue, incumbentValue any) Field {
	equal, err := jsonEqual(hostctlValue, incumbentValue)
	if err != nil {
		return Field{
			Field: spec.Field, Finding: FindingIndeterminate,
			HostctlValue: hostctlValue, IncumbentValue: incumbentValue,
			Evidence: fmt.Sprintf("the two values could not be compared as JSON: %v", err),
		}
	}
	if equal {
		return Field{
			Field: spec.Field, Finding: FindingEqual,
			HostctlValue: hostctlValue, IncumbentValue: incumbentValue,
			Evidence: fmt.Sprintf("hostctl's %s and the incumbent's %s decode to the same JSON value",
				spec.HostctlPointer, spec.IncumbentPointer),
		}
	}
	return Field{
		Field: spec.Field, Finding: FindingUnequal,
		HostctlValue: hostctlValue, IncumbentValue: incumbentValue,
		Evidence: fmt.Sprintf("hostctl's %s and the incumbent's %s decode to different JSON values",
			spec.HostctlPointer, spec.IncumbentPointer),
	}
}

func compareNumeric(spec StatusField, hostctlValue, incumbentValue any) Field {
	hostctlNumber, hostctlOK := asNumber(hostctlValue)
	incumbentNumber, incumbentOK := asNumber(incumbentValue)
	if !hostctlOK || !incumbentOK {
		var parts []string
		if !hostctlOK {
			parts = append(parts, fmt.Sprintf("hostctl's %s is a %s", spec.HostctlPointer, jsonTypeName(hostctlValue)))
		}
		if !incumbentOK {
			parts = append(parts, fmt.Sprintf("the incumbent's %s is a %s", spec.IncumbentPointer, jsonTypeName(incumbentValue)))
		}
		return Field{
			Field: spec.Field, Finding: FindingIndeterminate,
			HostctlValue: hostctlValue, IncumbentValue: incumbentValue,
			Evidence: "this field is declared numeric but " + strings.Join(parts, " and ") +
				"; the value is recorded as it was reported rather than coerced into a number",
		}
	}

	scale := spec.ScaleValue()
	scaled := incumbentNumber * scale
	recordedIncumbent := incumbentValue
	scaleNote := ""
	if spec.IncumbentScale != nil {
		// The recorded incumbent_value is the SCALED reading, because that is
		// the number this entry's finding is about. The raw reading and the
		// factor are named in the evidence so the conversion stays checkable
		// against the incumbent's own stdout in the sidecar.
		recordedIncumbent = json.Number(formatNumber(scaled))
		scaleNote = fmt.Sprintf(" The incumbent reported %s at %s and it is recorded here multiplied by %s: %s. Scale basis: %s.",
			formatNumber(incumbentNumber), spec.IncumbentPointer, spec.IncumbentScale.String(),
			formatNumber(scaled), spec.IncumbentScaleBasis)
	}

	difference := hostctlNumber - scaled
	if difference < 0 {
		difference = -difference
	}
	tolerance := spec.ToleranceValue()
	switch {
	case difference == 0:
		return Field{
			Field: spec.Field, Finding: FindingEqual,
			HostctlValue: hostctlValue, IncumbentValue: recordedIncumbent,
			Evidence: fmt.Sprintf("both implementations report %s.", formatNumber(hostctlNumber)) + scaleNote,
		}
	case difference <= tolerance:
		return Field{
			Field: spec.Field, Finding: FindingWithinTolerance,
			HostctlValue: hostctlValue, IncumbentValue: recordedIncumbent,
			Tolerance: &Tolerance{
				Value:          *spec.Tolerance,
				Basis:          spec.ToleranceBasis,
				FixedBeforeRun: true,
			},
			Evidence: fmt.Sprintf("the readings differ by %s, at or under the %s tolerance fixed in the recipe before the run.",
				formatNumber(difference), spec.Tolerance.String()) + scaleNote,
		}
	default:
		return Field{
			Field: spec.Field, Finding: FindingUnequal,
			HostctlValue: hostctlValue, IncumbentValue: recordedIncumbent,
			Evidence: fmt.Sprintf("the readings differ by %s, beyond the %s tolerance fixed in the recipe before the run.",
				formatNumber(difference), formatNumber(tolerance)) + scaleNote,
		}
	}
}

// compareMemberCount compares how many members each side reports.
//
// It records both collections in full alongside the counts. That is the honest
// form of this comparison: the two tools name the same volumes in different
// vocabularies -- hostctl by device identifier, the incumbent by volume name --
// so their membership is comparable as a size and not as a set, and a reader has
// to be able to see what was left uncompared.
func compareMemberCount(spec StatusField, hostctlValue, incumbentValue any) Field {
	hostctlMembers, hostctlOK := members(hostctlValue)
	incumbentMembers, incumbentOK := members(incumbentValue)
	if !hostctlOK || !incumbentOK {
		var parts []string
		if !hostctlOK {
			parts = append(parts, fmt.Sprintf("hostctl's %s is a %s", spec.HostctlPointer, jsonTypeName(hostctlValue)))
		}
		if !incumbentOK {
			parts = append(parts, fmt.Sprintf("the incumbent's %s is a %s", spec.IncumbentPointer, jsonTypeName(incumbentValue)))
		}
		return Field{
			Field: spec.Field, Finding: FindingIndeterminate,
			HostctlValue: hostctlValue, IncumbentValue: incumbentValue,
			Evidence: "this field is declared a member count but " + strings.Join(parts, " and ") +
				"; only an array or an object has members to count",
		}
	}
	const vocabularies = " The two collections are recorded in full next to the counts because they are " +
		"not comparable as sets: the two implementations name these members in different vocabularies, so only " +
		"how many there are was compared, not which."
	hostctlRecorded := map[string]any{"count": len(hostctlMembers), "members": hostctlMembers}
	incumbentRecorded := map[string]any{"count": len(incumbentMembers), "members": incumbentMembers}
	if len(hostctlMembers) == len(incumbentMembers) {
		return Field{
			Field: spec.Field, Finding: FindingEqual,
			HostctlValue: hostctlRecorded, IncumbentValue: incumbentRecorded,
			Evidence: fmt.Sprintf("both implementations report %d member(s).", len(hostctlMembers)) + vocabularies,
		}
	}
	return Field{
		Field: spec.Field, Finding: FindingUnequal,
		HostctlValue: hostctlRecorded, IncumbentValue: incumbentRecorded,
		Evidence: fmt.Sprintf("hostctl reports %d member(s) at %s, the incumbent %d at %s.",
			len(hostctlMembers), spec.HostctlPointer, len(incumbentMembers), spec.IncumbentPointer) + vocabularies,
	}
}

// members renders an array's elements or an object's keys as a sorted list of
// strings. Sorting is what makes the recorded collection readable next to the
// other side's; rendering non-string elements as compact JSON keeps a collection
// of objects from becoming a Go-formatted blob nobody can diff.
func members(value any) ([]string, bool) {
	switch container := value.(type) {
	case []any:
		rendered := make([]string, 0, len(container))
		for _, element := range container {
			rendered = append(rendered, renderMember(element))
		}
		sort.Strings(rendered)
		return rendered, true
	case map[string]any:
		keys := make([]string, 0, len(container))
		for key := range container {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		return keys, true
	default:
		return nil, false
	}
}

func renderMember(value any) string {
	if text, isString := value.(string); isString {
		return text
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprintf("%v", value)
	}
	return string(encoded)
}

// jsonEqual reports whether two decoded values are the same JSON value. Both
// sides are re-encoded rather than compared with reflect.DeepEqual so that the
// same number reaching the two sides as json.Number and as float64 -- which
// depends on how each document happened to be decoded, not on what either tool
// reported -- is not read as a disagreement.
func jsonEqual(left, right any) (bool, error) {
	leftBytes, err := json.Marshal(normalizeNumbers(left))
	if err != nil {
		return false, err
	}
	rightBytes, err := json.Marshal(normalizeNumbers(right))
	if err != nil {
		return false, err
	}
	return bytes.Equal(leftBytes, rightBytes), nil
}

// normalizeNumbers rewrites every number in a decoded document to its float64
// form, so 500 and 500.0 and json.Number("500") are one value.
func normalizeNumbers(value any) any {
	switch typed := value.(type) {
	case []any:
		out := make([]any, 0, len(typed))
		for _, element := range typed {
			out = append(out, normalizeNumbers(element))
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, element := range typed {
			out[key] = normalizeNumbers(element)
		}
		return out
	default:
		if number, ok := asNumber(value); ok {
			return number
		}
		return value
	}
}

// asNumber accepts the shapes a JSON number arrives in: json.Number when the
// document was decoded with UseNumber, float64 when it was not, and the Go
// integer types a hand-built document may carry. A string is NOT a number here,
// however numeric it looks.
func asNumber(value any) (float64, bool) {
	switch typed := value.(type) {
	case json.Number:
		number, err := typed.Float64()
		if err != nil {
			return 0, false
		}
		return number, true
	case float64:
		return typed, true
	case float32:
		return float64(typed), true
	case int:
		return float64(typed), true
	case int64:
		return float64(typed), true
	default:
		return 0, false
	}
}

// formatNumber renders a float without an exponent, so byte counts in evidence
// read as byte counts.
func formatNumber(value float64) string {
	return strconv.FormatFloat(value, 'f', -1, 64)
}
