package plan

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/boundedfs"
	"github.com/Git-on-my-level/hostctl/internal/canonical"
	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/storage/eval"
	"github.com/Git-on-my-level/hostctl/internal/storage/review"
	"github.com/Git-on-my-level/hostctl/internal/vcs"
)

const SchemaVersion = "2.0"

const StickyOwnership = "sticky_directory_ownership"

// ErrAdmissionCoverage leaves the failed assertion in BuildInput.Reports.
var ErrAdmissionCoverage = errors.New("plan admission failed class coverage")

// CandidateMeasurementOverflow defers an unknown-size directory unit without
// blocking a bounded batch of completely measured siblings. A unit is of
// unknown size when its walk overflows the entry limit or its own measurement
// budget runs out: one slow tree must never cost every other candidate.
const CandidateMeasurementOverflow = "candidate_measurement_overflow"

// Per-candidate measurement budgets, each also bounded by the time left in
// the planning deadline. Selection ranking spends at most a third of the
// remaining planning time; admission gives each directory unit its own share.
const (
	selectionMeasureCap = 30 * time.Second
	admissionMeasureCap = 60 * time.Second
)

// measureBudget is min(cap, remaining/divisor) of the parent's deadline.
func measureBudget(parent context.Context, cap time.Duration, divisor int64) (context.Context, context.CancelFunc) {
	budget := cap
	if deadline, ok := parent.Deadline(); ok {
		if share := time.Until(deadline) / time.Duration(divisor); share < budget {
			budget = share
		}
	}
	return context.WithTimeout(parent, budget)
}

// ownBudgetExpired is true when a measurement stopped because its own budget
// ran out while the parent deadline is still live.
func ownBudgetExpired(parent context.Context, err error) bool {
	return err != nil && parent.Err() == nil && errors.Is(err, context.DeadlineExceeded)
}

// measurementDeferrable is true when a candidate could not be completely
// measured within planning's own time: an entry limit, its unit budget, or the
// whole build's deadline while the caller's is still live. Such a candidate is
// deferred, never failed: candidates already planned are complete, and failing
// the build would discard them and stop every later run at the same tree.
func measurementDeferrable(caller context.Context, err error) bool {
	return boundedfs.EntryLimit(err) || ownBudgetExpired(caller, err)
}

const classPlanTimeout = 2 * time.Minute

// ScopeAdministrative marks the deregistration half of a whole-worktree
// candidate's expansion.
const ScopeAdministrative = "administrative"

// Recovery scopes act on a retained recovery under its class's salvage root,
// only as an authorised decider asked. ScopeRecovery removes the whole
// recovery; ScopeRecoveryArtifact removes one regenerable artifact directory
// inside it. Each is its own candidate (path equals candidate root).
const (
	ScopeRecovery         = "recovery"
	ScopeRecoveryArtifact = "recovery_artifact"
)

// IsRecoveryScope reports a scope that acts on a retained recovery.
func IsRecoveryScope(scope string) bool {
	return scope == ScopeRecovery || scope == ScopeRecoveryArtifact
}

// RecoveryAuthorization records, inside the plan digest, who authorised an
// action on a retained recovery and the exact state they judged.
type RecoveryAuthorization struct {
	Class       string `json:"class"`
	Recovery    string `json:"recovery"`
	Decision    string `json:"decision"`
	DecidedBy   string `json:"decided_by"`
	DecidedAt   string `json:"decided_at"`
	AskID       string `json:"ask_id,omitempty"`
	StateDigest string `json:"state_digest"`
}

// RecoveryTarget is one authorised path and the scope it is removed under.
type RecoveryTarget struct {
	Path          string
	Scope         string
	Authorization RecoveryAuthorization
}

type Identity struct {
	Device string `json:"device"`
	Inode  string `json:"inode"`
}

type Metadata struct {
	Mode       uint32 `json:"mode"`
	SizeBytes  int64  `json:"size_bytes"`
	ModifiedAt string `json:"modified_at"`
}

type Action struct {
	Class string `json:"class"`
	// CandidateRoot is the candidate this action belongs to: the path the
	// class selected, of which this action is one entry in the expansion.
	//
	// It exists because safety gating is candidate-atomic. Apply must evaluate
	// a gate once for a whole target and then act on all of its expansion or
	// none of it, and it cannot do that unless the plan says which actions
	// belong together. Reconstructing the grouping from path prefixes at apply
	// time would be a guess: candidates within one class can nest.
	CandidateRoot string `json:"candidate_root"`
	// Scope distinguishes the two kinds of action a candidate can expand into.
	// The default, omitted, is the candidate's own tree, and every such action
	// lies inside the candidate root. "administrative" is the SPEC §11.1
	// deregistration half of a whole-worktree candidate: the worktree's
	// administrative directory lives inside its repository, not under the
	// worktree, so these actions are deliberately outside the candidate root
	// and are the one exception to containment.
	//
	// It is a field rather than an inference because apply must never guess
	// which of two safety rules an action falls under, and because a plan that
	// contains no such action omits the member entirely and digests exactly as
	// it did before the field existed.
	Scope string `json:"scope,omitempty"`
	// ExpectedAdministrativeRoot binds a judged directory unit to the exact
	// registration that native Git owns, without scheduling its files again.
	ExpectedAdministrativeRoot string   `json:"expected_administrative_root,omitempty"`
	Path                       string   `json:"path"`
	Operation                  string   `json:"operation"`
	FilesystemIdentity         string   `json:"expected_filesystem_device"`
	TargetIdentity             Identity `json:"target_identity"`
	Metadata                   Metadata `json:"metadata"`
}

type Limits struct {
	MaxActionItems     int      `json:"max_action_items"`
	MaxActionBytes     int64    `json:"max_action_bytes"`
	PlannedActionItems int      `json:"planned_action_items"`
	PlannedActionBytes int64    `json:"planned_action_bytes"`
	Truncated          bool     `json:"truncated"`
	Reasons            []string `json:"reasons"`
}

type ConfigBinding struct {
	Source string  `json:"source"`
	Digest string  `json:"digest"`
	Commit *string `json:"commit"`
	Clean  *bool   `json:"clean"`
}

