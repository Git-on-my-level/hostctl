// Package apply is the apply substrate: everything a future `storage apply`
// needs in order to be safe, with no mutating code path in it.
//
// Nothing in this package touches the filesystem, and nothing in it deletes
// anything. It contains two pure decisions and one append-only journal:
//
//   - Validate answers "may this plan be acted on at all", per SPEC section 6's
//     whole-plan rejection table.
//   - Recheck answers "may this one action be acted on right now", given what
//     lstat says about the exact path at the moment of acting.
//   - journal.go records what was attempted, durably, before it is attempted.
//
// Keeping these separate from the eventual mutator is the point: they are the
// parts that must be exhaustively testable without a host to damage.
package apply

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"hostctl/internal/contract"
	storageplan "hostctl/internal/storage/plan"
)

// Refusal reason codes. These are stable identifiers: they appear in output and
// in the code registry, and renaming one is a contract change. Every code is
// prefixed `plan_` because each names a property of the whole plan artifact, not
// of a host condition -- the plan is what is being refused.
const (
	// The artifact does not hash to the digest it carries, so nothing else in
	// it can be trusted. Checked first and reported alongside the rest, because
	// a caller debugging a rewritten plan wants every discrepancy at once.
	ReasonDigestMismatch = "plan_digest_mismatch"
	// The artifact's schema_version is not the one this binary implements.
	ReasonSchemaUnsupported = "plan_schema_unsupported"
	// The plan was made for another host.
	ReasonHostMismatch = "plan_host_mismatch"
	// The plan is for another hostctl class entirely.
	ReasonClassMismatch = "plan_class_mismatch"
	// The plan's adapter id, or its adapter major version, is not the adapter
	// that would execute it.
	ReasonAdapterMismatch = "plan_adapter_mismatch"
	// The plan was produced by a different major version of hostctl.
	ReasonHostctlVersionMismatch = "plan_hostctl_version_mismatch"
	// The config source is not `ready`, so no prescription may be enforced.
	ReasonConfigNotReady = "plan_config_not_ready"
	// The prescription content changed after planning.
	ReasonConfigChanged = "plan_config_changed"
	// created_at or expires_at is not a UTC RFC 3339 timestamp.
	ReasonTimestampMalformed = "plan_timestamp_malformed"
	// created_at is further in the future than the permitted clock skew.
	ReasonFutureDated = "plan_future_dated"
	// The plan is past expires_at.
	ReasonExpired = "plan_expired"
	// The plan hit a limit and is therefore an incomplete description of what
	// the operator reviewed. Useful for review, never authorisation to mutate.
	ReasonTruncated = "plan_truncated"
	// The stable capability projection digest moved between plan and apply.
	ReasonCapabilityMismatch = "plan_capability_mismatch"
	// A capability the plan depends on is no longer supported, no longer
	// executable, incompletely probed, or its probe evidence has expired.
	ReasonCapabilityUnsatisfactory = "plan_capability_unsatisfactory"
	// An action's target identity or path is not a usable literal target.
	ReasonMalformedAction = "plan_malformed_action"
	// The plan carries a whole-worktree candidate's deregistration actions,
	// which no gate in this apply substrate can yet authorise.
	ReasonWorktreeDestroyUnsupported = "plan_worktree_destroy_unsupported"
	// The plan's declared action count or bytes disagree with the actual action
	// projection, or one policy class exceeds a declared per-class ceiling.
	ReasonActionCountMismatch = "plan_action_count_mismatch"
)

// MaxClockSkew is the future-dating tolerance SPEC section 6 fixes at 300
// seconds. It is not configurable: a host whose clock is further ahead than this
// cannot be trusted to evaluate its own plan expiry either.
const MaxClockSkew = 300 * time.Second

// Refusal is one reason a plan may not be applied. A plan may collect several;
// Validate reports all of them, because a caller repairing a stale environment
// should not have to discover its problems one run at a time.
type Refusal struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	// Action is the index into artifact.Actions for per-action refusals, and
	// nil for whole-plan ones.
	Action *int `json:"action,omitempty"`
}

