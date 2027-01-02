package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Git-on-my-level/hostctl/internal/judgment"
	"github.com/Git-on-my-level/hostctl/internal/recovery"
	"github.com/Git-on-my-level/hostctl/internal/removalrefusal"
	"github.com/Git-on-my-level/hostctl/internal/storage/darwinapfs"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/boundedfs"
	"github.com/Git-on-my-level/hostctl/internal/claims"
	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/lock"
	"github.com/Git-on-my-level/hostctl/internal/storage/apply"
	storageeval "github.com/Git-on-my-level/hostctl/internal/storage/eval"
	"github.com/Git-on-my-level/hostctl/internal/storage/model"
	storageplan "github.com/Git-on-my-level/hostctl/internal/storage/plan"
	"github.com/Git-on-my-level/hostctl/internal/storage/review"
	"github.com/Git-on-my-level/hostctl/internal/vcs"
	"github.com/Git-on-my-level/hostctl/internal/workspace"
)

// `storage apply --plan <path> --dry-run`.
//
// This pass implements the dry run only, and the dry run performs ZERO
// mutation: no file is created, written, removed or renamed, no lock inode is
// provisioned, no journal record is appended, no directory is made -- neither in
// the target tree nor in hostctl's own runtime area. Everything it reports about
// the lock and the journal is read by inspection, and anything it cannot observe
// without writing is reported as unobserved rather than discovered by writing.
//
// It answers exactly one question: given this frozen plan and the host as it is
// right now, what would apply do? That is the whole-plan verdict from
// apply.Validate, plus the per-action verdict from apply.Recheck against a fresh
// lstat of each literal path, plus what apply would find at the lock and journal
// inodes it would use.
//
// The mutating path below is deliberately separate from this dry-run result and
// its renderer. That keeps the established read half byte-stable while the write
// half uses the outcome vocabulary required by SPEC section 6.

// applyResult is the storage-apply.schema.json result.
type applyResult struct {
	// DryRun and Mutated are an explicit, machine-checkable statement that
	// nothing happened. A consumer never has to infer it from the absence of
	// evidence.
	DryRun     bool                    `json:"dry_run"`
	Mutated    bool                    `json:"mutated"`
	Plan       applyPlanIdentity       `json:"plan"`
	Validation applyValidation         `json:"validation"`
	Lock       applyLockObservation    `json:"lock"`
	Journal    applyJournalObservation `json:"journal"`
	Actions    []applyActionReport     `json:"actions"`
	Summary    applySummary            `json:"summary"`
	// WouldProceed answers the question the rest of this result only implies:
	// would a mutating apply, run right now, get as far as touching anything?
	// It is not summary.would_act, which is a rollup of the per-action re-check
	// and says nothing about whether apply could start. A plan can validate
	// cleanly and have twelve actions the gates permit while apply still refuses
	// because the class lock inode was never provisioned. Leaving a caller to
	// join validation, lock, and journal for itself is how one of them gets
	// forgotten, and the one most likely to be forgotten is the one that says
	// stop.
	WouldProceed bool `json:"would_proceed"`
	// Blockers names every reason WouldProceed is false, not the first. An
	// operator clearing them should see the whole list in one run.
	Blockers []string `json:"blockers"`
}

type applyPlanIdentity struct {
	Path           string   `json:"path"`
	Digest         string   `json:"digest"`
	CreatedAt      string   `json:"created_at"`
	ExpiresAt      string   `json:"expires_at"`
	ActionCount    int      `json:"action_count"`
	StorageClasses []string `json:"storage_classes"`
}

type applyValidation struct {
	Passed   bool           `json:"passed"`
	Refusals []applyRefusal `json:"refusals"`
}

// applyRefusal is one apply.Refusal rendered for the caller. Action index and
// path are null for whole-plan refusals; they are not omitted, because an absent
// field and a null field are different statements (SPEC §8).
type applyRefusal struct {
	Code        string  `json:"code"`
	Message     string  `json:"message"`
	ActionIndex *int    `json:"action_index"`
	Path        *string `json:"path"`
}

type applyLockObservation struct {
	Path         *string `json:"path"`
	State        string  `json:"state"`
	WouldAcquire bool    `json:"would_acquire"`
	Detail       string  `json:"detail"`
}

type applyJournalObservation struct {
	Path   *string `json:"path"`
	Exists bool    `json:"exists"`
	// UncertainPriorActions counts actions a previous run recorded as started
	// with no outcome. It is never negative: an absent or unreadable journal is
	// zero with exists false or a detail saying why, so a caller cannot mistake
	// "not known" for a count.
	UncertainPriorActions int    `json:"uncertain_prior_actions"`
	WouldAppend           bool   `json:"would_append"`
	Detail                string `json:"detail"`
}

type applyActionReport struct {
	Index     int    `json:"index"`
	Path      string `json:"path"`
	Operation string `json:"operation"`
	Decision  string `json:"decision"`
	// ResultIfUnacted is the SPEC §6 result vocabulary value this action would
	// carry if the run stopped here without performing a syscall. An action the
	// re-check would permit is `uncertain`, not `applied`: nothing was done.
	ResultIfUnacted string `json:"result_if_unacted"`
	Reason          string `json:"reason"`
}

type applySummary struct {
	Act           int `json:"act"`
	AlreadyAbsent int `json:"already_absent"`
	SkipGate      int `json:"skip_gate"`
	Indeterminate int `json:"indeterminate"`
	// WouldReclaimBytes sums the planned size of the actions that would be
	// performed, and only those. A skipped or absent target reclaims nothing, so
	// counting it here would overstate what apply is worth running for.
	WouldReclaimBytes int64 `json:"would_reclaim_bytes"`
	WouldAct          bool  `json:"would_act"`
}

// decisionIndeterminate is the fourth per-action decision, and it is this
// command's rather than apply.Recheck's: Recheck is only ever called with an
// observation, and an lstat that failed for any reason other than ENOENT is not
// an observation. "I could not look" is not "it is not there".
const decisionIndeterminate = "indeterminate"

// ApplyBudget bounds a mutating invocation. Nil or zero fields use the frozen
// plan's own ceilings; a negative numeric field forces a zero budget in tests.
// It is exposed on App only as a deterministic test seam; there is intentionally
// no argv that can raise or bypass a frozen limit.
type ApplyBudget struct {
	MaxItems  int
	MaxBytes  int64
	Deadline  time.Time
	MaxProbes int
}

type mutatingApplyResult struct {
	DryRun            bool                   `json:"dry_run"`
	Mutated           bool                   `json:"mutated"`
	MutationUncertain bool                   `json:"mutation_uncertain,omitempty"`
	Plan              applyPlanIdentity      `json:"plan"`
	Validation        applyValidation        `json:"validation"`
	Lock              mutatingLockReport     `json:"lock"`
	Journal           mutatingJournalReport  `json:"journal"`
	Actions           []mutatingActionReport `json:"actions"`
	Summary           mutatingApplySummary   `json:"summary"`
	Effectiveness     applyEffectiveness     `json:"effectiveness"`
}

type mutatingLockReport struct {
	Path     string `json:"path"`
	Acquired bool   `json:"acquired"`
	Detail   string `json:"detail"`
}

type mutatingJournalReport struct {
	Path   string `json:"path"`
	Opened bool   `json:"opened"`
	Closed bool   `json:"closed"`
	Detail string `json:"detail"`
	// Rotated says a journal for a different plan was retained aside and a
	// fresh one started, and RetainedPath is where the previous one went.
	Rotated      bool   `json:"rotated"`
	RetainedPath string `json:"retained_path,omitempty"`
	// UncertainPriorActions counts actions the retained journal recorded as
	// started with no outcome. They are reported, never assumed applied.
	UncertainPriorActions int `json:"uncertain_prior_actions"`
}

type mutatingActionReport struct {
	model.IgnoredDiscardCounts
	Index                int    `json:"index"`
	Path                 string `json:"path"`
	Operation            string `json:"operation"`
	Decision             string `json:"decision"`
	Result               string `json:"result"`
	MeasuredBytes        int64  `json:"measured_bytes"`
	MeasurementEstimated bool   `json:"measurement_estimated,omitempty"`
	// MeasuredPrivateBytes is the part of MeasuredBytes no clone shares: what
	// removal can actually free. Absent when the filesystem did not answer.
	MeasuredPrivateBytes *int64 `json:"measured_private_bytes,omitempty"`
	Reason               string `json:"reason"`
	class                string
}

type mutatingApplySummary struct {
	model.IgnoredDiscardCounts
	Applied               int   `json:"applied"`
	AlreadyAbsent         int   `json:"already_absent"`
	SkippedGate           int   `json:"skipped_gate"`
	SkippedInUse          int   `json:"skipped_in_use"`
	Uncertain             int   `json:"uncertain"`
	Failed                int   `json:"failed"`
	MeasuredBytes         int64 `json:"measured_reclaimed_bytes"`
	EstimatedMeasurements int   `json:"estimated_measurements,omitempty"`
	// MeasuredPrivateBytes sums the applied actions whose private size was
	// answered; PrivateUnmeasured counts the applied actions that were not.
	MeasuredPrivateBytes int64 `json:"measured_private_reclaimed_bytes"`
	PrivateUnmeasured    int   `json:"private_unmeasured_actions"`
	ObservedBytes        int64 `json:"observed_reclaimed_bytes"`
	ToleranceBytes       int64 `json:"reclaim_tolerance_bytes"`
}

type applyEffectiveness struct {
	FreeBytesBefore       int64 `json:"free_bytes_before"`
	FreeBytesAfter        int64 `json:"free_bytes_after"`
	ProtectedReserveBytes int64 `json:"protected_reserve_bytes"`
	BelowReserve          bool  `json:"below_reserve"`
	Effective             bool  `json:"effective"`
}

func (a *App) runStorageApply(request Request, source config.Source, envelope contract.Envelope) (contract.Envelope, int) {
	// SPEC §8: the side effect class is declared by the command shape, before and
	// independently of whether anything is performed. Without --dry-run the
	// caller asked for the mutating command, and the refusal says so.
	if !request.DryRun {
		envelope.SideEffectClass = "local_operational_write"
	}
	// SPEC §9: apply requires a ready prescription source, and the refusal is the
	// config exit. This is checked before anything else so a host with a broken
	// prescription gets the same answer from apply as from plan and doctor.
	if source.Identity.State != "ready" {
		notReadyNextActions(&envelope, request, source, true)
		return envelope, envelope.Fail(contract.ExitConfig, "config_not_ready", "applying a plan requires a ready config source", contract.ConfigStateDetails(source.Identity))
	}
	if !request.DryRun {
		return a.runMutatingStorageApply(request, source, envelope)
	}

	// SPEC §6: the plan file is read once into memory before validation, and no
	// later change to that file is followed. Everything below judges these bytes.
	data, err := os.ReadFile(request.PlanPath)
	if err != nil {
		return envelope, envelope.Fail(contract.ExitConfig, "apply_plan_unreadable", "the plan artifact could not be read", map[string]any{"plan": request.PlanPath, "error": err.Error()})
	}
	artifact, err := decodePlanArtifact(data)
	if err != nil {
		return envelope, envelope.Fail(contract.ExitConfig, "apply_plan_malformed", "the plan artifact is not a decodable storage plan", map[string]any{"plan": request.PlanPath, "error": err.Error()})
	}
	// A frozen plan is applied whole or not at all (SPEC §6), so --class here is
	// an assertion about the artifact rather than a filter on it: it names the
	// policy class the caller believes this plan is about.
	if request.Class != "" && !stringSliceContains(artifact.StorageClasses, request.Class) {
		return envelope, envelope.Fail(contract.ExitRefusal, "apply_class_not_in_plan", "the plan does not include the requested policy class", map[string]any{"class": request.Class, "storage_classes": artifact.StorageClasses})
	}

	shared, err := lock.AcquireShared()
	if err != nil {
		return envelope, envelope.Fail(contract.ExitRefusal, "shared_lock_unavailable", "M0 shared advisory lock could not be acquired", map[string]any{"error": err.Error()})
	}
	defer shared.Close()

	observation, probeErr := a.Storage.Observe()
	if probeErr != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "storage_probe_failed", "storage capacity facts could not be verified", map[string]any{"adapter": a.Storage.AdapterID(), "error": probeErr.Error()})
	}
	capabilities := a.Storage.Capabilities(&observation, nil, a.Now())
	if validationErr := contract.ValidateCapabilities(capabilities, contract.StorageBaselines, a.Now()); validationErr != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "capability_schema_invalid", "adapter capability projection violated its assurance schema", map[string]any{"error": validationErr.Error()})
	}

	acknowledgedCandidates, acknowledgementRefusals := acknowledgedWorktreeCandidates(artifact, source.Storage, false, a.Now())
	refusals := apply.Validate(artifact, apply.ValidateInput{
		HostID:         pointerValue(envelope.Host.ID),
		Class:          "storage",
		AdapterID:      observation.AdapterID,
		AdapterVersion: observation.AdapterVersion,
		HostctlVersion: Version,
		ConfigState:    source.Identity.State,
		ConfigDigest:   pointerValue(source.Identity.Digest),
		Capabilities:   capabilities,
		// A dry run requires no reclaim capability, because it reclaims nothing.
		// Naming class_apply here would refuse every dry run on every host for as
		// long as apply is unimplemented, which would hide exactly the per-action
		// report this command exists to produce. The capability a mutating apply
		// will require is reported as a warning instead, so the gap between "this
		// is what apply would do" and "apply may run at all" stays visible.
		RequiredCapabilities: nil,
		AllowWorktreeDestroy: supportsWorktreeApply(a.Storage),
		// The same classes a mutating `storage apply` accepts, so a plan it
		// refuses is refused here too. Validating as storage auto would made
		// the dry run report would_proceed for a plan apply then refused.
		WorktreeClasses:                applyWorktreeClasses(source.Storage, false),
		UnjudgedWorktreeClasses:        unjudgedWorktreeClasses(source.Storage, false),
		AcknowledgedWorktreeCandidates: acknowledgedCandidates,
		AcknowledgementRefusals:        acknowledgementRefusals,
		Now:                            a.Now(),
	})

	// SPEC §6: a command that combines config with a host probe re-reads and
	// re-hashes the config after the probe, and a change produces no claim.
	if exit, changed := a.confirmConfigUnchanged(&envelope, request, source, "the plan was checked against the host"); changed {
		return envelope, exit
	}

	result := applyResult{
		DryRun:  true,
		Mutated: false,
		Plan: applyPlanIdentity{
			Path: request.PlanPath, Digest: artifact.Digest,
			CreatedAt: artifact.CreatedAt, ExpiresAt: artifact.ExpiresAt,
			ActionCount: len(artifact.Actions), StorageClasses: nonNilStrings(artifact.StorageClasses),
		},
		Validation: applyValidation{Passed: len(refusals) == 0, Refusals: renderRefusals(artifact, refusals)},
		Actions:    []applyActionReport{},
	}
	// The lock and journal are observed either way. An operator whose plan was
	// refused still needs to know whether the class is locked and whether a
	// previous run left uncertain actions behind: those are host facts, and they
	// were established before the refusal was known.
	result.Lock = observeApplyLock("storage", result.Validation.Passed)
	result.Journal = observeApplyJournal("storage", result.Validation.Passed && len(artifact.Actions) > 0)
	if result.Journal.UncertainPriorActions > 0 {
		envelope.Warnings = append(envelope.Warnings, contract.Warn("apply_journal_uncertain_actions",
			"a previous apply recorded actions as started with no outcome; they are resolved only by re-checking their exact targets",
			map[string]any{"journal": result.Journal.Path, "uncertain_prior_actions": result.Journal.UncertainPriorActions}))
	}
	if capability, ok := capabilities["class_apply"]; !ok || capability.Status != "supported" || !capability.Executable {
		envelope.Warnings = append(envelope.Warnings, contract.Warn("apply_capability_unavailable",
			"this dry run reports what apply would do, but the capability a mutating apply requires is not satisfactory on this host",
			map[string]any{"capability": "class_apply", "status": capabilityStatus(capabilities, "class_apply")}))
	}

	if !result.Validation.Passed {
		// Whole-plan gates decide the plan, so no per-action work is done: an
		// action list computed from a plan that may not be acted on would read as
		// authorisation it is not. Each refusal keeps its own plan_* code.
		result.WouldProceed, result.Blockers = applyReadiness(result, capabilities)
		envelope.Result = result
		envelope.OK = false
		nextStoragePlan(&envelope)
		envelope.Errors = append(envelope.Errors, contract.Message{
			Code: "apply_refused", Message: "the plan may not be applied", Details: map[string]any{"refusals": result.Validation.Refusals},
		})
		return envelope, contract.ExitRefusal
	}

	result.Actions, result.Summary = recheckActions(artifact)
	result.WouldProceed, result.Blockers = applyReadiness(result, capabilities)
	envelope.Result = result
	// A dry run that discovers every action would be skipped still ran. What it
	// found belongs in the result, not in the exit code.
	return envelope, contract.ExitOK
}

