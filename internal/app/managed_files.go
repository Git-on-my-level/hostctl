package app

import (
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/lock"
	"github.com/Git-on-my-level/hostctl/internal/managedfiles"
	managedconfig "github.com/Git-on-my-level/hostctl/internal/managedfiles/config"
	"github.com/Git-on-my-level/hostctl/internal/managedfiles/mutate"
	managedplan "github.com/Git-on-my-level/hostctl/internal/managedfiles/plan"
)

type managedFileReferenceResult struct {
	Name        string                   `json:"name"`
	Description string                   `json:"description"`
	Observation managedfiles.Observation `json:"observation"`
}

func (a *App) runManagedFilesCapabilities(request Request, envelope contract.Envelope) (contract.Envelope, int) {
	set := a.ManagedFiles.Capabilities(a.Now())
	if err := contract.ValidateCapabilities(set, contract.ManagedFileBaselines, a.Now()); err != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "managed_file_capability_schema_invalid", "managed-files adapter capability projection violated its assurance schema", map[string]any{"error": err.Error()})
	}
	results := make([]contract.RequirementResult, 0, len(request.Requirements))
	matched := true
	for _, expression := range request.Requirements {
		result, err := contract.MatchRequirement(set, expression)
		if err != nil {
			return envelope, envelope.Fail(contract.ExitUsage, "requirement_invalid", err.Error(), map[string]any{"requirement": expression})
		}
		results = append(results, result)
		matched = matched && result.Matched
	}
	envelope.Result = map[string]any{"class": "managed-files", "adapter": a.ManagedFiles.ID(), "capabilities": set, "requirements": results}
	if !matched {
		envelope.OK = false
		envelope.Errors = append(envelope.Errors, contract.Message{Code: "managed_file_capability_requirement_unsatisfied", Message: "one or more managed-files capability requirements were not satisfied", Details: map[string]any{"requirements": results}})
		return envelope, contract.ExitRefusal
	}
	return envelope, contract.ExitOK
}

