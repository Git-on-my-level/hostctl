package app

import (
	"errors"
	"fmt"
	"sort"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/lock"
	"github.com/Git-on-my-level/hostctl/internal/packages"
	packageconfig "github.com/Git-on-my-level/hostctl/internal/packages/config"
)

type packageReferenceResult struct {
	Name             string   `json:"name"`
	AuthorityName    string   `json:"authority_name"`
	AuthorityKind    string   `json:"authority_kind"`
	Expect           string   `json:"expect"`
	State            string   `json:"state"`
	CatalogState     string   `json:"catalog_state"`
	ObservedVersions []string `json:"observed_versions"`
}

func (a *App) runPackagesCapabilities(request Request, envelope contract.Envelope) (contract.Envelope, int) {
	set := a.Packages.Capabilities(a.Now())
	if err := contract.ValidateCapabilities(set, contract.PackageBaselines, a.Now()); err != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "package_capability_schema_invalid", "packages adapter capability projection violated its assurance schema", map[string]any{"error": err.Error()})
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
	envelope.Result = map[string]any{"class": "packages", "adapter": a.Packages.ID(), "capabilities": set, "requirements": results}
	if !matched {
		envelope.OK = false
		envelope.Errors = append(envelope.Errors, contract.Message{Code: "package_capability_requirement_unsatisfied", Message: "one or more packages capability requirements were not satisfied", Details: map[string]any{"requirements": results}})
		return envelope, contract.ExitRefusal
	}
	return envelope, contract.ExitOK
}

func (a *App) runPackages(request Request, source config.Source, envelope contract.Envelope) (contract.Envelope, int) {
	if source.Identity.State != "ready" || source.Identity.Source == nil {
		return envelope, envelope.Fail(contract.ExitConfig, "config_not_ready", "packages operations require a ready prescription source", contract.ConfigStateDetails(source.Identity))
	}
	prescription, _, err := packageconfig.Load(*source.Identity.Source, envelope.Host.ID, a.Now())
	if err != nil {
		return packageConfigFailure(envelope, err)
	}
	if prescription.Manager != a.Packages.Manager() {
		return envelope, envelope.Fail(contract.ExitConfig, "packages_config_manager_mismatch", "packages prescription manager does not match the platform adapter", map[string]any{"prescribed": prescription.Manager, "adapter": a.Packages.Manager()})
	}
	held, lockErr := lock.AcquireShared()
	if lockErr != nil {
		return envelope, envelope.Fail(contract.ExitRefusal, "package_lock_unavailable", "packages read lock could not be acquired", map[string]any{"error": lockErr.Error()})
	}
	defer held.Close()
	snapshot, snapshotErr := a.Packages.Snapshot()
	if snapshotErr != nil {
		return envelope, envelope.Fail(contract.ExitRefusal, "package_snapshot_indeterminate", "the package authority did not produce a complete trustworthy snapshot", map[string]any{"adapter": a.Packages.ID()})
	}
	results, projectionErr := projectPackages(prescription, snapshot)
	if projectionErr != nil {
		return envelope, envelope.Fail(contract.ExitRefusal, "package_catalog_indeterminate", "the package authority cannot prove the prescribed catalog-current state", map[string]any{"error": projectionErr.Error(), "adapter": a.Packages.ID()})
	}
	if exit, changed := a.confirmConfigUnchanged(&envelope, request, source, "the package authority snapshot was inspected"); changed {
		return envelope, exit
	}
	counts := packageCounts(results)
	base := map[string]any{
		"adapter":     a.Packages.ID(),
		"manager":     a.Packages.Manager(),
		"observed_at": snapshot.ObservedAt.UTC().Format("2006-01-02T15:04:05Z"),
		"references":  results,
		"counts":      counts,
	}
	if request.Command == "packages.status" {
		if !request.All {
			summarizeStatus(base, results, counts, func(row packageReferenceResult) bool {
				return row.State == "present" && row.CatalogState != "outdated"
			})
		}
		envelope.Result = base
		return envelope, contract.ExitOK
	}
	if request.Command == "packages.inventory" {
		base["authority_snapshot_count"] = snapshot.AuthorityCount()
		base["capabilities"] = a.Packages.Capabilities(a.Now())
		envelope.Result = base
		return envelope, contract.ExitOK
	}
	if request.Command != "packages.doctor" {
		return envelope, envelope.Fail(contract.ExitUsage, "usage_error", "packages command is not implemented", nil)
	}
	findings := []finding{}
	for _, result := range results {
		if result.State == "absent" {
			findings = append(findings, finding{Code: "package_absent", Severity: "critical", Message: "prescribed package is absent", Evidence: map[string]any{"reference": result.Name, "authority_name": result.AuthorityName, "authority_kind": result.AuthorityKind}})
		}
		if result.State == "present" && result.Expect == "catalog_current" && result.CatalogState == "outdated" {
			findings = append(findings, finding{Code: "package_outdated", Severity: "critical", Message: "prescribed package is behind the installed local package catalog", Evidence: map[string]any{"reference": result.Name, "authority_name": result.AuthorityName, "authority_kind": result.AuthorityKind, "freshness_semantics": "current_in_installed_local_catalog"}})
		}
	}
	if counts["present"] < prescription.Coverage.MinPresent {
		findings = append(findings, finding{Code: "package_coverage_unmet", Severity: "critical", Message: "present package count is below the configured floor", Evidence: map[string]any{"present": counts["present"], "min_present": prescription.Coverage.MinPresent}})
	}
	state := "healthy"
	if len(findings) != 0 {
		state = "unhealthy"
		envelope.OK = false
		envelope.Errors = append(envelope.Errors, contract.Message{Code: "package_doctor_findings", Message: "one or more package findings require attention", Details: map[string]any{"finding_count": len(findings)}})
	}
	base["state"] = state
	base["findings"] = findings
	base["coverage"] = map[string]any{"min_present": prescription.Coverage.MinPresent, "present": counts["present"]}
	base["authority_snapshot_count"] = snapshot.AuthorityCount()
	envelope.Result = base
	if len(findings) != 0 {
		return envelope, contract.ExitRefusal
	}
	return envelope, contract.ExitOK
}