func (a *App) runMutatingStorageApply(request Request, source config.Source, envelope contract.Envelope) (contract.Envelope, int) {
	data, err := os.ReadFile(request.PlanPath)
	if err != nil {
		return envelope, envelope.Fail(contract.ExitConfig, "apply_plan_unreadable", "the plan artifact could not be read", map[string]any{"plan": request.PlanPath, "error": err.Error()})
	}
	artifact, err := decodePlanArtifact(data)
	if err != nil {
		return envelope, envelope.Fail(contract.ExitConfig, "apply_plan_malformed", "the plan artifact is not a decodable storage plan", map[string]any{"plan": request.PlanPath, "error": err.Error()})
	}
	return a.applyStorageArtifact(storageApplyInput{Request: request, Source: source, Envelope: envelope, Artifact: artifact, Caller: explicitStorageApply{PlanPath: request.PlanPath}})
}

// storageApplyInput is one mutating apply of a decoded plan artifact.
type storageApplyInput struct {
	Context  context.Context
	Request  Request
	Source   config.Source
	Envelope contract.Envelope
	Artifact storageplan.Artifact
	Caller   storageApplyCaller
}

// storageApplyCaller is who asked for the mutating apply. There are two
// callers, and each fixes three things together: the plan identity the result
// reports, who owns the exclusive class lock, and whether auto's allowances (a
// bounded batch, the auto-eligible worktree classes) apply. Each caller is its
// own type, so those three cannot disagree.
type storageApplyCaller interface {
	storageApplyCaller()
}

// explicitStorageApply is `storage apply --plan PATH`. Apply takes the
// exclusive class lock itself after whole-plan validation and releases it when
// the run finishes.
type explicitStorageApply struct {
	PlanPath string
}

// automaticStorageApply is `storage auto` applying the plan it has just frozen
// in process; the result reports inProcessPlanOrigin as the plan path. It runs
// under the class lock auto took for planning, so planning and applying share
// one acquisition, and that lock stays auto's to release.
type automaticStorageApply struct {
	ClassLock *lock.Exclusive
}

func (explicitStorageApply) storageApplyCaller()  {}
func (automaticStorageApply) storageApplyCaller() {}