func (a *App) runManagedFiles(request Request, source config.Source, envelope contract.Envelope) (contract.Envelope, int) {
	if source.Identity.State != "ready" || source.Identity.Source == nil {
		return envelope, envelope.Fail(contract.ExitConfig, "config_not_ready", "managed-files operations require a ready prescription source", contract.ConfigStateDetails(source.Identity))
	}
	prescription, _, err := managedconfig.Load(*source.Identity.Source, envelope.Host.ID, a.Now())
	if err != nil {
		return managedFilesConfigFailure(envelope, err)
	}
	held, lockErr := a.acquireManagedFilesShared()
	if lockErr != nil {
		return envelope, envelope.Fail(contract.ExitRefusal, "managed_file_lock_unavailable", "managed-files read lock could not be acquired", map[string]any{"error": lockErr.Error()})
	}
	defer held.Close()
	results := make([]managedFileReferenceResult, 0, len(prescription.References))
	counts := map[string]int{"total": 0, "current": 0, "absent": 0, "wrong_link": 0, "collision": 0, "source_missing": 0, "source_drift": 0, "stale_copy": 0, "wrong_owner": 0, "wrong_mode": 0, "unsafe_parent": 0, "unsafe_acl": 0, "indeterminate": 0}
	for _, reference := range managedconfig.SortedReferences(prescription) {
		observation := a.ManagedFiles.Inspect(prescription, reference)
		results = append(results, managedFileReferenceResult{Name: reference.Name, Description: reference.Description, Observation: observation})
		counts["total"]++
		counts[observation.State]++
	}
	if exit, changed := a.confirmConfigUnchanged(&envelope, request, source, "managed source documents and link attributes were inspected"); changed {
		return envelope, exit
	}
	base := map[string]any{"adapter": a.ManagedFiles.ID(), "references": results, "counts": counts}
	if request.Command == "managed-files.status" {
		if !request.All {
			summarizeStatus(base, results, counts, func(row managedFileReferenceResult) bool { return row.Observation.State == "current" })
		}
		envelope.Result = base
		if counts["indeterminate"] != 0 {
			envelope.OK = false
			envelope.Errors = append(envelope.Errors, contract.Message{Code: "managed_file_observation_indeterminate", Message: "one or more managed-file references could not be classified"})
			return envelope, contract.ExitRefusal
		}
		return envelope, contract.ExitOK
	}
	if request.Command == "managed-files.inventory" {
		base["capabilities"] = a.ManagedFiles.Capabilities(a.Now())
		envelope.Result = base
		if counts["indeterminate"] != 0 {
			envelope.OK = false
			envelope.Errors = append(envelope.Errors, contract.Message{Code: "managed_file_observation_indeterminate", Message: "one or more managed-file references could not be classified"})
			return envelope, contract.ExitRefusal
		}
		return envelope, contract.ExitOK
	}
	if request.Command != "managed-files.doctor" {
		return envelope, envelope.Fail(contract.ExitUsage, "usage_error", "managed-files command is not implemented", nil)
	}
	findings := []finding{}
	for _, result := range results {
		if result.Observation.State == "current" {
			continue
		}
		evidence := map[string]any{"reference": result.Name, "state": result.Observation.State}
		if copyObservation := result.Observation.Copy; copyObservation != nil {
			evidence["target_path"] = result.Observation.TargetPath
			evidence["mismatches"] = copyObservation.Mismatches
			evidence["install_authority"] = copyObservation.InstallAuthority
			// An absent or otherwise drifted copy can sit behind an unsafe
			// ancestor; the reinstall must not land there unexamined.
			evidence["unsafe_parent"] = copyObservation.UnsafeParent
			evidence["unsafe_reason"] = copyObservation.UnsafeReason
			evidence["acl_state"] = copyObservation.ACLState
			switch result.Observation.State {
			case "absent":
				findings = append(findings, finding{Code: "managed_file_copy_absent", Severity: "critical", Message: "root-owned copy target is absent", Evidence: evidence})
				continue
			case "stale_copy":
				findings = append(findings, finding{Code: "managed_file_copy_stale", Severity: "critical", Message: "root-owned copy bytes differ from the reviewed source", Evidence: evidence})
				continue
			case "wrong_owner":
				findings = append(findings, finding{Code: "managed_file_copy_wrong_owner", Severity: "critical", Message: "root-owned copy target is not owned by root", Evidence: evidence})
				continue
			case "wrong_mode":
				findings = append(findings, finding{Code: "managed_file_copy_wrong_mode", Severity: "critical", Message: "root-owned copy target mode differs from the prescription", Evidence: evidence})
				continue
			case "unsafe_parent":
				findings = append(findings, finding{Code: "managed_file_copy_unsafe_parent", Severity: "critical", Message: "an ancestor of the root-owned copy is a symlink, not root-owned, group or world writable, or grants write through an ACL", Evidence: evidence})
				continue
			case "unsafe_acl":
				findings = append(findings, finding{Code: "managed_file_copy_unsafe_acl", Severity: "critical", Message: "the root-owned copy has an ACL entry granting a non-root principal write-class rights", Evidence: evidence})
				continue
			case "collision":
				findings = append(findings, finding{Code: "managed_file_copy_wrong_type", Severity: "critical", Message: "root-owned copy target exists and is not a regular file", Evidence: evidence})
				continue
			}
		}
		switch result.Observation.State {
		case "absent":
			if result.Observation.ParentPath != "" {
				evidence["target_path"] = result.Observation.TargetPath
				evidence["parent_path"] = result.Observation.ParentPath
				findings = append(findings, finding{Code: "managed_file_parent_missing", Severity: "critical", Message: "the host provisioning authority must resolve the named ancestor and provision the target parent before the managed-file link can be applied", Evidence: evidence})
				continue
			}
			findings = append(findings, finding{Code: "managed_file_absent", Severity: "critical", Message: "managed-file target is absent", Evidence: evidence})
		case "wrong_link":
			findings = append(findings, finding{Code: "managed_file_wrong_link", Severity: "critical", Message: "managed-file target has different link text", Evidence: evidence})
		case "collision":
			findings = append(findings, finding{Code: "managed_file_collision", Severity: "critical", Message: "managed-file target exists and is not a symlink", Evidence: evidence})
		case "source_missing":
			findings = append(findings, finding{Code: "managed_file_source_missing", Severity: "critical", Message: "managed-file source is absent", Evidence: evidence})
		case "source_drift":
			findings = append(findings, finding{Code: "managed_file_source_drift", Severity: "critical", Message: "managed-file source digest differs from the prescription", Evidence: evidence})
		default:
			findings = append(findings, finding{Code: "managed_file_observation_indeterminate", Severity: "critical", Message: "managed-file reference could not be classified", Evidence: evidence})
		}
	}
	if counts["current"] < prescription.Coverage.MinCurrent {
		findings = append(findings, finding{Code: "managed_file_coverage_unmet", Severity: "critical", Message: "current reference count is below the configured floor", Evidence: map[string]any{"current": counts["current"], "min_current": prescription.Coverage.MinCurrent}})
	}
	state := "healthy"
	if len(findings) != 0 {
		state = "unhealthy"
		envelope.OK = false
		envelope.Errors = append(envelope.Errors, contract.Message{Code: "managed_file_doctor_findings", Message: "one or more managed-files findings require attention", Details: map[string]any{"finding_count": len(findings)}})
	}
	base["state"] = state
	base["findings"] = findings
	base["coverage"] = map[string]any{"min_current": prescription.Coverage.MinCurrent, "current": counts["current"]}
	envelope.Result = base
	if len(findings) != 0 {
		return envelope, contract.ExitRefusal
	}
	return envelope, contract.ExitOK
}

