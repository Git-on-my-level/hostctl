// Package removalrefusal carries removal policy separately from diagnostics.
package removalrefusal

import (
	"context"
	"errors"
	"strings"
)

const Unknown = "removal_unknown"

type Error struct {
	Code string
	Err  error
}

func (e *Error) Error() string      { return e.Err.Error() }
func (e *Error) Unwrap() error      { return e.Err }
func New(code, detail string) error { return &Error{Code: code, Err: errors.New(detail)} }

// Wrap supplies a source code without replacing an inner refusal or a native
// cancellation sentinel. Ordinary %w wrappers preserve this type via errors.As.
func Wrap(code string, err error) error {
	if err == nil {
		return nil
	}
	var existing *Error
	if errors.As(err, &existing) {
		return err
	}
	if source := Code(err); source != Unknown {
		code = source
	}
	return &Error{Code: code, Err: err}
}
func Code(err error) string {
	var refusal *Error
	if errors.As(err, &refusal) {
		if refusal.Code != "" {
			return refusal.Code
		}
		return Unknown
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "removal_deadline"
	}
	if errors.Is(err, context.Canceled) {
		return "removal_canceled"
	}
	return Unknown
}

// Transient is closed: unknown codes, including future codes, stay sticky.
func Transient(code string) bool {
	switch code {
	case "removal_deadline", "removal_canceled", "apply_operation_timeout", "measurement_limit", "traversal_limit_exceeded", "candidate_measurement_overflow",
		"apply_probe_timeout", "leftover_probe_timeout", "worktree_probe_timeout", "git_probe_timeout", "open_handle_tool_missing", "open_handle_probe_permission_denied", "open_handle_probe_ambiguous", "worktree_admin_open_handle_tool_missing", "worktree_admin_open_handle_probe_failed", "worktree_admin_open_handle_probe_timeout", "worktree_admin_open_handle_probe_permission_denied", "worktree_admin_open_handle_probe_ambiguous", "worktree_registration_indeterminate", "worktree_admin_probe_failed", "git_tool_missing", "git_probe_permission_denied", "git_probe_ambiguous", "git_probe_failed",
		"open_handle_present", "worktree_admin_open_handle_present", "open_handle_probe_failed", "open_handle_probe_timeout", "in_use", "needs_judgment", "authority_unavailable",
		"active_claim_claimed", "active_claim_indeterminate", "active_claim_document_absent", "active_claim_document_unreadable", "active_claim_document_malformed", "active_claim_authority_mismatch", "active_claim_document_stale",
		"apply_time_active_claim_claimed", "apply_time_active_claim_indeterminate", "apply_time_active_claim_document_absent", "apply_time_active_claim_document_unreadable", "apply_time_active_claim_document_malformed", "apply_time_active_claim_authority_mismatch", "apply_time_active_claim_document_stale":
		return true
	}
	return false
}

// GateCode decodes the existing code:detail gate protocol at its producer
// boundary, never from an error's diagnostic or a path embedded in its detail.
func GateCode(reason string) string {
	code, detail, _ := strings.Cut(reason, ":")
	if code == "active_claim" {
		verdict, _, _ := strings.Cut(detail, ":")
		return "active_claim_" + strings.TrimSpace(verdict)
	}
	if code == "" {
		return Unknown
	}
	return code
}