// applyStorageArtifact is the mutating apply body shared by `storage apply`
// and `storage auto`. It runs in four phases: admission (admitStorageApply),
// the class lock and journal (lockStorageApply), the per-action loop that
// re-checks, gates (candidateSafetyVerdict), journals and removes each action,
// and the final classification (storageApplyExit, finishMutatingApply).
func (a *App) applyStorageArtifact(input storageApplyInput) (contract.Envelope, int) {
	batch := *a
	batch.Storage = storageProbeBatch(a.Storage)
	a = &batch
	request, source, envelope, artifact := input.Request, input.Source, input.Envelope, input.Artifact
	// origin, automatic and held are the caller's facts as the phases read
	// them. held is the lock auto already holds, or nil until apply takes it.
	var origin string
	var automatic bool
	var held *lock.Exclusive
	switch caller := input.Caller.(type) {
	case explicitStorageApply:
		origin = caller.PlanPath
	case automaticStorageApply:
		origin, automatic, held = inProcessPlanOrigin, true, caller.ClassLock
	default:
		// Both callers name themselves; a missing caller is a programming error
		// caught before anything is read or locked.
		panic(fmt.Sprintf("applyStorageArtifact: unknown caller %T", input.Caller))
	}
	result := mutatingApplyResult{
		DryRun:     false,
		Plan:       applyPlanIdentity{Path: origin, Digest: artifact.Digest, CreatedAt: artifact.CreatedAt, ExpiresAt: artifact.ExpiresAt, ActionCount: len(artifact.Actions), StorageClasses: nonNilStrings(artifact.StorageClasses)},
		Validation: applyValidation{Refusals: []applyRefusal{}},
		Actions:    []mutatingActionReport{},
	}
	before, admitted, exit := a.admitStorageApply(request, source, artifact, automatic, &envelope, &result)
	if !admitted {
		return envelope, exit
	}

	held, journal, ready, exit := a.lockStorageApply(artifact, automatic, held, &envelope, &result)
	if !ready {
		return envelope, exit
	}

	if !automatic {
		// A frozen apply does not evaluate whole classes. Record capacity only
		// rather than treating its selected paths as whole-class observations.
		recordGrowthHistory(&envelope, before, a.Now(), nil)
	}

	budget := deriveApplyBudget(a.ApplyBudget, artifact)
	remove := a.ApplyRemove
	if remove == nil {
		remove = os.Remove
	}
	applyRemaining := budget.Deadline.Sub(a.Now())
	if applyRemaining < 0 {
		applyRemaining = 0
	}
	applyParent, cancelApply := applyDeadlineContext(input.Context, applyRemaining)
	defer cancelApply()
	// A directory unit is one remove_directory action whose path is the
	// candidate root and which stands for the whole tree beneath it. Apply may
	// execute it recursively only when no other action of the same candidate
	// lies inside that tree: a per-entry sibling would race the recursive
	// removal, and its own recorded inode identity could never be re-checked.
	//
	// A whole-worktree candidate is the case that made the earlier
	// sole-action test too narrow. Its expansion is the tree followed by the
	// administrative directory's own per-entry actions, which live outside the
	// tree and are still individually pinned, so the tree is still nobody
	// else's business. Refusing to collapse it left every worktree with more
	// entries than max_items permanently unplannable.
	candidateDirectoryUnit, candidateOtherInTree := directoryUnitCandidates(artifact)
	processed, authorizedBytes, probes := 0, int64(0), 0
	limitedReason := ""
	// Safety gating is candidate-atomic. A candidate expands into many actions,
	// and evaluating the gate per action lets one removal invalidate the verdict
	// for another action of the same candidate: removing a .gitignore first makes
	// a credential beneath it no longer ignored, so the ignored-content gate never
	// inspects it. A gate whose verdict can be invalidated by the same run that
	// consulted it is not a gate.
	//
	// The verdict is therefore computed once, against the candidate root rather
	// than the individual action path, and cached for every action of that
	// candidate. expand() emits a candidate's actions contiguously and
	// deepest-first, so the first action reaching DecisionAct triggers the probe
	// before any of that candidate's entries have been removed.
	candidateSafety := map[string]applySafetyVerdict{}
	// Active-claim documents are volatile host facts, not prescription state.
	// Plan already asked them, but apply asks again immediately before each new
	// candidate's candidate-atomic safety verdict. Reusing a class-wide snapshot
	// would let ownership that starts after an earlier candidate's check remain
	// invisible to a later destructive action in the same apply.
	administrativeRoots := plannedAdministrativeRoots(artifact)
	for index, action := range artifact.Actions {
		if reason := applyBudgetReason(budget, processed, authorizedBytes, probes, action, a.Now()); reason != "" {
			limitedReason = reason
			appendBudgetResults(&result, artifact.Actions[index:], index, reason)
			break
		}
		if a.ApplyBeforeAction != nil {
			a.ApplyBeforeAction(index, action)
		}
		report := mutatingActionReport{Index: index, Path: action.Path, Operation: action.Operation, class: action.Class}
		current, _ := a.resolveConfig(request.ConfigPath, envelope.Host.ID, a.Now())
		if configChanged(source, current) {
			report.Decision, report.Result = decisionIndeterminate, string(apply.ResultSkippedGate)
			report.Reason = "the prescription source changed before this action was re-checked"
		} else {
			probes++
			info, lstatErr := os.Lstat(action.Path)
			switch {
			case lstatErr != nil && errors.Is(lstatErr, fs.ErrNotExist):
				decision, reason := apply.Recheck(action, apply.Observed{Exists: false})
				report.Decision, report.Result, report.Reason = string(decision), string(decision.Result()), reason
			case lstatErr != nil:
				report.Decision, report.Result = decisionIndeterminate, string(apply.ResultSkippedGate)
				report.Reason = fmt.Sprintf("%s could not be examined: %v", action.Path, lstatErr)
			default:
				if reason := symlinkParentReason(action.Path); reason != "" {
					report.Decision, report.Result, report.Reason = string(apply.DecisionSkipGate), string(apply.ResultSkippedGate), reason
					break
				}
				directoryUnit := action.Operation == "remove_directory" && action.Path == action.CandidateRoot &&
					candidateDirectoryUnit[action.CandidateRoot] && !candidateOtherInTree[action.CandidateRoot]
				measureTimeout := applyStageTimeout(directoryUnit, budget.Deadline.Sub(a.Now()))
				measureCtx, cancelMeasure := applyDeadlineContext(applyParent, measureTimeout)
				measurement, measureErr := a.measureReclaimableDetail(measureCtx, action.Path, info, directoryUnit)
				measuredBytes := measurement.Apparent
				cancelMeasure()
				measurementEstimated := boundedfs.EntryLimit(measureErr)
				if measureErr != nil && !measurementEstimated {
					report.Decision, report.Result = string(apply.DecisionSkipGate), string(apply.ResultSkippedGate)
					if isApplyTimeout(measureErr) {
						report.Reason = applyTimeoutReason("bounded measurement", measureErr)
					} else {
						report.Reason = "bounded_measurement_failed: " + measureErr.Error()
					}
					break
				}
				if applyParent.Err() != nil || !a.Now().Before(budget.Deadline) {
					report.Decision, report.Result = string(apply.DecisionSkipGate), string(apply.ResultSkippedGate)
					report.Reason = applyTimeoutReason("bounded measurement", context.DeadlineExceeded)
					break
				}
				// Recursive measurement may be slow. Re-read the target and prescription
				// afterward, then run identity, claims and candidate safety checks below.
				if directoryUnit {
					current, _ = a.resolveConfig(request.ConfigPath, envelope.Host.ID, a.Now())
					if configChanged(source, current) {
						report.Decision, report.Result = decisionIndeterminate, string(apply.ResultSkippedGate)
						report.Reason = "the prescription source changed during directory measurement"
						break
					}
					info, lstatErr = os.Lstat(action.Path)
					if lstatErr != nil {
						report.Decision, report.Result = decisionIndeterminate, string(apply.ResultSkippedGate)
						report.Reason = fmt.Sprintf("target could not be re-examined after directory measurement: %v", lstatErr)
						break
					}
					if reason := symlinkParentReason(action.Path); reason != "" {
						report.Decision, report.Result, report.Reason = string(apply.DecisionSkipGate), string(apply.ResultSkippedGate), reason
						break
					}
				}
				if action.Scope == storageplan.ScopeAdministrative {
					report.Decision, report.Result = string(apply.DecisionSkipGate), string(apply.ResultSkippedGate)
					report.Reason = "worktree_admin_owned: registered worktree administrative state is owned by native Git; it is never unlinked separately"
					break
				}
				stat, ok := info.Sys().(*syscall.Stat_t)
				if !ok {
					report.Decision, report.Result = decisionIndeterminate, string(apply.ResultSkippedGate)
					report.Reason = fmt.Sprintf("%s has no lstat device and inode identity on this platform", action.Path)
				} else {
					decision, reason := apply.Recheck(action, apply.ObservedFromFileInfo(info, uint64(stat.Dev), uint64(stat.Ino)))
					report.Decision, report.Reason = string(decision), reason
					if decision == apply.DecisionAct {
						key := action.Class + "\x00" + action.CandidateRoot
						verdict, known := candidateSafety[key]
						if !known {
							verdict = a.candidateSafetyVerdict(applyParent, held, current, artifact, action, budget.Deadline)
							candidateSafety[key] = verdict
						}
						if !verdict.safe {
							report.Decision, report.Result = string(apply.DecisionSkipGate), string(apply.ResultSkippedGate)
							report.Reason = verdict.reason
							break
						}
						if action.ExpectedAdministrativeRoot != "" && (verdict.administrativeRoot == "" || filepath.Clean(action.ExpectedAdministrativeRoot) != filepath.Clean(verdict.administrativeRoot)) {
							report.Decision, report.Result = string(apply.DecisionSkipGate), string(apply.ResultSkippedGate)
							report.Reason = "worktree_administrative_scope_changed: the planned administrative root does not match the live registered worktree directory"
							break
						}
						if action.Scope == storageplan.ScopeAdministrative {
							plannedRoot := administrativeRoots[key]
							if plannedRoot == "" || verdict.administrativeRoot == "" || filepath.Clean(plannedRoot) != filepath.Clean(verdict.administrativeRoot) || (action.Path != verdict.administrativeRoot && !strings.HasPrefix(action.Path, strings.TrimSuffix(verdict.administrativeRoot, string(os.PathSeparator))+string(os.PathSeparator))) {
								report.Decision, report.Result = string(apply.DecisionSkipGate), string(apply.ResultSkippedGate)
								report.Reason = "worktree_administrative_scope_changed: the planned administrative expansion does not match the live registered worktree directory"
								break
							}
						}
						doRemove := remove
						judgedRemoval := false
						salvageBundle := ""
						retainedRecovery := false
						removalPin := ""
						var discarded, recoveryDiscarded model.IgnoredDiscardCounts
						var cancelRemove context.CancelFunc
						if directoryUnit {
							removeTimeout := applyStageTimeout(true, budget.Deadline.Sub(a.Now()))
							var removeCtx context.Context
							removeCtx, cancelRemove = applyDeadlineContext(applyParent, removeTimeout)
							if c := current.Storage.Classes[action.Class]; c.Destroy != nil {
								removeCtx = model.WithIgnoredSalvage(removeCtx, model.IgnoredSalvagePolicy{DiscardDisposable: c.Destroy.IgnoredDisposal == "credentials_and_symlinks", Discarded: &discarded, Enabled: c.Destroy.SalvageIgnored, MaxBytes: c.Destroy.SalvageIgnoredMaxBytes})
							}
							if a.ApplyRemoveDirectory != nil {
								doRemove = func(path string) error { return directoryRemovalFailure(a.ApplyRemoveDirectory(removeCtx, path)) }
							} else {
								// Never reuse the file-remove seam: os.Remove cannot
								// delete a tree and would spend apply-time failing
								// "directory not empty" on every unit.
								doRemove = func(path string) error {
									return directoryRemovalFailure(boundedfs.RemoveTree(removeCtx, path, info))
								}
							}
							if storageplan.IsRecoveryScope(action.Scope) {
								// A recovery is removed the way salvage would have removed it, never
								// by rm; an artifact inside one keeps the directory-unit removal.
								if action.Scope == storageplan.ScopeRecovery {
									doRemove = func(path string) error { return recovery.Remove(removeCtx, path) }
									if policy, compact := plannedCompaction(current, artifact, action); compact {
										class := current.Storage.Classes[action.Class]
										doRemove = func(path string) error {
											return recovery.Compact(removeCtx, path, policy.RegenerableNames, a.Now(), time.Duration(policy.CompactAfterHours)*time.Hour, policy.DisposableIgnored, a.compactionQuiescent(removeCtx, class, policy.RegenerableNames))
										}
									}
								}
							} else if class := current.Storage.Classes[action.Class]; class.EphemeralReclaim() {
								doRemove = func(path string) error {
									removed, err := vcs.RemoveEphemeralWorktreeContext(removeCtx, path, class.Destroy.SalvageRoot, a.Now(), func(ctx context.Context, admin string) error {
										fresh, _ := a.resolveConfig(request.ConfigPath, envelope.Host.ID, a.Now())
										if configChanged(source, fresh) {
											return errors.New("prescription changed during salvage")
										}
										if reason := symlinkParentReason(path); reason != "" {
											return errors.New(reason)
										}
										currentInfo, err := os.Lstat(path)
										if err != nil || !os.SameFile(info, currentInfo) {
											return errors.New("worktree identity changed during salvage")
										}
										if verdict := applyWorkspaceVerdict(held, fresh, path, a.Now()); !verdict.safe {
											return codedActivityGateError(verdict.code, verdict.reason)
										}
										if gate := storageeval.RecheckCandidateContext(ctx, path, class, a.Now(), artifact.Pressure); !gate.Passed {
											return activityRefusal(gate.Err)
										}
										if verdict := ephemeralWorktreeActivity(ctx, a.Storage, path, admin); !verdict.safe {
											return codedActivityGateError(verdict.code, verdict.reason)
										}
										return ctx.Err()
									})
									salvageBundle, removalPin = removed.Bundle, removed.Pin
									return err
								}
							} else {
								probeTimeout := applyStageTimeout(false, budget.Deadline.Sub(a.Now()))
								probeCtx, cancelProbe := applyDeadlineContext(applyParent, probeTimeout)
								linked, linkErr := vcs.IsLinkedWorktreeContext(probeCtx, action.Path)
								if linkErr != nil {
									cancelProbe()
									cancelRemove()
									report.Decision, report.Result = string(apply.DecisionSkipGate), string(apply.ResultSkippedGate)
									if isApplyTimeout(linkErr) {
										report.Reason = applyTimeoutReason("linked-worktree probe", linkErr)
									} else {
										report.Reason = fmt.Sprintf("linked-worktree marker could not be examined: %v", linkErr)
									}
									break
								}
								if linked {
									registered, regErr := vcs.IsRegisteredLinkedContext(probeCtx, action.Path)
									if regErr != nil {
										cancelProbe()
										cancelRemove()
										report.Decision, report.Result = string(apply.DecisionSkipGate), string(apply.ResultSkippedGate)
										if isApplyTimeout(regErr) {
											report.Reason = applyTimeoutReason("linked-worktree registry probe", regErr)
										} else {
											report.Reason = fmt.Sprintf("git worktree registry could not be examined: %v", regErr)
										}
										break
									}
									if !registered {
										reclaimDestroy := false
										if current.Storage != nil {
											if c, ok := current.Storage.Classes[action.Class]; ok {
												reclaimDestroy = c.Handler == "worktree_reclaim" && c.Destroy != nil && c.Destroy.Scope == "worktree"
											}
										}
										leftover := false
										var leftoverErr error
										if reclaimDestroy {
											leftover, leftoverErr = vcs.UnregisteredLeftoverContext(probeCtx, action.Path)
										}
										if leftoverErr != nil {
											cancelProbe()
											cancelRemove()
											report.Decision, report.Result = string(apply.DecisionSkipGate), string(apply.ResultSkippedGate)
											if isApplyTimeout(leftoverErr) {
												report.Reason = applyTimeoutReason("leftover-worktree probe", leftoverErr)
											} else {
												report.Reason = fmt.Sprintf("leftover worktree shape could not be examined: %v", leftoverErr)
											}
											break
										}
										if !leftover {
											cancelProbe()
											cancelRemove()
											report.Decision, report.Result = string(apply.DecisionSkipGate), string(apply.ResultSkippedGate)
											report.Reason = "a worktree-shaped directory the registry does not claim cannot be destroyed"
											break
										}
										// Missing registration cannot establish recoverable work. Never
										// let an old plan authorize rm of an unregistered tree.
										doRemove = func(string) error { return fmt.Errorf("worktree registration is absent; worktree kept") }
									} else {
										judged := false
										if current.Storage != nil {
											if c, ok := current.Storage.Classes[action.Class]; ok {
												judged = c.Judgment != nil
											}
										}
										if judged {
											judgedRemoval = true
											salvageRoot := ""
											salvageOpts := vcs.SalvageOptions{AllowDeliveredRemoval: true, IgnorableUntracked: current.Storage.Classes[action.Class].Destroy.IgnorableUntracked}
											if c := current.Storage.Classes[action.Class]; c.VcsSynced != nil {
												salvageOpts.Remote = c.VcsSynced.Remote
											}
											if c := current.Storage.Classes[action.Class]; c.Destroy != nil && c.Destroy.Salvage == "patch" {
												salvageRoot = c.Destroy.SalvageRoot
												if c.VcsSynced != nil {
													salvageOpts.Remote = c.VcsSynced.Remote
												}
											}
											if d := current.Storage.Classes[action.Class].Destroy; d.SalvageIgnored {
												salvageOpts.CaptureIgnored = func(ctx context.Context, path string) (map[string][]byte, error) {
													policy := model.IgnoredSalvage(ctx)
													policy.Enabled, policy.MaxBytes = true, d.SalvageIgnoredMaxBytes
													ctx = model.WithIgnoredSalvage(ctx, policy)
													return darwinapfs.CaptureNativeIgnoredSalvage(ctx, path, d.IgnoredCopiesOf == "primary_worktree")
												}
											}
											if d := current.Storage.Classes[action.Class].Destroy; d.IgnoredDisposal == "credentials_and_symlinks" {
												salvageOpts.DiscardIgnored = func(ctx context.Context, path string) (model.IgnoredDiscardCounts, error) {
													return darwinapfs.DiscardNativeIgnoredDisposable(ctx, path, d.IgnoredCopiesOf == "primary_worktree")
												}
											}
											salvageOpts.BeforeRemove = func(ctx context.Context, path string) error {
												fresh, _ := a.resolveConfig(request.ConfigPath, envelope.Host.ID, a.Now())
												if configChanged(source, fresh) {
													return fmt.Errorf("prescription changed during salvage")
												}
												return a.finalWorktreeGates(ctx, held, fresh, action)
											}
											salvageOpts.FinalContentActivity = func(ctx context.Context, path string) error {
												return a.finalWorktreeContentActivity(ctx, current, action)
											}
											if salvageRoot != "" {
												doRemove = func(path string) error {
													salvaged, err := vcs.RemoveLinkedJudgedSalvagingContext(removeCtx, path, salvageRoot, a.Now(), salvageOpts)
													salvageBundle = salvaged.Bundle
													retainedRecovery = !salvaged.Removed
													removalPin = salvaged.Pin
													recoveryDiscarded = salvaged.Discarded
													return err
												}
											} else {
												doRemove = func(path string) error {
													removed, err := vcs.RemoveLinkedDeliveredContext(removeCtx, path, salvageOpts)
													removalPin = removed.Pin
													return err
												}
											}
										} else {
											doRemove = func(path string) error {
												c := current.Storage.Classes[action.Class]
												opts := vcs.SalvageOptions{Remote: c.VcsSynced.Remote, BeforeRemove: func(ctx context.Context, path string) error { return a.finalWorktreeGates(ctx, held, current, action) }, FinalContentActivity: func(ctx context.Context, path string) error {
													return a.finalWorktreeContentActivity(ctx, current, action)
												}}
												removed, err := vcs.RemoveLinkedDeliveredContext(removeCtx, path, opts)
												removalPin = removed.Pin
												return err
											}
										}
									}
								}
								cancelProbe()
							}

						}
						if applyParent.Err() != nil || !a.Now().Before(budget.Deadline) {
							if cancelRemove != nil {
								cancelRemove()
							}
							report.Decision, report.Result = string(apply.DecisionSkipGate), string(apply.ResultSkippedGate)
							report.Reason = applyTimeoutReason("pre-mutation deadline", context.DeadlineExceeded)
							break
						}
						if current.Storage != nil {
							if class := current.Storage.Classes[action.Class]; class.Judgment != nil && !class.EphemeralReclaim() && action.Path == action.CandidateRoot && !storageplan.IsRecoveryScope(action.Scope) {
								gate := storageeval.RecheckCandidate(action.Path, class, a.Now())
								if !gate.Passed {
									if cancelRemove != nil {
										cancelRemove()
									}
									report.Decision, report.Result, report.Reason = string(apply.DecisionSkipGate), string(apply.ResultSkippedGate), gate.Reason
									break
								}
							}
						}
						// This complete safety walk is a gate, not an attempted
						// removal. Budget/deadline exhaustion keeps the whole tree.
						recoveryCheck := vcs.CheckRetainedRecoveryContext
						if current.Storage != nil && bundleExpiryAction(current.Storage.Classes[action.Class], action) {
							// Only an age-expiry class over a salvage root may
							// remove one whole patch bundle; a recovery, a path
							// inside a bundle, or a parent of one stays refused.
							recoveryCheck = func(ctx context.Context, path string) error {
								return vcs.CheckRetainedRecoveryWithContext(ctx, path, vcs.RecoveryCheck{ExpireBundle: true})
							}
						}
						if storageplan.IsRecoveryScope(action.Scope) {
							// The marker protects recoveries from every class; an
							// authorised recovery action passes only this narrower
							// check for its own recovery.
							recoveryCheck = func(ctx context.Context, path string) error {
								root, ok := recovery.RecoveryRoot(path)
								if !ok {
									return errors.New("recovery action target is in no retained recovery")
								}
								if err := recovery.CheckTarget(ctx, path, root, action.Scope == storageplan.ScopeRecovery); err != nil {
									return err
								}
								return checkRecoveryProtection(ctx, path, current.Storage.Classes[action.Class])
							}
						}
						if err := recoveryCheck(applyParent, action.Path); err != nil {
							if cancelRemove != nil {
								cancelRemove()
							}
							report.Decision, report.Result = string(apply.DecisionSkipGate), string(apply.ResultSkippedGate)
							if isApplyTimeout(err) {
								report.Reason = applyTimeoutReason("retained recovery safety probe", err)
							} else {
								report.Reason = "retained recovery safety probe incomplete: " + err.Error()
							}
							break
						}
						if directoryUnit && current.Storage != nil && current.Storage.Classes[action.Class].Handler == "worktree_artifacts" {
							marker, err := storageeval.CandidateProtectionMarker(applyParent, action.Path, current.Storage.Classes[action.Class])
							if err != nil || marker != "" {
								if cancelRemove != nil {
									cancelRemove()
								}
								report.Decision, report.Result = string(apply.DecisionSkipGate), string(apply.ResultSkippedGate)
								if err != nil {
									report.Reason = "candidate_gate_indeterminate: " + err.Error()
								} else {
									report.Reason = "protect_marker:" + marker
								}
								break
							}
						}
						started, recordErr := apply.StartedRecord(artifact.Digest, index, action, a.Now())
						if recordErr == nil {
							recordErr = journal.Append(started)
						}
						if recordErr != nil {
							if cancelRemove != nil {
								cancelRemove()
							}
							report.Result = string(apply.ResultUncertain)
							report.Reason = "journal start record was not durable; syscall was not attempted: " + recordErr.Error()
							result.Actions = append(result.Actions, report)
							result.Summary.Uncertain++
							appendStoppedResults(&result, artifact.Actions[index+1:], index+1, "journal failure stopped the run")
							return finishMutatingApply(envelope, result, held, journal, before, source, a, !automatic, contract.ExitOperational, "apply_journal_failed", report.Reason, "")
						}
						var refusalDigest string
						if judgedRemoval {
							// Bind any refusal to the state removal actually saw.
							if snap, err := judgment.Snapshot(context.Background(), action.Path); err == nil {
								refusalDigest = snap.StateDigest
							}
						}
						if err := held.Verify(); err != nil {
							if cancelRemove != nil {
								cancelRemove()
							}
							report.Decision, report.Result = string(apply.DecisionSkipGate), string(apply.ResultSkippedGate)
							report.Reason = "class lock no longer verifies; nothing removed: " + err.Error()
							break
						}
						removeErr := removalrefusal.Wrap(removalrefusal.Unknown, doRemove(action.Path))
						if cancelRemove != nil {
							cancelRemove()
						}
						if removeErr != nil {
							reportRemovalFailure(&result, &report, removeErr, salvageBundle)
							if judgedRemoval {
								if err := recordRemovalRefusal(action.Path, refusalDigest, removeErr, a.Now()); err != nil {
									report.Reason += "; the refusal could not be recorded: " + err.Error()
								}
							}
						} else {
							result.Mutated = true
							report.MeasuredBytes = measuredBytes
							report.MeasurementEstimated = measurementEstimated
							if measurement.PrivateKnown && !measurementEstimated {
								private := measurement.Private
								report.MeasuredPrivateBytes = &private
							}
							report.Result = string(apply.ResultApplied)
							if storageplan.IsRecoveryScope(action.Scope) {
								// Preserve the exact successful recovery gate in the
								// outcome journal, not the generic inode-check prose.
								report.Reason = verdict.reason
							}
							if !retainedRecovery {
								report.IgnoredDiscardCounts = discarded
							} else {
								report.IgnoredDiscardCounts = recoveryDiscarded
							}
							if removalPin != "" {
								report.Reason = "delivered tree removed without force; HEAD retained at " + removalPin
							}
							if salvageBundle != "" && retainedRecovery {
								report.MeasuredBytes = 0
								zero := int64(0)
								report.MeasuredPrivateBytes = &zero
								report.Reason = "active path reclaimed; complete registered recovery worktree retained at " + filepath.Join(salvageBundle, "worktree") + "; no disk bytes reclaimed"
							}
							if salvageBundle != "" && !retainedRecovery {
								// An archive moved within the volume frees nothing of its own;
								// the private split of the remainder is not measured.
								report.MeasuredPrivateBytes = nil
								info, err := os.Lstat(salvageBundle)
								if err != nil {
									report.MeasuredBytes = 0
								} else if preserved, err := a.measureReclaimable(applyParent, salvageBundle, info, true); err != nil {
									report.MeasuredBytes = 0
								} else {
									report.MeasuredBytes = max(0, measuredBytes-preserved)
								}
								if current.Storage.Classes[action.Class].EphemeralReclaim() {
									report.Reason += "; patch-only archive retained at " + salvageBundle
								} else {
									report.Reason += "; verified artifact archive retained at " + salvageBundle
								}
							}
							if judgedRemoval {
								_ = judgment.UpdateRefusal(action.Path, nil)
							}
						}
					} else {
						report.Result = string(decision.Result())
					}
				}
			}
		}
		if report.Result == string(apply.ResultSkippedGate) && knownInUseReason(report.Reason) {
			report.Result = string(apply.ResultSkippedInUse)
		}
		if report.MeasurementEstimated {
			report.Reason += "; measured_bytes estimated lower bound: entry limit reached"
		}
		outcome, recordErr := apply.OutcomeRecord(artifact.Digest, index, action, apply.Result(report.Result), report.MeasuredBytes, report.Reason, a.Now())
		if recordErr == nil {
			recordErr = journal.Append(outcome)
		}
		if recordErr != nil {
			reportOutcomeJournalFailure(&report, recordErr)
			result.Actions = append(result.Actions, report)
			addMutatingSummary(&result.Summary, report)
			appendStoppedResults(&result, artifact.Actions[index+1:], index+1, "journal failure stopped the run")
			return finishMutatingApply(envelope, result, held, journal, before, source, a, !automatic, contract.ExitOperational, "apply_journal_failed", recordErr.Error(), "")
		}
		result.Actions = append(result.Actions, report)
		addMutatingSummary(&result.Summary, report)
		processed++
		authorizedBytes += action.Metadata.SizeBytes
	}

	if limitedReason != "" {
		envelope.Limits.Limited, envelope.Limits.Reason = true, &limitedReason
	}
	exit, code, message := storageApplyExit(result, limitedReason, processed)
	return finishMutatingApply(envelope, result, held, journal, before, source, a, !automatic, exit, code, message, limitedReason)
}