// ValidateInput is the live truth a plan is checked against. Every member is
// observed now, by the caller, not read from the plan: a plan cannot be allowed
// to supply the values it is judged by.
type ValidateInput struct {
	// HostID is the live host identity.
	HostID string
	// Class is the hostctl class being applied ("storage").
	Class string
	// AdapterID and AdapterVersion identify the adapter that would execute the
	// actions. Only the major version is compared: a compatible minor upgrade
	// between plan and apply is not a safety event, a major one is.
	AdapterID      string
	AdapterVersion string
	// HostctlVersion is this binary's version; only its major part is compared.
	HostctlVersion string
	// ConfigState is the config source state (SPEC section 9). Anything other
	// than "ready" refuses.
	ConfigState string
	// ConfigDigest is the content digest of the live prescription.
	ConfigDigest string
	// Capabilities is the freshly re-probed capability projection.
	Capabilities contract.CapabilitySet
	// RequiredCapabilities names the capabilities that must be satisfactory for
	// these actions to run. Empty means the caller asserts none are needed,
	// which is itself a decision the caller has to make explicitly.
	RequiredCapabilities []string
	// Now is the apply-time clock reading.
	Now time.Time
}

// SchemaVersion is the plan schema version this substrate implements.
const SchemaVersion = storageplan.SchemaVersion

// Validate returns every reason the artifact may not be applied against the
// live state in input. An empty result means the whole-plan gates passed; each
// individual action must still pass Recheck immediately before it is acted on.
//
// It never returns early. Fail-closed here means "report the complete refusal
// set", not "report the first thing that looked wrong": an operator who fixes
// the first refusal and reruns should not discover a second one only after the
// exclusive lock is held.
func Validate(artifact storageplan.Artifact, input ValidateInput) []Refusal {
	var refusals []Refusal
	add := func(code, message string) {
		refusals = append(refusals, Refusal{Code: code, Message: message})
	}
	addAction := func(index int, code, message string) {
		i := index
		refusals = append(refusals, Refusal{Code: code, Message: message, Action: &i})
	}

	if artifact.SchemaVersion != SchemaVersion {
		add(ReasonSchemaUnsupported, fmt.Sprintf("plan schema_version %q is not the supported %q", artifact.SchemaVersion, SchemaVersion))
	}

	// The digest is recomputed with the shared canonicalization rule, over the
	// artifact as read, with its own digest member omitted. A plan that does not
	// hash to its own digest was rewritten after approval.
	recomputed, err := storageplan.Digest(artifact)
	switch {
	case err != nil:
		add(ReasonDigestMismatch, fmt.Sprintf("plan digest could not be recomputed: %v", err))
	case artifact.Digest == "":
		add(ReasonDigestMismatch, "plan carries no digest")
	case recomputed != artifact.Digest:
		add(ReasonDigestMismatch, fmt.Sprintf("plan digest %s does not match recomputed %s", artifact.Digest, recomputed))
	}

	if artifact.HostID != input.HostID {
		add(ReasonHostMismatch, fmt.Sprintf("plan host %q is not this host %q", artifact.HostID, input.HostID))
	}
	if artifact.Class != input.Class {
		add(ReasonClassMismatch, fmt.Sprintf("plan class %q is not %q", artifact.Class, input.Class))
	}
	if artifact.AdapterID != input.AdapterID {
		add(ReasonAdapterMismatch, fmt.Sprintf("plan adapter %q is not this adapter %q", artifact.AdapterID, input.AdapterID))
	} else if planned, live := majorVersion(artifact.AdapterVersion), majorVersion(input.AdapterVersion); planned != live {
		add(ReasonAdapterMismatch, fmt.Sprintf("plan adapter major version %q is not the running %q", planned, live))
	}
	if artifact.HostctlMajorVersion != majorVersion(input.HostctlVersion) {
		add(ReasonHostctlVersionMismatch, fmt.Sprintf("plan hostctl major version %q is not the running %q", artifact.HostctlMajorVersion, majorVersion(input.HostctlVersion)))
	}

	if input.ConfigState != "ready" {
		add(ReasonConfigNotReady, fmt.Sprintf("config source state is %q, not \"ready\"", input.ConfigState))
	}
	if artifact.Prescription.Digest != input.ConfigDigest {
		add(ReasonConfigChanged, fmt.Sprintf("prescription digest %s is not the live %s", artifact.Prescription.Digest, input.ConfigDigest))
	}

	created, createdErr := parseUTC(artifact.CreatedAt)
	expires, expiresErr := parseUTC(artifact.ExpiresAt)
	if createdErr != nil {
		add(ReasonTimestampMalformed, fmt.Sprintf("created_at %q is not a UTC RFC 3339 timestamp", artifact.CreatedAt))
	}
	if expiresErr != nil {
		add(ReasonTimestampMalformed, fmt.Sprintf("expires_at %q is not a UTC RFC 3339 timestamp", artifact.ExpiresAt))
	}
	if createdErr == nil && created.Sub(input.Now) > MaxClockSkew {
		add(ReasonFutureDated, fmt.Sprintf("created_at %s is %s ahead of now, beyond the %s skew allowance", artifact.CreatedAt, created.Sub(input.Now).Round(time.Second), MaxClockSkew))
	}
	// Expiry is inclusive of the boundary: at exactly expires_at the plan is
	// no longer fresh. A perishable artifact that is valid at its own expiry
	// instant is one race away from being applied after it.
	if expiresErr == nil && !input.Now.Before(expires) {
		add(ReasonExpired, fmt.Sprintf("plan expired at %s and now is %s", artifact.ExpiresAt, input.Now.UTC().Format(time.RFC3339)))
	}
	if createdErr == nil && expiresErr == nil && !expires.After(created) {
		add(ReasonTimestampMalformed, fmt.Sprintf("expires_at %s does not follow created_at %s", artifact.ExpiresAt, artifact.CreatedAt))
	}

	if artifact.Limits.Truncated {
		reasons := strings.Join(artifact.Limits.Reasons, ", ")
		if reasons == "" {
			reasons = "unstated"
		}
		add(ReasonTruncated, fmt.Sprintf("plan was truncated (%s); a truncated plan is reviewable but is not authorisation to mutate", reasons))
	} else {
		for name, counts := range artifact.ClassCounts {
			if counts.Truncated {
				add(ReasonTruncated, fmt.Sprintf("policy class %q was truncated while the plan does not declare truncation", name))
			}
		}
	}

	refusals = append(refusals, validateCapabilities(artifact, input)...)

	if mismatches := actionProjectionMismatches(artifact); len(mismatches) != 0 {
		add(ReasonActionCountMismatch, "plan action projection is inconsistent: "+strings.Join(mismatches, "; "))
	}

	seen := make(map[string]int, len(artifact.Actions))
	for index, action := range artifact.Actions {
		for _, message := range malformedAction(action) {
			addAction(index, ReasonMalformedAction, message)
		}
		// A whole-worktree candidate's deregistration actions are the one
		// designed exception to containment (SPEC §11.1). Apply authorises
		// them: ProbeApplySafety covers the tree and admin dir, then
		// git worktree remove -- with no --force. Containment already
		// exempts scope=administrative from the inside-root rule.
		if first, duplicate := seen[action.Path]; duplicate {
			addAction(index, ReasonMalformedAction, fmt.Sprintf("path %q is already planned as action %d", action.Path, first))
		} else {
			seen[action.Path] = index
		}
	}

	sortRefusals(refusals)
	return refusals
}

