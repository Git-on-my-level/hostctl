package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/lock"
	"github.com/Git-on-my-level/hostctl/internal/maintenance"
	"github.com/Git-on-my-level/hostctl/internal/recovery"
	storageeval "github.com/Git-on-my-level/hostctl/internal/storage/eval"
	storageplan "github.com/Git-on-my-level/hostctl/internal/storage/plan"
)

// inProcessPlanOrigin is the plan identity path for a plan that never left this
// process. SPEC §5 requires auto to apply a complete digested artifact; it does
// not require that artifact to have been a file.
const inProcessPlanOrigin = "in-process"

// autoResult is storage-auto-result.schema.json. storage-apply-result.schema.json
// does not fit: it names a plan by file path and identity fields, and SPEC §5
// requires the full plan artifact plus per-action outcomes in one envelope.
type autoResult struct {
	DiscoveryCheckpoint *discoveryCheckpointStats   `json:"discovery_checkpoint,omitempty"`
	Eligibility         map[string]classEligibility `json:"eligibility"`
	GoalFreeBytes       int64                       `json:"goal_free_bytes,omitempty"`
	TargetFreeBytes     int64                       `json:"target_free_bytes,omitempty"`
	NextAction          string                      `json:"next_action,omitempty"`
	Maintenance         *maintenance.State          `json:"maintenance,omitempty"`
	DryRun              bool                        `json:"dry_run"`
	Mutated             bool                        `json:"mutated"`
	MutationUncertain   bool                        `json:"mutation_uncertain,omitempty"`
	PlanOrigin          string                      `json:"plan_origin"`
	Plan                storageplan.Artifact        `json:"plan"`
	Validation          applyValidation             `json:"validation"`
	Lock                mutatingLockReport          `json:"lock"`
	Journal             mutatingJournalReport       `json:"journal"`
	Actions             []mutatingActionReport      `json:"actions"`
	Summary             mutatingApplySummary        `json:"summary"`
	Effectiveness       applyEffectiveness          `json:"effectiveness"`
	CapabilityEvidence  autoCapabilityEvidence      `json:"capability_evidence"`
	PinRetention        []recovery.PinPrune         `json:"pin_retention,omitempty"`
}

type autoCapabilityEvidence struct {
	Name        string                         `json:"name"`
	Status      string                         `json:"status"`
	Executable  bool                           `json:"executable"`
	ProbeState  string                         `json:"probe_state"`
	ProbedAt    string                         `json:"probed_at"`
	ValidUntil  string                         `json:"valid_until"`
	Constraints map[string]contract.Constraint `json:"constraints"`
}

// A kernel filesystem call can outlive every cooperative deadline. Keep the
// watchdog independent of the storage lock, the journal and the run's clock.
// Hard exit leaves the begun maintenance record and journal intact for recovery.
func startAutoWatchdog(timeout, grace time.Duration, exit func(int)) (context.Context, func()) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	finished := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		<-ctx.Done()
		if ctx.Err() != context.DeadlineExceeded {
			return
		}
		timer := time.NewTimer(grace)
		defer timer.Stop()
		// Even stderr may be stalled. Never put its write on the exit path.
		go fmt.Fprintln(os.Stderr, "storage auto exceeded its wall-clock deadline; forcing exit if shutdown stalls")
		select {
		case <-finished:
		case <-timer.C:
			exit(contract.ExitOperational)
		}
	}()
	return ctx, func() {
		close(finished)
		cancel()
		<-stopped
	}
}