// admitStorageApply is apply's admission phase. It refuses, before any lock
// is taken or any path is touched, a plan that does not include the requested
// class, a host whose capacity cannot be probed, an invalid capability
// projection, a prescription that changed during validation, and any
// whole-plan validation refusal. When it admits the plan it returns the
// capacity observation the run is measured against. When it refuses, the
// returned exit is the run's exit and envelope holds the refusal.
func (a *App) admitStorageApply(request Request, source config.Source, artifact storageplan.Artifact, automatic bool, envelope *contract.Envelope, result *mutatingApplyResult) (before model.Observation, admitted bool, exit int) {
	if request.Class != "" && !stringSliceContains(artifact.StorageClasses, request.Class) {
		appendStoppedResults(result, artifact.Actions, 0, "not attempted because the requested class is absent from the plan")
		envelope.Result = *result
		return before, false, envelope.Fail(contract.ExitRefusal, "apply_class_not_in_plan", "the plan does not include the requested policy class", map[string]any{"class": request.Class, "storage_classes": artifact.StorageClasses})
	}

	before, probeErr := a.Storage.Observe()
	if probeErr != nil {
		appendStoppedResults(result, artifact.Actions, 0, "not attempted because storage capacity could not be probed")
		envelope.Result = *result
		return before, false, envelope.Fail(contract.ExitOperational, "storage_probe_failed", "storage capacity facts could not be verified", map[string]any{"adapter": a.Storage.AdapterID(), "error": probeErr.Error()})
	}
	result.Effectiveness = applyEffectiveness{FreeBytesBefore: before.FreeBytes, FreeBytesAfter: before.FreeBytes, ProtectedReserveBytes: gibBytes(source.Storage.Headroom.ProtectedReserveGiB)}
	capabilities := a.Storage.Capabilities(&before, nil, a.Now())
	if validationErr := contract.ValidateCapabilities(capabilities, contract.StorageBaselines, a.Now()); validationErr != nil {
		appendStoppedResults(result, artifact.Actions, 0, "not attempted because the capability projection was invalid")
		envelope.Result = *result
		return before, false, envelope.Fail(contract.ExitOperational, "capability_schema_invalid", "adapter capability projection violated its assurance schema", map[string]any{"error": validationErr.Error()})
	}
	requiredCapabilities := []string{"class_apply"}
	if artifactRequiresStrictWorktreeSafety(artifact, source.Storage) {
		requiredCapabilities = append(requiredCapabilities, "worktree_reclaim")
	}
	acknowledgedCandidates, acknowledgementRefusals := acknowledgedWorktreeCandidates(artifact, source.Storage, automatic, a.Now())
	refusals := apply.Validate(artifact, apply.ValidateInput{
		HostID: pointerValue(envelope.Host.ID), Class: "storage",
		AdapterID: before.AdapterID, AdapterVersion: before.AdapterVersion,
		HostctlVersion: Version, ConfigState: source.Identity.State,
		ConfigDigest: pointerValue(source.Identity.Digest), Capabilities: capabilities,
		RequiredCapabilities: requiredCapabilities,
		AllowBoundedBatch:    automatic,
		AllowWorktreeDestroy: supportsWorktreeApply(a.Storage),
		WorktreeClasses:      applyWorktreeClasses(source.Storage, automatic),
		// Passed only so the refusal can name its cause.
		UnjudgedWorktreeClasses:        unjudgedWorktreeClasses(source.Storage, automatic),
		AcknowledgedWorktreeCandidates: acknowledgedCandidates,
		AcknowledgementRefusals:        acknowledgementRefusals,
		Now:                            a.Now(),
	})
	result.Validation = applyValidation{Passed: len(refusals) == 0, Refusals: renderRefusals(artifact, refusals)}
	if exit, changed := a.confirmConfigUnchanged(envelope, request, source, "the mutating plan was checked against the host"); changed {
		appendStoppedResults(result, artifact.Actions, 0, "not attempted because the prescription source changed during validation")
		envelope.Result = *result
		return before, false, exit
	}
	if len(refusals) != 0 {
		appendStoppedResults(result, artifact.Actions, 0, "not attempted because whole-plan validation refused the plan")
		envelope.Result, envelope.OK = *result, false
		envelope.Errors = append(envelope.Errors, contract.Message{Code: "apply_refused", Message: "the plan may not be applied", Details: map[string]any{"refusals": result.Validation.Refusals}})
		nextStoragePlan(envelope)
		return before, false, contract.ExitRefusal
	}
	return before, true, 0
}

// lockStorageApply is the step between admission and mutation. Unless the
// caller already holds it, it takes the exclusive storage class lock without
// waiting, then opens the plan's owner-only append journal, retaining aside a
// journal left by a different plan. A journal that cannot be opened safely
// releases a lock this apply took. It returns the lock and the open journal,
// or the exit the run ends with.
func (a *App) lockStorageApply(artifact storageplan.Artifact, automatic bool, held *lock.Exclusive, envelope *contract.Envelope, result *mutatingApplyResult) (_ *lock.Exclusive, _ *apply.Journal, ready bool, exit int) {
	if held == nil {
		var err error
		held, err = lock.AcquireExclusive("storage")
		if err != nil {
			message := "the exclusive storage class lock could not be acquired"
			if errors.Is(err, lock.ErrLockHeld) {
				message = "another process holds the storage class lock; apply refuses rather than waits"
			}
			path, _ := lock.LockPath("storage")
			result.Lock = mutatingLockReport{Path: path, Detail: message + ": " + err.Error()}
			result.Journal = mutatingJournalReport{Detail: "journal was not opened because the class lock was unavailable"}
			appendStoppedResults(result, artifact.Actions, 0, "not attempted because the class lock was unavailable")
			envelope.Result, envelope.OK = *result, false
			envelope.Errors = append(envelope.Errors, contract.Message{Code: "apply_lock_unavailable", Message: message, Details: map[string]any{"error": err.Error()}})
			return held, nil, false, contract.ExitRefusal
		}
	}
	result.Lock = mutatingLockReport{Path: held.Path(), Acquired: true, Detail: "exclusive non-blocking class lock acquired"}
	journalPath, err := lock.JournalPath("storage")
	if err == nil {
		err = ensureJournalDirectory(filepath.Dir(journalPath))
	}
	var journalReport mutatingJournalReport
	if err == nil {
		journalReport, err = prepareJournalForPlan(journalPath, artifact.Digest)
	}
	var journal *apply.Journal
	if err == nil {
		journal, err = apply.OpenJournal(journalPath)
	}
	if err != nil {
		var closeErr error
		if !automatic {
			closeErr = held.Close()
		}
		result.Lock.Acquired = automatic
		result.Lock.Detail = "exclusive class lock released after journal-open refusal"
		if closeErr != nil {
			result.Lock.Detail += ": " + closeErr.Error()
		}
		result.Journal = mutatingJournalReport{Path: journalPath, Detail: "the operational journal could not be opened safely: " + err.Error()}
		appendStoppedResults(result, artifact.Actions, 0, "not attempted because the journal was unavailable")
		envelope.Result, envelope.OK = *result, false
		envelope.Errors = append(envelope.Errors, contract.Message{Code: "apply_journal_failed", Message: "the operational journal could not be opened safely", Details: map[string]any{"error": err.Error()}})
		return held, nil, false, contract.ExitOperational
	}
	journalReport.Opened = true
	journalReport.Detail = "owner-only append journal opened"
	if journalReport.Rotated {
		journalReport.Detail = "previous plan's journal retained aside; fresh owner-only append journal opened"
	}
	result.Journal = journalReport
	if journalReport.Rotated {
		envelope.Warnings = append(envelope.Warnings, contract.Warn("apply_journal_rotated",
			"a journal for a different plan was retained aside and a fresh one started",
			map[string]any{"journal": journalPath, "retained": journalReport.RetainedPath, "uncertain_prior_actions": journalReport.UncertainPriorActions}))
	}
	if journalReport.UncertainPriorActions > 0 {
		envelope.Warnings = append(envelope.Warnings, contract.Warn("apply_journal_uncertain_actions",
			"a previous apply recorded actions as started with no outcome; they are resolved only by re-checking their exact targets",
			map[string]any{"journal": journalPath, "uncertain_prior_actions": journalReport.UncertainPriorActions}))
	}
	return held, journal, true, 0
}

// directoryUnitCandidates indexes the plan's candidates for the
// directory-unit rule described where it is applied: the candidates with a
// remove_directory action at their own root, and the candidates with any other
// action inside their tree.
func directoryUnitCandidates(artifact storageplan.Artifact) (unit, otherInTree map[string]bool) {
	unit, otherInTree = map[string]bool{}, map[string]bool{}
	for _, action := range artifact.Actions {
		if action.Path == action.CandidateRoot && action.Operation == "remove_directory" {
			unit[action.CandidateRoot] = true
			continue
		}
		if withinTree(action.CandidateRoot, action.Path) {
			otherInTree[action.CandidateRoot] = true
		}
	}
	return unit, otherInTree
}

// candidateSafetyVerdict is apply's gate evaluation for one candidate, run
// once, before the first of that candidate's actions that would act (see the
// candidate-atomic note where its verdict is cached). It asks, in order: the
// workspace lease, live claims, then either the recovery gate or the class's
// candidate re-check, and finally the class's own destroy-time safety probe.
// Every step fails closed; the first unsafe answer is the verdict.
func (a *App) candidateSafetyVerdict(ctx context.Context, held *lock.Exclusive, current config.Source, artifact storageplan.Artifact, action storageplan.Action, deadline time.Time) applySafetyVerdict {
	var class config.Class
	classFound := false
	if current.Storage != nil {
		class, classFound = current.Storage.Classes[action.Class]
	}
	verdict := applyWorkspaceVerdict(held, current, action.CandidateRoot, a.Now())
	if verdict.safe {
		verdict = a.applyTimeClaimVerdictAwaitingFresh(current, action.Class, action.CandidateRoot, action.Scope, deadline)
	}
	if verdict.safe && storageplan.IsRecoveryScope(action.Scope) {
		verdict = a.recoveryApplyVerdict(ctx, current, artifact, action)
	} else if verdict.safe {
		if !classFound {
			verdict = applySafetyVerdict{reason: "apply_candidate_recheck: class is absent from the current prescription"}
		} else if class.Retention == nil || (class.Handler == "worktree_reclaim" && class.Destroy != nil && class.Destroy.Scope == "worktree") {
			gate := storageeval.RecheckCandidateWithPressure(action.CandidateRoot, class, a.Now(), artifact.Pressure)
			if !gate.Passed {
				prefix := "candidate_recheck: "
				if class.Handler == "worktree_reclaim" && class.Destroy != nil && class.Destroy.Scope == "worktree" {
					prefix = "worktree_candidate_recheck: "
				}
				verdict = applySafetyVerdict{reason: prefix + gate.Reason}
			}
		}
	}
	if verdict.safe && !storageplan.IsRecoveryScope(action.Scope) {
		if class.EphemeralReclaim() {
			verdict = ephemeralWorktreeActivity(ctx, a.Storage, action.CandidateRoot, "")
		} else if class.Handler == "worktree_reclaim" && class.Destroy != nil && class.Destroy.Scope == "worktree" {
			leftover, leftoverErr := vcs.UnregisteredLeftover(action.CandidateRoot)
			if leftoverErr != nil {
				verdict = applySafetyVerdict{code: "authority_unavailable", reason: "worktree_registry_indeterminate: " + leftoverErr.Error()}
			} else if leftover {
				if prober, available := a.Storage.(StorageLeftoverWorktreeProber); !available {
					verdict = applySafetyVerdict{reason: "leftover_worktree_probe_unavailable: the adapter has no leftover destroy probe"}
				} else {
					safety := prober.ProbeLeftoverWorktreeApplySafety(action.CandidateRoot)
					verdict = applySafetyVerdict{safe: safety.Safe, reason: safety.Code + ": " + safety.Detail}
				}
			} else if class.Destroy.IgnoredCopiesOf != "" || class.Destroy.SalvageIgnored || class.Destroy.IgnoredDisposal != "" {
				options := model.WorktreeSafetyOptions{DiscardIgnored: class.Destroy.IgnoredDisposal == "credentials_and_symlinks", Judged: class.Judgment != nil, IgnoredCopiesOfPrimary: class.Destroy.IgnoredCopiesOf == "primary_worktree", SalvageIgnored: class.Destroy.SalvageIgnored, SalvageIgnoredMaxBytes: class.Destroy.SalvageIgnoredMaxBytes}
				if class.VcsSynced != nil {
					options.Remote = class.VcsSynced.Remote
				}
				if prober, available := a.Storage.(StorageWorktreeSafetyOptionsProber); !available {
					verdict = applySafetyVerdict{reason: "worktree_apply_probe_unavailable: the adapter cannot apply the prescribed ignored-content safety options"}
				} else if class.Destroy.IgnoredCopiesOf != "" && !options.IgnoredCopiesOfPrimary {
					verdict = applySafetyVerdict{reason: "worktree_apply_probe_unavailable: destroy.ignored_copies_of names an unsupported reference"}
				} else if !options.Judged && options.Remote == "" {
					verdict = applySafetyVerdict{reason: "worktree_vcs_policy_missing: the destroy prescription has no remote containment policy"}
				} else {
					safety := prober.ProbeWorktreeApplySafetyOptions(context.Background(), action.CandidateRoot, options)
					verdict = applySafetyVerdict{safe: safety.Safe, reason: safety.Code + ": " + safety.Detail, administrativeRoot: safety.AdministrativeRoot}
				}
			} else if class.Judgment != nil {
				if prober, available := a.Storage.(interface {
					ProbeJudgedWorktreeApplySafety(string) model.ApplySafety
				}); available {
					safety := prober.ProbeJudgedWorktreeApplySafety(action.CandidateRoot)
					verdict = applySafetyVerdict{safe: safety.Safe, reason: safety.Code + ": " + safety.Detail, administrativeRoot: safety.AdministrativeRoot}
				} else {
					verdict = applySafetyVerdict{reason: "judgment safety adapter unavailable"}
				}
			} else if class.VcsSynced == nil || class.VcsSynced.Remote == "" {
				verdict = applySafetyVerdict{reason: "worktree_vcs_policy_missing: the destroy prescription has no remote containment policy"}
			} else if prober, available := a.Storage.(StorageWorktreeApplySafetyProber); !available {
				verdict = applySafetyVerdict{reason: "worktree_apply_probe_unavailable: the adapter has no destroy-scope safety probe"}
			} else {
				safety := prober.ProbeWorktreeApplySafety(action.CandidateRoot, class.VcsSynced.Remote)
				verdict = applySafetyVerdict{safe: safety.Safe, reason: safety.Code + ": " + safety.Detail, administrativeRoot: safety.AdministrativeRoot}
			}
		} else if requiresGitObjectGarbage(class) {
			// RecheckCandidate above has just asked Git again; a file
			// inside an object store has no work tree to probe.
			if prober, supported := a.Storage.(StorageGitObjectGarbageProber); supported {
				safety := prober.ProbeGitObjectGarbageApplySafety(context.Background(), action.CandidateRoot)
				verdict = applySafetyVerdict{safe: safety.Safe, reason: safety.Code + ": " + safety.Detail}
			} else if prober, available := a.Storage.(StorageApplySafetyProber); available {
				safety := prober.ProbeApplySafety(action.CandidateRoot)
				verdict = applySafetyVerdict{safe: safety.Safe, reason: safety.Code + ": " + safety.Detail}
			} else {
				verdict = applySafetyVerdict{reason: "apply_safety_probe_unavailable: the adapter has no apply-time safety probe"}
			}
		} else if len(class.GeneratedFixtureProofs) != 0 {
			if prober, supported := a.Storage.(StorageGeneratedFixtureProber); !supported {
				verdict = applySafetyVerdict{reason: "apply_safety_probe_unavailable: adapter cannot verify generated_fixture_proofs"}
			} else {
				safety := prober.ProbeApplySafetyWithGeneratedFixtures(context.Background(), action.CandidateRoot, class.GeneratedFixtureProofs)
				verdict = applySafetyVerdict{safe: safety.Safe, reason: safety.Code + ": " + safety.Detail}
			}
		} else if prober, available := a.Storage.(StorageApplySafetyProber); !available {
			verdict = applySafetyVerdict{reason: "apply_safety_probe_unavailable: the adapter has no apply-time safety probe"}
		} else {
			safety := prober.ProbeApplySafety(action.CandidateRoot)
			verdict = applySafetyVerdict{safe: safety.Safe, reason: safety.Code + ": " + safety.Detail}
		}
	}
	return verdict
}