type ClassCounts struct {
	DeferredReasons     map[string]int `json:"deferred_reasons,omitempty"`
	AdmissionRejections map[string]int `json:"admission_rejections,omitempty"`
	MatchedCandidates   int            `json:"matched_candidates"`
	EligibleCandidates  int            `json:"eligible_candidates"`
	PlannedCandidates   int            `json:"planned_candidates"`
	PlannedActions      int            `json:"planned_actions"`
	VanishedCandidates  int            `json:"vanished_candidates"`
	Truncated           bool           `json:"truncated"`
	TruncationReasons   []string       `json:"truncation_reasons"`
}

// BoundedBatch is present only on an unattended bounded-progress artifact.
// It does not claim that the full eligible set fit in one run. It says the
// opposite explicitly while recording that every selected candidate is fully
// represented and may be applied as one reviewed operational batch.
type BoundedBatch struct {
	Mode                       string                       `json:"mode"`
	SourceProjectionTruncated  bool                         `json:"source_projection_truncated"`
	SelectionOrder             string                       `json:"selection_order"`
	CandidateBytesBasis        string                       `json:"candidate_bytes_basis"`
	SelectedCandidatesComplete bool                         `json:"selected_candidates_complete"`
	EligibleSetComplete        bool                         `json:"eligible_set_complete"`
	BacklogRemaining           bool                         `json:"backlog_remaining"`
	SelectedCandidates         int                          `json:"selected_candidates"`
	DeferredCandidates         int                          `json:"deferred_candidates"`
	SelectedCandidateBytes     int64                        `json:"selected_candidate_bytes"`
	DeferredCandidateBytes     int64                        `json:"deferred_candidate_bytes"`
	StopReasons                []string                     `json:"stop_reasons"`
	NextRun                    string                       `json:"next_run"`
	Classes                    map[string]BoundedBatchClass `json:"classes"`
}

type BoundedBatchClass struct {
	// Retained-recovery targets have their own authorization and byte basis,
	// separate from the evaluated candidate set and its backlog.
	SelectedRecoveryTargets int   `json:"selected_recovery_targets,omitempty"`
	SelectedRecoveryBytes   int64 `json:"selected_recovery_bytes,omitempty"`
	EligibleCandidates      int   `json:"eligible_candidates"`
	SelectedCandidates      int   `json:"selected_candidates"`
	DeferredCandidates      int   `json:"deferred_candidates"`
	SelectedCandidateBytes  int64 `json:"selected_candidate_bytes"`
	DeferredCandidateBytes  int64 `json:"deferred_candidate_bytes"`
	// SelectedCandidateOrder records the planner's digest-bound root order for
	// largest-first batches. Apply validates this sequence rather than trying
	// to reconstruct selection from mutable post-expansion filesystem sizes.
	SelectedCandidateOrder []string `json:"selected_candidate_order,omitempty"`
	StopReasons            []string `json:"stop_reasons"`
}

// ReviewAcknowledgement records, inside the frozen plan, that a person
// approved specific candidates of a review class. It is part of the artifact
// and therefore part of its digest: the approval travels with the plan into
// apply and into the journal, and cannot be attached to a plan afterwards.
type ReviewAcknowledgement struct {
	Class          string `json:"class"`
	AcknowledgedBy string `json:"acknowledged_by"`
	IssuedAt       string `json:"issued_at"`
	DocumentDigest string `json:"document_digest"`
	// Candidates are the approved candidate roots this plan actually admitted,
	// which is not necessarily every path the document approved: one that has
	// since failed a gate, changed identity, or vanished is not here.
	Candidates []string `json:"candidates"`
	// Identities are the device and inode each admitted candidate had on the
	// signed sheet. The sheet's identity check runs before the plan expands a
	// candidate into actions, so a directory swapped at the same path in
	// between would otherwise be planned under an approval given to another.
	// Build refuses a plan whose action on a candidate root targets a different
	// identity, and apply compares them again before it lets an acknowledgement
	// authorise removing a whole worktree.
	Identities []AcknowledgedIdentity `json:"identities,omitempty"`
}

// AcknowledgedIdentity is the directory a person approved at a path.
type AcknowledgedIdentity struct {
	Path   string `json:"path"`
	Device string `json:"device"`
	Inode  string `json:"inode"`
}

// AcknowledgedIdentityFault says why acknowledgement does not bind the plan's
// action on candidate's root, or returns "" when it does: the plan records the
// approved identity, holds an action on the root itself, and that action
// targets the approved device and inode.
func AcknowledgedIdentityFault(artifact Artifact, acknowledgement ReviewAcknowledgement, candidate string) string {
	var approved *AcknowledgedIdentity
	for index := range acknowledgement.Identities {
		if acknowledgement.Identities[index].Path == candidate {
			approved = &acknowledgement.Identities[index]
		}
	}
	if approved == nil {
		return "the plan records no approved identity for it"
	}
	planned := false
	for _, action := range artifact.Actions {
		if action.Class != acknowledgement.Class || action.Path != candidate {
			continue
		}
		planned = true
		if action.TargetIdentity.Device != approved.Device || action.TargetIdentity.Inode != approved.Inode {
			return fmt.Sprintf("it was approved as device %s inode %s and planned as device %s inode %s, so the path named a different directory when the plan was written", approved.Device, approved.Inode, action.TargetIdentity.Device, action.TargetIdentity.Inode)
		}
	}
	if !planned {
		return "the plan holds no action on the candidate root itself"
	}
	return ""
}

type Artifact struct {
	SchemaVersion        string                       `json:"schema_version"`
	HostID               string                       `json:"host_id"`
	Class                string                       `json:"class"`
	AdapterID            string                       `json:"adapter_id"`
	AdapterVersion       string                       `json:"adapter_version"`
	HostctlMajorVersion  string                       `json:"hostctl_major_version"`
	CreatedAt            string                       `json:"created_at"`
	ExpiresAt            string                       `json:"expires_at"`
	Prescription         ConfigBinding                `json:"prescription"`
	CapabilityDigest     string                       `json:"capability_digest"`
	StorageClasses       []string                     `json:"storage_classes"`
	ClassSelectorDigests map[string]string            `json:"class_selector_digests"`
	ClassCounts          map[string]ClassCounts       `json:"class_counts"`
	Pressure             *eval.PressureEvidence       `json:"pressure,omitempty"`
	AgeSelections        map[string]eval.AgeSelection `json:"age_selections,omitempty"`
	Actions              []Action                     `json:"actions"`
	Limits               Limits                       `json:"limits"`
	// Batch is omitted from ordinary attended plans. A truncated attended plan
	// remains review-only; only storage auto can request this explicit bounded
	// progress projection.
	Batch *BoundedBatch `json:"batch,omitempty"`
	// ReviewAcknowledgements is omitted entirely when no review class
	// contributed, so a plan that predates the mechanism digests identically.
	ReviewAcknowledgements []ReviewAcknowledgement `json:"review_acknowledgements,omitempty"`
	// RecoveryAuthorizations is omitted when no recovery was planned, so
	// plans without recovery actions digest exactly as before.
	RecoveryAuthorizations []RecoveryAuthorization `json:"recovery_authorizations,omitempty"`
	Digest                 string                  `json:"digest,omitempty"`
	// selectionOrder is an implementation binding used while an in-process
	// automatic run promotes a bounded batch. It is deliberately not serialized
	// separately: the resulting batch carries the order in its digest-bound
	// metadata, while ordinary plans retain their historical shape.
	selectionOrder string
}