func (a *App) runStorageAuto(request Request, source config.Source, envelope contract.Envelope) (returned contract.Envelope, returnExit int) {
	var freeBefore, freeAfter *int64
	eligibility := map[string]classEligibility{}
	var checkpoint *discoveryCheckpointStats
	defer func() {
		if result, ok := returned.Result.(autoResult); ok {
			result.DiscoveryCheckpoint = checkpoint
			result.Eligibility = eligibility
			returned.Result = result
		}
		if result, ok := returned.Result.(autoResult); ok && result.NextAction == "continue" && !ContinueStorageAuto(returned, returnExit) {
			result.NextAction = "inspect_no_progress"
			returned.Result = result
		}
		receipt := storageLoopReceipt(returned, returnExit, freeBefore, freeAfter, a.Now())
		receipt.Eligibility = eligibility
		// Early ready-config exits (including the held-lock map result) do not
		// carry an autoResult. Bind every receipt to the resolved prescription,
		// preserving numeric zero while unknown configuration remains null.
		if source.Identity.State == "ready" && source.Storage != nil {
			target := gibBytes(source.Storage.Headroom.TargetFreeGiB)
			goal := gibBytes(source.Storage.CleanupGoalFreeGiB())
			receipt.TargetFreeBytes, receipt.GoalFreeBytes = &target, &goal
		}
		if err := recordStorageLoop(request.Class, receipt); err != nil {
			if result, ok := returned.Result.(autoResult); ok {
				result.NextAction = "inspect_no_progress"
				returned.Result = result
			}
			returned.OK = false
			returned.Errors = append(returned.Errors, contract.Message{Code: "maintenance_state_unavailable", Message: "storage loop receipt could not be persisted", Details: map[string]any{"error": err.Error()}})
			if returnExit == contract.ExitOK {
				returnExit = contract.ExitOperational
				if result, ok := returned.Result.(autoResult); ok && (result.Mutated || result.MutationUncertain || result.Summary.Applied > 0) {
					returnExit = contract.ExitPartial
				}
			}
		}
	}()
	// SPEC §8: the class is declared by the command shape, including on refusals
	// that never reach a write. auto is a mutating command.
	envelope.SideEffectClass = "local_operational_write"
	if source.Identity.State != "ready" {
		notReadyNextActions(&envelope, request, source, true)
		return envelope, envelope.Fail(contract.ExitConfig, "config_not_ready", "unattended apply requires a ready config source", contract.ConfigStateDetails(source.Identity))
	}

	storage, err := autoEligibleStorage(source.Storage, request.Class)
	if err != nil {
		switch {
		case errors.Is(err, errAutoClassUnknown):
			return envelope, envelope.Fail(contract.ExitRefusal, "storage_class_unknown", err.Error(), map[string]any{"class": request.Class})
		case errors.Is(err, errAutoClassNotEligible):
			return envelope, envelope.Fail(contract.ExitRefusal, "auto_class_not_eligible", "a review class is never actionable unattended; absence of a human is not approval", map[string]any{"class": request.Class, "error": err.Error()})
		default:
			return envelope, envelope.Fail(contract.ExitRefusal, "auto_no_eligible_classes", "no eligibility:auto storage class is prescribed", map[string]any{})
		}
	}
	for name := range storage.Classes {
		eligibility[name] = classEligibility{State: "not_evaluated", BlockingReasons: map[string]int{}}
	}
	if name, class := worktreeAutoMissingClaim(storage); name != "" {
		return envelope, envelope.Fail(contract.ExitRefusal, "auto_worktree_claim_required", "a worktree_reclaim class cannot run unattended without active_claim; absence of a human is not approval", map[string]any{"class": name, "handler": class.Handler})
	}

	// Publish the bounded attempt before taking the storage lock. This is the
	// only way an observer can distinguish a lock refusal from a supervisor that
	// never invoked us. The admission lock is independent and short-lived; its
	// write failure is a hard refusal so cleanup never runs without evidence.
	admissionStore, err := maintenance.ScopedAdmissionStore(request.Class)
	if err != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "maintenance_state_unavailable", "storage-auto admission state could not be resolved; no cleanup was attempted", map[string]any{"error": err.Error()})
	}
	admissionAttempt, err := admissionStore.Begin(envelope.RequestID, request.Class, pointerValue(source.Identity.Digest), a.Now())
	if err != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "maintenance_state_unavailable", "storage-auto admission could not be recorded; no cleanup was attempted", map[string]any{"error": err.Error()})
	}
	admissionOutcome := "attempted"
	admissionCode := ""
	admissionRecorded := false
	// Registered before the storage-lock defers, so it runs after the lock is
	// released. The only admission write under the storage lock is
	// RecordAdmitted, which is bounded and part of no lock-order cycle.
	defer func() {
		if admissionRecorded {
			return
		}
		if err := admissionStore.Complete(admissionAttempt, admissionOutcome, returnExit, admissionCode, a.Now()); err != nil {
			details := map[string]any{"error": err.Error()}
			if result, ok := returned.Result.(autoResult); ok && (result.Mutated || result.MutationUncertain || result.Summary.Applied > 0 || returnExit == contract.ExitPartial) {
				// Preserve the completed result and report partial because the
				// cleanup may already have changed the host, even though its
				// terminal admission receipt could not be published.
				returned.OK = false
				returned.Errors = append(returned.Errors, contract.Message{Code: "maintenance_state_unavailable", Message: "storage-auto admission completion could not be recorded; inspect the operational journal before retrying", Details: details})
				returnExit = contract.ExitPartial
				return
			}
			returnExit = returned.Fail(contract.ExitOperational, "maintenance_state_unavailable", "storage-auto admission completion could not be recorded; inspect the operational journal before retrying", details)
		}
	}()

	held, wait, err := a.acquireAutoStorageLock()
	if err != nil {
		admissionOutcome = "refused"
		admissionCode = "apply_lock_unavailable"
		lockMessage := "the exclusive storage class lock could not be acquired"
		path, _ := lock.LockPath("storage")
		if errors.Is(err, lock.ErrLockWaitInterrupted) {
			// Nothing was held or changed. The streak is carried, not reset:
			// an interrupted wait is neither an admission nor contention.
			admissionCode = "storage_lock_wait_interrupted"
			return envelope, envelope.Fail(contract.ExitOperational, "storage_lock_wait_interrupted", "storage auto was interrupted while waiting for the storage lock; no cleanup was attempted", map[string]any{"error": err.Error(), "path": path, "lock_wait": autoLockWaitEvidence(wait)})
		}
		if errors.Is(err, lock.ErrLockHeld) {
			return a.recordAutoLockSkip(envelope, admissionStore, admissionAttempt, wait, &admissionRecorded)
		}
		return envelope, envelope.Fail(contract.ExitRefusal, "apply_lock_unavailable", lockMessage, map[string]any{"error": err.Error(), "path": path})
	}
	admissionOutcome = "admitted"
	runCtx, stopWatchdog := startAutoWatchdog(automaticEvaluationTimeout(storage)+10*time.Minute, 15*time.Second, os.Exit)
	defer stopWatchdog() // disarm only after the storage lock has been released
	defer func() {
		// This is registered before the completion recorder, so completion is
		// durable first. Scoped runs also report the actual released lock state.
		if err := held.Close(); err != nil {
			returnExit = returned.Fail(contract.ExitOperational, "apply_lock_unavailable", "storage lock release failed after the run", nil)
		} else if result, ok := returned.Result.(autoResult); ok {
			result.Lock.Acquired = false
			result.Lock.Detail = "exclusive class lock released after the journal and any maintenance completion"
			returned.Result = result
		}
	}()
	// Admission resets the lock-skip streak at the moment the lock is held,
	// not at completion: a long admitted run must not leave a stale streak for
	// a newer waiter to build on. No cleanup starts without this evidence.
	if _, err := admissionStore.RecordAdmitted(admissionAttempt, a.Now()); err != nil {
		admissionOutcome, admissionCode = "refused", "maintenance_state_unavailable"
		return envelope, envelope.Fail(contract.ExitOperational, "maintenance_state_unavailable", "storage-auto admission could not be recorded; no cleanup was attempted", map[string]any{"error": err.Error()})
	}
	// A valid plan for a subset cannot establish whole-host backlog coverage.
	backlogCoverageComplete := false
	evaluationDeferred := false
	// Scoped runs use separate receipts; only unscoped runs establish whole-host freshness.
	{
		store, err := maintenance.ScopedStore(request.Class)
		if err == nil {
			err = store.Begin(held, envelope.RequestID, pointerValue(source.Identity.Digest), a.Now())
		}
		if err != nil {
			return envelope, envelope.Fail(contract.ExitOperational, "maintenance_state_unavailable", "maintenance start could not be recorded; no cleanup was attempted", map[string]any{"error": err.Error()})
		}
		defer func() {
			completion := maintenance.Completion{ExitCode: returnExit, Details: autoOutcomeDetails(returned), NextAction: "inspect_failure", FreeBytesBefore: freeBefore, FreeBytesAfter: freeAfter, TargetFreeBytes: gibBytes(source.Storage.Headroom.TargetFreeGiB), GoalFreeBytes: gibBytes(source.Storage.CleanupGoalFreeGiB())}
			mutationPossible := false
			if result, ok := returned.Result.(autoResult); ok {
				mutationPossible = result.Mutated || result.MutationUncertain
				completion.Applied = result.Summary.Applied
				completion.ObservedBytes = result.Summary.ObservedBytes
				completion.FreeBytesBefore = &result.Effectiveness.FreeBytesBefore
				completion.FreeBytesAfter = &result.Effectiveness.FreeBytesAfter
				completion.NextAction = result.NextAction
				completion.BacklogKnown = backlogCoverageComplete && result.Validation.Passed
				// Positive live-use skips (SkippedInUse) are neutral, matching
				// autoOutcomeDetails and effectiveness evaluation: an active
				// process holding an eligible path is not a stalled reclaim
				// backlog. Unavailable probes stay in SkippedGate.
				completion.BacklogRemaining = evaluationDeferred || (result.Plan.Batch != nil && result.Plan.Batch.BacklogRemaining) || result.Summary.SkippedGate > 0 || result.Summary.Failed > 0 || result.Summary.Uncertain > 0
			}
			state, err := store.Finish(held, envelope.RequestID, completion, a.Now())
			if err != nil {
				code := contract.ExitOperational
				if mutationPossible || completion.Applied > 0 {
					code = contract.ExitPartial
				}
				returnExit = returned.Fail(code, "maintenance_state_unavailable", "maintenance completion could not be recorded; inspect the operational journal before retrying", map[string]any{"error": err.Error()})
			} else if result, ok := returned.Result.(autoResult); ok {
				result.Maintenance = &state
				returned.Result = result
			}
		}()
	}

	phase := func(name string) error {
		store, err := maintenance.ScopedStore(request.Class)
		if err != nil {
			return err
		}
		return store.Phase(held, envelope.RequestID, request.Class, name, a.Now())
	}
	if err := phase("observe"); err != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "maintenance_state_unavailable", "maintenance phase could not be recorded", nil)
	}

	observation, probeErr := a.Storage.Observe()
	if probeErr != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "storage_probe_failed", "storage capacity facts could not be verified", map[string]any{"adapter": a.Storage.AdapterID(), "error": probeErr.Error()})
	}
	freeBefore = &observation.FreeBytes
	capabilities := a.Storage.Capabilities(&observation, nil, a.Now())
	if validationErr := contract.ValidateCapabilities(capabilities, contract.StorageBaselines, a.Now()); validationErr != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "capability_schema_invalid", "adapter capability projection violated its assurance schema", map[string]any{"error": validationErr.Error()})
	}

	pressure := storageeval.SelectPressure(observation, storage)
	goalFreeBytes := gibBytes(storage.CleanupGoalFreeGiB())
	goalReached := goalFreeBytes > 0 && observation.FreeBytes >= goalFreeBytes
	reports := map[string]storageeval.Report{}
	// Publish once, under the storage lock, even if evaluated coverage later
	// refuses cleanup. The sample describes the pre-cleanup observation.
	defer func() { recordGrowthHistory(&returned, observation, a.Now(), reports) }()

	var skipped []string
	if goalReached {
		// No class was evaluated: freeze an empty plan, keep eligibility as
		// not_evaluated, and preserve the cursor and unknown backlog evidence.
		empty := *storage
		empty.Classes = map[string]config.Class{}
		storage = &empty
	} else {
		evalCtx, cancelEval := context.WithTimeout(runCtx, automaticEvaluationTimeout(storage))
		defer cancelEval()
		if err := phase("evaluate"); err != nil {
			return envelope, envelope.Fail(contract.ExitOperational, "maintenance_state_unavailable", "maintenance phase could not be recorded", nil)
		}
		schedule, saveCursor, err := evaluationSchedule(held, "auto:"+request.Class, pointerValue(source.Identity.Digest))
		if err != nil {
			return envelope, envelope.Fail(contract.ExitOperational, "maintenance_state_unavailable", "evaluation cursor could not be read", map[string]any{"error": err.Error()})
		}
		checkpoint = &schedule.CheckpointStats
		reports = evaluateClassesContext(scheduledContext(evalCtx, schedule), storage, a.Now(), &pressure, a.Storage)
		eligibility = eligibilityCounts(reports)
		if err := saveCursor(); err != nil {
			return envelope, envelope.Fail(contract.ExitOperational, "maintenance_state_unavailable", "evaluation cursor could not be saved; no cleanup attempted", map[string]any{"error": err.Error()})
		}
		evaluationDeferred = schedule.Deferred
		if schedule.Deferred {
			reason := schedule.LimitReason(evalCtx)
			envelope.Limits = contract.Limits{Limited: true, Reason: &reason}
		}
		storage, skipped = autoPlannableStorage(storage, reports)
		backlogCoverageComplete = len(skipped) == 0 && !evaluationDeferred
		if len(skipped) > 0 && storage == nil {
			exit := envelope.Fail(contract.ExitRefusal, "storage_class_not_plannable", "class evaluation did not satisfy its coverage and safety contract", unplannableClassDetails(skipped[0], reports[skipped[0]]))
			for _, name := range skipped[1:] {
				envelope.Errors = append(envelope.Errors, contract.Message{
					Code:    "storage_class_not_plannable",
					Message: "class evaluation did not satisfy its coverage and safety contract",
					Details: unplannableClassDetails(name, reports[name]),
				})
			}
			return envelope, exit
		}
	}

	if err := phase("plan"); err != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "maintenance_state_unavailable", "maintenance phase could not be recorded", nil)
	}
	planning := projectStoragePlanContext(runCtx, storageplan.BuildInput{
		EffectiveUID:     a.planEffectiveUID,
		MeasureDirectory: a.PlanMeasure,
		HostID:           pointerValue(envelope.Host.ID), AdapterID: observation.AdapterID, AdapterVersion: observation.AdapterVersion,
		HostctlVersion: Version, Now: a.Now(), Source: source.Identity, Storage: storage, Capabilities: capabilities, Pressure: &pressure, Reports: reports,
		// auto carries no review-sheet acknowledgement. Its only recorded
		// human authority is a retained-recovery answer, admitted inside
		// projectStoragePlan solely while attributable, state-bound and fresh.
	}, nil)
	envelope.Warnings = append(envelope.Warnings, planning.RecoveryWarnings...)
	if planning.Err != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "storage_plan_failed", "a frozen storage plan could not be projected", map[string]any{"error": planning.Err.Error()})
	}
	for name, report := range planning.Reports {
		if rejected := report.AdmissionRejections[storageplan.StickyOwnership]; rejected > 0 {
			item := eligibility[name]
			item.Eligible, item.State = report.EligibleCandidates, report.State
			item.BlockingReasons[storageplan.StickyOwnership] += rejected
			limitBlockingReasons(item.BlockingReasons)
			eligibility[name] = item
		}
	}
	for name, report := range planning.Reports {
		if report.State != "healthy" {
			return envelope, envelope.Fail(contract.ExitRefusal, "storage_class_not_plannable", "class evaluation did not satisfy its coverage and safety contract", unplannableClassDetails(name, report))
		}
	}
	addPlanningBlockers(eligibility, planning.Artifact)
	if planning.Artifact.Limits.Truncated {
		batch, batchErr := storageplan.PromoteBoundedBatch(planning.Artifact, storage, planning.Reports)
		if batchErr != nil {
			return envelope, envelope.Fail(contract.ExitOperational, "storage_plan_failed", "the truncated projection could not be promoted to a complete bounded batch", map[string]any{"error": batchErr.Error()})
		}
		planning.Artifact = batch
	}
	if exit, changed := a.confirmConfigUnchanged(&envelope, request, source, "the unattended plan was frozen"); changed {
		return envelope, exit
	}
	if planning.Artifact.Batch != nil && planning.Artifact.Batch.BacklogRemaining {
		reason := strings.Join(planning.Artifact.Batch.StopReasons, ",")
		envelope.Limits = contract.Limits{Limited: true, Reason: &reason}
	}

	if runCtx.Err() != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "apply_operation_timeout", "storage auto exceeded its wall-clock deadline before apply", nil)
	}
	if err := phase("apply"); err != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "maintenance_state_unavailable", "maintenance phase could not be recorded", nil)
	}
	applyRequest := request
	if goalReached {
		// The requested class was checked before admission. An empty goal-stop
		// plan deliberately names no evaluated classes and can authorize no act.
		applyRequest.Class = ""
	}
	envelope, exit := a.applyStorageArtifact(storageApplyInput{Context: runCtx, Request: applyRequest, Source: source, Envelope: envelope, Artifact: planning.Artifact, Caller: automaticStorageApply{ClassLock: held}})
	result := autoResultFrom(planning.Artifact, envelope.Result, capabilities)
	result.TargetFreeBytes = gibBytes(source.Storage.Headroom.TargetFreeGiB)
	result.GoalFreeBytes = goalFreeBytes
	result.NextAction = "hourly"
	if result.GoalFreeBytes > 0 && result.Effectiveness.FreeBytesAfter < result.GoalFreeBytes {
		result.NextAction = "inspect_no_progress"
		if (exit == contract.ExitOK || exit == contract.ExitPartial) && result.Summary.Applied > 0 && !result.MutationUncertain && result.Effectiveness.FreeBytesAfter > result.Effectiveness.FreeBytesBefore {
			result.NextAction = "continue"
			if !ContinueStorageAuto(contract.Envelope{Result: result, Errors: envelope.Errors}, exit) {
				result.NextAction = "inspect_no_progress"
			}
		}
	}
	if runCtx.Err() == nil && !result.DryRun && (exit == contract.ExitOK || exit == contract.ExitPartial) && !result.MutationUncertain {
		var pinWarnings []contract.Message
		result.PinRetention, pinWarnings = prunePrescribedPins(source.Storage, a.Now())
		envelope.Warnings = append(envelope.Warnings, pinWarnings...)
	}
	envelope.Result = result
	freeBefore = &result.Effectiveness.FreeBytesBefore
	freeAfter = &result.Effectiveness.FreeBytesAfter
	enrichAutoCapabilityRefusal(&envelope, capabilities)
	if len(skipped) > 0 {
		for _, name := range skipped {
			envelope.Errors = append(envelope.Errors, contract.Message{
				Code:    "storage_class_not_plannable",
				Message: "class evaluation did not satisfy its coverage and safety contract",
				Details: unplannableClassDetails(name, reports[name]),
			})
		}
		envelope.OK = false
		if exit == contract.ExitOK {
			exit = contract.ExitPartial
		}
	}
	return envelope, exit
}

