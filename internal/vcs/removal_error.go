package vcs

import (
	"context"
	"errors"
	"fmt"
	"github.com/Git-on-my-level/hostctl/internal/removalrefusal"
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

// submoduleReleasedState describes a worktree left behind after a submodule
// release: proven regenerable, but no longer as its owner left it.
const submoduleReleasedState = "the worktree is kept, its submodule checkouts are unpopulated and its per-worktree submodule repositories removed (proven to hold nothing their remotes lack); `git submodule update --init --recursive` restores them"

// submoduleReleaseIncomplete reports a release that began deleting proven
// regenerable submodule state and stopped. It is a native mutation failure
// with its own persistent code, whatever the underlying error wraps.
func submoduleReleaseIncomplete(err error) error {
	return &NativeRemovalError{Err: &removalrefusal.Error{Code: "submodule_release_incomplete", Err: fmt.Errorf("submodule release did not complete; the worktree is kept with its proven-regenerable submodule state partly removed: %w", err)}}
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
