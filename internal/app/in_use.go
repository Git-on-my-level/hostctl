package app

import (
	"github.com/Git-on-my-level/hostctl/internal/removalrefusal"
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

type inUseGateError struct {
	reason string
	cause  error
}

func (e *inUseGateError) Unwrap() error { return e.cause }
func (e *inUseGateError) Error() string { return e.reason }
func activityGateError(reason string) error {
	return codedActivityGateError(removalrefusal.GateCode(reason), reason)
}
func codedActivityGateError(code, reason string) error {
	return activityRefusal(removalrefusal.New(code, reason))
}
func activityRefusal(err error) error {
	switch removalrefusal.Code(err) {
	case "open_handle_present", "worktree_admin_open_handle_present", "apply_time_active_claim_claimed", "active_claim_claimed", "in_use":
		return &inUseGateError{reason: err.Error(), cause: err}
	}
	return err
}