type BuildInput struct {
	// EffectiveUID supplies the planning identity in tests. Production uses os.Geteuid.
	EffectiveUID func() int
	// MeasureDirectory is a deterministic accounting test seam; production uses
	// the bounded streaming measurement below. It never supplies a safety verdict.
	MeasureDirectory func(context.Context, string) (int64, error)
	HostID           string
	AdapterID        string
	AdapterVersion   string
	HostctlVersion   string
	Now              time.Time
	Source           contract.Config
	Storage          *config.Storage
	Capabilities     contract.CapabilitySet
	Reports          map[string]eval.Report
	Pressure         *eval.PressureEvidence
	// Acknowledgements are the operator confirmations presented for review
	// classes, keyed by class name, already restricted to candidates that
	// still pass the class's gates and still have the identity that was
	// approved. A review class with no binding contributes no actions, exactly
	// as before.
	Acknowledgements map[string]review.Binding
	// Recoveries are authorised retained-recovery targets per class, already
	// checked against live identity and state. Absent classes plan none.
	Recoveries map[string][]RecoveryTarget
}

func planningTimeout(storage *config.Storage) time.Duration {
	if storage != nil && storage.Automatic.PlanningTimeoutSeconds != nil {
		return time.Duration(*storage.Automatic.PlanningTimeoutSeconds) * time.Second
	}
	return classPlanTimeout
}

func Build(input BuildInput) (Artifact, error) {
	return BuildContext(context.Background(), input)
}