// storageApplyExit classifies a finished run: a budget that stopped it is a
// refusal when nothing was processed and partial otherwise, and a failed,
// uncertain or non-safety-skipped action makes it partial.
func storageApplyExit(result mutatingApplyResult, limitedReason string, processed int) (exit int, code, message string) {
	exit, code, message = contract.ExitOK, "apply_partial", "one or more planned actions failed, were skipped, or remain uncertain"
	if limitedReason != "" {
		if processed == 0 {
			exit = contract.ExitRefusal
		} else {
			exit = contract.ExitPartial
		}
		code, message = "apply_budget_limited", "an apply budget stopped the run before every planned action was processed"
	} else if result.Summary.Failed+result.Summary.Uncertain > 0 || (result.Summary.SkippedGate > 0 && !safetySkipsOnly(result)) {
		exit, code, message = contract.ExitPartial, "apply_partial", "one or more planned actions failed, were skipped, or remain uncertain"
		if unappliedOnly(result, applyOperationTimeoutCode) {
			code, message = "apply_operation_timeout", "a planned action exceeded its remaining apply deadline"
		}
	}
	return exit, code, message
}

// applyTimeClaimVerdict uses candidate-specific observations. A fresh, covering
// unclaimed answer permits reclaim without a coordination attestation. Claims
// and every unavailable or ambiguous answer still fail closed.
func applyTimeClaimVerdict(source config.Source, className, candidate string, now time.Time) applySafetyVerdict {
	return applyTimeScopedClaimVerdict(source, className, candidate, "", now)
}

// applyTimeScopedClaimVerdict is applyTimeClaimVerdict for an action of the
// given plan scope. A recovery-scope target is not a worktree candidate: its
// claim is still asked, but the worktree candidate gates would ask whether
// the target is itself a registered, judged worktree, which an artifact inside
// a recovery never is. recoveryApplyVerdict re-derives what authorised it.
func applyTimeScopedClaimVerdict(source config.Source, className, candidate, scope string, now time.Time) applySafetyVerdict {
	syncVerdict := func(class config.Class) applySafetyVerdict {
		if storageplan.IsRecoveryScope(scope) {
			return applySafetyVerdict{safe: true}
		}
		return applyTimeSyncVerdictAt(class, candidate, now)
	}
	if source.Storage == nil {
		return applySafetyVerdict{safe: false, code: "apply_time_active_claim_indeterminate", reason: "apply_time_active_claim_indeterminate: current storage prescription is unavailable"}
	}
	class, ok := source.Storage.Classes[className]
	if !ok {
		return applySafetyVerdict{safe: false, code: "apply_time_active_claim_indeterminate", reason: fmt.Sprintf("apply_time_active_claim_indeterminate: class %s is absent from the current prescription", className)}
	}
	if class.ActiveClaim == nil || class.ActiveClaim.Document == "" {
		return syncVerdict(class)
	}
	probe := claims.Ask(class.ActiveClaim.Document, class.ActiveClaim.AuthorityID, now)
	answer := probe.Evaluate(candidate)
	if answer.Verdict == claims.Passed {
		return syncVerdict(class)
	}
	code := answer.Code
	if code == "" {
		code = "active_claim_" + string(answer.Verdict)
	}
	return applySafetyVerdict{safe: false, code: "apply_time_" + code, reason: fmt.Sprintf("apply_time_%s: authority %s: %s", code, class.ActiveClaim.AuthorityID, answer.Reason)}
}

// applyTimeClaimVerdictAwaitingFresh is applyTimeClaimVerdict, except that a
// claims document found stale is re-read until it is fresh again, for at most
// ClaimFreshWait and never past the apply deadline. A fresh answer, whether
// passed or claimed, is used as is; a document still stale at the bound is
// refused exactly as before, and the reason says how long apply waited. The
// check is never relaxed: only fresh evidence can admit a candidate.
func (a *App) applyTimeClaimVerdictAwaitingFresh(source config.Source, className, candidate, scope string, deadline time.Time) applySafetyVerdict {
	verdict := applyTimeScopedClaimVerdict(source, className, candidate, scope, a.Now())
	staleCode := "apply_time_" + claims.CodeStale + ":"
	if verdict.safe || !strings.HasPrefix(verdict.reason, staleCode) || a.ClaimFreshWait <= 0 || a.Sleep == nil {
		return verdict
	}
	waited := time.Duration(0)
	for waited < a.ClaimFreshWait && a.Now().Add(claimFreshPoll).Before(deadline) {
		a.Sleep(claimFreshPoll)
		waited += claimFreshPoll
		verdict = applyTimeScopedClaimVerdict(source, className, candidate, scope, a.Now())
		if verdict.safe || !strings.HasPrefix(verdict.reason, staleCode) {
			return verdict
		}
	}
	verdict.reason += fmt.Sprintf(" (still stale after waiting %s for a fresh document)", waited)
	return verdict
}

func applyTimeSyncVerdictAt(class config.Class, candidate string, now time.Time) applySafetyVerdict {
	if class.EphemeralReclaim() || class.Handler != "worktree_reclaim" || class.Destroy == nil || class.Destroy.Scope != "worktree" {
		return applySafetyVerdict{safe: true}
	}
	if class.Judgment != nil {
		gate := storageeval.RecheckCandidate(candidate, class, now)
		if !gate.Passed {
			return applySafetyVerdict{code: removalrefusal.Code(gate.Err), reason: gate.Reason}
		}
		return liveJudgedCompletion(context.Background(), class, candidate, now)
	}
	leftover, err := vcs.UnregisteredLeftover(candidate)
	if err != nil {
		return applySafetyVerdict{code: "authority_unavailable", reason: "worktree_registry_indeterminate: " + err.Error()}
	}
	if leftover {
		// The live registry has disowned this directory. It has no line of work
		// to sync; the candidate and leftover safety gates still run before rm.
		return applySafetyVerdict{safe: true}
	}

	if class.VcsSynced == nil || strings.TrimSpace(class.VcsSynced.Remote) == "" {
		return applySafetyVerdict{safe: false, code: "authority_unavailable", reason: "apply_time_vcs_synced_indeterminate: worktree destroy class names no remote"}
	}
	verdict := vcs.Synced(candidate, class.VcsSynced.Remote)
	if verdict.Status != vcs.SyncPassed {
		code := "vcs_sync_refused"
		if verdict.Status == vcs.SyncIndeterminate {
			code = "authority_unavailable"
		}
		return applySafetyVerdict{safe: false, code: code, reason: fmt.Sprintf("apply_time_vcs_synced_%s: %s", verdict.Status, verdict.Reason)}
	}
	return applySafetyVerdict{safe: true}
}

// finalWorktreeGates runs after bundle IO under the same held storage lock as
// admission. No earlier candidate cache may substitute for these live reads.
func (a *App) finalWorktreeGates(ctx context.Context, held *lock.Exclusive, source config.Source, action storageplan.Action) (err error) {
	defer func() { err = removalrefusal.Wrap(removalrefusal.Unknown, err) }()
	if err := ctx.Err(); err != nil {
		return err
	}
	if source.Storage == nil {
		return fmt.Errorf("storage prescription is absent")
	}
	class, ok := source.Storage.Classes[action.Class]
	if !ok || class.Destroy == nil {
		return fmt.Errorf("worktree class or destroy policy is absent")
	}
	gate := storageeval.RecheckCandidate(action.Path, class, a.Now())
	if !gate.Passed {
		return activityRefusal(gate.Err)
	}
	if class.Judgment != nil {
		if verdict := liveJudgedCompletion(ctx, class, action.Path, a.Now()); !verdict.safe {
			return codedActivityGateError(verdict.code, verdict.reason)
		}
	}
	// Enumerate expanded untracked paths even for a salvage class. Recapture
	// below binds their bytes; unbundled admission may ignore only artifacts.
	paths, err := vcs.UntrackedPathsContext(ctx, action.Path)
	if err != nil {
		return err
	}
	if class.Destroy.Salvage != "patch" {
		if !vcs.CompileUntrackedMatcher(class.Destroy.IgnorableUntracked).AllIgnorable(paths) {
			return removalrefusal.New("unique_untracked_content", "unique untracked content; worktree kept")
		}
	}
	options := model.WorktreeSafetyOptions{DiscardIgnored: class.Destroy.IgnoredDisposal == "credentials_and_symlinks", Judged: true, IgnoredCopiesOfPrimary: class.Destroy.IgnoredCopiesOf == "primary_worktree", SalvageIgnored: class.Destroy.SalvageIgnored, SalvageIgnoredMaxBytes: class.Destroy.SalvageIgnoredMaxBytes}
	if class.VcsSynced != nil {
		options.Remote = class.VcsSynced.Remote
	}
	var safety model.ApplySafety
	if prober, ok := a.Storage.(StorageWorktreeSafetyOptionsProber); ok {
		safety = prober.ProbeWorktreeApplySafetyOptions(ctx, action.Path, options)
	} else if prober, ok := a.Storage.(interface {
		ProbeJudgedWorktreeApplySafety(string) model.ApplySafety
	}); ok && !options.IgnoredCopiesOfPrimary && !options.SalvageIgnored && !options.DiscardIgnored {
		safety = prober.ProbeJudgedWorktreeApplySafety(action.Path)
	} else {
		return removalrefusal.New("authority_unavailable", "final worktree activity probe unavailable")
	}
	if !safety.Safe {
		return codedActivityGateError(safety.Code, safety.Code+": "+safety.Detail)
	}
	expectedAdmin := action.ExpectedAdministrativeRoot
	if expectedAdmin == "" {
		expectedAdmin, _ = vcs.AdminDirContext(ctx, action.Path)
	}
	if safety.AdministrativeRoot != expectedAdmin {
		return fmt.Errorf("worktree administrative root changed")
	}
	if verdict := applyWorkspaceVerdict(held, source, action.Path, a.Now()); !verdict.safe {
		return codedActivityGateError(verdict.code, verdict.reason)
	}
	if verdict := applyTimeClaimVerdict(source, action.Class, action.Path, a.Now()); !verdict.safe {
		return codedActivityGateError(verdict.code, verdict.reason)
	}
	return ctx.Err()
}

// finalWorktreeContentActivity is intentionally local: no config resolution,
// completion proof, archive writes or ref publication follows these gates.
func (a *App) finalWorktreeContentActivity(ctx context.Context, source config.Source, action storageplan.Action) (err error) {
	defer func() { err = removalrefusal.Wrap(removalrefusal.Unknown, err) }()
	if source.Storage == nil {
		return removalrefusal.New("authority_unavailable", "final content policy unavailable")
	}
	class, ok := source.Storage.Classes[action.Class]
	if !ok || class.Destroy == nil {
		return removalrefusal.New("authority_unavailable", "final content policy unavailable")
	}
	options := model.WorktreeSafetyOptions{DiscardIgnored: class.Destroy.IgnoredDisposal == "credentials_and_symlinks", Judged: true, IgnoredCopiesOfPrimary: class.Destroy.IgnoredCopiesOf == "primary_worktree", SalvageIgnored: class.Destroy.SalvageIgnored, SalvageIgnoredMaxBytes: class.Destroy.SalvageIgnoredMaxBytes}
	expected := action.ExpectedAdministrativeRoot
	if expected == "" {
		var err error
		expected, err = vcs.AdminDirContext(ctx, action.Path)
		if err != nil {
			return err
		}
	}
	var safety model.ApplySafety
	if prober, ok := a.Storage.(StorageWorktreeFinalContentActivityProber); ok {
		safety = prober.ProbeWorktreeContentActivity(ctx, action.Path, options)
	} else if prober, ok := a.Storage.(StorageWorktreeSafetyOptionsProber); ok {
		safety = prober.ProbeWorktreeApplySafetyOptions(ctx, action.Path, options)
	} else if prober, ok := a.Storage.(interface {
		ProbeJudgedWorktreeApplySafety(string) model.ApplySafety
	}); ok && !options.IgnoredCopiesOfPrimary && !options.SalvageIgnored && !options.DiscardIgnored {
		safety = prober.ProbeJudgedWorktreeApplySafety(action.Path)
	} else {
		return removalrefusal.New("authority_unavailable", "final ignored-content and activity probe unavailable")
	}
	if !safety.Safe {
		return codedActivityGateError(safety.Code, safety.Code+": "+safety.Detail)
	}
	if safety.AdministrativeRoot != expected {
		return fmt.Errorf("final administrative identity changed")
	}
	return ctx.Err()
}

