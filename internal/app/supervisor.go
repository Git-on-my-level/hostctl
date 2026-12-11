package app

import (
	"errors"
	"os"
	"strings"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/supervisor"
)

func (a *App) supervisorAdapter() supervisor.Adapter {
	if a.Supervisor != nil {
		return a.Supervisor
	}
	return supervisor.Default()
}

func (a *App) supervisorPaths(source config.Source) (supervisor.Paths, error) {
	if a.SupervisorPaths != nil {
		return a.SupervisorPaths(source)
	}
	return defaultSupervisorPaths(source)
}

func (a *App) supervisorInputs(source config.Source) (supervisor.Adapter, config.Supervisor, supervisor.Paths, []supervisor.Artifact, error) {
	judgeOnly := source.Storage != nil && source.Storage.Supervisor == nil && hasAutoJudgment(source.Storage)
	publisher := (*config.ClaimsPublisher)(nil)
	if source.Storage != nil {
		publisher = source.Storage.ClaimsPublisher
	}
	// A publisher alone still derives its own unit, with no maintenance unit.
	claimsOnly := source.Storage != nil && source.Storage.Supervisor == nil && !judgeOnly && publisher != nil
	if judgeOnly || claimsOnly {
		copyStorage := *source.Storage
		copyStorage.Supervisor = &config.Supervisor{}
		source.Storage = &copyStorage
	}
	if source.Storage == nil || source.Storage.Supervisor == nil {
		return nil, config.Supervisor{}, supervisor.Paths{}, nil, errors.New("no supervisor schedule is prescribed")
	}
	paths, err := a.supervisorPaths(source)
	if err != nil {
		return nil, config.Supervisor{}, paths, nil, err
	}
	adapter, err := selectSupervisorForScope(*source.Storage.Supervisor, paths, a.supervisorAdapter())
	if err != nil {
		return nil, config.Supervisor{}, paths, nil, err
	}
	raw := adapter
	if hasAutoJudgment(source.Storage) {
		adapter = supervisor.WithJudgment(adapter, judgeOnly)
	}
	if publisher != nil {
		inner := adapter
		if claimsOnly {
			inner = nil
		}
		adapter = supervisor.WithClaimsPublisher(inner, raw, publisher.Refresh())
	}
	artifacts, err := adapter.Derive(*source.Storage.Supervisor, paths)
	return adapter, *source.Storage.Supervisor, paths, artifacts, err
}

func (a *App) observeSupervisor(source config.Source) (supervisor.State, error) {
	return a.observeSupervisorAt(source, a.Now())
}

func (a *App) observeSupervisorAt(source config.Source, now time.Time) (supervisor.State, error) {
	adapter, spec, paths, artifacts, err := a.supervisorInputs(source)
	if err != nil {
		return supervisor.State{}, err
	}
	return supervisor.NormalizeRunState(spec, paths, artifacts, supervisor.ObserveAt(adapter, spec, paths, artifacts, now)), nil
}

func (a *App) runSupervisorCapabilities(request Request, source config.Source, envelope contract.Envelope) (contract.Envelope, int) {
	if source.Identity.State != "ready" {
		return envelope, envelope.Fail(contract.ExitConfig, "config_not_ready", "supervisor capability projection requires a ready prescription", contract.ConfigStateDetails(source.Identity))
	}
	now := a.Now()
	state, err := a.observeSupervisorAt(source, now)
	if err != nil {
		state = supervisor.State{Drift: []supervisor.Drift{}, Available: false, Adapter: "unavailable", Evidence: err.Error(), Run: supervisor.RunState{Status: "never_inspected", Command: "storage auto", Freshness: supervisor.FreshnessState{Expected: true, Status: "unknown", MaxAgeSeconds: 26 * 60 * 60}, Evidence: []string{err.Error()}, Constraints: []string{"hostctl execution outcome was not inspected"}}}
	}
	set := supervisorCapabilities(state, now)
	if validationErr := contract.ValidateCapabilities(set, contract.SupervisorBaselines, now); validationErr != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "supervisor_capability_schema_invalid", "supervisor capability projection violated its assurance schema", map[string]any{"error": validationErr.Error()})
	}
	results := make([]contract.RequirementResult, 0, len(request.Requirements))
	matched := true
	for _, expression := range request.Requirements {
		result, requirementErr := contract.MatchRequirement(set, expression)
		if requirementErr != nil {
			return envelope, envelope.Fail(contract.ExitUsage, "requirement_invalid", requirementErr.Error(), map[string]any{"requirement": expression})
		}
		results = append(results, result)
		matched = matched && result.Matched
	}
	envelope.Result = map[string]any{"class": "supervisor", "adapter": state.Adapter, "capabilities": set, "requirements": results, "state": state}
	if !matched {
		envelope.OK = false
		envelope.Errors = append(envelope.Errors, contract.Message{Code: "supervisor_capability_requirement_unsatisfied", Message: "one or more supervisor capability requirements were not satisfied", Details: map[string]any{"requirements": results}})
		return envelope, contract.ExitRefusal
	}
	return envelope, contract.ExitOK
}

const supervisorCapabilityTTL = 30 * time.Second

