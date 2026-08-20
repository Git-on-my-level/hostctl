package comparison

import (
	"encoding/json"
	"fmt"
	"sort"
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
// "truncated". Silent capping would be the same failure the candidate_paths
// rule exists to prevent -- an omission that reads as agreement.
const PathValueCap = 50

// MissingPathEvidenceCap bounds how many missing paths the
// incumbent_paths_covered evidence names before falling back to a count.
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
	fieldCandidateSetStable    = "candidate_set_stable"
	fieldDiscoveredCount       = "discovered_count"
	fieldEligibleCount         = "eligible_count"
	fieldCandidatePaths        = "candidate_paths"
	fieldIncumbentPathsCovered = "incumbent_paths_covered"
	fieldHostctlOnlyPaths      = "hostctl_only_paths"
)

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
	order := []string{
		fieldCandidateSetStable,
		fieldDiscoveredCount,
		fieldEligibleCount,
		fieldCandidatePaths,
		fieldIncumbentPathsCovered,
		fieldHostctlOnlyPaths,
	}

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
	fields = append(fields,
		compareCount(name(fieldDiscoveredCount), "discovered", hostctl.DiscoveredCount, incumbent.DiscoveredCount),
		compareCount(name(fieldEligibleCount), "eligible", hostctl.EligibleCount, incumbent.EligibleCount),
	)

	pathFields, redactions := comparePaths(name, hostctl, incumbent)
	fields = append(fields, pathFields...)
	return fields, redactions
}