func autoPlannableStorage(storage *config.Storage, reports map[string]storageeval.Report) (*config.Storage, []string) {
	skipped := make([]string, 0)
	plannable := map[string]config.Class{}
	for name, class := range storage.Classes {
		if reports[name].State == "healthy" {
			plannable[name] = class
			continue
		}
		skipped = append(skipped, name)
	}
	sort.Strings(skipped)
	if len(plannable) == 0 {
		return nil, skipped
	}
	if len(skipped) == 0 {
		return storage, nil
	}
	filtered := *storage
	filtered.Classes = plannable
	return &filtered, skipped
}

func unplannableClassDetails(name string, report storageeval.Report) map[string]any {
	return map[string]any{"class": name, "state": report.State, "report": report}
}

var (
	errAutoNoEligibleClasses = errors.New("no eligibility:auto storage class is prescribed")
	errAutoClassNotEligible  = errors.New("class eligibility is not auto")
	errAutoClassUnknown      = errors.New("storage class is not in the prescription")
)

func autoEligibleStorage(storage *config.Storage, className string) (*config.Storage, error) {
	if storage == nil {
		return nil, errAutoNoEligibleClasses
	}
	if className != "" {
		class, ok := storage.Classes[className]
		if !ok {
			return nil, fmt.Errorf("%w: %s", errAutoClassUnknown, className)
		}
		if class.Eligibility != "auto" {
			return nil, fmt.Errorf("%w: %s is %s", errAutoClassNotEligible, className, class.Eligibility)
		}
		scoped, err := scopedStorage(storage, className)
		if err != nil {
			return nil, fmt.Errorf("%w: %s", errAutoClassUnknown, className)
		}
		return scoped, nil
	}
	filtered := *storage
	filtered.Classes = map[string]config.Class{}
	for name, class := range storage.Classes {
		if class.Eligibility == "auto" {
			filtered.Classes[name] = class
		}
	}
	if len(filtered.Classes) == 0 {
		return nil, errAutoNoEligibleClasses
	}
	return &filtered, nil
}

