package app

import (
	"errors"
	"os"

	"hostctl/internal/config"
	"hostctl/internal/contract"
	"hostctl/internal/supervisor"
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
	if source.Storage == nil || source.Storage.Supervisor == nil {
		return nil, config.Supervisor{}, supervisor.Paths{}, nil, errors.New("no supervisor schedule is prescribed")
	}
	paths, err := a.supervisorPaths(source)
	if err != nil {
		return nil, config.Supervisor{}, paths, nil, err
	}
	adapter := a.supervisorAdapter()
	artifacts, err := adapter.Derive(*source.Storage.Supervisor, paths)
	return adapter, *source.Storage.Supervisor, paths, artifacts, err
}

func (a *App) observeSupervisor(source config.Source) (supervisor.State, error) {
	adapter, spec, paths, artifacts, err := a.supervisorInputs(source)
	if err != nil {
		return supervisor.State{}, err
	}
	return adapter.Observe(spec, paths, artifacts), nil
}

func (a *App) runSupervisorCapabilities(request Request, source config.Source, envelope contract.Envelope) (contract.Envelope, int) {
	if source.Identity.State != "ready" {
		return envelope, envelope.Fail(contract.ExitConfig, "config_not_ready", "supervisor capability projection requires a ready prescription", contract.ConfigStateDetails(source.Identity))
	}
	state, err := a.observeSupervisor(source)
	if err != nil {
		envelope.Result = map[string]any{"class": "supervisor", "status": "unavailable", "evidence": err.Error()}
		return envelope, contract.ExitOK
	}
	status := "supported"
	if !state.Available {
		status = "unavailable"
	}
	envelope.Result = map[string]any{"class": "supervisor", "adapter": state.Adapter, "status": status, "executable": state.Available, "evidence": state.Evidence, "state": state}
	return envelope, contract.ExitOK
}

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
	if err := adapter.Apply(plan.Operation, spec, paths, artifacts); err != nil {
		return envelope, envelope.Fail(contract.ExitRefusal, "supervisor_apply_refused", err.Error(), map[string]any{"operation": plan.Operation})
	}
	state := adapter.Observe(spec, paths, artifacts)
	envelope.Result = map[string]any{"operation": plan.Operation, "mutated": true, "state": state, "plan_digest": plan.Digest}
	return envelope, contract.ExitOK
}