// actionProjectionMismatches checks the digest-bound accounting that makes the
// plan's limits reviewable at apply time. automatic.max_items and
// automatic.max_bytes_gib are per-policy-class ceilings (SPEC section 6): an
// N-class plan may legitimately carry N times either ceiling. The aggregate
// fields still have to equal the literal action list, while each class's actual
// actions and bytes have to agree with its ClassCounts entry and fit one class
// budget.
func actionProjectionMismatches(artifact storageplan.Artifact) []string {
	var mismatches []string
	if artifact.Limits.MaxActionItems <= 0 {
		mismatches = append(mismatches, fmt.Sprintf("limits.max_action_items must be positive, got %d", artifact.Limits.MaxActionItems))
	}
	if artifact.Limits.MaxActionBytes <= 0 {
		mismatches = append(mismatches, fmt.Sprintf("limits.max_action_bytes must be positive, got %d", artifact.Limits.MaxActionBytes))
	}
	if artifact.Limits.PlannedActionItems != len(artifact.Actions) {
		mismatches = append(mismatches, fmt.Sprintf("limits.planned_action_items is %d but the plan carries %d actions", artifact.Limits.PlannedActionItems, len(artifact.Actions)))
	}

	listed := make(map[string]bool, len(artifact.StorageClasses))
	for _, name := range artifact.StorageClasses {
		if listed[name] {
			mismatches = append(mismatches, fmt.Sprintf("storage_classes lists policy class %q more than once", name))
		}
		listed[name] = true
	}

	actualItems := make(map[string]int, len(artifact.ClassCounts))
	actualBytes := make(map[string]int64, len(artifact.ClassCounts))
	totalBytes := int64(0)
	totalOverflow := false
	classOverflow := map[string]bool{}
	unknownActionClasses := map[string]bool{}
	for _, action := range artifact.Actions {
		actualItems[action.Class]++
		if !listed[action.Class] {
			unknownActionClasses[action.Class] = true
		}
		if action.Metadata.SizeBytes < 0 {
			// malformedAction reports the negative value itself. Do not let it
			// cancel positive bytes and manufacture a matching aggregate here.
			continue
		}
		var ok bool
		totalBytes, ok = checkedAddInt64(totalBytes, action.Metadata.SizeBytes)
		if !ok {
			totalOverflow = true
		}
		classBytes, classOK := checkedAddInt64(actualBytes[action.Class], action.Metadata.SizeBytes)
		if !classOK {
			classOverflow[action.Class] = true
		} else {
			actualBytes[action.Class] = classBytes
		}
	}

	for _, name := range sortedBoolKeys(unknownActionClasses) {
		mismatches = append(mismatches, fmt.Sprintf("action names policy class %q, which is absent from storage_classes", name))
	}
	for name := range artifact.ClassCounts {
		if !listed[name] {
			mismatches = append(mismatches, fmt.Sprintf("class_counts names policy class %q, which is absent from storage_classes", name))
		}
	}

	declaredItems := 0
	for _, name := range sortedBoolKeys(listed) {
		counts, ok := artifact.ClassCounts[name]
		if !ok {
			mismatches = append(mismatches, fmt.Sprintf("storage class %q has no class_counts entry", name))
			continue
		}
		declaredItems += counts.PlannedActions
		if counts.PlannedActions != actualItems[name] {
			mismatches = append(mismatches, fmt.Sprintf("class_counts[%q].planned_actions is %d but the plan carries %d actions for that class", name, counts.PlannedActions, actualItems[name]))
		}
		if artifact.Limits.MaxActionItems > 0 && actualItems[name] > artifact.Limits.MaxActionItems {
			mismatches = append(mismatches, fmt.Sprintf("policy class %q carries %d actions, above its per-class ceiling of %d", name, actualItems[name], artifact.Limits.MaxActionItems))
		}
		if classOverflow[name] {
			mismatches = append(mismatches, fmt.Sprintf("policy class %q action bytes overflow int64", name))
		} else if artifact.Limits.MaxActionBytes > 0 && actualBytes[name] > artifact.Limits.MaxActionBytes {
			mismatches = append(mismatches, fmt.Sprintf("policy class %q carries %d action bytes, above its per-class ceiling of %d", name, actualBytes[name], artifact.Limits.MaxActionBytes))
		}
	}
	if declaredItems != len(artifact.Actions) {
		mismatches = append(mismatches, fmt.Sprintf("class_counts planned_actions sum to %d but the plan carries %d actions", declaredItems, len(artifact.Actions)))
	}
	if totalOverflow {
		mismatches = append(mismatches, "action metadata bytes overflow int64")
	} else if artifact.Limits.PlannedActionBytes != totalBytes {
		mismatches = append(mismatches, fmt.Sprintf("limits.planned_action_bytes is %d but action metadata sum to %d", artifact.Limits.PlannedActionBytes, totalBytes))
	}

	sort.Strings(mismatches)
	return mismatches
}