// BuildContext carries one class-wide planning deadline through every
// candidate expansion. Individual filesystem walks retain bounded entry and
// depth limits. A candidate whose walk stops on a limit or on this deadline is
// deferred whole, never planned partially; any other walk failure is an error.
func BuildContext(parent context.Context, input BuildInput) (Artifact, error) {
	if parent == nil {
		parent = context.Background()
	}
	uid := os.Geteuid()
	if input.EffectiveUID != nil {
		uid = input.EffectiveUID()
	}
	measure := input.MeasureDirectory
	if measure == nil {
		measure = apparentTreeBytesContext
	}
	ctx, cancel := context.WithTimeout(parent, planningTimeout(input.Storage))
	defer cancel()
	if input.HostID == "" || input.Storage == nil || input.Source.Source == nil || input.Source.Digest == nil {
		return Artifact{}, fmt.Errorf("plan binding is incomplete")
	}
	created := input.Now.UTC().Truncate(time.Second)
	capabilityDigest, err := input.Capabilities.StableDigest()
	if err != nil {
		return Artifact{}, fmt.Errorf("canonicalize capabilities: %w", err)
	}
	classNames := make([]string, 0, len(input.Storage.Classes))
	for name := range input.Storage.Classes {
		classNames = append(classNames, name)
	}
	sort.Strings(classNames)
	artifact := Artifact{
		SchemaVersion: SchemaVersion, HostID: input.HostID, Class: "storage",
		AdapterID: input.AdapterID, AdapterVersion: input.AdapterVersion,
		HostctlMajorVersion: major(input.HostctlVersion), CreatedAt: created.Format(time.RFC3339),
		ExpiresAt:        created.Add(time.Duration(input.Storage.Plans.MaxAgeMinutes) * time.Minute).Format(time.RFC3339),
		Prescription:     ConfigBinding{Source: *input.Source.Source, Digest: *input.Source.Digest, Commit: input.Source.Commit, Clean: input.Source.Clean},
		CapabilityDigest: capabilityDigest, StorageClasses: classNames, ClassSelectorDigests: map[string]string{}, ClassCounts: map[string]ClassCounts{}, Actions: []Action{}, Pressure: input.Pressure,
		Limits: Limits{MaxActionItems: input.Storage.Automatic.MaxItems, MaxActionBytes: AutomaticByteLimit(input.Storage, input.Pressure), Reasons: []string{}},
	}
	artifact.selectionOrder = effectiveSelectionOrder(input.Storage, input.Pressure)
	if input.Pressure != nil {
		artifact.AgeSelections = make(map[string]eval.AgeSelection, len(classNames))
	}
	for _, className := range classNames {
		if err := ctx.Err(); err != nil {
			return Artifact{}, fmt.Errorf("class %s planning: %w", className, err)
		}
		report, ok := input.Reports[className]
		if !ok {
			return Artifact{}, fmt.Errorf("class %s was not evaluated", className)
		}
		if report.State == "indeterminate" {
			// The class could not be evaluated (unreadable root, incomplete
			// discovery). A sibling that failed a sentinel is withheld by eval
			// without flipping class state; those eligible peers still plan.
			return Artifact{}, fmt.Errorf("class %s evaluation is indeterminate", className)
		}
		artifact.ClassSelectorDigests[className] = report.SelectorDigest
		artifact.ClassCounts[className] = ClassCounts{AdmissionRejections: report.AdmissionRejections, MatchedCandidates: report.MatchedCandidates, EligibleCandidates: report.EligibleCandidates, VanishedCandidates: report.VanishedCandidates, TruncationReasons: []string{}}
		if input.Pressure != nil {
			artifact.AgeSelections[className] = eval.SelectAge(input.Storage.Classes[className], input.Pressure)
		}
	}
	for _, className := range classNames {
		report := input.Reports[className]
		paths := make([]string, 0, len(report.Candidates))
		candidatePaths := make(map[string]struct{}, len(report.Candidates))
		for _, candidate := range report.Candidates {
			paths = append(paths, candidate.Path)
			candidatePaths[candidate.Path] = struct{}{}
		}
		class := input.Storage.Classes[className]
		if class.Eligibility == "review" {
			// A review class contributes nothing unless a person said so, in
			// writing, for these exact candidates. That is the whole difference
			// between review and auto, and it is enforced here rather than in
			// the gates: every gate already passed, which is why these
			// candidates are on the sheet at all.
			binding, acknowledged := input.Acknowledgements[className]
			if !acknowledged || len(binding.Approved) == 0 {
				counts := artifact.ClassCounts[className]
				counts.VanishedCandidates = report.VanishedCandidates
				artifact.ClassCounts[className] = counts
				input.Reports[className] = report
				continue
			}
			admitted := []string{}
			for _, retained := range report.Retained {
				if retained.Reason != "eligibility_review" {
					continue
				}
				if _, ok := binding.Approved[filepath.Clean(retained.Path)]; !ok {
					continue
				}
				admitted = append(admitted, retained.Path)
			}
			sort.Strings(admitted)
			paths = append(paths, admitted...)
			candidatePaths = make(map[string]struct{}, len(admitted))
			for _, path := range admitted {
				candidatePaths[path] = struct{}{}
			}
			counts := artifact.ClassCounts[className]
			counts.EligibleCandidates = len(admitted)
			artifact.ClassCounts[className] = counts
			identities := make([]AcknowledgedIdentity, 0, len(admitted))
			for _, path := range admitted {
				approved := binding.Approved[filepath.Clean(path)]
				identities = append(identities, AcknowledgedIdentity{Path: path, Device: approved.Device, Inode: approved.Inode})
			}
			artifact.ReviewAcknowledgements = append(artifact.ReviewAcknowledgements, ReviewAcknowledgement{
				Class: className, AcknowledgedBy: binding.AcknowledgedBy, IssuedAt: binding.IssuedAt,
				DocumentDigest: binding.DocumentDigest, Candidates: admitted, Identities: identities,
			})
		}
		// Sub-actions prune destroyable descendants of *retained* candidates,
		// which for a review class would touch candidates nobody acknowledged.
		// A review class contributes only what was signed for.
		if class.Eligibility != "review" {
			for _, retained := range report.Retained {
				subPaths, err := retainedSubActionsContext(ctx, retained.Path, class.HandlerParameters.SubActions, &report)
				if err != nil {
					return Artifact{}, fmt.Errorf("class %s retained sub-actions: %w", className, err)
				}
				paths = append(paths, subPaths...)
			}
		}
		sizes, err := selectionSizesUsing(ctx, report.Candidates, class, class.Eligibility, artifact.selectionOrder, measure)
		if err != nil {
			return Artifact{}, fmt.Errorf("class %s selection sizes: %w", className, err)
		}
		sortPaths(paths, candidatePaths, sizes, class.Eligibility, artifact.selectionOrder)
		classItems := 0
		classBytes := int64(0)
		orderedPaths := unique(paths)
		if class.Handler == "bounded_tree" && uid != 0 {
			counts := artifact.ClassCounts[className]
			orderedPaths, err = filterStickyTargets(ctx, orderedPaths, candidatePaths, &report, &counts, uint32(uid))
			if err != nil {
				return Artifact{}, fmt.Errorf("class %s sticky ownership: %w", className, err)
			}
			if report.EligibleCandidates != input.Reports[className].EligibleCandidates {
				report.CheckEligibleFloor(class.Coverage.MinEligibleItems)
				if report.State == "drift" {
					input.Reports[className] = report
					return Artifact{}, fmt.Errorf("class %s: %w", className, ErrAdmissionCoverage)
				}
			}
			artifact.ClassCounts[className] = counts
		}
		for pathIndex, path := range orderedPaths {
			var actions []Action
			var err error
			destroysWorktree := class.Handler == "worktree_reclaim" && class.Destroy != nil && class.Destroy.Scope == "worktree"
			// Directory candidates are one apply action. Per-entry expansion
			// spent the apply-time budget probing tens of thousands of cache
			// blobs and never deleted the tree. worktree_artifacts already
			// planned this way; bounded_tree and whole-worktree reclaim now
			// do too. Judged removal owns native deregistration; nonjudged
			// administrative actions retain their existing per-entry form.
			planDirectoryUnit := class.Handler == "worktree_artifacts" || class.Handler == "bounded_tree" || destroysWorktree
			if planDirectoryUnit {
				unitCtx, cancelUnit := measureBudget(ctx, admissionMeasureCap, 2)
				actions, err = expandRootContextUsing(unitCtx, className, path, &report, measure)
				cancelUnit()
			} else {
				actions, err = expandContext(ctx, className, path, &report)
			}
			if planDirectoryUnit && measurementDeferrable(parent, err) {
				// Unknown total bytes cannot fit a finite byte ceiling. Defer
				// this whole candidate and keep planning its smaller siblings.
				limitClass(&artifact, className, CandidateMeasurementOverflow)
				countDeferredCandidates(&artifact, className, CandidateMeasurementOverflow, []string{path}, candidatePaths)
				continue
			}
			if err != nil {
				return Artifact{}, fmt.Errorf("class %s target %s: %w", className, path, err)
			}
			// The administrative directory is deregistered after the tree, never
			// before: the reverse order would manufacture an unregistered
			// worktree-shaped directory that this class can then never touch
			// again, so a crash would strand precisely what it exists to remove
			// (SPEC §11.1). Measure its bounded expansion for both policies:
			// nonjudged plans retain the entries, while judged native removal
			// binds its root and charges the same bytes on the directory unit.
			var adminActions []Action
			if destroysWorktree && !class.EphemeralReclaim() {
				leftover, leftoverErr := vcs.UnregisteredLeftoverContext(ctx, path)
				if leftoverErr != nil {
					return Artifact{}, fmt.Errorf("class %s target %s leftover probe: %w", className, path, leftoverErr)
				}
				if leftover {
					// Vanished admin dirs are why leftovers exist. Do not
					// fail the class plan trying to expand them.
				} else {
					admin, adminErr := vcs.AdminDirContext(ctx, path)
					if adminErr != nil {
						return Artifact{}, fmt.Errorf("class %s target %s admin dir: %w", className, path, adminErr)
					}
					adminActions, adminErr = expandContext(ctx, className, admin, &report)
					if adminErr != nil {
						return Artifact{}, fmt.Errorf("class %s target %s admin expand: %w", className, path, adminErr)
					}
					for i := range adminActions {
						adminActions[i].CandidateRoot, adminActions[i].Scope = path, ScopeAdministrative
					}
					if class.Judgment != nil {
						if len(actions) != 1 || actions[0].Path != path || actions[0].Operation != "remove_directory" {
							return Artifact{}, fmt.Errorf("class %s target %s judged worktree is not a directory unit", className, path)
						}
						actions[0].ExpectedAdministrativeRoot = admin
						// Keep the same conservative total byte charge. Admin
						// entries are measured and validated, but native removal
						// owns them rather than spending action items on noops.
						for _, action := range adminActions {
							if action.Metadata.SizeBytes < 0 || actions[0].Metadata.SizeBytes > math.MaxInt64-action.Metadata.SizeBytes {
								return Artifact{}, fmt.Errorf("class %s target %s administrative byte total overflow", className, path)
							}
							actions[0].Metadata.SizeBytes += action.Metadata.SizeBytes
						}
						adminActions = nil
					} else {
						actions = append(actions, adminActions...)
					}
				}
			}
			if len(actions) == 0 {
				continue
			}
			expansionBytes := int64(0)
			for _, action := range actions {
				if action.Metadata.SizeBytes < 0 || expansionBytes > math.MaxInt64-action.Metadata.SizeBytes {
					return Artifact{}, fmt.Errorf("class %s target %s byte total overflow", className, path)
				}
				expansionBytes += action.Metadata.SizeBytes
			}
			collapsed := false
			collapseToDirectoryUnit := func() (bool, error) {
				if len(actions) == 1 && actions[0].ExpectedAdministrativeRoot != "" {
					return false, nil
				}
				if collapsed || expansionBytes > artifact.Limits.MaxActionBytes {
					return collapsed, nil
				}
				treeEnd := len(actions) - len(adminActions) - 1
				collapsible := treeEnd >= 0 &&
					actions[treeEnd].Operation == "remove_directory" &&
					actions[treeEnd].Path == path
				if _, isCandidate := candidatePaths[path]; !collapsible || !isCandidate {
					return false, nil
				}
				unit, unitErr := expandRootContextUsing(ctx, className, path, &report, measure)
				if unitErr != nil {
					return false, fmt.Errorf("class %s target %s directory unit: %w", className, path, unitErr)
				}
				if len(unit) == 0 {
					return false, nil
				}
				// The complete per-entry expansion above is the authority for the
				// compact unit's regular-file byte charge. Do not re-walk and risk
				// admitting a partial measurement under the byte ceiling.
				treeBytes := int64(0)
				for _, action := range actions[:treeEnd+1] {
					if !os.FileMode(action.Metadata.Mode).IsRegular() {
						continue
					}
					if action.Metadata.SizeBytes < 0 || treeBytes > math.MaxInt64-action.Metadata.SizeBytes {
						return false, fmt.Errorf("class %s target %s compact byte total overflow", className, path)
					}
					treeBytes += action.Metadata.SizeBytes
				}
				unit[0].Metadata.SizeBytes = treeBytes
				unitBytes := treeBytes
				for _, action := range adminActions {
					if action.Metadata.SizeBytes < 0 || unitBytes > math.MaxInt64-action.Metadata.SizeBytes {
						return false, fmt.Errorf("class %s target %s administrative byte total overflow", className, path)
					}
					unitBytes += action.Metadata.SizeBytes
				}
				actions, expansionBytes = append(unit, adminActions...), unitBytes
				collapsed = true
				return true, nil
			}
			// A target is admitted whole or not at all. expand orders an expansion
			// deepest-first, so its last action is the removal of the target itself:
			// admitting a prefix would authorise emptying a directory while keeping
			// the directory, and would count that target as planned. A budget is a
			// reason to plan fewer targets, never to plan half of one.
			if len(actions) > artifact.Limits.MaxActionItems || expansionBytes > artifact.Limits.MaxActionBytes {
				// An eligible directory candidate whose only offence is entry count is
				// still one reviewable unit: collapse it to a single directory-unit
				// removal, the same representation worktree_artifacts always uses and
				// apply already executes candidate-atomically. Item overflow otherwise
				// leaves the candidate unplannable for as long as it exists, which on a
				// live host means the largest trees — the ones reclaim is for — are
				// exactly the ones never reclaimed. The byte ceiling is not negotiable
				// by representation: a tree over max_action_bytes stays skipped.
				//
				// A whole-worktree candidate ends its own tree with the worktree
				// directory and then continues into the administrative directory.
				// collapseToDirectoryUnit preserves that normative order.
				wasCollapsed, collapseErr := collapseToDirectoryUnit()
				if collapseErr != nil {
					return Artifact{}, collapseErr
				}
				if !wasCollapsed || len(actions) > artifact.Limits.MaxActionItems || expansionBytes > artifact.Limits.MaxActionBytes {
					// This target cannot fit an empty budget either, so stopping here
					// would block every later target for as long as it exists. Skip it,
					// and say so with its own reason: the budget is too small for this
					// target rather than merely used up.
					limitClass(&artifact, className, "candidate_exceeds_limit")
					countDeferredCandidates(&artifact, className, "candidate_exceeds_limit", []string{path}, candidatePaths)
					continue
				}
			}
			if classItems+len(actions) > artifact.Limits.MaxActionItems {
				// The candidate fits an empty budget but not the remainder. Prefer
				// the already-supported directory-unit representation when it lets
				// the whole candidate fit; otherwise stop loudly at the class cap.
				wasCollapsed, collapseErr := collapseToDirectoryUnit()
				if collapseErr != nil {
					return Artifact{}, collapseErr
				}
				if !wasCollapsed || classItems+len(actions) > artifact.Limits.MaxActionItems {
					limitClass(&artifact, className, "max_action_items")
					countDeferredCandidates(&artifact, className, "max_action_items", orderedPaths[pathIndex:], candidatePaths)
					break
				}
			}
			if expansionBytes > artifact.Limits.MaxActionBytes-classBytes {
				limitClass(&artifact, className, "max_action_bytes")
				countDeferredCandidates(&artifact, className, "max_action_bytes", orderedPaths[pathIndex:], candidatePaths)
				break
			}
			if artifact.Limits.PlannedActionBytes > math.MaxInt64-expansionBytes {
				return Artifact{}, fmt.Errorf("class %s target %s planned byte total overflow", className, path)
			}
			artifact.Actions = append(artifact.Actions, actions...)
			artifact.Limits.PlannedActionBytes += expansionBytes
			classItems += len(actions)
			classBytes += expansionBytes
			counts := artifact.ClassCounts[className]
			counts.PlannedActions += len(actions)
			if _, isCandidate := candidatePaths[path]; isCandidate {
				counts.PlannedCandidates++
			}
			artifact.ClassCounts[className] = counts
		}
		authorised := map[string]bool{}
		recoveries := input.Recoveries[className]
		for targetIndex, target := range recoveries {
			unitCtx, cancelUnit := measureBudget(ctx, admissionMeasureCap, 2)
			actions, err := expandRootContextUsing(unitCtx, className, target.Path, &report, measure)
			cancelUnit()
			if measurementDeferrable(parent, err) {
				// A recovery target is not an evaluated candidate, so its
				// deferral is counted as a recovery, never as candidate backlog.
				limitClass(&artifact, className, CandidateMeasurementOverflow)
				countRecoveriesDeferred(&artifact, className, 1)
				continue
			}
			if err != nil {
				return Artifact{}, fmt.Errorf("class %s recovery %s: %w", className, target.Path, err)
			}
			if len(actions) != 1 || actions[0].Operation != "remove_directory" {
				continue
			}
			actions[0].Scope = target.Scope
			bytes := actions[0].Metadata.SizeBytes
			if bytes < 0 {
				return Artifact{}, fmt.Errorf("class %s recovery %s has negative byte size", className, target.Path)
			}
			if classItems+1 > artifact.Limits.MaxActionItems {
				limitClass(&artifact, className, "max_action_items")
				countRecoveriesDeferred(&artifact, className, len(recoveries)-targetIndex)
				break
			}
			if bytes > artifact.Limits.MaxActionBytes-classBytes {
				limitClass(&artifact, className, "max_action_bytes")
				countRecoveriesDeferred(&artifact, className, 1)
				continue
			}
			if artifact.Limits.PlannedActionBytes > math.MaxInt64-bytes {
				return Artifact{}, fmt.Errorf("class %s recovery %s planned byte total overflow", className, target.Path)
			}
			artifact.Actions = append(artifact.Actions, actions...)
			artifact.Limits.PlannedActionBytes += bytes
			classItems++
			classBytes += bytes
			counts := artifact.ClassCounts[className]
			counts.PlannedActions++
			counts.PlannedCandidates++
			artifact.ClassCounts[className] = counts
			if key := target.Authorization.Recovery + "\x00" + target.Authorization.Decision; !authorised[key] {
				authorised[key] = true
				artifact.RecoveryAuthorizations = append(artifact.RecoveryAuthorizations, target.Authorization)
			}
		}
		counts := artifact.ClassCounts[className]
		counts.VanishedCandidates = report.VanishedCandidates
		artifact.ClassCounts[className] = counts
		input.Reports[className] = report
	}
	// Admission budgets remain per class. Execution has one deadline, so a
	// class-name prefix must not spend it on small files before large trees.
	// Keep every candidate expansion intact and preserve its internal order.
	if artifact.selectionOrder == selectionOrderLargest {
		orderCandidateGroupsByBytes(artifact.Actions, input.Storage)
	}
	artifact.Limits.PlannedActionItems = len(artifact.Actions)
	// An approval binds a directory, not a path. Checked on the finished plan,
	// because a candidate is identified again each time it is expanded.
	for _, acknowledgement := range artifact.ReviewAcknowledgements {
		for _, identity := range acknowledgement.Identities {
			for _, action := range artifact.Actions {
				if action.Class == acknowledgement.Class && action.Path == identity.Path &&
					(action.TargetIdentity.Device != identity.Device || action.TargetIdentity.Inode != identity.Inode) {
					return Artifact{}, fmt.Errorf("class %s target %s: %s; run storage review again", acknowledgement.Class, identity.Path, AcknowledgedIdentityFault(artifact, acknowledgement, identity.Path))
				}
			}
		}
	}
	artifact.Digest, err = Digest(artifact)
	if err != nil {
		return Artifact{}, fmt.Errorf("canonicalize plan: %w", err)
	}
	return artifact, nil
}

