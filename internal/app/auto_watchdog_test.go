package app

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/lock"
)

func TestAutoWatchdogReleasesWedgedStorageLock(t *testing.T) {
	const helper = "HOSTCTL_TEST_WEDGED_AUTO"
	if path := os.Getenv(helper); path != "" {
		held, err := lock.AcquireExclusiveAt(path)
		if err != nil {
			t.Fatal(err)
		}
		defer runtime.KeepAlive(held)
		ctx, stop := startAutoWatchdog(20*time.Millisecond, 50*time.Millisecond, os.Exit)
		defer stop()
		<-ctx.Done()
		if !errors.Is(ctx.Err(), context.DeadlineExceeded) || held.Verify() != nil {
			t.Fatal("deadline did not cancel the run while holding storage.lock")
		}
		select {} // simulate a syscall that ignores cancellation
	}
	fixture := newApplyFixture(t)
	lockPath := provisionApplyLock(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAutoWatchdogReleasesWedgedStorageLock$")
	cmd.Dir = fixture.root
	cmd.Env = append(os.Environ(), helper+"="+lockPath)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != contract.ExitOperational || !strings.Contains(string(out), "wall-clock deadline") {
		t.Fatalf("wedged run: %v %s", err, out)
	}
	held, err := lock.AcquireExclusiveAt(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
}

func TestAutoWatchdogDisarmsOnReturnAndDuringGrace(t *testing.T) {
	for _, expire := range []bool{false, true} {
		ctx, stop := startAutoWatchdog(10*time.Millisecond, time.Second, func(int) { t.Error("forced a completed run to exit") })
		if expire {
			<-ctx.Done()
		}
		stop()
	}
}
