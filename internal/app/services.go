package app

import (
	"errors"
	"os/user"
	"sort"
	"strings"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/lock"
	"github.com/Git-on-my-level/hostctl/internal/services"
	serviceconfig "github.com/Git-on-my-level/hostctl/internal/services/config"
	"github.com/Git-on-my-level/hostctl/internal/services/procfact"
	"github.com/Git-on-my-level/hostctl/internal/services/readiness"
)

type serviceReferenceResult struct {
	Name            string                    `json:"name"`
	AuthorityName   string                    `json:"authority_name"`
	AuthorityKind   string                    `json:"authority_kind"`
	AuthorityDomain *string                   `json:"authority_domain"`
	Expect          string                    `json:"expect"`
	State           string                    `json:"state"`
	Activity        string                    `json:"activity"`
	LastExitCode    *int                      `json:"last_exit_code"`
	Satisfied       bool                      `json:"satisfied"`
	SupervisorPID   *int                      `json:"supervisor_pid"`
	Diagnostics     *serviceDiagnosticsResult `json:"diagnostics,omitempty"`
	Readiness       *readiness.Result         `json:"readiness,omitempty"`
	Orientation     *serviceOrientationResult `json:"orientation,omitempty"`
}

type serviceOrientationResult struct {
	NativeInspection serviceNativeInspection  `json:"native_inspection"`
	Files            []serviceOrientationFile `json:"files"`
}

type serviceNativeInspection struct {
	State             string   `json:"state"`
	InspectArgv       []string `json:"inspect_argv"`
	RecoveryArgv      []string `json:"recovery_argv"`
	RecoveryExecuted  bool     `json:"recovery_executed"`
	RecoveryPrivilege string   `json:"recovery_privilege"`
	Evidence          string   `json:"evidence"`
}

type serviceOrientationFile struct {
	Role   string `json:"role"`
	Path   string `json:"path"`
	Source string `json:"source"`
}

type serviceDiagnosticsResult struct {
	Identity   diagnosticComparison `json:"identity"`
	Version    diagnosticComparison `json:"version"`
	Scheduling diagnosticScheduling `json:"scheduling"`
	Health     diagnosticHealth     `json:"health"`
}

type diagnosticComparison struct {
	Expected *string `json:"expected"`
	Observed *string `json:"observed"`
	State    string  `json:"state"`
	Evidence string  `json:"evidence"`
}

// diagnosticScheduling keeps the two scheduling authorities separate. On
// launchd, ProcessType comes from the plist on disk while SpawnType comes from
// the loaded launchctl unit. The plist alone is not proof of effective loaded
// scheduling, so a missing or uncorrelated loaded value remains unavailable.
type diagnosticScheduling struct {
	Expected   *string `json:"expected"`
	Configured *string `json:"configured"`
	Loaded     *string `json:"loaded"`
	State      string  `json:"state"`
	Source     string  `json:"source"`
	Evidence   string  `json:"evidence"`
}