const (
	selectionOrderLegacy  = "candidate_path_lexicographic"
	selectionOrderLargest = "largest_candidate_bytes"
)

// effectiveSelectionOrder uses largest-first for automatic runs unless the
// prescription explicitly asks for lexicographic order. Review plans stay
// path-ordered in sortPaths. Pressure tier does not change the order: a warn
// or idle auto tick still has to spend its window on the largest complete
// units.
func effectiveSelectionOrder(storage *config.Storage, pressure *eval.PressureEvidence) string {
	if storage != nil && storage.Automatic.SelectionOrder == selectionOrderLegacy {
		return selectionOrderLegacy
	}
	return selectionOrderLargest
}

func sortPaths(paths []string, candidatePaths map[string]struct{}, sizes map[string]int64, eligibility, order string) {
	if order != selectionOrderLargest || eligibility != "auto" {
		sort.Strings(paths)
		return
	}
	sort.SliceStable(paths, func(i, j int) bool {
		_, leftCandidate := candidatePaths[paths[i]]
		_, rightCandidate := candidatePaths[paths[j]]
		if leftCandidate != rightCandidate {
			return leftCandidate
		}
		if leftCandidate && sizes[paths[i]] != sizes[paths[j]] {
			return sizes[paths[i]] > sizes[paths[j]]
		}
		return paths[i] < paths[j]
	})
}

