package changestamp

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// fakeClock answers Now from a script (repeating its last entry) and records
// every requested sleep.
type fakeClock struct {
	now    []time.Time
	sleeps []time.Duration
}

func (c *fakeClock) clock() Clock {
	return Clock{
		Now: func() (time.Time, error) {
			next := c.now[0]
			if len(c.now) > 1 {
				c.now = c.now[1:]
			}
			return next, nil
		},
		Sleep: func(ctx context.Context, d time.Duration) error {
			c.sleeps = append(c.sleeps, d)
			return ctx.Err()
		},
	}
}

func (c *fakeClock) slept() (total time.Duration) {
	for _, d := range c.sleeps {
		total += d
	}
	return total
}

// observed returns a stat function reporting the given change times in turn.
func observed(t *testing.T, ctimes ...time.Time) func() (fs.FileInfo, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, []byte("first"), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if ChangeTime(info).IsZero() {
		t.Fatal("platform reported no change time")
	}
	return func() (fs.FileInfo, error) {
		next := ctimes[0]
		if len(ctimes) > 1 {
			ctimes = ctimes[1:]
		}
		return withChangeTime(info, next), nil
	}
}

// A sub-microsecond stamp, so its granule is the platform floor.
var ctime = time.Unix(1_700_000_000, 123_456_789)

func TestSettleTrustsAQuiescentFileWithoutWaiting(t *testing.T) {
	clock := &fakeClock{now: []time.Time{ctime.Add(granuleOf(ctime))}}
	got, err := settle(context.Background(), clock.clock(), observed(t, ctime))
	if err != nil || got == nil || len(clock.sleeps) != 0 {
		t.Fatalf("quiescent file: info=%v err=%v sleeps=%v", got, err, clock.sleeps)
	}
}

// The racy case, forced deterministically: the stamping clock has not left
// the file's granule when it is observed, so the observation is not trusted.
// It waits on that clock for the granule to pass and observes again.
func TestSettleWaitsOutARacyObservationThenTrustsIt(t *testing.T) {
	g := granuleOf(ctime)
	clock := &fakeClock{now: []time.Time{ctime, ctime, ctime.Add(g)}}
	got, err := settle(context.Background(), clock.clock(), observed(t, ctime))
	if err != nil || got == nil {
		t.Fatalf("settled file refused: %v", err)
	}
	if len(clock.sleeps) != 1 || clock.sleeps[0] != max(g, pollStep) {
		t.Fatalf("racy observation waited %v, want one wait of %v", clock.sleeps, max(g, pollStep))
	}
}

func TestSettleRefusesAFileStillChangingAfterTheWait(t *testing.T) {
	g := granuleOf(ctime)
	later := ctime.Add(g)
	// The second observation finds a newer change still inside the clock's
	// granule: a writer that keeps changing the file is never bound.
	clock := &fakeClock{now: []time.Time{ctime, ctime.Add(g)}}
	_, err := settle(context.Background(), clock.clock(), observed(t, ctime, later))
	if !errors.Is(err, ErrUnsettled) {
		t.Fatalf("still-changing file: err=%v sleeps=%v", err, clock.sleeps)
	}
}

func TestSettleRefusesAChangeTimeAheadOfTheClockWithoutWaiting(t *testing.T) {
	clock := &fakeClock{now: []time.Time{ctime.Add(-time.Hour)}}
	_, err := settle(context.Background(), clock.clock(), observed(t, ctime))
	if !errors.Is(err, ErrUnsettled) || len(clock.sleeps) != 0 {
		t.Fatalf("future change time: err=%v sleeps=%v", err, clock.sleeps)
	}
}

func TestSettleWaitIsBoundedWhenTheStampingClockStalls(t *testing.T) {
	clock := &fakeClock{now: []time.Time{ctime}}
	_, err := settle(context.Background(), clock.clock(), observed(t, ctime))
	if !errors.Is(err, ErrUnsettled) {
		t.Fatalf("stalled clock: %v", err)
	}
	if limit := granuleOf(ctime) + waitSlack + pollStep; clock.slept() > limit {
		t.Fatalf("stalled clock waited %v, bound %v", clock.slept(), limit)
	}
}