func autoResultFrom(artifact storageplan.Artifact, existing any, capabilities contract.CapabilitySet) autoResult {
	out := autoResult{
		PlanOrigin:         inProcessPlanOrigin,
		Plan:               artifact,
		Validation:         applyValidation{Refusals: []applyRefusal{}},
		Actions:            []mutatingActionReport{},
		CapabilityEvidence: classApplyEvidence(capabilities),
	}
	result, ok := existing.(mutatingApplyResult)
	if !ok {
		return out
	}
	out.DryRun = result.DryRun
	out.Mutated = result.Mutated
	out.MutationUncertain = result.MutationUncertain
	out.Validation = result.Validation
	if out.Validation.Refusals == nil {
		out.Validation.Refusals = []applyRefusal{}
	}
	out.Lock = result.Lock
	out.Journal = result.Journal
	out.Actions = result.Actions
	if out.Actions == nil {
		out.Actions = []mutatingActionReport{}
	}
	out.Summary = result.Summary
	out.Effectiveness = result.Effectiveness
	return out
}

func classApplyEvidence(set contract.CapabilitySet) autoCapabilityEvidence {
	capability, ok := set["class_apply"]
	if !ok {
		return autoCapabilityEvidence{Name: "class_apply", Status: "absent", ProbeState: "unknown", Constraints: map[string]contract.Constraint{}}
	}
	constraints := capability.Constraints
	if constraints == nil {
		constraints = map[string]contract.Constraint{}
	}
	status := capability.Status
	if status == "" {
		status = "absent"
	}
	probeState := capability.ProbeState
	if probeState == "" {
		probeState = "unknown"
	}
	return autoCapabilityEvidence{
		Name: "class_apply", Status: status, Executable: capability.Executable,
		ProbeState: probeState, ProbedAt: capability.ProbedAt, ValidUntil: capability.ValidUntil,
		Constraints: constraints,
	}
}