func selectionSizesUsing(ctx context.Context, candidates []eval.Candidate, class config.Class, eligibility, order string, measure func(context.Context, string) (int64, error)) (map[string]int64, error) {
	sizes := make(map[string]int64, len(candidates))
	measureTree := order == selectionOrderLargest && eligibility == "auto" &&
		class.Handler == "worktree_reclaim" && class.Destroy != nil && class.Destroy.Scope == "worktree" && class.Age.Source == "self"
	// Ranking grants no removal authority, so it may use lower bounds, but it
	// must not spend the deadline admission needs. The whole sizing phase gets
	// at most a third of the remaining planning time.
	phase, cancelPhase := measureBudget(ctx, 1<<62, 3)
	defer cancelPhase()
	for _, candidate := range candidates {
		size := candidate.SizeBytes
		if measureTree && phase.Err() == nil {
			one, cancelOne := measureBudget(phase, selectionMeasureCap, 1)
			measured, err := measure(one, candidate.Path)
			cancelOne()
			switch {
			case err == nil, boundedfs.EntryLimit(err):
				// A lower bound may rank candidates, but admission below requires
				// a complete measurement before charging the byte budget.
				size = measured
			case errors.Is(err, context.DeadlineExceeded):
				// Too slow to rank: keep the evaluation's lower bound. Admission
				// measures it again under its own budget, or defers it.
			default:
				return nil, fmt.Errorf("measure %s: %w", candidate.Path, err)
			}
		}
		sizes[candidate.Path] = size
	}
	return sizes, nil
}

