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
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/contract"
	storageplan "github.com/Git-on-my-level/hostctl/internal/storage/plan"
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
	// A bounded-progress artifact is produced and consumed only by one locked
	// storage-auto invocation; an attended file apply cannot replay it.
	ReasonBoundedBatchUnsupported = "plan_bounded_batch_unsupported"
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
	// AllowBoundedBatch is true only for the in-process storage-auto path.
	AllowBoundedBatch bool
	// AllowWorktreeDestroy is true only when the running adapter exposes the
	// worktree-specific apply-time gate set.
	AllowWorktreeDestroy bool
	// WorktreeClasses names the config classes whose reviewed prescription is
	// handler=worktree_reclaim with destroy.scope=worktree.
	WorktreeClasses map[string]bool
	// UnjudgedWorktreeClasses names the destroy-scoped whole-worktree classes
	// the caller left out of WorktreeClasses only because this is an explicit
	// apply and the class declares no judgment policy. It changes no decision:
	// it lets the refusal name the actual cause.
	UnjudgedWorktreeClasses map[string]bool
	// AcknowledgedWorktreeCandidates names, per class, the whole-worktree
	// candidate roots a person approved on a review sheet that this plan
	// carries. The caller derives it from the plan's review acknowledgements
	// and keeps only what the live prescription still allows. It authorises
	// the administrative removal of exactly those candidates and nothing
	// else: not a sibling in the same class, and never a recovery action.
	AcknowledgedWorktreeCandidates map[string]map[string]bool
	// AcknowledgementRefusals says, by class and candidate root, why an
	// acknowledgement the plan carries authorises nothing for that candidate.
	// It only words the refusal; it authorises nothing.
	AcknowledgementRefusals map[string]map[string]string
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
	if artifact.Batch != nil && !input.AllowBoundedBatch {
		add(ReasonBoundedBatchUnsupported, "bounded-progress plans are auto-only in-process artifacts and cannot be applied from a plan file")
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
		// designed exception to containment (SPEC §11.1): the administrative
		// directory lives inside the repository, not under the worktree. Only
		// the worktree-specific adapter probe plus a destroy-scoped reviewed
		// prescription can authorise them; ordinary containment remains strict.
		administrative := action.Scope == storageplan.ScopeAdministrative || action.ExpectedAdministrativeRoot != ""
		authorised := input.AllowWorktreeDestroy && (input.WorktreeClasses[action.Class] || input.AcknowledgedWorktreeCandidates[action.Class][action.CandidateRoot])
		if administrative && !authorised {
			message := fmt.Sprintf("action path %q includes administrative removal, but class %q is not authorised by a destroy-scoped worktree prescription and adapter", action.Path, action.Class)
			if reason := input.AcknowledgementRefusals[action.Class][action.CandidateRoot]; input.AllowWorktreeDestroy && reason != "" {
				message = fmt.Sprintf("action path %q includes administrative removal, and the review acknowledgement in this plan does not authorise it for candidate %q of class %q: %s", action.Path, action.CandidateRoot, action.Class, reason)
			} else if input.AllowWorktreeDestroy && input.UnjudgedWorktreeClasses[action.Class] {
				message = fmt.Sprintf("action path %q includes administrative removal, but class %q declares no judgment policy and no current review acknowledgement in this plan admits candidate %q: `storage apply` authorises administrative removal for a judged class, or for a candidate of a review class with active_claim that a sheet signed within the last day admits, and `storage auto` authorises it for a class whose eligibility is auto", action.Path, action.Class, action.CandidateRoot)
			}
			addAction(index, ReasonWorktreeDestroyUnsupported, message)
		}
		// A retained recovery is acted on only under an authorisation recorded
		// inside this plan's digest: a decider's reclaim for the recovery
		// itself, or the prescription's strip for an artifact inside it.
		if storageplan.IsRecoveryScope(action.Scope) {
			if !input.AllowWorktreeDestroy || !input.WorktreeClasses[action.Class] {
				message := fmt.Sprintf("recovery action %q is not authorised by a destroy-scoped worktree prescription and adapter", action.Path)
				if input.AllowWorktreeDestroy && input.UnjudgedWorktreeClasses[action.Class] {
					message = fmt.Sprintf("recovery action %q belongs to class %q, which declares no judgment policy: `storage apply` authorises recovery actions only for a judged class", action.Path, action.Class)
				}
				addAction(index, ReasonWorktreeDestroyUnsupported, message)
			} else if !recoveryActionAuthorized(artifact.RecoveryAuthorizations, action) {
				addAction(index, ReasonMalformedAction, fmt.Sprintf("recovery action %q has no matching recovery authorization in the plan", action.Path))
			}
		}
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
	mismatches = append(mismatches, boundedBatchMismatches(artifact)...)
	mismatches = append(mismatches, administrativeProjectionMismatches(artifact)...)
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

func administrativeProjectionMismatches(artifact storageplan.Artifact) []string {
	type candidateState struct {
		seenTreeRoot bool
		adminStarted bool
		adminPaths   []string
		adminRoot    string
	}
	states := map[string]*candidateState{}
	closed := map[string]bool{}
	lastKey := ""
	var mismatches []string
	for _, action := range artifact.Actions {
		key := action.Class + "\x00" + action.CandidateRoot
		if key != lastKey {
			if closed[key] {
				mismatches = append(mismatches, fmt.Sprintf("candidate %q has non-contiguous actions", action.CandidateRoot))
			}
			if lastKey != "" {
				closed[lastKey] = true
			}
			lastKey = key
		}
		state := states[key]
		if state == nil {
			state = &candidateState{}
			states[key] = state
		}
		if action.Scope == storageplan.ScopeAdministrative {
			state.adminStarted = true
			state.adminPaths = append(state.adminPaths, action.Path)
			state.adminRoot = action.Path
			continue
		}
		if state.adminStarted {
			mismatches = append(mismatches, fmt.Sprintf("candidate %q returns to tree actions after administrative actions", action.CandidateRoot))
		}
		if action.Path == action.CandidateRoot && action.Operation == "remove_directory" {
			state.seenTreeRoot = true
		}
	}
	for key, state := range states {
		if len(state.adminPaths) == 0 {
			continue
		}
		if !state.seenTreeRoot {
			mismatches = append(mismatches, fmt.Sprintf("candidate %q has administrative actions without a terminal tree-root removal", key))
		}
		for _, path := range state.adminPaths {
			if path != state.adminRoot && !strings.HasPrefix(path, strings.TrimSuffix(state.adminRoot, "/")+"/") {
				mismatches = append(mismatches, fmt.Sprintf("candidate %q administrative path %q is outside terminal administrative root %q", key, path, state.adminRoot))
			}
		}
	}
	return mismatches
}

func boundedBatchMismatches(artifact storageplan.Artifact) []string {
	batch := artifact.Batch
	if batch == nil {
		return nil
	}
	var mismatches []string
	mismatches = append(mismatches, boundedBatchActionStructureMismatches(artifact)...)
	if batch.Mode != storageplan.BoundedBatchMode || !batch.SourceProjectionTruncated || !storageplan.ValidBoundedBatchSelectionOrder(batch.SelectionOrder) || batch.CandidateBytesBasis != storageplan.BoundedBatchBytesBasis || batch.NextRun != storageplan.BoundedBatchNextRun {
		mismatches = append(mismatches, "bounded batch contract identifiers are unsupported")
	}
	if !batch.SelectedCandidatesComplete || !batch.EligibleSetComplete {
		mismatches = append(mismatches, "bounded batch does not declare complete selected candidates and eligible-set evaluation")
	}
	if !batch.BacklogRemaining || batch.DeferredCandidates <= 0 {
		mismatches = append(mismatches, "bounded batch does not declare a remaining backlog")
	}
	if batch.SelectedCandidates < 0 || len(artifact.Actions) == 0 || batch.SelectedCandidateBytes < 0 || batch.DeferredCandidateBytes < 0 {
		mismatches = append(mismatches, "bounded batch candidate counts and bytes do not describe positive progress")
	}
	if artifact.Limits.Truncated {
		mismatches = append(mismatches, "bounded batch is also marked truncated")
	}
	if len(artifact.ReviewAcknowledgements) != 0 {
		mismatches = append(mismatches, "bounded unattended batch carries review acknowledgements")
	}

	listed := map[string]bool{}
	for _, name := range artifact.StorageClasses {
		listed[name] = true
	}
	selectedRoots := map[string]map[string]bool{}
	for _, action := range artifact.Actions {
		if selectedRoots[action.Class] == nil {
			selectedRoots[action.Class] = map[string]bool{}
		}
		selectedRoots[action.Class][action.CandidateRoot] = true
	}
	selectedTotal, deferredTotal := 0, 0
	selectedBytes, deferredBytes := int64(0), int64(0)
	stopSet := map[string]bool{}
	for _, name := range artifact.StorageClasses {
		progress, ok := batch.Classes[name]
		if !ok {
			mismatches = append(mismatches, fmt.Sprintf("bounded batch has no class progress for %q", name))
			continue
		}
		counts := artifact.ClassCounts[name]
		if progress.EligibleCandidates != counts.EligibleCandidates || progress.SelectedCandidates+progress.SelectedRecoveryTargets != counts.PlannedCandidates {
			mismatches = append(mismatches, fmt.Sprintf("bounded batch class %q candidate counts disagree with class_counts", name))
		}
		if progress.EligibleCandidates < 0 || progress.SelectedCandidates < 0 || progress.DeferredCandidates < 0 || progress.SelectedCandidateBytes < 0 || progress.DeferredCandidateBytes < 0 {
			mismatches = append(mismatches, fmt.Sprintf("bounded batch class %q has negative counts or bytes", name))
		}
		if progress.DeferredCandidates != counts.EligibleCandidates-progress.SelectedCandidates {
			mismatches = append(mismatches, fmt.Sprintf("bounded batch class %q deferred candidates disagree with eligible minus selected", name))
		}
		if len(selectedRoots[name]) != progress.SelectedCandidates+progress.SelectedRecoveryTargets {
			mismatches = append(mismatches, fmt.Sprintf("bounded batch class %q selects %d candidate roots but declares %d", name, len(selectedRoots[name]), counts.PlannedCandidates))
		}
		recoveryCount, recoveryBytes := 0, int64(0)
		for _, action := range artifact.Actions {
			if action.Class == name && storageplan.IsRecoveryScope(action.Scope) {
				recoveryCount++
				var ok bool
				recoveryBytes, ok = checkedAddInt64(recoveryBytes, action.Metadata.SizeBytes)
				if !ok || action.Metadata.SizeBytes < 0 {
					mismatches = append(mismatches, "bounded batch recovery bytes invalid or overflow int64")
				}
			}
		}
		if progress.SelectedRecoveryTargets != recoveryCount || progress.SelectedRecoveryBytes != recoveryBytes {
			mismatches = append(mismatches, fmt.Sprintf("bounded batch class %q recovery accounting disagrees with its actions", name))
		}
		selectedTotal += progress.SelectedCandidates
		deferredTotal += progress.DeferredCandidates
		var okBytes bool
		selectedBytes, okBytes = checkedAddInt64(selectedBytes, progress.SelectedCandidateBytes)
		if !okBytes {
			mismatches = append(mismatches, "bounded batch selected candidate bytes overflow int64")
		}
		deferredBytes, okBytes = checkedAddInt64(deferredBytes, progress.DeferredCandidateBytes)
		if !okBytes {
			mismatches = append(mismatches, "bounded batch deferred candidate bytes overflow int64")
		}
		for _, reason := range progress.StopReasons {
			if reason == "candidate_exceeds_limit" {
				mismatches = append(mismatches, fmt.Sprintf("bounded batch class %q contains a permanently oversized candidate", name))
			}
			stopSet[reason] = true
		}
	}
	for name := range batch.Classes {
		if !listed[name] {
			mismatches = append(mismatches, fmt.Sprintf("bounded batch names unknown storage class %q", name))
		}
	}
	if selectedTotal != batch.SelectedCandidates || deferredTotal != batch.DeferredCandidates || selectedBytes != batch.SelectedCandidateBytes || deferredBytes != batch.DeferredCandidateBytes {
		mismatches = append(mismatches, "bounded batch aggregate candidate counts or bytes disagree with its classes")
	}
	declaredStops := append([]string(nil), batch.StopReasons...)
	actualStops := make([]string, 0, len(stopSet))
	for reason := range stopSet {
		actualStops = append(actualStops, reason)
	}
	sort.Strings(declaredStops)
	sort.Strings(actualStops)
	if strings.Join(declaredStops, "\x00") != strings.Join(actualStops, "\x00") || len(actualStops) == 0 {
		mismatches = append(mismatches, "bounded batch stop reasons disagree with its classes")
	}
	return mismatches
}

func boundedBatchActionStructureMismatches(artifact storageplan.Artifact) []string {
	if artifact.Batch == nil {
		return nil
	}
	type group struct {
		class string
		root  string
		bytes int64
		items []storageplan.Action
	}
	var groups []group
	seen := map[string]bool{}
	for _, action := range artifact.Actions {
		key := action.Class + "\x00" + action.CandidateRoot
		if len(groups) == 0 || groups[len(groups)-1].class+"\x00"+groups[len(groups)-1].root != key {
			if seen[key] {
				return []string{fmt.Sprintf("bounded batch candidate %q is not one contiguous action group", action.CandidateRoot)}
			}
			seen[key] = true
			groups = append(groups, group{class: action.Class, root: action.CandidateRoot, bytes: -1})
		}
		groups[len(groups)-1].items = append(groups[len(groups)-1].items, action)
	}
	var mismatches []string
	for index := range groups {
		current := &groups[index]
		rootIndex := -1
		adminStarted := false
		var regularBytes int64
		for itemIndex, action := range current.items {
			if action.Scope == storageplan.ScopeAdministrative {
				adminStarted = true
				continue
			}
			if adminStarted {
				mismatches = append(mismatches, fmt.Sprintf("bounded batch candidate %q returns to tree actions after administrative actions", current.root))
			}
			if action.Path == current.root && (action.Operation == "remove_directory" || action.Operation == "remove_file") {
				rootIndex = itemIndex
				current.bytes = action.Metadata.SizeBytes
			}
			if action.Scope != storageplan.ScopeAdministrative && os.FileMode(action.Metadata.Mode).IsRegular() && action.Metadata.SizeBytes >= 0 {
				var ok bool
				regularBytes, ok = checkedAddInt64(regularBytes, action.Metadata.SizeBytes)
				if !ok {
					mismatches = append(mismatches, fmt.Sprintf("candidate %q regular-file byte total overflows int64", current.root))
				}
			}
		}
		// Expanded directory actions carry the filesystem directory entry size
		// on their root, not the candidate's apparent bytes. For the largest
		// selection order, use the complete regular-file sum when available; a
		// compact directory unit already records that sum on its root action.
		if regularBytes > 0 {
			current.bytes = regularBytes
		}
		if rootIndex < 0 {
			mismatches = append(mismatches, fmt.Sprintf("bounded batch candidate %q has no complete tree-root removal", current.root))
		} else {
			for itemIndex := rootIndex + 1; itemIndex < len(current.items); itemIndex++ {
				if current.items[itemIndex].Scope != storageplan.ScopeAdministrative {
					mismatches = append(mismatches, fmt.Sprintf("bounded batch candidate %q has tree actions after its root removal", current.root))
				}
			}
		}
	}
	if artifact.Batch.SelectionOrder == storageplan.BoundedBatchSelectionOrderLargest || artifact.Batch.SelectionOrder == storageplan.BoundedBatchSelectionOrderGlobalLargest {
		actualOrder := map[string][]string{}
		for _, current := range groups {
			roots := actualOrder[current.class]
			if len(roots) == 0 || roots[len(roots)-1] != current.root {
				actualOrder[current.class] = append(roots, current.root)
			}
		}
		for className, progress := range artifact.Batch.Classes {
			declared := progress.SelectedCandidateOrder
			actual := actualOrder[className]
			if len(declared) != progress.SelectedCandidates+progress.SelectedRecoveryTargets || len(actual) != len(declared) {
				mismatches = append(mismatches, fmt.Sprintf("bounded batch class %q does not declare its complete selected candidate order", className))
				continue
			}
			for index := range declared {
				if declared[index] != actual[index] {
					mismatches = append(mismatches, fmt.Sprintf("bounded batch class %q candidate order disagrees with its action groups", className))
					break
				}
			}
		}
	}
	for index := 1; index < len(groups); index++ {
		previous, current := groups[index-1], groups[index]
		ordered := current.class > previous.class
		if artifact.Batch.SelectionOrder == storageplan.BoundedBatchSelectionOrderGlobalLargest {
			left, right := storageplan.CandidateGroupBytes(previous.items), storageplan.CandidateGroupBytes(current.items)
			ordered = right < left || (right == left && (current.class > previous.class || (current.class == previous.class && current.root > previous.root)))
			if !ordered {
				mismatches = append(mismatches, "bounded batch candidate groups are not ordered by the declared selection order")
			}
			continue
		}
		if current.class == previous.class {
			if artifact.Batch.SelectionOrder == storageplan.BoundedBatchSelectionOrderLargest {
				// The planner records the selected root order in digest-bound
				// metadata. Expansion bytes are intentionally not compared here:
				// active producers may change them between evaluation and apply.
				ordered = true
			} else {
				ordered = current.root > previous.root
			}
		}
		if !ordered {
			mismatches = append(mismatches, "bounded batch candidate groups are not ordered by the declared selection order")
		}
	}
	for left := range groups {
		for right := left + 1; right < len(groups); right++ {
			if groups[left].root == groups[right].root || strings.HasPrefix(groups[left].root, strings.TrimSuffix(groups[right].root, "/")+"/") || strings.HasPrefix(groups[right].root, strings.TrimSuffix(groups[left].root, "/")+"/") {
				mismatches = append(mismatches, fmt.Sprintf("bounded batch candidate roots %q and %q overlap", groups[left].root, groups[right].root))
			}
		}
	}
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
	names := append([]string(nil), input.RequiredCapabilities...)
	sort.Strings(names)
	// A required capability whose live probe timed out or was partial was not
	// observed completely, so it refuses as unsatisfactory naming the incomplete
	// probe. If the live digest also differs from the plan, still report the
	// mismatch alongside (noting the incomplete probe) so a transient probe
	// failure cannot mask a genuine capability change elsewhere in the set.
	var incompleteNames []string
	for _, name := range names {
		if capability, present := input.Capabilities[name]; present && incompleteProbe(capability.ProbeState) {
			incompleteNames = append(incompleteNames, name)
		}
	}
	if live != artifact.CapabilityDigest {
		message := fmt.Sprintf("capability digest %s is not the live %s", artifact.CapabilityDigest, live)
		if len(incompleteNames) > 0 {
			message += fmt.Sprintf(" (incomplete live probe for %s; re-probe to distinguish a transient probe failure from a capability change)", strings.Join(incompleteNames, ", "))
		}
		refusals = append(refusals, Refusal{Code: ReasonCapabilityMismatch, Message: message})
	}
	for _, name := range names {
		capability, present := input.Capabilities[name]
		if !present {
			refusals = append(refusals, Refusal{Code: ReasonCapabilityUnsatisfactory, Message: fmt.Sprintf("required capability %q is absent from the live projection", name)})
			continue
		}
		if incompleteProbe(capability.ProbeState) {
			refusals = append(refusals, Refusal{Code: ReasonCapabilityUnsatisfactory, Message: fmt.Sprintf("required capability %q could not be probed completely (probe_state %s); its live projection is not comparable with the plan", name, capability.ProbeState)})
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

// incompleteProbe is true for a probe that did not finish observing: it timed
// out or saw only part of what it inspects.
func incompleteProbe(state string) bool {
	return state == "timeout" || state == "partial"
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
	if action.Scope != "" && action.Scope != storageplan.ScopeAdministrative && !storageplan.IsRecoveryScope(action.Scope) {
		messages = append(messages, fmt.Sprintf("action scope %q is not a known scope", action.Scope))
	}
	if storageplan.IsRecoveryScope(action.Scope) && (action.Path != action.CandidateRoot || action.Operation != "remove_directory" || action.ExpectedAdministrativeRoot != "") {
		messages = append(messages, "a recovery action must be one whole directory removal that is its own candidate")
	}
	if action.ExpectedAdministrativeRoot != "" {
		if action.ExpectedAdministrativeRoot == "/" || !filepath.IsAbs(action.ExpectedAdministrativeRoot) || filepath.Clean(action.ExpectedAdministrativeRoot) != action.ExpectedAdministrativeRoot || action.ExpectedAdministrativeRoot == action.CandidateRoot || strings.HasPrefix(action.ExpectedAdministrativeRoot, strings.TrimSuffix(action.CandidateRoot, "/")+"/") {
			messages = append(messages, "expected administrative root must be a canonical absolute path outside the candidate")
		}
		if action.Scope != "" || action.Path != action.CandidateRoot || action.Operation != "remove_directory" {
			messages = append(messages, "expected administrative root is valid only on a whole candidate directory removal")
		}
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
		ReasonBoundedBatchUnsupported, ReasonWorktreeDestroyUnsupported,
	}
	sort.Strings(codes)
	return codes
}

func recoveryActionAuthorized(authorizations []storageplan.RecoveryAuthorization, action storageplan.Action) bool {
	for _, auth := range authorizations {
		if auth.Class != action.Class || auth.DecidedBy == "" || auth.StateDigest == "" {
			continue
		}
		switch action.Scope {
		case storageplan.ScopeRecovery:
			if (auth.Decision == "reclaim" || auth.Decision == "compact") && auth.Recovery == action.Path {
				return true
			}
		case storageplan.ScopeRecoveryArtifact:
			if auth.Decision == "strip" && strings.HasPrefix(action.Path, strings.TrimSuffix(auth.Recovery, "/")+"/") {
				return true
			}
		}
	}
	return false
}
