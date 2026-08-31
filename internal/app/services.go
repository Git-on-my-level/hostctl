package app

import (
	"errors"
	"sort"

	"hostctl/internal/config"
	"hostctl/internal/contract"
	"hostctl/internal/lock"
	"hostctl/internal/services"
	serviceconfig "hostctl/internal/services/config"
)

type serviceReferenceResult struct {
	Name            string  `json:"name"`
	AuthorityName   string  `json:"authority_name"`
	AuthorityKind   string  `json:"authority_kind"`
	AuthorityDomain *string `json:"authority_domain"`
	Expect          string  `json:"expect"`
	State           string  `json:"state"`
	Activity        string  `json:"activity"`
	LastExitCode    *int    `json:"last_exit_code"`
	Satisfied       bool    `json:"satisfied"`
}

func (a *App) runServicesCapabilities(request Request, envelope contract.Envelope) (contract.Envelope, int) {
	set := a.Services.Capabilities(a.Now())
	if err := contract.ValidateCapabilities(set, contract.ServiceBaselines, a.Now()); err != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "service_capability_schema_invalid", "services adapter capability projection violated its assurance schema", map[string]any{"error": err.Error()})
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
	envelope.Result = map[string]any{"class": "services", "adapter": a.Services.ID(), "capabilities": set, "requirements": results}
	if !matched {
		envelope.OK = false
		envelope.Errors = append(envelope.Errors, contract.Message{Code: "service_capability_requirement_unsatisfied", Message: "one or more services capability requirements were not satisfied", Details: map[string]any{"requirements": results}})
		return envelope, contract.ExitRefusal
	}
	return envelope, contract.ExitOK
}

func (a *App) runServices(request Request, source config.Source, envelope contract.Envelope) (contract.Envelope, int) {
	if source.Identity.State != "ready" || source.Identity.Source == nil {
		return envelope, envelope.Fail(contract.ExitConfig, "config_not_ready", "services operations require a ready prescription source", contract.ConfigStateDetails(source.Identity))
	}
	prescription, _, err := serviceconfig.Load(*source.Identity.Source, envelope.Host.ID, a.Now())
	if err != nil {
		return serviceConfigFailure(envelope, err)
	}
	if prescription.Manager != a.Services.Manager() {
		return envelope, envelope.Fail(contract.ExitConfig, "services_config_manager_mismatch", "services prescription manager does not match the platform adapter", map[string]any{"prescribed": prescription.Manager, "adapter": a.Services.Manager()})
	}
	held, lockErr := lock.AcquireShared()
	if lockErr != nil {
		return envelope, envelope.Fail(contract.ExitRefusal, "service_lock_unavailable", "services read lock could not be acquired", map[string]any{"error": lockErr.Error()})
	}
	defer held.Close()
	references := serviceconfig.SortedReferences(prescription)
	targets := make([]services.Target, 0, len(references))
	for _, reference := range references {
		targets = append(targets, services.Target{Name: reference.Authority.Name, Domain: reference.Authority.Domain})
	}
	snapshot, snapshotErr := a.Services.Observe(targets)
	if snapshotErr != nil {
		return envelope, envelope.Fail(contract.ExitRefusal, "service_snapshot_indeterminate", "the native supervisor did not produce a complete trustworthy observation", map[string]any{"adapter": a.Services.ID()})
	}
	results, projectionErr := projectServices(references, snapshot)
	if projectionErr != nil {
		return envelope, envelope.Fail(contract.ExitRefusal, "service_snapshot_indeterminate", "the native supervisor observation was incomplete", map[string]any{"adapter": a.Services.ID()})
	}
	if exit, changed := a.confirmConfigUnchanged(&envelope, request, source, "the native service authority was inspected"); changed {
		return envelope, exit
	}
	counts := serviceCounts(results)
	base := map[string]any{"adapter": a.Services.ID(), "manager": a.Services.Manager(), "observed_at": snapshot.ObservedAt.UTC().Format("2006-01-02T15:04:05Z"), "references": results, "counts": counts}
	if request.Command == "services.status" {
		envelope.Result = base
		return envelope, contract.ExitOK
	}
	if request.Command == "services.inventory" {
		base["capabilities"] = a.Services.Capabilities(a.Now())
		envelope.Result = base
		return envelope, contract.ExitOK
	}
	if request.Command != "services.doctor" {
		return envelope, envelope.Fail(contract.ExitUsage, "usage_error", "services command is not implemented", nil)
	}
	findings := []finding{}
	for _, result := range results {
		if result.State == "absent" {
			findings = append(findings, finding{Code: "service_absent", Severity: "critical", Message: "prescribed native service unit is absent", Evidence: map[string]any{"reference": result.Name, "authority_name": result.AuthorityName}})
		} else if !result.Satisfied {
			findings = append(findings, finding{Code: "service_expectation_unmet", Severity: "critical", Message: "prescribed native service state is not satisfied", Evidence: map[string]any{"reference": result.Name, "expect": result.Expect, "state": result.State, "activity": result.Activity}})
		}
	}
	if counts["satisfied"] < prescription.Coverage.MinSatisfied {
		findings = append(findings, finding{Code: "service_coverage_unmet", Severity: "critical", Message: "satisfied service count is below the configured floor", Evidence: map[string]any{"satisfied": counts["satisfied"], "min_satisfied": prescription.Coverage.MinSatisfied}})
	}
	state := "healthy"
	if len(findings) != 0 {
		state = "unhealthy"
		envelope.OK = false
		envelope.Errors = append(envelope.Errors, contract.Message{Code: "service_doctor_findings", Message: "one or more services findings require attention", Details: map[string]any{"finding_count": len(findings)}})
	}
	base["state"] = state
	base["findings"] = findings
	base["coverage"] = map[string]any{"min_satisfied": prescription.Coverage.MinSatisfied, "satisfied": counts["satisfied"]}
	envelope.Result = base
	if len(findings) != 0 {
		return envelope, contract.ExitRefusal
	}
	return envelope, contract.ExitOK
}