func checkedAddInt64(left, right int64) (int64, bool) {
	const maxInt64 = int64(^uint64(0) >> 1)
	if right > maxInt64-left {
		return left, false
	}
	return left + right, true
}

func sortedBoolKeys(values map[string]bool) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// validateCapabilities enforces the three-part capability contract of SPEC
// section 6: the stable projection digest still matches, the live probes are
// unexpired, and the status is still satisfactory.
func validateCapabilities(artifact storageplan.Artifact, input ValidateInput) []Refusal {
	var refusals []Refusal
	live, err := input.Capabilities.StableDigest()
	if err != nil {
		return []Refusal{{Code: ReasonCapabilityMismatch, Message: fmt.Sprintf("live capability digest could not be computed: %v", err)}}
	}
	if live != artifact.CapabilityDigest {
		refusals = append(refusals, Refusal{Code: ReasonCapabilityMismatch, Message: fmt.Sprintf("capability digest %s is not the live %s", artifact.CapabilityDigest, live)})
	}
	names := append([]string(nil), input.RequiredCapabilities...)
	sort.Strings(names)
	for _, name := range names {
		capability, present := input.Capabilities[name]
		if !present {
			refusals = append(refusals, Refusal{Code: ReasonCapabilityUnsatisfactory, Message: fmt.Sprintf("required capability %q is absent from the live projection", name)})
			continue
		}
		if capability.Status != "supported" {
			refusals = append(refusals, Refusal{Code: ReasonCapabilityUnsatisfactory, Message: fmt.Sprintf("required capability %q is %s", name, capability.Status)})
			continue
		}
		if !capability.Executable {
			refusals = append(refusals, Refusal{Code: ReasonCapabilityUnsatisfactory, Message: fmt.Sprintf("required capability %q is supported but not executable", name)})
		}
		if capability.ProbeState != "complete" {
			refusals = append(refusals, Refusal{Code: ReasonCapabilityUnsatisfactory, Message: fmt.Sprintf("required capability %q was probed %s", name, capability.ProbeState)})
		}
		// Probe freshness is a different clock from plan perishability: the
		// plan may be minutes old and still fresh, but the probe backing it
		// must be unexpired right now.
		until, err := time.Parse(time.RFC3339, capability.ValidUntil)
		if err != nil {
			refusals = append(refusals, Refusal{Code: ReasonCapabilityUnsatisfactory, Message: fmt.Sprintf("required capability %q has an unreadable valid_until %q", name, capability.ValidUntil)})
			continue
		}
		if !input.Now.Before(until) {
			refusals = append(refusals, Refusal{Code: ReasonCapabilityUnsatisfactory, Message: fmt.Sprintf("required capability %q evidence expired at %s", name, capability.ValidUntil)})
		}
	}
	return refusals
}