type diagnosticHealth struct {
	Configured bool    `json:"configured"`
	URL        *string `json:"url"`
	State      string  `json:"state"`
	StatusCode *int    `json:"status_code"`
	Evidence   string  `json:"evidence"`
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
	if request.Service != "" {
		reference, ok := prescription.References[request.Service]
		if !ok {
			return envelope, envelope.Fail(contract.ExitConfig, "service_reference_unknown", "service reference is not prescribed", map[string]any{"service": request.Service})
		}
		references = []serviceconfig.Reference{reference}
	}
	uid := ""
	if current, err := user.Current(); err == nil {
		uid = current.Uid
	}
	lookup := a.ProcessLookup
	if lookup == nil {
		lookup = procfact.Lookup
	}
	targets := make([]services.Target, 0, len(references))
	for _, reference := range references {
		target := services.Target{Name: reference.Authority.Name, Domain: reference.Authority.Domain}
		if reference.Diagnostics != nil {
			target.Diagnostics = &services.DiagnosticSpec{
				ExpectedIdentity:    reference.Diagnostics.ExpectedIdentity,
				ExpectedVersion:     reference.Diagnostics.ExpectedVersion,
				ExpectedProcessType: reference.Diagnostics.ExpectedProcessType,
			}
			if reference.Diagnostics.Health != nil {
				target.Diagnostics.HealthURL = reference.Diagnostics.Health.URL
				target.Diagnostics.HealthStatus = reference.Diagnostics.Health.ExpectedStatus
				target.Diagnostics.HealthIdentityField = reference.Diagnostics.Health.IdentityField
				target.Diagnostics.HealthVersionField = reference.Diagnostics.Health.VersionField
			}
		}
		targets = append(targets, target)
	}
	snapshot, snapshotErr := a.Services.Observe(targets)
	if snapshotErr != nil {
		return envelope, envelope.Fail(contract.ExitRefusal, "service_snapshot_indeterminate", "the native supervisor did not produce a complete trustworthy observation", map[string]any{"adapter": a.Services.ID()})
	}
	results, projectionErr := projectServices(references, snapshot, prescription.Manager, uid, a.Now(), lookup)
	if projectionErr != nil {
		return envelope, envelope.Fail(contract.ExitRefusal, "service_snapshot_indeterminate", "the native supervisor observation was incomplete", map[string]any{"adapter": a.Services.ID()})
	}
	if exit, changed := a.confirmConfigUnchanged(&envelope, request, source, "the native service authority was inspected"); changed {
		return envelope, exit
	}
	counts := serviceCounts(results)
	base := map[string]any{"adapter": a.Services.ID(), "manager": a.Services.Manager(), "observed_at": snapshot.ObservedAt.UTC().Format("2006-01-02T15:04:05Z"), "references": results, "counts": counts}
	if request.Command == "services.status" {
		if request.Service != "" {
			base["service"] = request.Service
		} else if !request.All {
			if attention := summarizeStatus(base, results, counts, serviceHealthy); len(attention) > 0 {
				// Rows stay short: inspection and recovery argv for one unit
				// are a second read away.
				for i := range attention {
					attention[i].Orientation = nil
				}
				envelope.NextActions = append(envelope.NextActions, contract.Message{Code: "next_services_status", Message: "inspect one service with its native inspection and recovery argv", Details: map[string]any{"argv": []string{"hostctl", "services", "status", "--service", attention[0].Name}}})
			}
		}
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
		if result.Diagnostics != nil {
			appendServiceDiagnosticFindings(&findings, result)
		}
		appendApplicationReadinessFindings(&findings, result)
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

func projectServices(references []serviceconfig.Reference, snapshot services.Snapshot, manager, uid string, now time.Time, lookup procfact.Inspector) ([]serviceReferenceResult, error) {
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
		result := serviceReferenceResult{Name: reference.Name, AuthorityName: reference.Authority.Name, AuthorityKind: reference.Authority.Kind, AuthorityDomain: domain, Expect: reference.Expect, State: observed.State, Activity: observed.Activity, LastExitCode: observed.LastExitCode, SupervisorPID: observed.SupervisorPID, Satisfied: satisfied}
		orientation := projectServiceOrientation(reference, manager, uid)
		result.Orientation = &orientation
		if reference.Diagnostics != nil {
			result.Diagnostics = projectServiceDiagnostics(reference.Diagnostics, observed)
		}
		if reference.Readiness != nil {
			evaluated := readiness.Evaluate(readiness.Spec{ReceiptPath: reference.Readiness.ReceiptPath, MaxAge: time.Duration(reference.Readiness.MaxAgeSeconds) * time.Second, ExpectedApplicationID: reference.Readiness.ExpectedApplicationID, ExpectedRevision: reference.Readiness.ExpectedRevision}, now, lookup)
			result.Readiness = &evaluated
		}
		results = append(results, result)
	}
	sort.Slice(results, func(i, j int) bool { return results[i].Name < results[j].Name })
	return results, nil
}

func projectServiceDiagnostics(spec *serviceconfig.Diagnostics, observed services.Observation) *serviceDiagnosticsResult {
	return &serviceDiagnosticsResult{
		Identity:   compareDiagnostic("identity", spec.ExpectedIdentity, diagnosticObservationValue(observed.Diagnostics, func(d *services.DiagnosticObservation) *string { return d.Identity })),
		Version:    compareDiagnostic("version", spec.ExpectedVersion, diagnosticObservationValue(observed.Diagnostics, func(d *services.DiagnosticObservation) *string { return d.Version })),
		Scheduling: projectDiagnosticScheduling(spec.ExpectedProcessType, observed),
		Health:     projectDiagnosticHealth(spec.Health, observed.Diagnostics),
	}
}

func diagnosticObservationValue(observation *services.DiagnosticObservation, selectValue func(*services.DiagnosticObservation) *string) *string {
	if observation == nil {
		return nil
	}
	return selectValue(observation)
}

func projectDiagnosticScheduling(expected string, observed services.Observation) diagnosticScheduling {
	result := diagnosticScheduling{Source: "native_supervisor_scheduling"}
	if observed.ProcessType != "" || observed.SpawnType != "" || observed.PlistPath != "" {
		result.Source = "launchd_exact_plist_and_loaded_authority"
	}
	if observed.ProcessType != "" {
		result.Configured = services.StringPointer(observed.ProcessType)
	}
	if observed.SpawnType != "" {
		result.Loaded = services.StringPointer(observed.SpawnType)
	}
	if expected == "" {
		result.State = "not_configured"
		result.Evidence = "service scheduling expectation was not configured"
		return result
	}
	result.Expected = services.StringPointer(expected)
	if result.Configured == nil {
		result.State = "unavailable"
		result.Evidence = "launchd ProcessType was unavailable from the exact native plist path; plist configuration alone cannot prove effective loaded scheduling"
		return result
	}
	if *result.Configured != expected {
		result.State = "mismatch"
		result.Evidence = "configured launchd ProcessType did not match the per-host expectation"
		return result
	}
	if result.Loaded == nil {
		result.State = "unavailable"
		result.Evidence = "loaded launchctl spawn type was unavailable; plist configuration alone cannot prove effective loaded scheduling"
		return result
	}
	if launchdSpawnMatches(expected, *result.Loaded) {
		result.State = "match"
		result.Evidence = "configured plist ProcessType and loaded launchctl spawn type corroborated the per-host expectation"
		return result
	}
	result.State = "unavailable"
	result.Evidence = "loaded launchctl spawn type could not be correlated safely with the configured ProcessType; effective scheduling remains unavailable"
	return result
}

func launchdSpawnMatches(expected, loaded string) bool {
	fields := strings.Fields(strings.ToLower(loaded))
	return len(fields) > 0 && fields[0] == strings.ToLower(expected)
}

func compareDiagnostic(kind, expected string, observed *string) diagnosticComparison {
	result := diagnosticComparison{Observed: observed}
	if expected == "" {
		result.State = "not_configured"
		result.Evidence = "endpoint-reported " + kind + " expectation was not configured"
		return result
	}
	result.Expected = services.StringPointer(expected)
	if observed == nil {
		result.State = "unavailable"
		result.Evidence = "endpoint-reported " + kind + " evidence was unavailable from the configured local health document"
	} else if *observed == expected {
		result.State = "match"
		result.Evidence = "endpoint-reported " + kind + " matched the per-host expectation"
	} else {
		result.State = "mismatch"
		result.Evidence = "endpoint-reported " + kind + " did not match the per-host expectation"
	}
	return result
}

func projectDiagnosticHealth(spec *serviceconfig.Health, observed *services.DiagnosticObservation) diagnosticHealth {
	if spec == nil {
		return diagnosticHealth{State: "not_configured", Evidence: "local HTTP health was not configured"}
	}
	url := spec.URL
	result := diagnosticHealth{Configured: true, URL: &url}
	if observed == nil || observed.Health == nil {
		result.State = "unavailable"
		result.Evidence = "local HTTP health evidence was unavailable"
		return result
	}
	result.State = observed.Health.State
	result.StatusCode = observed.Health.StatusCode
	result.Evidence = observed.Health.Evidence
	return result
}

func appendServiceDiagnosticFindings(findings *[]finding, result serviceReferenceResult) {
	diagnostics := result.Diagnostics
	if diagnostics.Identity.Expected != nil {
		if diagnostics.Identity.State == "mismatch" {
			*findings = append(*findings, finding{Code: "service_identity_drift", Severity: "critical", Message: "endpoint-reported service identity does not match its per-host expectation", Evidence: map[string]any{"reference": result.Name, "expected": diagnostics.Identity.Expected, "observed": diagnostics.Identity.Observed, "state": diagnostics.Identity.State, "evidence": diagnostics.Identity.Evidence}})
		} else if diagnostics.Identity.State == "unavailable" {
			*findings = append(*findings, finding{Code: "service_identity_unavailable", Severity: "critical", Message: "endpoint-reported service identity could not be established", Evidence: map[string]any{"reference": result.Name, "expected": diagnostics.Identity.Expected, "observed": diagnostics.Identity.Observed, "state": diagnostics.Identity.State, "evidence": diagnostics.Identity.Evidence}})
		}
	}
	if diagnostics.Version.Expected != nil {
		if diagnostics.Version.State == "mismatch" {
			*findings = append(*findings, finding{Code: "service_version_drift", Severity: "critical", Message: "endpoint-reported service version does not match its per-host expectation", Evidence: map[string]any{"reference": result.Name, "expected": diagnostics.Version.Expected, "observed": diagnostics.Version.Observed, "state": diagnostics.Version.State, "evidence": diagnostics.Version.Evidence}})
		} else if diagnostics.Version.State == "unavailable" {
			*findings = append(*findings, finding{Code: "service_version_unavailable", Severity: "critical", Message: "endpoint-reported service version could not be established", Evidence: map[string]any{"reference": result.Name, "expected": diagnostics.Version.Expected, "observed": diagnostics.Version.Observed, "state": diagnostics.Version.State, "evidence": diagnostics.Version.Evidence}})
		}
	}
	if diagnostics.Scheduling.Expected != nil {
		if diagnostics.Scheduling.State == "mismatch" {
			*findings = append(*findings, finding{Code: "service_schedule_drift", Severity: "critical", Message: "configured service scheduling does not match its per-host expectation", Evidence: map[string]any{"reference": result.Name, "expected": diagnostics.Scheduling.Expected, "configured": diagnostics.Scheduling.Configured, "loaded": diagnostics.Scheduling.Loaded, "state": diagnostics.Scheduling.State, "source": diagnostics.Scheduling.Source, "evidence": diagnostics.Scheduling.Evidence}})
		} else if diagnostics.Scheduling.State == "unavailable" {
			*findings = append(*findings, finding{Code: "service_schedule_unavailable", Severity: "critical", Message: "effective service scheduling could not be established from both plist configuration and loaded supervisor evidence", Evidence: map[string]any{"reference": result.Name, "expected": diagnostics.Scheduling.Expected, "configured": diagnostics.Scheduling.Configured, "loaded": diagnostics.Scheduling.Loaded, "state": diagnostics.Scheduling.State, "source": diagnostics.Scheduling.Source, "evidence": diagnostics.Scheduling.Evidence}})
		}
	}
	if diagnostics.Health.Configured && diagnostics.Health.State != "healthy" {
		code := "service_health_unavailable"
		message := "configured local service health evidence was unavailable"
		if diagnostics.Health.State == "unhealthy" {
			code = "service_health_unhealthy"
			message = "configured local service health endpoint did not satisfy its expected status"
		}
		*findings = append(*findings, finding{Code: code, Severity: "critical", Message: message, Evidence: map[string]any{"reference": result.Name, "url": diagnostics.Health.URL, "status_code": diagnostics.Health.StatusCode, "state": diagnostics.Health.State}})
	}
}
func projectServiceOrientation(reference serviceconfig.Reference, manager, uid string) serviceOrientationResult {
	inspection := services.InspectionArgv(manager, reference.Authority.Domain, uid, reference.Authority.Name)
	files := []serviceOrientationFile{}
	seen := map[string]bool{}
	add := func(role, path string) {
		if path == "" || seen[path] {
			return
		}
		seen[path] = true
		files = append(files, serviceOrientationFile{Role: role, Path: path, Source: "prescription"})
	}
	if reference.Orientation != nil {
		for _, file := range reference.Orientation.Files {
			add(file.Role, file.Path)
		}
	}
	if reference.Readiness != nil {
		add("receipt", reference.Readiness.ReceiptPath)
	}
	return serviceOrientationResult{
		NativeInspection: serviceNativeInspection{State: inspection.State, InspectArgv: nonNilStrings(inspection.InspectArgv), RecoveryArgv: nonNilStrings(inspection.RecoveryArgv), RecoveryExecuted: false, RecoveryPrivilege: inspection.RecoveryPrivilege, Evidence: inspection.Evidence},
		Files:            files,
	}
}

func appendApplicationReadinessFindings(findings *[]finding, result serviceReferenceResult) {
	if result.Readiness == nil {
		return
	}
	evidence := map[string]any{"reference": result.Name, "verdict": result.Readiness.Verdict, "receipt_state": result.Readiness.Receipt.State, "liveness": result.Readiness.Process.Liveness}
	switch result.Readiness.Verdict {
	case "ready":
		return
	case "missing":
		*findings = append(*findings, finding{Code: "application_readiness_missing", Severity: "critical", Message: "prescribed application readiness receipt is absent", Evidence: evidence})
	case "malformed":
		*findings = append(*findings, finding{Code: "application_readiness_malformed", Severity: "critical", Message: "prescribed application readiness receipt is malformed", Evidence: evidence})
	case "indeterminate":
		*findings = append(*findings, finding{Code: "application_readiness_indeterminate", Severity: "critical", Message: "prescribed application readiness could not be established", Evidence: evidence})
	case "stale":
		*findings = append(*findings, finding{Code: "application_readiness_stale", Severity: "critical", Message: "prescribed application readiness receipt is stale or names a dead or reused pid", Evidence: evidence})
	case "mismatch":
		if result.Readiness.ApplicationID.State == "mismatch" {
			*findings = append(*findings, finding{Code: "application_identity_mismatch", Severity: "critical", Message: "application receipt identity does not match the prescribed expectation", Evidence: evidence})
		}
		if result.Readiness.Revision.State == "mismatch" {
			*findings = append(*findings, finding{Code: "application_revision_mismatch", Severity: "critical", Message: "application receipt revision does not match the prescribed expectation", Evidence: evidence})
		}
	default:
		*findings = append(*findings, finding{Code: "application_readiness_not_ready", Severity: "critical", Message: "prescribed application is not ready", Evidence: evidence})
	}
	if result.Readiness.Verdict != "mismatch" {
		if result.Readiness.ApplicationID.State == "mismatch" {
			*findings = append(*findings, finding{Code: "application_identity_mismatch", Severity: "critical", Message: "application receipt identity does not match the prescribed expectation", Evidence: evidence})
		}
		if result.Readiness.Revision.State == "mismatch" {
			*findings = append(*findings, finding{Code: "application_revision_mismatch", Severity: "critical", Message: "application receipt revision does not match the prescribed expectation", Evidence: evidence})
		}
	}
}

// serviceHealthy is services doctor's own judgement of one row, plus the last
// exit code: a waiting unit whose last run failed satisfies its expectation and
// still deserves to be seen.
func serviceHealthy(row serviceReferenceResult) bool {
	var findings []finding
	if row.Diagnostics != nil {
		appendServiceDiagnosticFindings(&findings, row)
	}
	appendApplicationReadinessFindings(&findings, row)
	return row.Satisfied && len(findings) == 0 && (row.LastExitCode == nil || *row.LastExitCode == 0)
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
