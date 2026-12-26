package lock

import (
	"context"
	"errors"
	"fmt"
	"syscall"
	"time"
)

// Bounded waiting for the exclusive class lock.
//
// SPEC §6 makes "no waiting" the default for every mutator. storage auto is
// the one bounded exception (SPEC storage-auto admission): an hourly
// unattended run that finds the lock held by a short reader or another apply
// should wait a bounded time on the SAME inode rather than skip the whole hour.
//
// flock(2) has no portable timeout, and neither Darwin's nor Linux's flock
// gives a blocked exclusive request preference over later shared requests, so
// a blocking LOCK_EX would neither be boundable without signal tricks nor be
// fairer than polling. The wait therefore polls LOCK_EX|LOCK_NB with capped
// exponential backoff. Nothing is held while waiting, so the waiter cannot
// deadlock any holder; continuous overlapping readers can still outlast the
// deadline, which is exactly the contended skip the caller must then record.

// ErrLockWaitInterrupted reports that the caller's context ended before the
// lock was acquired or the deadline passed. Nothing was held or changed.
var ErrLockWaitInterrupted = errors.New("class lock wait was interrupted")

const (
	lockWaitInitialBackoff = 50 * time.Millisecond
	lockWaitMaxBackoff     = 2 * time.Second
)

// Holder modes reported when the deadline passes with the lock still held.
// flock exposes no holder identity on either platform, so identity is never
// reported; only the mode a single non-blocking shared probe can establish.
const (
	// HolderExclusive: a shared probe was refused, so an exclusive holder
	// (another apply/auto/workspace mutation or the installer) held the inode.
	HolderExclusive = "exclusive"
	// HolderSharedOrReleased: a shared probe was granted after the exclusive
	// attempt was refused, so the holders were shared readers or the holder
	// released in between. The two cannot be told apart without guessing.
	HolderSharedOrReleased = "shared_or_released"
	// HolderUnknown: the probe itself failed.
	HolderUnknown = "unknown"
)

// WaitOptions bounds AcquireExclusiveWait. Now and Sleep are seams so tests
// can drive the deadline without sleeping; nil selects the real clock and a
// context-aware timer.
type WaitOptions struct {
	Timeout time.Duration
	Now     func() time.Time
	Sleep   func(context.Context, time.Duration) error
}

// WaitReport says what the bounded wait did. HolderMode is set only when the
// deadline passed with the lock still held.
type WaitReport struct {
	Waited     time.Duration
	Timeout    time.Duration
	Attempts   int
	HolderMode string
}

// AcquireExclusiveWait is AcquireExclusiveAt with a bounded, cancellable wait
// on contention. A non-positive Timeout makes exactly one attempt, identical to
// AcquireExclusiveAt. Errors other than ErrLockHeld (absent or insecure inode)
// return immediately: waiting cannot repair an installation defect.
//
// On deadline it returns ErrLockHeld; on cancellation ErrLockWaitInterrupted.
func AcquireExclusiveWait(ctx context.Context, path string, opts WaitOptions) (*Exclusive, WaitReport, error) {
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	sleep := opts.Sleep
	if sleep == nil {
		sleep = sleepContext
	}
	if ctx == nil {
		ctx = context.Background()
	}
	report := WaitReport{Timeout: opts.Timeout}
	if report.Timeout < 0 {
		report.Timeout = 0
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, report, fmt.Errorf("%w: %v", ErrLockWaitInterrupted, ctxErr)
	}
	start := now()
	deadline := start.Add(report.Timeout)
	backoff := lockWaitInitialBackoff
	for {
		report.Attempts++
		held, err := AcquireExclusiveAt(path)
		report.Waited = elapsed(start, now())
		if err == nil {
			return held, report, nil
		}
		if !errors.Is(err, ErrLockHeld) {
			return nil, report, err
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, report, fmt.Errorf("%w: %v", ErrLockWaitInterrupted, ctxErr)
		}
		remaining := deadline.Sub(now())
		if remaining <= 0 {
			report.HolderMode = probeHolderMode(path)
			return nil, report, err
		}
		pause := backoff
		if pause > remaining {
			pause = remaining
		}
		if sleepErr := sleep(ctx, pause); sleepErr != nil {
			report.Waited = elapsed(start, now())
			return nil, report, fmt.Errorf("%w: %v", ErrLockWaitInterrupted, sleepErr)
		}
		if backoff < lockWaitMaxBackoff {
			backoff *= 2
			if backoff > lockWaitMaxBackoff {
				backoff = lockWaitMaxBackoff
			}
		}
	}
}

func elapsed(start, at time.Time) time.Duration {
	if d := at.Sub(start); d > 0 {
		return d
	}
	return 0
}

func sleepContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// probeHolderMode takes and immediately releases a non-blocking shared lock on
// the same inode. It never creates the inode and never waits.
func probeHolderMode(path string) string {
	file, err := openLock(path, syscall.O_RDONLY)
	if err != nil {
		return HolderUnknown
	}
	defer file.Close()
	if err := flockEINTR(int(file.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return HolderExclusive
		}
		return HolderUnknown
	}
	_ = flockEINTR(int(file.Fd()), syscall.LOCK_UN)
	return HolderSharedOrReleased
}
