package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"syscall"

	"hostctl/internal/config"
	"hostctl/internal/contract"
	"hostctl/internal/lock"
	"hostctl/internal/storage/apply"
	storageplan "hostctl/internal/storage/plan"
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
// Mutating apply is not implemented. Invoking `storage apply` without --dry-run
// refuses; it never silently degrades into a dry run, because a caller that
// believes it deleted something is worse off than one told it deleted nothing.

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
		nextStorageApplyDryRun(&envelope, request.PlanPath)
		return envelope, envelope.Fail(contract.ExitRefusal, "apply_not_implemented",
			"mutating storage apply is not implemented in this milestone; re-run with --dry-run to report what it would do",
			map[string]any{"plan": request.PlanPath})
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
		Now:                  a.Now(),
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
	var artifact storageplan.Artifact
	decoder := json.NewDecoder(strings.NewReader(string(data)))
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
	file, err := os.OpenFile(path, os.O_RDONLY, 0)
	if err != nil {
		observation.Detail = fmt.Sprintf("the lock inode could not be opened for a probe: %v", err)
		return observation
	}
	defer file.Close()
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			observation.State = "held"
			observation.Detail = "another process holds the class lock; apply would refuse rather than wait"
			return observation
		}
		observation.Detail = fmt.Sprintf("the lock inode could not be probed: %v", err)
		return observation
	}
	_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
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