func enrichAutoCapabilityRefusal(envelope *contract.Envelope, capabilities contract.CapabilitySet) {
	evidence := classApplyEvidence(capabilities)
	if evidence.Status == "supported" && evidence.Executable {
		return
	}
	for i, message := range envelope.Errors {
		if message.Code != "apply_refused" {
			continue
		}
		details := message.Details
		if details == nil {
			details = map[string]any{}
		}
		details["capability"] = evidence
		envelope.Errors[i].Details = details
	}
}

func worktreeAutoMissingClaim(storage *config.Storage) (string, config.Class) {
	if storage == nil {
		return "", config.Class{}
	}
	for name, class := range storage.Classes {
		if class.Handler == "worktree_reclaim" && class.Eligibility == "auto" && (class.ActiveClaim == nil || class.ActiveClaim.Document == "") {
			return name, class
		}
	}
	return "", config.Class{}
}

// acquireAutoStorageLock waits, bounded and cancellably, for the exclusive
// lock on the one pre-provisioned storage inode workspace admission and
// destructive cleanup share. It never creates or replaces that inode. Signals
// end the wait cleanly instead of killing the process mid-wait.
func (a *App) acquireAutoStorageLock() (*lock.Exclusive, lock.WaitReport, error) {
	path, err := lock.LockPath("storage")
	if err != nil {
		return nil, lock.WaitReport{}, err
	}
	parent := a.Context
	if parent == nil {
		parent = context.Background()
	}
	ctx, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	defer stop()
	held, report, err := lock.AcquireExclusiveWait(ctx, path, lock.WaitOptions{Timeout: a.AutoLockWait, Now: a.Now, Sleep: a.LockWaitSleep})
	if err == nil && ctx.Err() != nil {
		// A signal that arrived as the lock was granted would otherwise be
		// swallowed by stop(). Honour it before any cleanup starts.
		_ = held.Close()
		return nil, report, fmt.Errorf("%w: %v", lock.ErrLockWaitInterrupted, ctx.Err())
	}
	return held, report, err
}