func TestSettleFailsClosedWithoutAClockOrChangeTime(t *testing.T) {
	broken := Clock{Now: func() (time.Time, error) { return time.Time{}, errors.New("no clock") }, Sleep: sleepContext}
	if _, err := settle(context.Background(), broken, observed(t, ctime)); !errors.Is(err, ErrUnsettled) {
		t.Fatalf("unreadable stamping clock was trusted: %v", err)
	}
	stat := observed(t, ctime)
	info, _ := stat()
	if _, err := Settle(context.Background(), func() (fs.FileInfo, error) { return fakeInfo{info}, nil }); !errors.Is(err, ErrNoChangeTime) {
		t.Fatalf("missing change time was trusted: %v", err)
	}
}

func TestSettlePassesStatErrorsAndCancellationThrough(t *testing.T) {
	_, err := Settle(context.Background(), func() (fs.FileInfo, error) { return os.Lstat(filepath.Join(t.TempDir(), "absent")) })
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("stat error was not preserved: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	clock := &fakeClock{now: []time.Time{ctime}}
	if _, err := settle(ctx, clock.clock(), observed(t, ctime)); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled settle: %v", err)
	}
}

type fakeInfo struct{ fs.FileInfo }

func (fakeInfo) Sys() any { return nil }

func TestGranuleWidensForCoarseStamps(t *testing.T) {
	for _, tc := range []struct {
		nsec int
		want time.Duration
	}{
		{123_456_789, minGranule},
		{123_456_000, max(minGranule, time.Microsecond)},
		{120_000_000, max(minGranule, 10*time.Millisecond)},
		{0, max(minGranule, 2*time.Second)},
	} {
		if got := granuleOf(time.Unix(1_700_000_000, int64(tc.nsec))); got != tc.want {
			t.Errorf("nsec %d: granule %v, want %v", tc.nsec, got, tc.want)
		}
	}
	stat := observed(t, time.Unix(1_700_000_000, 0))
	info, _ := stat()
	if GranuleFor(info) != max(minGranule, 2*time.Second) {
		t.Fatalf("whole-second change time kept granule %v", GranuleFor(info))
	}
	if pollStep <= 0 || pollStep > time.Second {
		t.Fatalf("implausible stamping-clock step %v", pollStep)
	}
	t.Logf("stamping-clock step on this host: %v", pollStep)
}

type statInfo struct {
	fs.FileInfo
	sys any
}

func (i statInfo) Sys() any { return i.sys }

// On a filesystem that stamps ctime from a coarse clock, a same-size rewrite
// with a restored mtime made right after an observation can leave identity,
// size, mode, mtime and ctime all unchanged. This first proves the host can
// produce that race (skipping when it cannot, e.g. nanosecond APFS), then
// proves an observation bound through Settle never compares equal after the
// same edit.
func TestSettledObservationAlwaysExposesASameGranuleEdit(t *testing.T) {
	const attempts = 200
	path := filepath.Join(t.TempDir(), "file")
	edit := func() fs.FileInfo {
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("later"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
			t.Fatal(err)
		}
		after, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		return after
	}
	reset := func() {
		if err := os.WriteFile(path, []byte("first"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	raced := 0
	for range attempts {
		reset()
		before, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		if sameStamps(before, edit()) {
			raced++
		}
	}
	if raced == 0 {
		t.Skipf("filesystem gave every same-size restored-mtime edit a new change time in %d attempts; the coarse-stamp race cannot be produced here", attempts)
	}
	t.Logf("unsettled observations accepted %d/%d same-granule edits", raced, attempts)
	for range attempts {
		reset()
		before, err := Settle(context.Background(), func() (fs.FileInfo, error) { return os.Lstat(path) })
		if err != nil {
			t.Fatal(err)
		}
		if sameStamps(before, edit()) {
			t.Fatal("settled observation accepted a same-size edit with a restored mtime")
		}
	}
}

func sameStamps(a, b fs.FileInfo) bool {
	return os.SameFile(a, b) && a.Size() == b.Size() && a.Mode() == b.Mode() && a.ModTime().Equal(b.ModTime()) && ChangeTime(a).Equal(ChangeTime(b))
}