// hostctlValueFor keeps an unavailable-incumbent entry honest: hostctl's side
// is still a real observation and is recorded, so the entry says "hostctl saw
// this, the incumbent said nothing" rather than "nothing is known".
func hostctlValueFor(field string, set CandidateSet) any {
	switch field {
	case fieldDiscoveredCount:
		return countValue(set.DiscoveredCount)
	case fieldEligibleCount:
		return countValue(set.EligibleCount)
	case fieldCandidatePaths, fieldHostctlOnlyPaths:
		value, _, _ := capPaths(set.Paths)
		return value
	case fieldIncumbentPathsCovered:
		return len(set.Paths)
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

func compareCount(field, label string, hostctl, incumbent int) Field {
	switch {
	case hostctl < 0 && incumbent < 0:
		return Field{
			Field: field, Finding: FindingNotCompared,
			HostctlValue: nil, IncumbentValue: nil,
			Evidence: "neither implementation reports a " + label + " count",
		}
	case hostctl < 0:
		return Field{
			Field: field, Finding: FindingUnavailableHostctl,
			HostctlValue: nil, IncumbentValue: incumbent,
			Evidence: "hostctl reported no " + label + " count for this class; recorded rather than read as zero",
		}
	case incumbent < 0:
		return Field{
			Field: field, Finding: FindingUnavailableIncumbent,
			HostctlValue: hostctl, IncumbentValue: nil,
			Evidence: "the incumbent does not report a " + label + " count; omission recorded rather than treated as agreement",
		}
	case hostctl == incumbent:
		return Field{
			Field: field, Finding: FindingEqual,
			HostctlValue: hostctl, IncumbentValue: incumbent,
			Evidence: fmt.Sprintf("both implementations report %d %s entries", hostctl, label),
		}
	default:
		return Field{
			Field: field, Finding: FindingUnequal,
			HostctlValue: hostctl, IncumbentValue: incumbent,
			Evidence: fmt.Sprintf("hostctl reports %d %s entries, the incumbent reports %d (difference %d)",
				hostctl, label, incumbent, hostctl-incumbent),
		}
	}
}

// comparePaths emits the three path entries. They are separate fields because
// they answer three different questions and a truncated enumeration answers
// them differently:
//
//   - candidate_paths is set equality and is only askable when BOTH sides
//     enumerated completely;
//   - incumbent_paths_covered is directional and survives truncation, because
//     "everything the incumbent did name, hostctl also named" is checkable
//     against a partial list;
//   - hostctl_only_paths needs a COMPLETE incumbent list, because a path
//     missing from a truncated one is missing for an uninteresting reason.
func comparePaths(name func(string) string, hostctl, incumbent CandidateSet) ([]Field, []Redaction) {
	var redactions []Redaction
	note := func(field string, capped bool, shown, total int) {
		if !capped {
			return
		}
		redactions = append(redactions, Redaction{
			Field:  "comparison[" + field + "]",
			Reason: fmt.Sprintf("path list capped at %d of %d entries to keep the bundle reviewable", shown, total),
			Method: RedactionTruncated,
		})
	}

	hostctlPaths, hostctlCapped, hostctlNote := capPaths(hostctl.Paths)
	incumbentPaths, incumbentCapped, incumbentNote := capPaths(incumbent.Paths)

	completeness := describeCompleteness(hostctl, incumbent)

	var setField Field
	switch {
	case !hostctl.PathsComplete || !incumbent.PathsComplete:
		setField = Field{
			Field: name(fieldCandidatePaths), Finding: FindingNotCompared,
			HostctlValue: hostctlPaths, IncumbentValue: incumbentPaths,
			Evidence: "set equality is not askable when either enumeration is incomplete. " + completeness +
				". The values recorded here are the partial enumerations as produced, not a compared set" +
				hostctlNote + incumbentNote,
		}
	default:
		missing, extra := setDifference(incumbent.Paths, hostctl.Paths)
		if len(missing) == 0 && len(extra) == 0 {
			setField = Field{
				Field: name(fieldCandidatePaths), Finding: FindingEqual,
				HostctlValue: hostctlPaths, IncumbentValue: incumbentPaths,
				Evidence: fmt.Sprintf("both enumerations are complete and name the same %d paths", len(hostctl.Paths)) +
					hostctlNote + incumbentNote,
			}
		} else {
			setField = Field{
				Field: name(fieldCandidatePaths), Finding: FindingUnequal,
				HostctlValue: hostctlPaths, IncumbentValue: incumbentPaths,
				Evidence: fmt.Sprintf("both enumerations are complete and differ: %d path(s) only the incumbent named, %d only hostctl named. %s%s%s",
					len(missing), len(extra), namePaths("incumbent-only", missing), namePaths("hostctl-only", extra), hostctlNote+incumbentNote),
			}
		}
	}
	note(name(fieldCandidatePaths), hostctlCapped || incumbentCapped, PathValueCap, len(hostctl.Paths)+len(incumbent.Paths))

	var coveredField Field
	switch {
	case len(incumbent.Paths) == 0:
		coveredField = Field{
			Field: name(fieldIncumbentPathsCovered), Finding: FindingNotCompared,
			HostctlValue: len(hostctl.Paths), IncumbentValue: 0,
			Evidence: "the incumbent enumerated no paths, so there is nothing to check hostctl's coverage against. " + completeness,
		}
	default:
		missing, _ := setDifference(incumbent.Paths, hostctl.Paths)
		covered := len(incumbent.Paths) - len(missing)
		if len(missing) == 0 {
			coveredField = Field{
				Field: name(fieldIncumbentPathsCovered), Finding: FindingEqual,
				HostctlValue: covered, IncumbentValue: len(incumbent.Paths),
				Evidence: fmt.Sprintf("every one of the %d paths the incumbent enumerated is present in hostctl's enumeration. %s",
					len(incumbent.Paths), completeness),
			}
		} else {
			coveredField = Field{
				Field: name(fieldIncumbentPathsCovered), Finding: FindingUnequal,
				HostctlValue: covered, IncumbentValue: len(incumbent.Paths),
				Evidence: fmt.Sprintf("hostctl did not enumerate %d of the %d paths the incumbent named. %s. %s",
					len(missing), len(incumbent.Paths), namePaths("absent from hostctl", missing), completeness),
			}
		}
	}

	var onlyField Field
	switch {
	case !incumbent.PathsComplete:
		onlyField = Field{
			Field: name(fieldHostctlOnlyPaths), Finding: FindingNotCompared,
			HostctlValue: hostctlPaths, IncumbentValue: incumbentPaths,
			Evidence: "a hostctl-only path cannot be distinguished from a path the incumbent stopped printing. " + completeness +
				hostctlNote + incumbentNote,
		}
		note(name(fieldHostctlOnlyPaths), hostctlCapped || incumbentCapped, PathValueCap, len(hostctl.Paths)+len(incumbent.Paths))
	default:
		_, extra := setDifference(incumbent.Paths, hostctl.Paths)
		extraValue, extraCapped, extraNote := capPaths(extra)
		if len(extra) == 0 {
			onlyField = Field{
				Field: name(fieldHostctlOnlyPaths), Finding: FindingEqual,
				HostctlValue: []string{}, IncumbentValue: []string{},
				Evidence: fmt.Sprintf("hostctl named no path outside the incumbent's complete enumeration of %d paths", len(incumbent.Paths)),
			}
		} else {
			onlyField = Field{
				Field: name(fieldHostctlOnlyPaths), Finding: FindingHostctlOnly,
				HostctlValue: extraValue, IncumbentValue: []string{},
				Evidence: fmt.Sprintf("hostctl named %d path(s) absent from the incumbent's complete enumeration of %d; PLAN.md M1 makes any hostctl-only target blocking. %s%s",
					len(extra), len(incumbent.Paths), namePaths("hostctl-only", extra), extraNote),
			}
			note(name(fieldHostctlOnlyPaths), extraCapped, PathValueCap, len(extra))
		}
	}

	return []Field{setField, coveredField, onlyField}, redactions
}

// describeCompleteness names both sides' caps concretely. It is required prose
// for every not_compared path entry: "could not compare" without saying what
// stopped each side is the same omission the rule exists to forbid.
func describeCompleteness(hostctl, incumbent CandidateSet) string {
	describe := func(who string, set CandidateSet) string {
		if set.PathsComplete {
			return fmt.Sprintf("%s enumeration complete (%d paths)", who, len(set.Paths))
		}
		reason := set.Truncation
		if strings.TrimSpace(reason) == "" {
			reason = "truncated for an unstated reason"
		}
		return fmt.Sprintf("%s truncated: %s (%d paths enumerated)", who, reason, len(set.Paths))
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
		"discovered_count": countValue(set.DiscoveredCount),
		"eligible_count":   countValue(set.EligibleCount),
		"path_count":       len(set.Paths),
		"paths_complete":   set.PathsComplete,
	}
}

// describeDrift returns "" when plan A and plan B agree, and otherwise names
// what moved. Naming it is the point: an indeterminate finding whose evidence
// says only "unstable" cannot be acted on.
func describeDrift(a, b CandidateSet) string {
	var parts []string
	if a.DiscoveredCount != b.DiscoveredCount {
		parts = append(parts, fmt.Sprintf("discovered_count %d -> %d", a.DiscoveredCount, b.DiscoveredCount))
	}
	if a.EligibleCount != b.EligibleCount {
		parts = append(parts, fmt.Sprintf("eligible_count %d -> %d", a.EligibleCount, b.EligibleCount))
	}
	if a.PathsComplete != b.PathsComplete {
		parts = append(parts, fmt.Sprintf("paths_complete %t -> %t", a.PathsComplete, b.PathsComplete))
	}
	goneA, newB := setDifference(a.Paths, b.Paths)
	if len(goneA) != 0 {
		parts = append(parts, namePaths("present in plan A only", goneA))
	}
	if len(newB) != 0 {
		parts = append(parts, namePaths("present in plan B only", newB))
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
	const field = "free_bytes"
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