func liveJudgedCompletion(ctx context.Context, class config.Class, candidate string, now time.Time) applySafetyVerdict {
	if class.VcsSynced == nil || class.VcsSynced.Remote == "" {
		return applySafetyVerdict{code: "authority_unavailable", reason: "live completion remote is absent"}
	}
	delivery := vcs.DeliveredContext(ctx, candidate, class.VcsSynced.Remote)
	if delivery.Status == vcs.SyncPassed {
		return applySafetyVerdict{safe: true}
	}
	if delivery.Status == vcs.SyncIndeterminate {
		return applySafetyVerdict{code: "authority_unavailable", reason: "live delivery unavailable: " + delivery.Reason}
	}
	head, err := vcs.HeadCommitContext(ctx, candidate)
	if err != nil {
		return applySafetyVerdict{code: "authority_unavailable", reason: "live completion head unavailable: " + err.Error()}
	}
	opts := judgment.CompletionOptions{}
	if class.VcsSynced.MergedWork != nil {
		opts.PatchEquivalence = class.VcsSynced.MergedWork.PatchEquivalence
		opts.GitHubPulls = class.VcsSynced.MergedWork.GitHubPulls
	}
	completion := judgment.NewCollector().Completion(ctx, candidate, class.VcsSynced.Remote, head, opts)
	if completion.Problem != "" {
		return applySafetyVerdict{code: "authority_unavailable", reason: "live completion unavailable: " + completion.Problem}
	}
	if completion.State == "concluded" {
		return applySafetyVerdict{safe: true}
	}
	if completion.State == "unresolved" && class.Destroy != nil && class.Destroy.Salvage == "patch" && class.Destroy.UniqueWorkSalvageAfterHours > 0 {
		info, err := os.Lstat(candidate)
		if err == nil && now.Sub(info.ModTime()) >= time.Duration(class.Destroy.UniqueWorkSalvageAfterHours)*time.Hour {
			return applySafetyVerdict{safe: true}
		}
	}
	return applySafetyVerdict{reason: "live completion is " + completion.State + "; worktree kept"}
}

func ensureJournalDirectory(path string) error {
	if err := os.Mkdir(path, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("create apply journal directory %s: %w", path, err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("inspect apply journal directory %s: %w", path, err)
	}
	if !info.IsDir() || info.Mode()&fs.ModeSymlink != 0 || info.Mode().Perm()&^fs.FileMode(0o700) != 0 {
		return fmt.Errorf("apply journal directory %s is not an owner-only directory", path)
	}
	return nil
}

// prepareJournalForPlan makes the journal usable by the requested plan.
//
// A journal is scoped to one plan (SPEC section 6). It answers what this run
// did and what is uncertain from the run before it; it is not an archive. An
// append-only journal bound to one plan digest and never rotated makes the
// second apply on a host refuse until a human deletes a file, so an unattended
// verb succeeds exactly once and then fails on every tick, silently and
// forever. That was found by dogfooding rather than by tests.
//
// A run whose plan digest differs from the journal's therefore rotates it,
// retaining exactly one previous journal. Rotation happens only after the
// previous journal has been read and its uncertain actions counted, because the
// retained copy exists for crash recovery and for nothing else. Any failure to
// read, rotate, or write fails the run closed, as any journal failure does.
func prepareJournalForPlan(path, digest string) (mutatingJournalReport, error) {
	report := mutatingJournalReport{Path: path}
	if _, err := os.Lstat(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return report, nil
		}
		return report, fmt.Errorf("inspect apply journal %s: %w", path, err)
	}
	replay, err := apply.ReplayJournal(path)
	if err != nil {
		return report, err
	}
	if replay.PlanDigest == "" || replay.PlanDigest == digest {
		// Same plan, or an empty journal: append to it. Resuming the same plan
		// is exactly what the uncertain-action replay is for.
		report.UncertainPriorActions = len(replay.Uncertain())
		return report, nil
	}
	report.UncertainPriorActions = len(replay.Uncertain())
	retained := path + ".previous"
	if info, err := os.Lstat(retained); err == nil {
		if !info.Mode().IsRegular() {
			return report, fmt.Errorf("refusing to overwrite non-regular previous apply journal %s", retained)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return report, fmt.Errorf("inspect previous apply journal %s: %w", retained, err)
	}
	if err := os.Rename(path, retained); err != nil {
		return report, fmt.Errorf("retain previous apply journal as %s: %w", retained, err)
	}
	if dir, err := os.Open(filepath.Dir(path)); err != nil {
		return report, fmt.Errorf("open apply journal directory for sync: %w", err)
	} else {
		syncErr := dir.Sync()
		closeErr := dir.Close()
		if syncErr != nil {
			return report, fmt.Errorf("sync apply journal directory: %w", syncErr)
		}
		if closeErr != nil {
			return report, fmt.Errorf("close apply journal directory: %w", closeErr)
		}
	}
	report.Rotated, report.RetainedPath = true, retained
	return report, nil
}

func deriveApplyBudget(override *ApplyBudget, artifact storageplan.Artifact) ApplyBudget {
	createdDeadline, _ := time.Parse(time.RFC3339, artifact.ExpiresAt)
	budget := ApplyBudget{MaxItems: len(artifact.Actions), MaxBytes: artifact.Limits.PlannedActionBytes, Deadline: createdDeadline, MaxProbes: len(artifact.Actions)}
	if override == nil {
		return budget
	}
	if override.MaxItems != 0 {
		budget.MaxItems = override.MaxItems
	}
	if override.MaxBytes != 0 {
		budget.MaxBytes = override.MaxBytes
	}
	if !override.Deadline.IsZero() {
		budget.Deadline = override.Deadline
	}
	if override.MaxProbes != 0 {
		budget.MaxProbes = override.MaxProbes
	}
	if budget.MaxItems < 0 {
		budget.MaxItems = 0
	}
	if budget.MaxBytes < 0 {
		budget.MaxBytes = 0
	}
	if budget.MaxProbes < 0 {
		budget.MaxProbes = 0
	}
	return budget
}

func ephemeralWorktreeActivity(ctx context.Context, adapter StorageAdapter, path, admin string) applySafetyVerdict {
	prober, ok := adapter.(StorageOpenHandleProber)
	if !ok {
		return applySafetyVerdict{code: "authority_unavailable", reason: "the adapter cannot probe worktree open handles"}
	}
	paths := []string{path}
	if admin != "" {
		paths = append(paths, admin)
	}
	for _, target := range paths {
		safety := prober.ProbeOpenHandles(ctx, target, true)
		if !safety.Safe {
			return applySafetyVerdict{code: safety.Code, reason: safety.Code + ": " + safety.Detail}
		}
	}
	return applySafetyVerdict{safe: true}
}

func supportsWorktreeApply(adapter StorageAdapter) bool {
	_, ok := adapter.(StorageWorktreeApplySafetyProber)
	return ok
}

func applyWorktreeClasses(storage *config.Storage, automatic bool) map[string]bool {
	classes := destroyScopedWorktreeClasses(storage)
	if !automatic {
		for name := range classes {
			if storage.Classes[name].Judgment == nil {
				delete(classes, name)
			}
		}
	}
	return classes
}

// unjudgedWorktreeClasses names the destroy-scoped whole-worktree classes an
// explicit apply does not accept: those with no judgment policy. storage auto
// accepts every destroy-scoped class, so the set is empty for it.
func unjudgedWorktreeClasses(storage *config.Storage, automatic bool) map[string]bool {
	accepted := applyWorktreeClasses(storage, automatic)
	unjudged := map[string]bool{}
	for name := range destroyScopedWorktreeClasses(storage) {
		if !accepted[name] {
			unjudged[name] = true
		}
	}
	return unjudged
}

// acknowledgedWorktreeCandidates names the whole-worktree candidates an
// explicit apply may remove because a person approved them: the candidate
// roots in the plan's review acknowledgements, for each class the live
// prescription still holds to the conditions below. storage auto takes no
// sheet, so the set is empty for it.
//
// The class must be a destroy-scoped worktree class on review. It must name a
// claims document, the precondition storage auto sets for removing a whole
// worktree with nobody watching; apply re-reads that document for each
// candidate. A class with ephemeral_ttl_reclaim plans no administrative
// removal and is not this path. The sheet must have been issued within
// review.Lifetime: a plan's own age limit is prescribed separately and can be
// longer than the day a signature is good for.
func acknowledgedWorktreeCandidates(artifact storageplan.Artifact, storage *config.Storage, automatic bool, now time.Time) (admitted map[string]map[string]bool, refused map[string]map[string]string) {
	admitted, refused = map[string]map[string]bool{}, map[string]map[string]string{}
	if automatic || storage == nil {
		return admitted, refused
	}
	destroyScoped := destroyScopedWorktreeClasses(storage)
	for _, acknowledgement := range artifact.ReviewAcknowledgements {
		class := storage.Classes[acknowledgement.Class]
		if !destroyScoped[acknowledgement.Class] || class.Eligibility != "review" || class.EphemeralReclaim() {
			// Not this path. The class is refused, or authorised, on its own terms.
			continue
		}
		reason := ""
		issued, err := time.Parse(time.RFC3339, acknowledgement.IssuedAt)
		switch {
		case class.ActiveClaim == nil || class.ActiveClaim.Document == "":
			reason = "the class names no active_claim document, which removing a whole worktree requires so that each one is checked for a live session at apply"
		case err != nil:
			reason = fmt.Sprintf("the sheet's issue time %q cannot be read", acknowledgement.IssuedAt)
		case now.Before(issued):
			reason = fmt.Sprintf("the sheet is dated %s, which is in the future", acknowledgement.IssuedAt)
		case !now.Before(issued.Add(review.Lifetime)):
			reason = fmt.Sprintf("the sheet was issued at %s and is good for %s; run storage review again", acknowledgement.IssuedAt, review.Lifetime)
		}
		for _, candidate := range acknowledgement.Candidates {
			why := reason
			if why == "" {
				why = storageplan.AcknowledgedIdentityFault(artifact, acknowledgement, candidate)
			}
			if why != "" {
				if refused[acknowledgement.Class] == nil {
					refused[acknowledgement.Class] = map[string]string{}
				}
				refused[acknowledgement.Class][candidate] = why
				continue
			}
			if admitted[acknowledgement.Class] == nil {
				admitted[acknowledgement.Class] = map[string]bool{}
			}
			admitted[acknowledgement.Class][candidate] = true
		}
	}
	return admitted, refused
}

func destroyScopedWorktreeClasses(storage *config.Storage) map[string]bool {
	classes := map[string]bool{}
	if storage == nil {
		return classes
	}
	for name, class := range storage.Classes {
		if class.Handler == "worktree_reclaim" && class.Destroy != nil && class.Destroy.Scope == "worktree" {
			classes[name] = true
		}
	}
	return classes
}

func plannedAdministrativeRoots(artifact storageplan.Artifact) map[string]string {
	roots := map[string]string{}
	for _, action := range artifact.Actions {
		if action.Scope == storageplan.ScopeAdministrative {
			roots[action.Class+"\x00"+action.CandidateRoot] = action.Path
		}
	}
	return roots
}

func artifactRequiresStrictWorktreeSafety(artifact storageplan.Artifact, storage *config.Storage) bool {
	for _, action := range artifact.Actions {
		if action.Scope == storageplan.ScopeAdministrative || action.ExpectedAdministrativeRoot != "" {
			return true
		}
		if storage != nil {
			class := storage.Classes[action.Class]
			if !class.EphemeralReclaim() && class.Handler == "worktree_reclaim" && class.Destroy != nil && class.Destroy.Scope == "worktree" && action.Path == action.CandidateRoot {
				return true
			}
		}
	}
	return false
}

func applyBudgetReason(b ApplyBudget, items int, bytes int64, probes int, action storageplan.Action, now time.Time) string {
	switch {
	case items >= b.MaxItems:
		return "max_action_items"
	case action.Metadata.SizeBytes > b.MaxBytes-bytes:
		return "max_action_bytes"
	case !now.Before(b.Deadline):
		return "apply_time"
	case probes >= b.MaxProbes:
		return "apply_probes"
	default:
		return ""
	}
}

const applyOperationTimeoutCode = "apply_operation_timeout"
const applyPointOperationTimeout = 30 * time.Second

func applyStageTimeout(directoryUnit bool, remaining time.Duration) time.Duration {
	if remaining <= 0 {
		return 0
	}
	if directoryUnit {
		return remaining
	}
	if remaining > applyPointOperationTimeout {
		return applyPointOperationTimeout
	}
	return remaining
}

func applyDeadlineContext(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if parent == nil {
		parent = context.Background()
	}
	if timeout <= 0 {
		ctx, cancel := context.WithCancel(parent)
		cancel()
		return ctx, cancel
	}
	return context.WithTimeout(parent, timeout)
}

func isApplyTimeout(err error) bool {
	return err != nil && (errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled))
}

func applyTimeoutReason(stage string, err error) string {
	detail := stage + " exceeded its remaining apply deadline"
	if err != nil {
		detail += ": " + err.Error()
	}
	return applyOperationTimeoutCode + ": " + detail
}

func reportRemovalFailure(result *mutatingApplyResult, report *mutatingActionReport, err error, salvageBundle string) {
	report.Result = string(apply.ResultFailed)
	var inUse *inUseGateError
	if errors.As(err, &inUse) {
		report.Result = string(apply.ResultSkippedInUse)
		report.Decision = string(apply.DecisionSkipGate)
	}
	if isApplyTimeout(err) {
		report.Reason = applyTimeoutReason("directory removal", err)
	} else {
		report.Reason = err.Error()
	}
	var native *vcs.NativeRemovalError
	var directory *directoryRemovalError
	if errors.As(err, &native) {
		report.Result = string(apply.ResultFailed)
		result.MutationUncertain = true
		report.Reason += "; native removal may have partially changed the worktree or its registration"
	} else if errors.As(err, &directory) {
		report.Result = string(apply.ResultFailed)
		result.MutationUncertain = true
		report.Reason += "; directory removal may have partially changed the target tree"
	}
	// A pre-mutation transient refusal is deferred. Once a native command has
	// started, retain the failed/uncertain result even for a timeout or busy path:
	// skipping cannot erase evidence of possible partial deletion.
	if !errors.As(err, &native) && !errors.As(err, &directory) && !errors.As(err, &inUse) && removalrefusal.Transient(removalrefusal.Code(err)) {
		report.Result = string(apply.ResultSkippedGate)
		report.Decision = string(apply.DecisionSkipGate)
		if knownInUseReason(err.Error()) {
			report.Result = string(apply.ResultSkippedInUse)
		}
	}
	if salvageBundle != "" {
		// A returned bundle path means publication occurred, even when later
		// synchronization, verification, or native source removal failed.
		result.Mutated = true
		report.Reason += "; recovery salvage bundle: " + salvageBundle
	}
}

