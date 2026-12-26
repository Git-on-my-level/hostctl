package lock

import (
	"context"
	"errors"
	"syscall"
	"testing"
	"time"
)

// fakeWaitClock advances only when the wait sleeps, so tests drive minutes of
// deadline without sleeping.
type fakeWaitClock struct {
	now    time.Time
	sleeps []time.Duration
	onWake func(n int)
}

func (c *fakeWaitClock) Now() time.Time { return c.now }
func (c *fakeWaitClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.sleeps = append(c.sleeps, d)
	c.now = c.now.Add(d)
	if c.onWake != nil {
		c.onWake(len(c.sleeps))
	}
	return ctx.Err()
}

func TestAcquireExclusiveWaitAcquiresWhenHolderReleasesBeforeDeadline(t *testing.T) {
	path := provision(t, t.TempDir(), "storage")
	holder, err := AcquireExclusiveAt(path)
	if err != nil {
		t.Fatal(err)
	}
	clock := &fakeWaitClock{now: time.Unix(1_700_000_000, 0)}
	clock.onWake = func(n int) {
		if n == 3 {
			_ = holder.Close()
		}
	}
	held, report, err := AcquireExclusiveWait(context.Background(), path, WaitOptions{Timeout: 3 * time.Minute, Now: clock.Now, Sleep: clock.Sleep})
	if err != nil {
		t.Fatalf("wait failed after release: %v report=%+v", err, report)
	}
	defer held.Close()
	if held.Path() != path || report.Attempts != 4 || report.HolderMode != "" {
		t.Fatalf("report=%+v", report)
	}
	// Backoff doubles from its initial step rather than spinning.
	want := []time.Duration{50 * time.Millisecond, 100 * time.Millisecond, 200 * time.Millisecond}
	for i, d := range want {
		if clock.sleeps[i] != d {
			t.Fatalf("sleeps=%v want prefix %v", clock.sleeps, want)
		}
	}
	if report.Waited != 350*time.Millisecond {
		t.Fatalf("waited=%v", report.Waited)
	}
}

func TestAcquireExclusiveWaitStopsAtDeadlineAndReportsExclusiveHolder(t *testing.T) {
	path := provision(t, t.TempDir(), "storage")
	holder, err := AcquireExclusiveAt(path)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	clock := &fakeWaitClock{now: time.Unix(1_700_000_000, 0)}
	held, report, err := AcquireExclusiveWait(context.Background(), path, WaitOptions{Timeout: 3 * time.Minute, Now: clock.Now, Sleep: clock.Sleep})
	if held != nil || !errors.Is(err, ErrLockHeld) {
		t.Fatalf("held=%v err=%v", held, err)
	}
	if report.Waited != 3*time.Minute || report.Timeout != 3*time.Minute || report.HolderMode != HolderExclusive {
		t.Fatalf("report=%+v", report)
	}
	var total time.Duration
	for _, d := range clock.sleeps {
		if d > lockWaitMaxBackoff || d <= 0 {
			t.Fatalf("sleep %v outside (0,%v]", d, lockWaitMaxBackoff)
		}
		total += d
	}
	if total != 3*time.Minute {
		t.Fatalf("slept %v past or short of the deadline", total)
	}
	// The holder's lock is untouched by the waiter's probe.
	if _, err := AcquireExclusiveAt(path); !errors.Is(err, ErrLockHeld) {
		t.Fatalf("probe disturbed the holder: %v", err)
	}
}