func supervisorCapabilities(state supervisor.State, now time.Time) contract.CapabilitySet {
	status := "unavailable"
	probeState := "failed"
	if state.Available {
		status = "degraded"
		probeState = "partial"
		if state.Installed && state.Loaded && len(state.Drift) == 0 && state.Run.Status == "healthy" {
			status = "supported"
			probeState = "complete"
		}
	}
	constraints := map[string]contract.Constraint{
		"authority":          supervisorImplementation(state.Adapter, "the selected adapter delegates scheduling and native unit state to the selected native supervisor domain"),
		"unit_identity":      supervisorImplementation(map[string]any{"unit": state.Run.Unit, "receipt_path": state.Run.ReceiptPath}, "the derived unit and hostctl receipt path are projected from the ready prescription and host path policy"),
		"native_state":       supervisorProbe(map[string]any{"available": state.Available, "writable": state.Writable, "will_survive_reboot": state.WillSurviveReboot, "installed": state.Installed, "loaded": state.Loaded, "active": state.Active, "incumbent": state.Incumbent}, state.Available, state.Evidence),
		"execution_receipt":  supervisorProbe(supervisorRunValue(state.Run), state.Run.Inspected, strings.Join(state.Run.Evidence, "; ")),
		"freshness":          supervisorProbe(state.Run.Freshness, state.Run.Inspected, strings.Join(state.Run.Evidence, "; ")),
		"workload_readiness": supervisorImplementation("not_verified", "native supervisor state and the hostctl receipt do not establish downstream workload readiness"),
		"mutation":           supervisorImplementation(false, "this capability command only observes; native supervisor mutation remains an explicit supervisor apply operation"),
	}
	return contract.CapabilitySet{"supervisor_state": contract.Capability{Status: status, Executable: state.Available, Constraints: constraints, ProbedAt: now.UTC().Format(time.RFC3339Nano), ValidUntil: now.UTC().Add(supervisorCapabilityTTL).Format(time.RFC3339Nano), ProbeState: probeState}}
}

func supervisorRunValue(run supervisor.RunState) map[string]any {
	return map[string]any{"status": run.Status, "inspected": run.Inspected, "command": run.Command, "unit": run.Unit, "receipt_path": run.ReceiptPath, "receipt_version": run.ReceiptVersion, "outcome": run.Outcome, "last_start": run.LastStart, "last_finish": run.LastFinish, "exit_code": run.ExitCode, "freshness": run.Freshness, "evidence": run.Evidence, "constraints": run.Constraints}
}

func supervisorImplementation(value any, evidence string) contract.Constraint {
	return contract.Constraint{Value: value, Basis: "implementation", Evidence: stringAddress(evidence), EvidenceKind: "guarantee"}
}

func supervisorProbe(value any, inspected bool, evidence string) contract.Constraint {
	if !inspected {
		return contract.Constraint{Value: nil, Basis: "unknown", EvidenceKind: "unknown"}
	}
	if evidence == "" {
		evidence = "the supervisor observation completed"
	}
	return contract.Constraint{Value: value, Basis: "probe", Evidence: stringAddress(evidence), EvidenceKind: "direct"}
}

func stringAddress(value string) *string { return &value }

func (a *App) runSupervisorPlan(request Request, source config.Source, envelope contract.Envelope) (contract.Envelope, int) {
	if source.Identity.State != "ready" {
		return envelope, envelope.Fail(contract.ExitConfig, "config_not_ready", "supervisor planning requires a ready prescription", contract.ConfigStateDetails(source.Identity))
	}
	adapter, spec, paths, _, err := a.supervisorInputs(source)
	if err != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "supervisor_unavailable", "supervisor artifacts could not be derived", map[string]any{"error": err.Error()})
	}
	plan, err := supervisor.BuildPlan(request.Operation, adapter, spec, paths)
	if err != nil {
		return envelope, envelope.Fail(contract.ExitUsage, "supervisor_operation_invalid", err.Error(), nil)
	}
	envelope.Result = plan
	return envelope, contract.ExitOK
}

func (a *App) runSupervisorApply(request Request, source config.Source, envelope contract.Envelope) (contract.Envelope, int) {
	envelope.SideEffectClass = "local_operational_write"
	if source.Identity.State != "ready" {
		return envelope, envelope.Fail(contract.ExitConfig, "config_not_ready", "supervisor apply requires a ready prescription", contract.ConfigStateDetails(source.Identity))
	}
	b, err := os.ReadFile(request.PlanPath)
	if err != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "supervisor_plan_unreadable", "supervisor plan could not be read", map[string]any{"error": err.Error()})
	}
	plan, err := supervisor.DecodePlan(b)
	if err != nil {
		return envelope, envelope.Fail(contract.ExitRefusal, "supervisor_plan_invalid", err.Error(), nil)
	}
	adapter, spec, paths, artifacts, err := a.supervisorInputs(source)
	if err != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "supervisor_unavailable", err.Error(), nil)
	}
	current, err := supervisor.BuildPlan(plan.Operation, adapter, spec, paths)
	if err != nil || current.Digest != plan.Digest || plan.Adapter != adapter.ID() || plan.Incumbent != spec.PreviousAuthority {
		return envelope, envelope.Fail(contract.ExitRefusal, "supervisor_plan_stale", "supervisor plan no longer matches the prescription, binary contract, or host paths", nil)
	}
	units, err := supervisor.ApplyReport(adapter, plan.Operation, spec, paths, artifacts)
	if err != nil {
		return envelope, envelope.Fail(contract.ExitRefusal, "supervisor_apply_refused", err.Error(), map[string]any{"operation": plan.Operation, "units": units})
	}
	state := adapter.Observe(spec, paths, artifacts)
	envelope.Result = map[string]any{"operation": plan.Operation, "mutated": supervisor.Mutated(plan.Operation, units), "state": state, "plan_digest": plan.Digest, "units": units}
	if plan.Operation == "run" {
		envelope.Result.(map[string]any)["execution"] = "native_request_accepted_completion_unverified"
		envelope.Result.(map[string]any)["observation_command"] = []string{"hostctl", "storage", "activity"}
	}
	return envelope, contract.ExitOK
}