type directoryRemovalError struct{ err error }

func (e *directoryRemovalError) Error() string { return e.err.Error() }
func (e *directoryRemovalError) Unwrap() error { return e.err }

func directoryRemovalFailure(err error) error {
	if err == nil {
		return nil
	}
	var lookup *exec.Error
	var start *os.PathError
	if errors.As(err, &lookup) || (errors.As(err, &start) && (start.Op == "fork/exec" || start.Op == "chdir")) {
		return err
	}
	return &directoryRemovalError{err: err}
}

func reportOutcomeJournalFailure(report *mutatingActionReport, err error) {
	if report.Result == string(apply.ResultApplied) {
		report.Result = string(apply.ResultUncertain)
		report.Reason += "; syscall succeeded but its outcome was not durable: " + err.Error()
	}
}

func unappliedOnly(result mutatingApplyResult, want string) bool {
	found := false
	for _, action := range result.Actions {
		switch apply.Result(action.Result) {
		case apply.ResultApplied, apply.ResultAlreadyAbsent:
			continue
		}
		code, _ := splitActionReason(action.Reason)
		if code != want {
			return false
		}
		found = true
	}
	return found
}

func appendBudgetResults(result *mutatingApplyResult, actions []storageplan.Action, start int, reason string) {
	appendStoppedResults(result, actions, start, "apply_budget_limited: not attempted because the "+reason+" budget bound the run")
}

func appendStoppedResults(result *mutatingApplyResult, actions []storageplan.Action, start int, reason string) {
	for offset, action := range actions {
		report := mutatingActionReport{Index: start + offset, Path: action.Path, Operation: action.Operation, Decision: decisionIndeterminate, Result: string(apply.ResultSkippedGate), Reason: reason}
		result.Actions = append(result.Actions, report)
		result.Summary.SkippedGate++
	}
}

func addMutatingSummary(summary *mutatingApplySummary, report mutatingActionReport) {
	switch apply.Result(report.Result) {
	case apply.ResultApplied:
		summary.Applied++
		summary.Credentials += report.Credentials
		summary.Symlinks += report.Symlinks
		summary.MeasuredBytes += report.MeasuredBytes
		if report.MeasurementEstimated {
			summary.EstimatedMeasurements++
		}
		if report.MeasuredPrivateBytes != nil {
			summary.MeasuredPrivateBytes += *report.MeasuredPrivateBytes
		} else {
			summary.PrivateUnmeasured++
		}
	case apply.ResultAlreadyAbsent:
		summary.AlreadyAbsent++
	case apply.ResultSkippedGate:
		summary.SkippedGate++
	case apply.ResultSkippedInUse:
		summary.SkippedInUse++
	case apply.ResultUncertain:
		summary.Uncertain++
	case apply.ResultFailed:
		summary.Failed++
	}
}

// Shared-extent reporting thresholds: a class is named when its applied
// removals measured at least sharedExtentMinBytes and every one of them
// answered a private size totalling under a quarter of the measured bytes.
const (
	sharedExtentMinBytes = int64(1) << 30
	sharedExtentMaxRatio = 4
)

// sharedExtentClasses names classes whose applied removals were mostly
// clone-shared. A class with any unanswered private size is not named: an
// unknown is not evidence of sharing.
func sharedExtentClasses(actions []mutatingActionReport) []map[string]any {
	type tally struct {
		measured, private int64
		unknown           bool
	}
	byClass := map[string]*tally{}
	for _, report := range actions {
		if apply.Result(report.Result) != apply.ResultApplied || report.class == "" {
			continue
		}
		t := byClass[report.class]
		if t == nil {
			t = &tally{}
			byClass[report.class] = t
		}
		t.measured += report.MeasuredBytes
		if report.MeasuredPrivateBytes == nil {
			t.unknown = true
		} else {
			t.private += *report.MeasuredPrivateBytes
		}
	}
	names := make([]string, 0, len(byClass))
	for name := range byClass {
		names = append(names, name)
	}
	slices.Sort(names)
	var shared []map[string]any
	for _, name := range names {
		t := byClass[name]
		if t.unknown || t.measured < sharedExtentMinBytes || t.private*sharedExtentMaxRatio >= t.measured {
			continue
		}
		shared = append(shared, map[string]any{
			"class":                    name,
			"measured_reclaimed_bytes": t.measured,
			"measured_private_bytes":   t.private,
		})
	}
	return shared
}

func symlinkParentReason(path string) string {
	parent := filepath.Dir(path)
	for parent != filepath.Dir(parent) {
		info, err := os.Lstat(parent)
		if err != nil {
			return fmt.Sprintf("parent %s could not be examined: %v", parent, err)
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return fmt.Sprintf("parent %s is a symlink; apply never traverses a substituted parent", parent)
		}
		parent = filepath.Dir(parent)
	}
	return ""
}

func finishMutatingApply(envelope contract.Envelope, result mutatingApplyResult, held *lock.Exclusive, journal *apply.Journal, before model.Observation, _ config.Source, a *App, releaseLock bool, exit int, code, message, limitedReason string) (contract.Envelope, int) {
	after, probeErr := a.Storage.Observe()
	if probeErr == nil {
		result.Effectiveness.FreeBytesAfter = after.FreeBytes
		if delta := after.FreeBytes - before.FreeBytes; delta > 0 {
			result.Summary.ObservedBytes = delta
		}
	}
	result.Summary.ToleranceBytes = before.AllocationUnit * int64(result.Summary.Applied+1)
	result.Effectiveness.BelowReserve = before.FreeBytes < result.Effectiveness.ProtectedReserveBytes
	difference := result.Summary.MeasuredBytes - result.Summary.ObservedBytes
	if difference < 0 {
		difference = -difference
	}
	// Free-space observations cover the whole filesystem, not just this run.
	// Attribute an improvement to reclaim only when hostctl actually applied at
	// least one planned action. Otherwise a concurrent cleanup, snapshot change,
	// or writer stopping can make a zero-action run look effective.
	result.Effectiveness.Effective = !result.Effectiveness.BelowReserve || (result.Summary.Applied > 0 && result.Summary.ObservedBytes > 0)
	// A pre-action budget refusal remains a refusal even below reserve. The
	// effectiveness rule judges completed or partially completed runs; it must
	// not rewrite "nothing was authorized" into "partial mutation".
	if exit != contract.ExitOperational && exit != contract.ExitRefusal {
		if probeErr != nil && result.Summary.Applied > 0 {
			exit, code, message = contract.ExitPartial, "ineffective_reclaim", "free space could not be re-probed after successful removals"
		} else if result.Effectiveness.BelowReserve && (result.Summary.Applied == 0 || result.Summary.ObservedBytes == 0) && !(len(result.Actions) > 0 && result.Summary.SkippedInUse == len(result.Actions)) {
			exit, code, message = contract.ExitPartial, "ineffective_reclaim", "the run applied no reclaim action or reclaimed no observed free space while below the protected reserve"
		} else if result.Summary.Applied > 0 && difference > result.Summary.ToleranceBytes &&
			(result.Summary.EstimatedMeasurements == 0 || result.Summary.MeasuredBytes > result.Summary.ObservedBytes) {
			// Journaled bytes and the free-space delta measure different things on a
			// copy-on-write filesystem: clones share extents, purgeable space and
			// snapshots defer release, and concurrent writers move the baseline for
			// the whole window. A run that observably freed space is not a failed
			// reclaim because those numbers disagree — the disagreement is reported,
			// with its numbers, and the ineffective_reclaim verdict stays reserved
			// for runs that freed nothing observable where it mattered.
			message := "journaled reclaimed bytes and the observed free-space change disagree beyond tolerance"
			if result.Summary.EstimatedMeasurements > 0 {
				// Observed reclaim above a lower bound is compatible with it.
				// Only a lower bound above the observed delta can diverge.
				message = "estimated lower bound of reclaimed bytes exceeds the observed free-space change beyond tolerance"
			}
			envelope.Warnings = append(envelope.Warnings, contract.Message{
				Code:    "reclaim_measurement_divergence",
				Message: message,
				Details: map[string]any{
					"measured_reclaimed_bytes":         result.Summary.MeasuredBytes,
					"estimated_measurements":           result.Summary.EstimatedMeasurements,
					"observed_reclaimed_bytes":         result.Summary.ObservedBytes,
					"reclaim_tolerance_bytes":          result.Summary.ToleranceBytes,
					"difference_bytes":                 difference,
					"measured_private_reclaimed_bytes": result.Summary.MeasuredPrivateBytes,
					"private_unmeasured_actions":       result.Summary.PrivateUnmeasured,
				},
			})
		}
	}
	if shared := sharedExtentClasses(result.Actions); len(shared) > 0 {
		envelope.Warnings = append(envelope.Warnings, contract.Message{
			Code:    "reclaim_shared_extents",
			Message: "applied removals in these classes were mostly extents shared with surviving clones, so they freed far less than their measured bytes",
			Details: map[string]any{"classes": shared},
		})
	}
	if err := journal.Close(); err != nil {
		result.Journal.Detail = "journal close failed: " + err.Error()
		if result.Mutated || result.MutationUncertain || result.Summary.Applied > 0 {
			exit = contract.ExitPartial
		} else {
			exit = contract.ExitOperational
		}
		code, message = "apply_journal_failed", result.Journal.Detail
	} else {
		result.Journal.Closed = true
		result.Journal.Detail = "journal closed durably before releasing the class lock"
	}
	if !releaseLock {
		result.Lock.Detail = "exclusive class lock retained by auto until maintenance completion is durable"
	} else if err := held.Close(); err != nil {
		result.Lock.Detail = "class lock release failed: " + err.Error()
		if result.Mutated || result.MutationUncertain || result.Summary.Applied > 0 {
			exit = contract.ExitPartial
		} else {
			exit = contract.ExitOperational
		}
		code, message = "apply_lock_unavailable", result.Lock.Detail
	} else {
		result.Lock.Acquired = false
		result.Lock.Detail = "exclusive class lock released after the journal closed"
	}
	result.Mutated = result.Mutated || result.Summary.Applied > 0
	envelope.Result = result
	if exit != contract.ExitOK {
		envelope.OK = false
		if limitedReason != "" {
			envelope.Limits.Limited, envelope.Limits.Reason = true, &limitedReason
		}
		switch code {
		case "apply_budget_limited":
			envelope.Errors = append(envelope.Errors, contract.Message{Code: "apply_budget_limited", Message: message, Details: map[string]any{}})
		case "apply_operation_timeout":
			envelope.Errors = append(envelope.Errors, contract.Message{Code: "apply_operation_timeout", Message: message, Details: unappliedDetails(result)})
		case "apply_journal_failed":
			envelope.Errors = append(envelope.Errors, contract.Message{Code: "apply_journal_failed", Message: message, Details: map[string]any{}})
		case "apply_lock_unavailable":
			envelope.Errors = append(envelope.Errors, contract.Message{Code: "apply_lock_unavailable", Message: message, Details: map[string]any{}})
		case "ineffective_reclaim":
			envelope.Errors = append(envelope.Errors, contract.Message{Code: "ineffective_reclaim", Message: message, Details: map[string]any{
				"applied":                  result.Summary.Applied,
				"measured_reclaimed_bytes": result.Summary.MeasuredBytes,
				"estimated_measurements":   result.Summary.EstimatedMeasurements,
				"observed_reclaimed_bytes": result.Summary.ObservedBytes,
				"free_bytes_before":        result.Effectiveness.FreeBytesBefore,
				"free_bytes_after":         result.Effectiveness.FreeBytesAfter,
				"protected_reserve_bytes":  result.Effectiveness.ProtectedReserveBytes,
				"below_reserve":            result.Effectiveness.BelowReserve,
			}})
		default:
			envelope.Errors = append(envelope.Errors, contract.Message{Code: "apply_partial", Message: message, Details: unappliedDetails(result)})
		}
	}
	return envelope, exit
}

// unappliedSampleLimit bounds the per-action sample carried in an apply_partial
// error. A 2000-action plan can skip 2000 actions, and an error message is not
// the place to repeat the action array — the full record is always in
// `result.actions` and in the journal.
const unappliedSampleLimit = 20

// unappliedDetails names what did not apply, and why. A partial apply whose
// error reads only "one or more planned actions failed, were skipped, or
// remain uncertain" makes every caller re-derive the answer by walking the
// action array — the same empty-details defect doctor carried until it started
// reporting its findings. The reason histogram is what automation branches on
// (five skips all reading `ignored_secret_pattern` is one prescription bug, not
// five); the sample is what a person reads first.
func unappliedDetails(result mutatingApplyResult) map[string]any {
	reasons, omitted := map[string]int{}, 0
	sample := make([]map[string]any, 0, unappliedSampleLimit)
	for _, action := range result.Actions {
		switch apply.Result(action.Result) {
		case apply.ResultApplied, apply.ResultAlreadyAbsent:
			continue
		}
		code, detail := splitActionReason(action.Reason)
		reasons[code]++
		if len(sample) == unappliedSampleLimit {
			omitted++
			continue
		}
		sample = append(sample, map[string]any{
			"path": action.Path, "result": action.Result, "code": code, "detail": detail,
		})
	}
	details := map[string]any{
		"applied":        result.Summary.Applied,
		"skipped_gate":   result.Summary.SkippedGate,
		"skipped_in_use": result.Summary.SkippedInUse,
		"uncertain":      result.Summary.Uncertain,
		"failed":         result.Summary.Failed,
		"reasons":        reasons,
		"unapplied":      sample,
	}
	if omitted > 0 {
		// Disclose the cap rather than let a truncated sample read as the
		// whole story.
		details["unapplied_omitted"] = omitted
	}
	return details
}

// splitActionReason recovers the gate code from an action reason. Gate verdicts
// are written "code: detail"; anything else is prose from a failure path and is
// reported whole under a code that says so.
func splitActionReason(reason string) (string, string) {
	// Judgment reasons nest a reader code under the admission gate. Accept
	// both the historical compact spelling and the current spaced form.
	if _, detail, ok := strings.Cut(reason, "needs_judgment:"); ok {
		code, message, found := strings.Cut(strings.TrimSpace(detail), ":")
		if found {
			switch code {
			case "judgment_candidate_missing", "judgment_verdict_expired":
				return code, strings.TrimSpace(message)
			}
		}
		// Retain, uncertain, and unreadable authority details all remain
		// judgment refusals. Never reinterpret their prose as another gate.
		return "needs_judgment", strings.TrimSpace(detail)
	}
	code, detail, found := strings.Cut(reason, ": ")
	if !found || code == "" || strings.ContainsAny(code, " 	") {
		return "unspecified", reason
	}
	return code, detail
}