func (a *App) runManagedFilesPlan(request Request, source config.Source, envelope contract.Envelope) (contract.Envelope, int) {
	if source.Identity.State != "ready" || source.Identity.Source == nil {
		return envelope, envelope.Fail(contract.ExitConfig, "config_not_ready", "managed-files planning requires a ready prescription source", contract.ConfigStateDetails(source.Identity))
	}
	prescription, _, err := managedconfig.Load(*source.Identity.Source, envelope.Host.ID, a.Now())
	if err != nil {
		return managedFilesConfigFailure(envelope, err)
	}
	held, err := a.acquireManagedFilesShared()
	if err != nil {
		return envelope, envelope.Fail(contract.ExitRefusal, "managed_file_lock_unavailable", "managed-files planning lock could not be acquired", map[string]any{"error": err.Error()})
	}
	defer held.Close()
	observations := map[string]managedfiles.Observation{}
	for _, reference := range managedconfig.SortedReferences(prescription) {
		observations[reference.Name] = a.ManagedFiles.Inspect(prescription, reference)
	}
	if exit, changed := a.confirmConfigUnchanged(&envelope, request, source, "managed-file mutation plan was being frozen"); changed {
		return envelope, exit
	}
	artifact, err := managedplan.Build(managedplan.BuildInput{HostID: valueOrEmpty(envelope.Host.ID), AdapterID: a.ManagedFiles.ID(), Now: a.Now(), Source: source.Identity, Prescription: prescription, Capabilities: a.ManagedFiles.Capabilities(a.Now()), Observations: observations})
	if err != nil {
		return envelope, envelope.Fail(contract.ExitRefusal, "managed_file_plan_refused", "managed-files plan could not be frozen safely", map[string]any{"error": err.Error()})
	}
	envelope.Result = artifact
	if len(artifact.PrivilegedInstallRequired) != 0 {
		envelope.Warnings = append(envelope.Warnings, contract.Message{Code: "managed_file_privileged_install_required", Message: "root-owned copy targets differ from the prescription; hostctl verifies them and never writes them, so rerun the reviewed privileged installer", Details: map[string]any{"references": artifact.PrivilegedInstallRequired}})
	}
	envelope.NextActions = append(envelope.NextActions, contract.Message{Code: "next_managed_files_apply_dry_run", Message: "save this frozen plan, review it, then re-check it without mutation", Details: map[string]any{"argv": []string{"hostctl", "managed-files", "apply", "--plan", "<saved-plan.json>", "--dry-run"}}})
	if len(artifact.Refusals) != 0 {
		envelope.OK = false
		envelope.Errors = append(envelope.Errors, contract.Message{Code: "managed_file_reference_refused", Message: "one or more managed-file references were deferred because their observed target state cannot authorize an action", Details: map[string]any{"refusal_count": len(artifact.Refusals), "references": artifact.Refusals}})
		return envelope, contract.ExitPartial
	}
	return envelope, contract.ExitOK
}

