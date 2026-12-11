package app

import (
	"fmt"
	"os"
	"runtime"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/supervisor"
)

func selectSupervisorForScope(spec config.Supervisor, paths supervisor.Paths, fallback supervisor.Adapter) (supervisor.Adapter, error) {
	return selectSupervisorForScopeWith(spec, paths, fallback, runtime.GOOS, os.Getuid(), resolveSystemOwner)
}

func selectSupervisorForScopeWith(spec config.Supervisor, paths supervisor.Paths, fallback supervisor.Adapter, goos string, uid int, lookup func(string) (supervisor.SystemOwner, error)) (supervisor.Adapter, error) {
	if spec.Scope == nil || *spec.Scope != "system" {
		if err := requireSupervisorScope(spec, fallback.ID()); err != nil {
			return nil, err
		}
		return fallback, nil
	}
	if spec.Owner == nil {
		return nil, fmt.Errorf("system supervisor owner is missing")
	}
	owner, err := lookup(*spec.Owner)
	if err != nil {
		return nil, err
	}
	if owner.UID != uid || paths.Home != owner.Home {
		return nil, fmt.Errorf("system supervisor plans and observation must run as the declared owner with its native home")
	}
	adapter := supervisor.NewSystem(goos, nil, owner)
	if err := requireSupervisorScope(spec, adapter.ID()); err != nil {
		return nil, err
	}
	return adapter, nil
}