// Check whole removal targets before the first budget cutoff. Bounded batch
// promotion counts every remaining report candidate as selected or deferred.
func filterStickyTargets(ctx context.Context, paths []string, candidates map[string]struct{}, report *eval.Report, counts *ClassCounts, uid uint32) ([]string, error) {
	skipped := map[string]bool{}
	kept := paths[:0]
	for _, path := range paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		conflict, err := stickyConflict(path, uid)
		// Leave disappeared targets to expansion's vanished-candidate accounting.
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		if conflict {
			skipped[path] = true
			if _, ok := candidates[path]; ok {
				counts.EligibleCandidates--
				delete(candidates, path)
			}
			continue
		}
		kept = append(kept, path)
	}
	if len(skipped) > 0 {
		counts.AdmissionRejections = maps.Clone(counts.AdmissionRejections)
		if counts.AdmissionRejections == nil {
			counts.AdmissionRejections = map[string]int{}
		}
		counts.AdmissionRejections[StickyOwnership] += len(skipped)
		report.AdmissionRejections = counts.AdmissionRejections
		report.Candidates = slices.DeleteFunc(slices.Clone(report.Candidates), func(c eval.Candidate) bool { return skipped[c.Path] })
		report.EligibleCandidates = len(report.Candidates)
	}
	return kept, nil
}

func stickyConflict(path string, uid uint32) (bool, error) {
	parent, err := os.Stat(filepath.Dir(path))
	if err != nil {
		return false, err
	}
	if parent.Mode()&os.ModeSticky == 0 {
		return false, nil
	}
	entry, err := os.Lstat(path)
	if err != nil {
		return false, err
	}
	dir, dirOK := parent.Sys().(*syscall.Stat_t)
	stat, entryOK := entry.Sys().(*syscall.Stat_t)
	if !dirOK || !entryOK {
		return false, fmt.Errorf("ownership unavailable for %s", path)
	}
	return stickyOwnershipConflict(uid, dir.Uid, stat.Uid), nil
}

func stickyOwnershipConflict(uid, dirOwner, entryOwner uint32) bool {
	return uid != 0 && uid != dirOwner && uid != entryOwner
}

func expandRootContextUsing(ctx context.Context, class, root string, report *eval.Report, measure func(context.Context, string) (int64, error)) ([]Action, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	info, err := os.Lstat(root)
	if err != nil {
		if eval.RecordVanished(report, root, err) {
			return nil, nil
		}
		return nil, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nil, fmt.Errorf("lstat identity unavailable")
	}
	operation := "remove_file"
	if info.IsDir() {
		operation = "remove_directory"
	}
	device := strconv.FormatUint(uint64(stat.Dev), 10)
	size := info.Size()
	if info.IsDir() {
		walked, walkErr := measure(ctx, root)
		if walkErr != nil {
			return nil, walkErr
		}
		size = walked
	}
	return []Action{{
		Class:              class,
		CandidateRoot:      root,
		Path:               root,
		Operation:          operation,
		FilesystemIdentity: device,
		TargetIdentity:     Identity{device, strconv.FormatUint(uint64(stat.Ino), 10)},
		Metadata:           Metadata{uint32(info.Mode()), size, info.ModTime().UTC().Format(time.RFC3339Nano)},
	}}, nil
}

// Tests lower this to prove an incomplete measurement cannot undercharge
// the automatic byte budget.
var directoryUnitMeasureLimit = boundedfs.MaxWorktreeEntries

func apparentTreeBytesContext(ctx context.Context, root string) (int64, error) {
	var total int64
	err := boundedfs.Walk(ctx, root, directoryUnitMeasureLimit, boundedfs.MaxDepth, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return fmt.Errorf("inspect %s while measuring directory unit: %w", path, err)
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		if info.Size() < 0 || total > math.MaxInt64-info.Size() {
			return fmt.Errorf("directory unit byte total overflow at %s", path)
		}
		total += info.Size()
		return nil
	})
	if err != nil {
		if errors.Is(err, boundedfs.ErrLimit) {
			return total, fmt.Errorf("measure directory unit %s: traversal_limit_exceeded: %w", root, err)
		}
		return 0, fmt.Errorf("measure directory unit %s: %w", root, err)
	}
	return total, nil
}

func expandContext(ctx context.Context, class, root string, report *eval.Report) ([]Action, error) {
	var actions []Action
	rootVanished := false
	err := boundedfs.Walk(ctx, root, boundedfs.MaxEntries, boundedfs.MaxDepth, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if eval.RecordVanished(report, path, walkErr) {
				if path == root {
					rootVanished = true
					return fs.SkipAll
				}
				return nil
			}
			return walkErr
		}
		info, err := os.Lstat(path)
		if err != nil {
			if eval.RecordVanished(report, path, err) {
				if path == root {
					rootVanished = true
				}
				return nil
			}
			return err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return fmt.Errorf("lstat identity unavailable")
		}
		operation := "remove_file"
		if info.IsDir() {
			operation = "remove_directory"
		}
		device := strconv.FormatUint(uint64(stat.Dev), 10)
		actions = append(actions, Action{Class: class, CandidateRoot: root, Path: path, Operation: operation, FilesystemIdentity: device, TargetIdentity: Identity{device, strconv.FormatUint(uint64(stat.Ino), 10)}, Metadata: Metadata{uint32(info.Mode()), info.Size(), info.ModTime().UTC().Format(time.RFC3339Nano)}})
		return nil
	})
	if err != nil {
		if errors.Is(err, boundedfs.ErrLimit) {
			return nil, fmt.Errorf("expand directory %s: traversal_limit_exceeded: %w", root, err)
		}
		return nil, err
	}
	if rootVanished {
		return nil, nil
	}
	sort.SliceStable(actions, func(i, j int) bool {
		depthI := len(strings.Split(filepath.Clean(actions[i].Path), string(filepath.Separator)))
		depthJ := len(strings.Split(filepath.Clean(actions[j].Path), string(filepath.Separator)))
		if depthI == depthJ {
			return actions[i].Path < actions[j].Path
		}
		return depthI > depthJ
	})
	return actions, nil
}

