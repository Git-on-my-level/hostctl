package app

import (
	"errors"

	"hostctl/internal/config"
	"hostctl/internal/contract"
	"hostctl/internal/lock"
	"hostctl/internal/managedfiles"
	managedconfig "hostctl/internal/managedfiles/config"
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
	held, lockErr := lock.AcquireShared()
	if lockErr != nil {
		return envelope, envelope.Fail(contract.ExitRefusal, "managed_file_lock_unavailable", "managed-files read lock could not be acquired", map[string]any{"error": lockErr.Error()})
	}
	defer held.Close()
	results := make([]managedFileReferenceResult, 0, len(prescription.References))
	counts := map[string]int{"total": 0, "current": 0, "absent": 0, "wrong_link": 0, "collision": 0, "source_missing": 0, "source_drift": 0, "indeterminate": 0}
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
		switch result.Observation.State {
		case "absent":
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
