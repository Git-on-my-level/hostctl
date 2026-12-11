package app

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/configsource"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/supervisor"
)

func (a *App) runConfigSourceSchedule(request Request, envelope contract.Envelope, paths configsource.Paths) (contract.Envelope, int) {
	schedulePaths, err := a.configSourceSchedulePaths()
	if err != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "supervisor_unavailable", "config source schedule host paths could not be resolved", map[string]any{"error": err.Error()})
	}
	adapter := a.supervisorAdapter()
	source, sourceStatus := a.resolveConfig(request.ConfigPath, envelope.Host.ID, a.Now())
	// Prove optional storage absence; malformed storage cannot select user scope.
	if sourceStatus.Configured && source.Storage == nil {
		hostSource, _ := a.resolveConfig(request.ConfigPath, envelope.Host.ID, a.Now(), "host")
		if readyHostWithoutStorage(hostSource) {
			source = hostSource
		}
	}
	if err := requireConfigSourceSchedulePlacement(source, sourceStatus); err != nil {
		return envelope, envelope.Fail(contract.ExitConfig, "config_not_ready", err.Error(), nil)
	}
	if source.Storage != nil && source.Storage.Supervisor != nil {
		adapter, err = selectSupervisorForScope(*source.Storage.Supervisor, schedulePaths, adapter)
		if err != nil {
			return envelope, envelope.Fail(contract.ExitOperational, "supervisor_unavailable", err.Error(), nil)
		}
		if source.Storage.Supervisor.Scope != nil && *source.Storage.Supervisor.Scope == "system" {
			if source.Identity.Source == nil {
				return envelope, envelope.Fail(contract.ExitConfig, "config_not_ready", "system schedule prescription path is unavailable", nil)
			}
			ownerPaths, ownerErr := systemOwnerSourcePaths(runtime.GOOS, schedulePaths.Home)
			if ownerErr == nil && paths != ownerPaths {
				ownerErr = fmt.Errorf("system config source schedules require the owner's standard enrollment paths")
			}
			if ownerErr == nil {
				ownerErr = requireSystemEnrollment(ownerPaths, *source.Identity.Source, envelope.Host.ID)
			}
			if source.Identity.State != "ready" || ownerErr != nil {
				return envelope, envelope.Fail(contract.ExitConfig, "config_not_ready", "system schedule requires the owner's ready enrolled prescription", nil)
			}
		}
	}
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
		units, err := supervisor.ApplyReport(adapter, plan.Operation, config.Supervisor{}, schedulePaths, artifacts)
		if err != nil {
			return envelope, envelope.Fail(contract.ExitRefusal, "supervisor_apply_refused", err.Error(), map[string]any{"operation": plan.Operation, "units": units})
		}
		envelope.Result = map[string]any{"operation": plan.Operation, "mutated": supervisor.Mutated(plan.Operation, units), "plan_digest": plan.Digest, "units": units}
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

// requireConfigSourceSchedulePlacement refuses schedule install/plan/apply when
// an enrolled managed source cannot prove placement from a ready prescription.
// A ready host with no storage document retains user scope; an unenrolled
// orphan can still be retired in the existing user domain.
func requireConfigSourceSchedulePlacement(source config.Source, status configsource.Status) error {
	if !status.Configured {
		return nil
	}
	if source.Identity.State != "ready" || (source.Storage == nil && !readyHostWithoutStorage(source)) {
		return fmt.Errorf("config source schedule placement is unavailable while the enrolled prescription is not ready")
	}
	return nil
}

// readyHostWithoutStorage distinguishes an absent optional class from an
// unreadable, malformed, or dangling-symlink document for that class.
func readyHostWithoutStorage(source config.Source) bool {
	if source.Identity.State != "ready" || source.Identity.Source == nil {
		return false
	}
	root := *source.Identity.Source
	dir := filepath.Join(root, "storage")
	if info, err := os.Lstat(dir); err != nil {
		return os.IsNotExist(err)
	} else if !info.IsDir() {
		return false
	}
	for _, name := range []string{"ephemeral.json", "ephemeral.yaml", "ephemeral.yml"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			return false
		}
	}
	return true
}