func retainedSubActionsContext(ctx context.Context, root string, subActions []config.SubAction, report *eval.Report) ([]string, error) {
	var paths []string
	for _, action := range subActions {
		if action.Type != "prune_matching_descendants" {
			return nil, fmt.Errorf("unknown sub-action type %q", action.Type)
		}
		err := boundedfs.Walk(ctx, root, boundedfs.MaxEntries, boundedfs.MaxDepth, func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				if eval.RecordVanished(report, path, walkErr) {
					return nil
				}
				return walkErr
			}
			if path == root {
				return nil
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			for _, pattern := range action.RelativeGlobs {
				matched, err := filepath.Match(pattern, rel)
				if err != nil {
					return err
				}
				if matched {
					paths = append(paths, path)
					if entry.IsDir() {
						return filepath.SkipDir
					}
					break
				}
			}
			return nil
		})
		if err != nil {
			if errors.Is(err, boundedfs.ErrLimit) {
				return nil, fmt.Errorf("retained sub-actions directory %s: traversal_limit_exceeded: %w", root, err)
			}
			return nil, err
		}
	}
	return unique(paths), nil
}

// digest and writeCanonical delegate to internal/canonical, which owns the RFC
// 8785 rule for both sides of the plan/apply boundary. They stay here as named
// package functions because the canonicalization contract is pinned from this
// package's tests (golden_test.go).
func digest(value any) (string, error) { return canonical.Digest(value) }

func writeCanonical(out *bytes.Buffer, value any) error { return canonical.Write(out, value) }

// Digest recomputes an artifact's digest over its own content with the digest
// member omitted, which is exactly what apply must do to a plan it read off
// disk. Exported so validation cannot reimplement it.
func Digest(artifact Artifact) (string, error) {
	artifact.Digest = ""
	return digest(artifact)
}

func limitClass(artifact *Artifact, className, reason string) {
	limit(&artifact.Limits, reason)
	counts := artifact.ClassCounts[className]
	counts.Truncated = true
	for _, existing := range counts.TruncationReasons {
		if existing == reason {
			artifact.ClassCounts[className] = counts
			return
		}
	}
	counts.TruncationReasons = append(counts.TruncationReasons, reason)
	artifact.ClassCounts[className] = counts
}

func limit(limits *Limits, reason string) {
	limits.Truncated = true
	for _, existing := range limits.Reasons {
		if existing == reason {
			return
		}
	}
	limits.Reasons = append(limits.Reasons, reason)
}

func unique(values []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(values))
	for _, value := range values {
		if !seen[value] {
			seen[value] = true
			out = append(out, value)
		}
	}
	return out
}

func major(version string) string {
	version = strings.TrimPrefix(version, "v")
	if at := strings.IndexByte(version, '.'); at >= 0 {
		return version[:at]
	}
	return version
}

// AutomaticByteLimit scales the throughput ceiling to the observed deficit.
// It changes neither age selection nor any candidate or final deletion gate.
// The cleanup goal does not raise this ceiling: above the SLO target, normal
// ticks retain automatic.max_bytes_gib even while working toward a higher goal.
func AutomaticByteLimit(storage *config.Storage, pressure *eval.PressureEvidence) int64 {
	limit := int64(storage.Automatic.MaxBytesGiB * (1 << 30))
	if pressure != nil && storage.Headroom.TargetFreeGiB > 0 {
		deficit := int64(storage.Headroom.TargetFreeGiB*(1<<30)) - pressure.FreeBytes
		if deficit > limit {
			limit = deficit
		}
	}
	return limit
}

// CandidateGroupBytes is the conservative byte charge frozen into a complete
// candidate expansion. It is independent of live producers at apply time.
func CandidateGroupBytes(actions []Action) int64 {
	var total int64
	for _, action := range actions {
		// Build has already checked each expansion for overflow.
		total += action.Metadata.SizeBytes
	}
	return total
}

func orderCandidateGroupsByBytes(actions []Action, storage *config.Storage) {
	type group struct {
		actions   []Action
		bytes     int64
		automatic bool
	}
	var groups []group
	for start := 0; start < len(actions); {
		end := start + 1
		for end < len(actions) && actions[end].Class == actions[start].Class && actions[end].CandidateRoot == actions[start].CandidateRoot {
			end++
		}
		items := append([]Action(nil), actions[start:end]...)
		groups = append(groups, group{items, CandidateGroupBytes(items), storage.Classes[items[0].Class].Eligibility == "auto"})
		start = end
	}
	sort.SliceStable(groups, func(i, j int) bool {
		left, right := groups[i], groups[j]
		if left.automatic != right.automatic {
			return left.automatic
		}
		if left.automatic && left.bytes != right.bytes {
			return left.bytes > right.bytes
		}
		if left.actions[0].Class != right.actions[0].Class {
			return left.actions[0].Class < right.actions[0].Class
		}
		return left.actions[0].CandidateRoot < right.actions[0].CandidateRoot
	})
	offset := 0
	for _, group := range groups {
		offset += copy(actions[offset:], group.actions)
	}
}

func countRecoveriesDeferred(artifact *Artifact, className string, n int) {
	if n <= 0 {
		return
	}
	counts := artifact.ClassCounts[className]
	if counts.DeferredReasons == nil {
		counts.DeferredReasons = map[string]int{}
	}
	counts.DeferredReasons[RecoveryOutsideBatch] += n
	artifact.ClassCounts[className] = counts
}

func countDeferredCandidates(artifact *Artifact, className, reason string, paths []string, candidates map[string]struct{}) {
	counts := artifact.ClassCounts[className]
	for _, path := range paths {
		if _, ok := candidates[path]; !ok {
			continue
		}
		if counts.DeferredReasons == nil {
			counts.DeferredReasons = map[string]int{}
		}
		counts.DeferredReasons[reason]++
	}
	artifact.ClassCounts[className] = counts
}
