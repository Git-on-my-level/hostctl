package app

import (
	"fmt"
	"github.com/Git-on-my-level/hostctl/internal/configsource"
	"os"
)

// requireSystemEnrollment binds an administrative schedule operation to the
// exact ready prescription selected by the owner's existing enrollment. The
// supplied --config is a selector, not permission to install from another repo.
func requireSystemEnrollment(paths configsource.Paths, explicit string, hostID *string) error {
	if hostID == nil || *hostID == "" {
		return fmt.Errorf("system schedule requires a verified native host identity")
	}
	status := configsource.Inspect(paths, hostID)
	return checkSystemEnrollment(status, explicit)
}

func checkSystemEnrollment(status configsource.Status, explicit string) error {
	if !status.Configured || status.State != "ready" || !status.InSync || status.PrescriptionPath == nil {
		return fmt.Errorf("system schedule requires the owner's ready, synchronized enrolled prescription")
	}
	selected, err := os.Stat(configsource.HostRoot(*status.PrescriptionPath))
	if err != nil {
		return fmt.Errorf("inspect enrolled prescription root: %w", err)
	}
	supplied, err := os.Stat(explicit)
	if err != nil {
		return fmt.Errorf("inspect explicit prescription root: %w", err)
	}
	if !selected.IsDir() || !supplied.IsDir() || !os.SameFile(selected, supplied) {
		return fmt.Errorf("explicit system schedule prescription does not match the owner's enrolled host root")
	}
	return nil
}
