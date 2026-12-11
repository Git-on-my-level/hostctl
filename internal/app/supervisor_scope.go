package app

import (
	"fmt"
	"github.com/Git-on-my-level/hostctl/internal/config"
)

// requireSupervisorScope prevents a new prescription from silently falling
// back to the old scheduling authority when its requested adapter is absent.
func requireSupervisorScope(spec config.Supervisor, adapterID string) error {
	scope := "user"
	if spec.Scope != nil {
		scope = *spec.Scope
	}
	switch scope {
	case "user":
		if adapterID == "supervisor/launchd-user" || adapterID == "supervisor/systemd-user" {
			return nil
		}
	case "system":
		if adapterID == "supervisor/launchd-system" || adapterID == "supervisor/systemd-system" {
			return nil
		}
	}
	return fmt.Errorf("supervisor adapter %s does not implement prescribed scope %s", adapterID, scope)
}