func projectPackages(config *packageconfig.Config, snapshot packages.Snapshot) ([]packageReferenceResult, error) {
	references := packageconfig.SortedReferences(config)
	results := make([]packageReferenceResult, 0, len(references))
	for _, reference := range references {
		identity := packages.IdentityFor(reference)
		observed, present := snapshot.Packages[identity]
		state := "absent"
		versions := []string{}
		catalogState := "not_requested"
		if present {
			state = "present"
			versions = append(versions, observed.Versions...)
			sort.Strings(versions)
			if reference.Expect == "catalog_current" {
				if observed.CatalogState != "current" && observed.CatalogState != "outdated" {
					return nil, fmt.Errorf("reference %s catalog state is unavailable", reference.Name)
				}
				catalogState = observed.CatalogState
			}
		}
		results = append(results, packageReferenceResult{Name: reference.Name, AuthorityName: identity.Name, AuthorityKind: identity.Kind, Expect: reference.Expect, State: state, CatalogState: catalogState, ObservedVersions: versions})
	}
	return results, nil
}

func packageCounts(results []packageReferenceResult) map[string]int {
	counts := map[string]int{"total": len(results), "present": 0, "absent": 0, "current": 0, "outdated": 0, "not_requested": 0}
	for _, result := range results {
		counts[result.State]++
		counts[result.CatalogState]++
	}
	return counts
}

func packageConfigFailure(envelope contract.Envelope, err error) (contract.Envelope, int) {
	var configErr *packageconfig.Error
	if errors.As(err, &configErr) {
		switch configErr.Code {
		case "packages_config_missing":
			return envelope, envelope.Fail(contract.ExitConfig, "packages_config_missing", "config source has no packages prescription", map[string]any{"path": configErr.Path})
		case "packages_config_host_mismatch":
			return envelope, envelope.Fail(contract.ExitConfig, "packages_config_host_mismatch", "packages prescription does not match the live host", map[string]any{"path": configErr.Path})
		case "packages_config_expired":
			return envelope, envelope.Fail(contract.ExitConfig, "packages_config_expired", "packages prescription has expired", map[string]any{"path": configErr.Path})
		default:
			return envelope, envelope.Fail(contract.ExitConfig, "packages_config_invalid", "packages prescription is invalid", map[string]any{"path": configErr.Path, "reason": configErr.Code})
		}
	}
	return envelope, envelope.Fail(contract.ExitOperational, "packages_config_invalid", "packages prescription could not be loaded", nil)
}