func (a *App) runManagedFilesMutation(request Request, source config.Source, envelope contract.Envelope) (contract.Envelope, int) {
	if !request.DryRun {
		envelope.SideEffectClass = "local_operational_write"
	}
	if source.Identity.State != "ready" || source.Identity.Source == nil {
		return envelope, envelope.Fail(contract.ExitConfig, "config_not_ready", "managed-files mutation requires a ready prescription source", contract.ConfigStateDetails(source.Identity))
	}
	artifact, err := managedplan.Read(request.PlanPath)
	if err != nil {
		return envelope, envelope.Fail(contract.ExitRefusal, "managed_file_plan_invalid", "managed-files plan could not be validated", map[string]any{"error": err.Error()})
	}
	if err := validateManagedFilePlanBinding(artifact, source, envelope, a.ManagedFiles.ID(), a.ManagedFiles.Capabilities(a.Now()), a.Now()); err != nil {
		return envelope, envelope.Fail(contract.ExitRefusal, "managed_file_plan_stale", "managed-files plan no longer binds the live host and prescription", map[string]any{"error": err.Error()})
	}
	prescription, _, err := managedconfig.Load(*source.Identity.Source, envelope.Host.ID, a.Now())
	if err != nil {
		return managedFilesConfigFailure(envelope, err)
	}
	if err := validateManagedFileActions(artifact, prescription); err != nil {
		return envelope, envelope.Fail(contract.ExitRefusal, "managed_file_plan_stale", "managed-files plan actions no longer match the prescription", map[string]any{"error": err.Error()})
	}
	if request.DryRun {
		held, lockErr := a.acquireManagedFilesShared()
		if lockErr != nil {
			return envelope, envelope.Fail(contract.ExitRefusal, "managed_file_lock_unavailable", "managed-files dry-run lock could not be acquired", map[string]any{"error": lockErr.Error()})
		}
		defer held.Close()
		result, err := mutate.Execute(artifact, directionForManagedCommand(request.Command), true, a.Now())
		if err != nil {
			return envelope, envelope.Fail(contract.ExitRefusal, "managed_file_precondition_changed", "managed-files dry run found a changed precondition", map[string]any{"error": err.Error()})
		}
		envelope.Result = result
		return envelope, managedFilesMutationCompletion(&envelope, request.Command, artifact)
	}
	held, err := a.ManagedFilesExclusiveLock()
	if err != nil {
		return envelope, envelope.Fail(contract.ExitRefusal, "managed_file_lock_unavailable", "managed-files exclusive lock could not be acquired", map[string]any{"error": err.Error()})
	}
	defer held.Close()
	if exit, changed := a.confirmConfigUnchanged(&envelope, request, source, "managed-file mutation was about to start"); changed {
		return envelope, exit
	}
	if request.Command == "managed-files.apply" {
		for _, action := range artifact.Actions {
			reference := prescription.References[action.Name]
			observation := a.ManagedFiles.Inspect(prescription, reference)
			if observation.ObservedDigest == nil || *observation.ObservedDigest != action.SourceSHA256 || observation.State == "source_drift" || observation.State == "source_missing" || observation.State == "indeterminate" || observation.State == "collision" {
				return envelope, envelope.Fail(contract.ExitRefusal, "managed_file_source_revalidation_failed", "managed-file source or target could not be revalidated", map[string]any{"reference": action.Name, "state": observation.State})
			}
		}
	}
	if verifier, ok := held.(interface{ Verify() error }); ok {
		if err := verifier.Verify(); err != nil {
			return envelope, envelope.Fail(contract.ExitRefusal, "managed_file_lock_unavailable", "managed-files exclusive lock no longer verifies", map[string]any{"error": err.Error()})
		}
	}
	result, err := mutate.Execute(artifact, directionForManagedCommand(request.Command), false, a.Now())
	if err != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "managed_file_mutation_failed", "managed-files mutation did not complete", map[string]any{"error": err.Error()})
	}
	envelope.Result = result
	if exit, changed := a.confirmConfigUnchanged(&envelope, request, source, "managed-file mutation completed"); changed {
		return envelope, exit
	}
	return envelope, managedFilesMutationCompletion(&envelope, request.Command, artifact)
}

func managedFilesMutationCompletion(envelope *contract.Envelope, command string, artifact managedplan.Artifact) int {
	if command != "managed-files.apply" || len(artifact.Refusals) == 0 {
		return contract.ExitOK
	}
	envelope.OK = false
	envelope.Errors = append(envelope.Errors, contract.Message{Code: "managed_file_reference_refused", Message: "managed-files apply processed the safe actions but one or more references remain refused", Details: map[string]any{"refusal_count": len(artifact.Refusals), "references": artifact.Refusals}})
	return contract.ExitPartial
}

func directionForManagedCommand(command string) string {
	if command == "managed-files.reverse" {
		return "reverse"
	}
	return "forward"
}