func projectServices(references []serviceconfig.Reference, snapshot services.Snapshot) ([]serviceReferenceResult, error) {
	if len(snapshot.Services) != len(references) {
		return nil, services.ErrObservationIncomplete
	}
	results := make([]serviceReferenceResult, 0, len(references))
	for _, reference := range references {
		target := services.Target{Name: reference.Authority.Name, Domain: reference.Authority.Domain}
		observed, ok := snapshot.Services[target.Key()]
		if !ok {
			return nil, services.ErrObservationIncomplete
		}
		satisfied := observed.State == "loaded" && ((reference.Expect == "loaded" && (observed.Activity == "running" || observed.Activity == "waiting")) || (reference.Expect == "running" && observed.Activity == "running"))
		var domain *string
		if reference.Authority.Domain != "" {
			value := reference.Authority.Domain
			domain = &value
		}
		results = append(results, serviceReferenceResult{Name: reference.Name, AuthorityName: reference.Authority.Name, AuthorityKind: reference.Authority.Kind, AuthorityDomain: domain, Expect: reference.Expect, State: observed.State, Activity: observed.Activity, LastExitCode: observed.LastExitCode, Satisfied: satisfied})
	}
	sort.Slice(results, func(i, j int) bool { return results[i].Name < results[j].Name })
	return results, nil
}
func serviceCounts(results []serviceReferenceResult) map[string]int {
	counts := map[string]int{"total": len(results), "loaded": 0, "absent": 0, "running": 0, "waiting": 0, "failed": 0, "other": 0, "not_loaded": 0, "satisfied": 0, "unsatisfied": 0}
	for _, result := range results {
		counts[result.State]++
		counts[result.Activity]++
		if result.Satisfied {
			counts["satisfied"]++
		} else {
			counts["unsatisfied"]++
		}
	}
	return counts
}
func serviceConfigFailure(envelope contract.Envelope, err error) (contract.Envelope, int) {
	var configErr *serviceconfig.Error
	if errors.As(err, &configErr) {
		switch configErr.Code {
		case "services_config_missing":
			return envelope, envelope.Fail(contract.ExitConfig, "services_config_missing", "config source has no services prescription", map[string]any{"path": configErr.Path})
		case "services_config_host_mismatch":
			return envelope, envelope.Fail(contract.ExitConfig, "services_config_host_mismatch", "services prescription does not match the live host", map[string]any{"path": configErr.Path})
		case "services_config_expired":
			return envelope, envelope.Fail(contract.ExitConfig, "services_config_expired", "services prescription has expired", map[string]any{"path": configErr.Path})
		default:
			return envelope, envelope.Fail(contract.ExitConfig, "services_config_invalid", "services prescription is invalid", map[string]any{"path": configErr.Path, "reason": configErr.Code})
		}
	}
	return envelope, envelope.Fail(contract.ExitOperational, "services_config_invalid", "services prescription could not be loaded", nil)
}
