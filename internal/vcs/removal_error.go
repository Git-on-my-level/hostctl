package vcs

import (
	"context"
	"errors"
	"hostctl/internal/removalrefusal"
	"os"
	"os/exec"
	"time"
)

// NativeRemovalError reports failure after issuing the native worktree deletion
// command. Git removes entries incrementally; an error or cancellation does not
// establish that the working tree or its registration remained unchanged.
// Preflight and salvage failures do not use this type.
type NativeRemovalError struct {
	Err error
}

func (e *NativeRemovalError) Error() string { return e.Err.Error() }
func (e *NativeRemovalError) Unwrap() error { return e.Err }

func nativeRemovalFailure(err error) error {
	return nativeRemovalFailureCode("git_worktree_remove_refused", err)
}
func nativeRemovalFailureCode(code string, err error) error {
	// These errors establish that exec could not start the deletion command.
	// Deadline/cancellation errors alone cannot establish that fact.
	var lookup *exec.Error
	var start *os.PathError
	if errors.As(err, &lookup) || (errors.As(err, &start) && (start.Op == "fork/exec" || start.Op == "chdir")) {
		return removalrefusal.Wrap("authority_unavailable", err)
	}
	return &NativeRemovalError{Err: removalrefusal.Wrap(code, err)}
}

// Directory deletion consumes the caller's remaining apply budget. A caller
// without a deadline still gets a finite native-authority fallback.
func nativeRemovalTimeout(ctx context.Context) time.Duration {
	if ctx != nil {
		if deadline, ok := ctx.Deadline(); ok {
			remaining := time.Until(deadline)
			if remaining <= 0 {
				return time.Nanosecond
			}
			return remaining
		}
	}
	return 30 * time.Second
}
