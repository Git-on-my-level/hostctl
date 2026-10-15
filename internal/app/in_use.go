package app

import (
	"fmt"
	"strings"
)

// A positive, current activity observation is normal contention. An unavailable
// or indeterminate probe remains a failed gate, never positive in-use evidence.
func knownInUseReason(reason string) bool {
	code, _, _ := strings.Cut(reason, ":")
	switch code {
	case "open_handle_present", "worktree_admin_open_handle_present", "apply_time_active_claim_claimed":
		return true
	case "active_claim":
		return strings.HasPrefix(reason, "active_claim:claimed:")
	}
	return false
}

type inUseGateError struct{ reason string }

func (e *inUseGateError) Error() string { return e.reason }
func activityGateError(reason string) error {
	if knownInUseReason(reason) {
		return &inUseGateError{reason}
	}
	return fmt.Errorf("%s", reason)
}