func validateManagedFilePlanBinding(artifact managedplan.Artifact, source config.Source, envelope contract.Envelope, adapterID string, capabilities contract.CapabilitySet, now time.Time) error {
	if envelope.Host.ID == nil || artifact.HostID != *envelope.Host.ID {
		return errors.New("host identity differs")
	}
	if artifact.AdapterID != adapterID {
		return errors.New("adapter identity differs")
	}
	if source.Identity.Source == nil || source.Identity.Digest == nil || artifact.Prescription.Source != *source.Identity.Source || artifact.Prescription.Digest != *source.Identity.Digest {
		return errors.New("config source or digest differs")
	}
	if !sameOptionalString(artifact.Prescription.Commit, source.Identity.Commit) || !sameOptionalBool(artifact.Prescription.Clean, source.Identity.Clean) {
		return errors.New("config commit or cleanliness differs")
	}
	expires, err := time.Parse(time.RFC3339, artifact.ExpiresAt)
	if err != nil || !now.Before(expires) {
		return errors.New("plan has expired")
	}
	digest, err := capabilities.StableDigest()
	if err != nil || digest != artifact.CapabilityDigest {
		return errors.New("capability assurance differs")
	}
	return nil
}

func validateManagedFileActions(artifact managedplan.Artifact, prescription *managedconfig.Config) error {
	if artifact.ReferenceCount != len(prescription.References) {
		return errors.New("reference count differs")
	}
	for _, action := range artifact.Actions {
		reference, ok := prescription.References[action.Name]
		if !ok {
			return fmt.Errorf("reference %s is absent", action.Name)
		}
		if reference.Target.VerifyOnly() {
			return fmt.Errorf("reference %s is a verify-only root-owned copy and is never written", action.Name)
		}
		if managedconfig.ExpectedSourcePath(prescription, reference) != action.SourcePath || reference.Source.SHA256 != action.SourceSHA256 || reference.Target.Path != action.TargetPath || action.DesiredLinkText != action.SourcePath {
			return fmt.Errorf("reference %s mapping differs", action.Name)
		}
	}
	for _, refusal := range artifact.Refusals {
		reference, ok := prescription.References[refusal.Name]
		if !ok {
			return fmt.Errorf("refused reference %s is absent", refusal.Name)
		}
		// A verify-only collision is a drifted copy, recorded as a privileged
		// install. Only an indeterminate copy is a per-reference refusal.
		// Symlink refusals, including parent_missing, bind to the target path.
		if reference.Target.Path != refusal.TargetPath || (reference.Target.VerifyOnly() && refusal.State != "indeterminate") {
			return fmt.Errorf("refused reference %s mapping differs", refusal.Name)
		}
	}
	return nil
}

func sameOptionalString(left, right *string) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}
func sameOptionalBool(left, right *bool) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}
func valueOrEmpty(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func defaultManagedFilesSharedLock() (io.Closer, error) {
	return lock.AcquireSharedClass("managed-files")
}
func defaultManagedFilesExclusiveLock() (io.Closer, error) {
	return lock.AcquireExclusive("managed-files")
}
func (a *App) acquireManagedFilesShared() (io.Closer, error) {
	if a.ManagedFilesSharedLock != nil {
		return a.ManagedFilesSharedLock()
	}
	// Direct unit tests of the read helper predate mutation; the real Run path
	// always installs the fixed class-lock function above.
	return lock.AcquireShared()
}

func managedFilesConfigFailure(envelope contract.Envelope, err error) (contract.Envelope, int) {
	var configErr *managedconfig.Error
	if errors.As(err, &configErr) {
		switch configErr.Code {
		case "managed_files_config_missing":
			return envelope, envelope.Fail(contract.ExitConfig, "managed_files_config_missing", "config source has no managed-files prescription", map[string]any{"path": configErr.Path})
		case "managed_files_config_host_mismatch":
			return envelope, envelope.Fail(contract.ExitConfig, "managed_files_config_host_mismatch", "managed-files prescription does not match the live host", map[string]any{"path": configErr.Path})
		case "managed_files_config_expired":
			return envelope, envelope.Fail(contract.ExitConfig, "managed_files_config_expired", "managed-files prescription has expired", map[string]any{"path": configErr.Path})
		default:
			return envelope, envelope.Fail(contract.ExitConfig, "managed_files_config_invalid", "managed-files prescription is invalid", map[string]any{"path": configErr.Path, "reason": configErr.Code})
		}
	}
	return envelope, envelope.Fail(contract.ExitOperational, "managed_files_config_invalid", "managed-files prescription could not be loaded", nil)
}