// malformedAction reports every way an action fails to be a literal, resolvable,
// bounded target. An action that is not a literal target cannot be re-checked
// against the exact path it would touch, which is the only thing making the
// mutation safe.
func malformedAction(action storageplan.Action) []string {
	var messages []string
	pathMalformed := true
	switch {
	case action.Path == "":
		messages = append(messages, "action path is empty")
	case !strings.HasPrefix(action.Path, "/"):
		messages = append(messages, fmt.Sprintf("action path %q is not absolute", action.Path))
	case strings.Contains(action.Path, "/../") || strings.HasSuffix(action.Path, "/..") || strings.Contains(action.Path, "/./") || strings.HasSuffix(action.Path, "/."):
		messages = append(messages, fmt.Sprintf("action path %q is not resolved: apply never re-resolves a path", action.Path))
	case strings.HasSuffix(action.Path, "/"):
		messages = append(messages, fmt.Sprintf("action path %q has a trailing separator", action.Path))
	case action.Path == "/":
		messages = append(messages, "action path is the filesystem root")
	default:
		pathMalformed = false
	}
	if action.Class == "" {
		messages = append(messages, "action names no policy class")
	}
	// Safety gating is candidate-atomic, and apply cannot group a plan's actions
	// by candidate unless the plan says which candidate each belongs to. A plan
	// without it is refused rather than applied with per-action gating, because
	// per-action gating is the defect this field exists to fix.
	switch {
	case action.CandidateRoot == "":
		messages = append(messages, "action names no candidate root, so its safety gate cannot be evaluated for the whole candidate")
	case !strings.HasPrefix(action.CandidateRoot, "/"):
		messages = append(messages, fmt.Sprintf("action candidate root %q is not absolute", action.CandidateRoot))
	// Containment is only askable of a path that is itself well formed; a
	// malformed path is one defect and should report one message.
	case !pathMalformed && action.Scope != storageplan.ScopeAdministrative && action.Path != action.CandidateRoot && !strings.HasPrefix(action.Path, strings.TrimSuffix(action.CandidateRoot, "/")+"/"):
		messages = append(messages, fmt.Sprintf("action path %q is not inside its candidate root %q", action.Path, action.CandidateRoot))
	}
	if action.Scope != "" && action.Scope != storageplan.ScopeAdministrative {
		messages = append(messages, fmt.Sprintf("action scope %q is not a known scope", action.Scope))
	}
	switch action.Operation {
	case "remove_file", "remove_directory":
	case "":
		messages = append(messages, "action names no operation")
	default:
		messages = append(messages, fmt.Sprintf("action operation %q is not a known operation", action.Operation))
	}
	if !numericIdentity(action.TargetIdentity.Device) {
		messages = append(messages, fmt.Sprintf("action target device %q is not a numeric identity", action.TargetIdentity.Device))
	}
	if !numericIdentity(action.TargetIdentity.Inode) {
		messages = append(messages, fmt.Sprintf("action target inode %q is not a numeric identity", action.TargetIdentity.Inode))
	}
	if !numericIdentity(action.FilesystemIdentity) {
		messages = append(messages, fmt.Sprintf("action expected filesystem device %q is not a numeric identity", action.FilesystemIdentity))
	} else if numericIdentity(action.TargetIdentity.Device) && action.FilesystemIdentity != action.TargetIdentity.Device {
		messages = append(messages, fmt.Sprintf("action target device %s is not on the expected filesystem %s", action.TargetIdentity.Device, action.FilesystemIdentity))
	}
	if action.Metadata.SizeBytes < 0 {
		messages = append(messages, fmt.Sprintf("action size %d is negative", action.Metadata.SizeBytes))
	}
	if _, err := parseUTC(action.Metadata.ModifiedAt); err != nil {
		messages = append(messages, fmt.Sprintf("action modified_at %q is not a UTC RFC 3339 timestamp", action.Metadata.ModifiedAt))
	}
	return messages
}

