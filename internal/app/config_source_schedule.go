package app

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"hostctl/internal/config"
	"hostctl/internal/configsource"
	"hostctl/internal/contract"
	"hostctl/internal/supervisor"
)

func (a *App) runConfigSourceSchedule(request Request, envelope contract.Envelope, paths configsource.Paths) (contract.Envelope, int) {
	schedulePaths, err := a.configSourceSchedulePaths()
	if err != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "supervisor_unavailable", "config source schedule host paths could not be resolved", map[string]any{"error": err.Error()})
	}
	adapter := a.supervisorAdapter()
	switch request.Command {
	case "config.source.schedule.plan":
		if request.Operation == "install" || request.Operation == "enable" {
			if _, err := configsource.ReadState(paths); err != nil {
				return envelope, envelope.Fail(contract.ExitConfig, "config_source_not_configured", "installing or enabling a config source schedule requires an enrolled source", map[string]any{"error": err.Error()})
			}
		}
		plan, err := supervisor.BuildConfigSourcePlan(request.Operation, adapter, schedulePaths)
		if err != nil {
			return envelope, envelope.Fail(contract.ExitUsage, "supervisor_operation_invalid", err.Error(), nil)
		}
		envelope.Result = plan
		return envelope, contract.ExitOK
	case "config.source.schedule.apply":
		envelope.SideEffectClass = "local_operational_write"
		b, err := os.ReadFile(request.PlanPath)
		if err != nil {
			return envelope, envelope.Fail(contract.ExitOperational, "supervisor_plan_unreadable", "config source schedule plan could not be read", map[string]any{"error": err.Error()})
		}
		plan, err := supervisor.DecodePlan(b)
		if err != nil {
			return envelope, envelope.Fail(contract.ExitRefusal, "supervisor_plan_invalid", err.Error(), nil)
		}
		if plan.Operation == "install" || plan.Operation == "enable" {
			if _, err := configsource.ReadState(paths); err != nil {
				return envelope, envelope.Fail(contract.ExitConfig, "config_source_not_configured", "installing or enabling a config source schedule requires an enrolled source", map[string]any{"error": err.Error()})
			}
		}
		current, err := supervisor.BuildConfigSourcePlan(plan.Operation, adapter, schedulePaths)
		if err != nil || current.Digest != plan.Digest || plan.Adapter != adapter.ID() {
			return envelope, envelope.Fail(contract.ExitRefusal, "supervisor_plan_stale", "config source schedule plan no longer matches the binary contract or host paths", nil)
		}
		artifacts, err := supervisor.DeriveConfigSource(adapter, schedulePaths)
		if err != nil {
			return envelope, envelope.Fail(contract.ExitOperational, "supervisor_unavailable", err.Error(), nil)
		}
		if err := adapter.Apply(plan.Operation, config.Supervisor{}, schedulePaths, artifacts); err != nil {
			return envelope, envelope.Fail(contract.ExitRefusal, "supervisor_apply_refused", err.Error(), map[string]any{"operation": plan.Operation})
		}
		envelope.Result = map[string]any{"operation": plan.Operation, "mutated": true, "plan_digest": plan.Digest}
		return envelope, contract.ExitOK
	default:
		return envelope, envelope.Fail(contract.ExitUsage, "usage_error", "config source schedule command is not implemented", nil)
	}
}

func (a *App) configSourceSchedulePaths() (supervisor.Paths, error) {
	if a.ConfigSourceSchedulePaths != nil {
		return a.ConfigSourceSchedulePaths()
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return supervisor.Paths{}, err
	}
	binary, err := os.Executable()
	if err != nil {
		return supervisor.Paths{}, err
	}
	launcher, err := exec.LookPath("hostctl")
	if err != nil {
		return supervisor.Paths{}, fmt.Errorf("installed hostctl must be on PATH: %w", err)
	}
	launcher, err = filepath.Abs(launcher)
	if err != nil {
		return supervisor.Paths{}, err
	}
	running, err := os.Stat(binary)
	if err != nil {
		return supervisor.Paths{}, err
	}
	installed, err := os.Stat(launcher)
	if err != nil || !os.SameFile(running, installed) {
		return supervisor.Paths{}, fmt.Errorf("run schedule commands through the installed hostctl on PATH")
	}
	return supervisor.Paths{Home: home, Binary: launcher}, nil
}