func TestAcquireExclusiveWaitReportsSharedHolderWithoutGuessingIdentity(t *testing.T) {
	path := provision(t, t.TempDir(), "storage")
	reader, err := openLock(path, syscall.O_RDONLY)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if err := syscall.Flock(int(reader.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	clock := &fakeWaitClock{now: time.Unix(1_700_000_000, 0)}
	_, report, err := AcquireExclusiveWait(context.Background(), path, WaitOptions{Timeout: time.Second, Now: clock.Now, Sleep: clock.Sleep})
	if !errors.Is(err, ErrLockHeld) || report.HolderMode != HolderSharedOrReleased {
		t.Fatalf("err=%v report=%+v", err, report)
	}
}

func TestAcquireExclusiveWaitHonoursCancellation(t *testing.T) {
	path := provision(t, t.TempDir(), "storage")
	holder, err := AcquireExclusiveAt(path)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	ctx, cancel := context.WithCancel(context.Background())
	clock := &fakeWaitClock{now: time.Unix(1_700_000_000, 0)}
	clock.onWake = func(n int) {
		if n == 2 {
			cancel()
		}
	}
	_, report, err := AcquireExclusiveWait(ctx, path, WaitOptions{Timeout: time.Hour, Now: clock.Now, Sleep: clock.Sleep})
	if !errors.Is(err, ErrLockWaitInterrupted) || errors.Is(err, ErrLockHeld) {
		t.Fatalf("err=%v", err)
	}
	if len(clock.sleeps) != 2 || report.HolderMode != "" {
		t.Fatalf("wait continued after cancellation: sleeps=%v report=%+v", clock.sleeps, report)
	}
}

func TestAcquireExclusiveWaitRealTimerReturnsPromptlyOnCancel(t *testing.T) {
	path := provision(t, t.TempDir(), "storage")
	holder, err := AcquireExclusiveAt(path)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, _, err = AcquireExclusiveWait(ctx, path, WaitOptions{Timeout: time.Hour})
	if !errors.Is(err, ErrLockWaitInterrupted) {
		t.Fatalf("err=%v", err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("cancellation took %v", took)
	}
}

func TestAcquireExclusiveWaitDoesNotWaitOnInstallationDefects(t *testing.T) {
	clock := &fakeWaitClock{now: time.Unix(1_700_000_000, 0)}
	_, report, err := AcquireExclusiveWait(context.Background(), t.TempDir()+"/storage.lock", WaitOptions{Timeout: time.Hour, Now: clock.Now, Sleep: clock.Sleep})
	if !errors.Is(err, ErrLockInodeAbsent) || len(clock.sleeps) != 0 || report.Attempts != 1 {
		t.Fatalf("err=%v sleeps=%v report=%+v", err, clock.sleeps, report)
	}
}

func TestAcquireExclusiveWaitZeroTimeoutIsSingleAttempt(t *testing.T) {
	path := provision(t, t.TempDir(), "storage")
	holder, err := AcquireExclusiveAt(path)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	clock := &fakeWaitClock{now: time.Unix(1_700_000_000, 0)}
	_, report, err := AcquireExclusiveWait(context.Background(), path, WaitOptions{Now: clock.Now, Sleep: clock.Sleep})
	if !errors.Is(err, ErrLockHeld) || len(clock.sleeps) != 0 || report.Attempts != 1 || report.Waited != 0 {
		t.Fatalf("err=%v sleeps=%v report=%+v", err, clock.sleeps, report)
	}
}

func TestAcquireExclusiveWaitCanceledBeforeFirstAttemptDoesNotAcquire(t *testing.T) {
	path := provision(t, t.TempDir(), "storage")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	clock := &fakeWaitClock{now: time.Unix(1_700_000_000, 0)}
	held, report, err := AcquireExclusiveWait(ctx, path, WaitOptions{Timeout: time.Minute, Now: clock.Now, Sleep: clock.Sleep})
	if held != nil || !errors.Is(err, ErrLockWaitInterrupted) {
		if held != nil {
			_ = held.Close()
		}
		t.Fatalf("held=%v err=%v", held, err)
	}
	if report.Attempts != 0 || len(clock.sleeps) != 0 {
		t.Fatalf("canceled wait attempted acquisition: report=%+v sleeps=%v", report, clock.sleeps)
	}
	// Lock remains free for an uncanceled caller.
	live, err := AcquireExclusiveAt(path)
	if err != nil {
		t.Fatalf("lock unexpectedly busy after canceled wait: %v", err)
	}
	_ = live.Close()
}