// safetySkipsOnly is true when every skipped action is a per-candidate probe
// that retained that path. Those skips must not fail the tick; failed and
// uncertain actions still do. A non-probe skip (credential, not allowlisted)
// still fails the tick so a real gate refusal stays visible.
func safetySkipsOnly(result mutatingApplyResult) bool {
	if result.Summary.SkippedGate == 0 {
		return false
	}
	seen := 0
	for _, action := range result.Actions {
		if action.Result != string(apply.ResultSkippedGate) {
			continue
		}
		seen++
		code, _ := splitActionReason(action.Reason)
		switch code {
		case "git_probe_failed", "git_probe_timeout", "git_probe_not_repository",
			"open_handle_probe_failed", "open_handle_probe_timeout", "open_handle_present":
		default:
			return false
		}
	}
	return seen == result.Summary.SkippedGate && seen > 0
}

// applyReadiness collects every reason a mutating apply would not get as far as
// its first destructive syscall right now. The order is the order apply itself
// would hit them: it validates the plan, then requires the capability, then
// takes the class lock, then reconciles the journal.
//
// An empty blocker list is not a promise that apply would succeed. Each action
// is re-checked again at the moment it is acted on, and a target can change
// between this dry run and that one — which is exactly why the re-check exists.
// It is a statement that nothing known right now stands in the way.
func applyReadiness(result applyResult, capabilities contract.CapabilitySet) (bool, []string) {
	blockers := []string{}
	if !result.Validation.Passed {
		for _, refusal := range result.Validation.Refusals {
			blockers = append(blockers, refusal.Code)
		}
	}
	if capability, ok := capabilities["class_apply"]; !ok || capability.Status != "supported" || !capability.Executable {
		blockers = append(blockers, "class_apply_unavailable")
	}
	switch result.Lock.State {
	case "free":
	case "held":
		blockers = append(blockers, "class_lock_held")
	case "absent":
		blockers = append(blockers, "class_lock_not_provisioned")
	default:
		blockers = append(blockers, "class_lock_indeterminate")
	}
	if result.Journal.UncertainPriorActions > 0 {
		blockers = append(blockers, "journal_uncertain_prior_actions")
	}
	return len(blockers) == 0, blockers
}

// decodePlanArtifact decodes the bytes read from the plan file into the plan
// schema, rejecting unknown members and trailing content. A plan is a
// digest-bound artifact: bytes that are not exactly one plan object are not a
// plan, and guessing at them would mean validating something other than what the
// file says.
func decodePlanArtifact(data []byte) (storageplan.Artifact, error) {
	unwrapped, err := contract.UnwrapPlanEnvelope(data, "storage.plan")
	if err != nil {
		return storageplan.Artifact{}, err
	}
	var artifact storageplan.Artifact
	decoder := json.NewDecoder(strings.NewReader(string(unwrapped)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&artifact); err != nil {
		return storageplan.Artifact{}, err
	}
	if err := decoder.Decode(new(json.RawMessage)); !errors.Is(err, io.EOF) {
		return storageplan.Artifact{}, fmt.Errorf("plan artifact carries more than one JSON document")
	}
	return artifact, nil
}

func renderRefusals(artifact storageplan.Artifact, refusals []apply.Refusal) []applyRefusal {
	rendered := make([]applyRefusal, 0, len(refusals))
	for _, refusal := range refusals {
		entry := applyRefusal{Code: refusal.Code, Message: refusal.Message}
		if refusal.Action != nil {
			index := *refusal.Action
			entry.ActionIndex = &index
			if index >= 0 && index < len(artifact.Actions) {
				path := artifact.Actions[index].Path
				entry.Path = &path
			}
		}
		rendered = append(rendered, entry)
	}
	return rendered
}

// recheckActions re-checks every planned action against the exact literal path
// it names, in plan order, immediately as a mutating apply would (SPEC §6). It
// only ever reads: lstat, never stat, so a symlink substituted for a planned
// target is seen as a symlink rather than followed.
func recheckActions(artifact storageplan.Artifact) ([]applyActionReport, applySummary) {
	reports := make([]applyActionReport, 0, len(artifact.Actions))
	var summary applySummary
	for index, action := range artifact.Actions {
		report := applyActionReport{Index: index, Path: action.Path, Operation: action.Operation}
		info, err := os.Lstat(action.Path)
		switch {
		case err != nil && errors.Is(err, fs.ErrNotExist):
			decision, reason := apply.Recheck(action, apply.Observed{Exists: false})
			report.Decision, report.Reason = string(decision), reason
			report.ResultIfUnacted = string(decision.Result())
		case err != nil:
			// Fail closed: an unreadable target is not an absent target, and it is
			// not re-checkable either, so it is neither acted on nor called gone.
			report.Decision = decisionIndeterminate
			report.Reason = fmt.Sprintf("%s could not be examined: %v", action.Path, err)
			report.ResultIfUnacted = string(apply.ResultSkippedGate)
		default:
			stat, ok := info.Sys().(*syscall.Stat_t)
			if !ok {
				report.Decision = decisionIndeterminate
				report.Reason = fmt.Sprintf("%s has no lstat device and inode identity on this platform", action.Path)
				report.ResultIfUnacted = string(apply.ResultSkippedGate)
				break
			}
			decision, reason := apply.Recheck(action, apply.ObservedFromFileInfo(info, uint64(stat.Dev), uint64(stat.Ino)))
			report.Decision, report.Reason = string(decision), reason
			report.ResultIfUnacted = string(decision.Result())
		}
		switch report.Decision {
		case string(apply.DecisionAct):
			summary.Act++
			summary.WouldReclaimBytes += action.Metadata.SizeBytes
		case string(apply.DecisionAlreadyAbsent):
			summary.AlreadyAbsent++
		case string(apply.DecisionSkipGate):
			summary.SkipGate++
		default:
			summary.Indeterminate++
		}
		reports = append(reports, report)
	}
	summary.WouldAct = summary.Act > 0
	return reports, summary
}

// observeApplyLock reports the per-class exclusive lock inode without touching
// it. It never calls lock.AcquireExclusive: acquiring is what apply does, and
// acquiring requires an inode that a dry run must never provision. An absent
// inode is reported as absent -- the installation defect SPEC §6 requires to be
// surfaced rather than repaired in passing.
func observeApplyLock(class string, wouldAcquire bool) applyLockObservation {
	observation := applyLockObservation{State: "indeterminate", WouldAcquire: wouldAcquire}
	path, err := lock.LockPath(class)
	if err != nil {
		observation.Detail = fmt.Sprintf("the lock inode path could not be resolved: %v", err)
		return observation
	}
	observation.Path = &path
	info, err := os.Lstat(path)
	switch {
	case err != nil && errors.Is(err, fs.ErrNotExist):
		observation.State = "absent"
		observation.Detail = "no lock inode exists; the installer provisions it and hostctl never creates it, so apply would refuse with an installation defect"
		return observation
	case err != nil:
		observation.Detail = fmt.Sprintf("the lock inode could not be examined: %v", err)
		return observation
	case !info.Mode().IsRegular():
		observation.Detail = fmt.Sprintf("the lock inode is %v, not a regular file", info.Mode())
		return observation
	}
	// A shared, non-blocking probe on the inode that already exists: it succeeds
	// exactly when nobody holds the lock exclusively, which is the question, and
	// it is the least disruptive way to ask it. It creates nothing and is
	// released immediately.
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		observation.Detail = fmt.Sprintf("the lock inode could not be opened for a probe: %v", err)
		return observation
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() {
		observation.Detail = "the lock inode changed or is not a regular file"
		return observation
	}
	var flockErr error
	for {
		flockErr = syscall.Flock(int(file.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
		if !errors.Is(flockErr, syscall.EINTR) {
			break
		}
	}
	if flockErr != nil {
		if errors.Is(flockErr, syscall.EWOULDBLOCK) {
			observation.State = "held"
			observation.Detail = "another process holds the class lock; apply would refuse rather than wait"
			return observation
		}
		observation.Detail = fmt.Sprintf("the lock inode could not be probed: %v", flockErr)
		return observation
	}
	for {
		if !errors.Is(syscall.Flock(int(file.Fd()), syscall.LOCK_UN), syscall.EINTR) {
			break
		}
	}
	observation.State = "free"
	observation.Detail = "the lock inode exists and is not held; apply would acquire it exclusively"
	return observation
}

// observeApplyJournal reports the operational journal apply would append to. It
// only ever reads: a journal that does not exist stays non-existent, because
// creating one here would write an empty file into a run that promised to write
// nothing, and would make the next run believe a previous apply had started.
func observeApplyJournal(class string, wouldAppend bool) applyJournalObservation {
	observation := applyJournalObservation{WouldAppend: wouldAppend}
	path, err := lock.JournalPath(class)
	if err != nil {
		observation.Detail = fmt.Sprintf("the journal path could not be resolved: %v", err)
		return observation
	}
	observation.Path = &path
	if _, err := os.Lstat(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			observation.Detail = "no journal exists at this path; a mutating apply would create it and record every action before attempting it"
			return observation
		}
		observation.Detail = fmt.Sprintf("the journal could not be examined: %v", err)
		return observation
	}
	observation.Exists = true
	replay, err := apply.ReplayJournal(path)
	if err != nil {
		observation.Detail = fmt.Sprintf("the journal exists but could not be replayed: %v", err)
		return observation
	}
	observation.UncertainPriorActions = len(replay.Uncertain())
	observation.Detail = fmt.Sprintf("the journal exists and replays %d record(s) for plan %s", len(replay.Records), nullableJournalPlan(replay.PlanDigest))
	if replay.TornFinalRecord {
		observation.Detail += "; its final record is torn, which leaves that action uncertain"
	}
	return observation
}

func nullableJournalPlan(digest string) string {
	if digest == "" {
		return "(none named)"
	}
	return digest
}

func capabilityStatus(set contract.CapabilitySet, name string) string {
	capability, ok := set[name]
	if !ok {
		return "absent"
	}
	return capability.Status
}

// applySafetyVerdict is one candidate's safety-gate outcome, computed once and
// reused for every action in that candidate's expansion.
type applySafetyVerdict struct {
	safe               bool
	code               string
	reason             string
	administrativeRoot string
}

// withinTree reports whether path lies strictly beneath root. String prefixes
// alone would make /a/bc look like a child of /a/b.
func withinTree(root, path string) bool {
	if root == "" || root == path {
		return false
	}
	return strings.HasPrefix(path, strings.TrimSuffix(root, string(os.PathSeparator))+string(os.PathSeparator))
}

// measureReclaimableDetail adds the private split to measureReclaimable. The
// ApplyMeasure seam answers apparent bytes only, so its private size is unknown.
func (a *App) measureReclaimableDetail(ctx context.Context, path string, info os.FileInfo, directoryUnit bool) (boundedfs.Measurement, error) {
	if a != nil && a.ApplyMeasure != nil {
		v, err := a.ApplyMeasure(ctx, path, info, directoryUnit)
		return boundedfs.Measurement{Apparent: v}, err
	}
	return measureReclaimableDetail(ctx, path, info, directoryUnit)
}

func measureReclaimableDetail(ctx context.Context, path string, info os.FileInfo, directoryUnit bool) (boundedfs.Measurement, error) {
	if info == nil {
		return boundedfs.Measurement{PrivateKnown: true}, nil
	}
	if !directoryUnit || !info.IsDir() {
		m := boundedfs.Measurement{Apparent: info.Size()}
		if info.Mode().IsRegular() {
			private, ok, err := boundedfs.PrivateSize(path)
			m.Private, m.PrivateKnown = private, ok && err == nil
		} else {
			// A directory or link entry holds no data extents of its own here.
			m.PrivateKnown = true
		}
		return m, nil
	}
	// Same edge cases as measureReclaimable, in one walk.
	empty, err := boundedfs.ImmediateEmpty(path)
	if err != nil {
		return boundedfs.Measurement{}, err
	}
	if empty {
		return boundedfs.Measurement{PrivateKnown: true}, nil
	}
	m, err := boundedfs.MeasureDetail(ctx, path, boundedfs.MaxWorktreeEntries)
	if boundedfs.EntryLimit(err) {
		return boundedfs.Measurement{Apparent: m.Apparent}, err
	}
	if err != nil {
		return boundedfs.Measurement{}, err
	}
	if m.Apparent == 0 {
		// measureReclaimable charges the directory inode here; it has no
		// file data to share, so it is private.
		m.Apparent = info.Size()
		if m.PrivateKnown {
			m.Private = info.Size()
		}
	}
	return m, nil
}

func (a *App) measureReclaimable(ctx context.Context, path string, info os.FileInfo, directoryUnit bool) (int64, error) {
	if a != nil && a.ApplyMeasure != nil {
		return a.ApplyMeasure(ctx, path, info, directoryUnit)
	}
	return measureReclaimable(ctx, path, info, directoryUnit)
}

func measureReclaimable(ctx context.Context, path string, info os.FileInfo, directoryUnit bool) (int64, error) {
	if info == nil {
		return 0, nil
	}
	if !directoryUnit || !info.IsDir() {
		return info.Size(), nil
	}
	empty, err := boundedfs.ImmediateEmpty(path)
	if err != nil {
		return 0, err
	}
	if empty {
		return 0, nil
	}
	total, err := boundedfs.Measure(ctx, path, boundedfs.MaxWorktreeEntries)
	if boundedfs.EntryLimit(err) {
		// Preserve the typed overflow so the caller labels this lower bound
		// in both the receipt and the durable outcome journal.
		return total, err
	}
	if err != nil {
		return 0, err
	}
	if total == 0 {
		total = info.Size()
	}
	return total, nil
}

func applyWorkspaceVerdict(held *lock.Exclusive, source config.Source, candidate string, now time.Time) applySafetyVerdict {
	store, err := workspace.DefaultStore()
	if err != nil {
		return applySafetyVerdict{code: "authority_unavailable", reason: "workspace_state_unavailable: " + err.Error()}
	}
	enrolled := false
	if source.Identity.Source != nil {
		_, err := os.Lstat(filepath.Join(*source.Identity.Source, "workspace", "workspace.json"))
		enrolled = err == nil || !os.IsNotExist(err)
	}
	blocked, reason := store.Protection(held, candidate, now, enrolled)
	return applySafetyVerdict{safe: !blocked, code: removalrefusal.GateCode(reason), reason: reason}
}

// truncateReason bounds an error recorded in operational state.
func truncateReason(s string) string {
	const max = 512
	if len(s) > max {
		return s[:max]
	}
	return s
}

// Detail is bounded for storage, but persistence depends only on the source code.
func recordRemovalRefusal(path, digest string, err error, now time.Time) error {
	if err == nil || digest == "" || removalrefusal.Transient(removalrefusal.Code(err)) {
		return nil
	}
	return judgment.UpdateRefusal(path, &judgment.Refusal{StateDigest: digest, Code: removalrefusal.Code(err), Detail: truncateReason(err.Error()), At: now.UTC().Format(time.RFC3339Nano)})
}

// requiresGitObjectGarbage reports whether every candidate of class must pass a
// git_object_garbage sentinel, which RecheckCandidate re-asks Git at apply.
func requiresGitObjectGarbage(class config.Class) bool {
	if class.Retention != nil {
		return false
	}
	for _, name := range class.RequireSentinels {
		if sentinel, ok := class.Sentinels[name]; ok && sentinel.Type == "git_object_garbage" {
			return true
		}
	}
	return false
}