func numericIdentity(value string) bool {
	if value == "" {
		return false
	}
	_, err := strconv.ParseUint(value, 10, 64)
	return err == nil
}

// parseUTC accepts only a UTC RFC 3339 timestamp. An offset-bearing timestamp is
// rejected rather than converted: the plan schema says UTC, and silently
// accepting +02:00 would make two hosts disagree about what a plan says.
func parseUTC(value string) (time.Time, error) {
	if !strings.HasSuffix(value, "Z") {
		return time.Time{}, fmt.Errorf("timestamp %q is not UTC", value)
	}
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse timestamp %q: %w", value, err)
	}
	return parsed.UTC(), nil
}

func majorVersion(version string) string {
	version = strings.TrimPrefix(version, "v")
	if at := strings.IndexByte(version, '.'); at >= 0 {
		return version[:at]
	}
	return version
}

// sortRefusals gives a deterministic report order: by code, then by action
// index, then by message. Callers diff refusal sets between runs.
func sortRefusals(refusals []Refusal) {
	sort.SliceStable(refusals, func(i, j int) bool {
		if refusals[i].Code != refusals[j].Code {
			return refusals[i].Code < refusals[j].Code
		}
		left, right := -1, -1
		if refusals[i].Action != nil {
			left = *refusals[i].Action
		}
		if refusals[j].Action != nil {
			right = *refusals[j].Action
		}
		if left != right {
			return left < right
		}
		return refusals[i].Message < refusals[j].Message
	})
}

// Codes returns every refusal code this package can emit, sorted. The code
// registry gate consumes it, so a new constant cannot be added without the
// registry noticing.
func Codes() []string {
	codes := []string{
		ReasonActionCountMismatch, ReasonAdapterMismatch, ReasonCapabilityMismatch,
		ReasonCapabilityUnsatisfactory, ReasonClassMismatch, ReasonConfigChanged,
		ReasonConfigNotReady, ReasonDigestMismatch, ReasonExpired, ReasonFutureDated,
		ReasonHostMismatch, ReasonHostctlVersionMismatch, ReasonMalformedAction,
		ReasonSchemaUnsupported, ReasonTimestampMalformed, ReasonTruncated,
		ReasonWorktreeDestroyUnsupported,
	}
	sort.Strings(codes)
	return codes
}