func autoLockWaitEvidence(wait lock.WaitReport) maintenance.LockWait {
	mode := wait.HolderMode
	if mode == "" {
		mode = lock.HolderUnknown
	}
	attempts := wait.Attempts
	if attempts < 1 {
		attempts = 1
	}
	return maintenance.LockWait{
		WaitedMS: wait.Waited.Milliseconds(), DeadlineMS: wait.Timeout.Milliseconds(), Attempts: attempts,
		HolderMode: mode, HolderIdentity: "unknown",
	}
}

// recordAutoLockSkip turns a lock still held at the wait deadline into an
// honest skip: exit 0 because a single contended hour is a normal race and
// nothing destructive ran, but limited, warned, and durably counted in the
// admission receipt (never in the execution receipt, so it cannot refresh
// maintenance freshness). Failure to record it is never green.
func (a *App) recordAutoLockSkip(envelope contract.Envelope, store maintenance.AdmissionStore, attempt maintenance.Admission, wait lock.WaitReport, recorded *bool) (contract.Envelope, int) {
	evidence := autoLockWaitEvidence(wait)
	*recorded = true
	completed, superseded, err := store.CompleteWith(attempt, maintenance.AdmissionCompletion{Outcome: "skipped", ExitCode: contract.ExitOK, Code: maintenance.AdmissionLockContendedCode, LockWait: &evidence, At: a.Now()})
	if err != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "maintenance_state_unavailable", "storage-auto lock-contention skip could not be recorded; no cleanup was attempted", map[string]any{"error": err.Error(), "lock_wait": evidence})
	}
	skips := 0
	if completed.ConsecutiveLockSkips != nil {
		skips = *completed.ConsecutiveLockSkips
	}
	result := map[string]any{
		"outcome": "skipped", "reason": "already running", "next_action": "wait_for_running_apply",
		"lock_wait": evidence, "consecutive_lock_skips": skips,
		"lock_starved_after": maintenance.LockStarvedAfter, "admission_superseded": superseded,
	}
	envelope.Result = result
	reason := "storage_lock_wait_deadline"
	envelope.Limits = contract.Limits{Limited: true, Reason: &reason}
	envelope.Warnings = append(envelope.Warnings, contract.Warn("storage_auto_lock_contended", "the storage lock stayed held past storage auto's bounded wait; this run skipped and was recorded as a contention skip", map[string]any{"lock_wait": evidence, "consecutive_lock_skips": skips, "lock_starved_after": maintenance.LockStarvedAfter}))
	return envelope, contract.ExitOK
}
