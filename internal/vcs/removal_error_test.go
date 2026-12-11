package vcs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/boundedexec"
)

func TestNativeRemovalFailureDistinguishesProcessStartFromPossibleMutation(t *testing.T) {
	for _, tc := range []struct {
		err       error
		uncertain bool
	}{
		{&exec.Error{Name: "/missing/git", Err: exec.ErrNotFound}, false},
		{&os.PathError{Op: "fork/exec", Path: "/missing/git", Err: os.ErrNotExist}, false},
		{&os.PathError{Op: "unlink", Path: "/tree/source", Err: os.ErrPermission}, true},
		{context.DeadlineExceeded, true},
		{&exec.ExitError{}, true},
	} {
		wrapped := nativeRemovalFailure(fmt.Errorf("native remove failed: %w", tc.err))
		var native *NativeRemovalError
		if errors.As(wrapped, &native) != tc.uncertain || !errors.Is(wrapped, tc.err) {
			t.Fatalf("error=%v uncertainty=%v", wrapped, tc.uncertain)
		}
	}
}

func TestNativeRemovalTimeoutHonorsRemainingDirectoryBudget(t *testing.T) {
	//lint:ignore SA1012 a nil context is a supported input and takes the fallback
	if nativeRemovalTimeout(nil) != 30*time.Second || nativeRemovalTimeout(context.Background()) != 30*time.Second {
		t.Fatal("deadline-free native deletion lost its finite fallback")
	}
	for _, budget := range []time.Duration{10 * time.Second, 5 * time.Minute} {
		ctx, cancel := context.WithTimeout(context.Background(), budget)
		remaining := nativeRemovalTimeout(ctx)
		cancel()
		if remaining > budget || remaining < budget-time.Second {
			t.Fatalf("budget %s truncated to %s", budget, remaining)
		}
	}
	expired, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if nativeRemovalTimeout(expired) != time.Nanosecond || expired.Err() != context.DeadlineExceeded {
		t.Fatal("expired caller must remain canceled without restarting the fallback window")
	}
}

func TestNativeRemovalWindowStillCancelsTheAuthority(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	started := time.Now()
	_, err := boundedexec.Run(ctx, "", nil, nativeRemovalTimeout(ctx), "/bin/sleep", "5")
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(started) > 2*time.Second {
		t.Fatalf("native authority escaped its supplied deadline: %v after %s", err, time.Since(started))
	}
}
