package changestamp

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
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
	// A caller deadline that expires while waiting for a whole-second fallback
	// must cancel the wait instead of sleeping for the full granule.
	deadlineCtx, deadlineCancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer deadlineCancel()
	wholeSec := time.Unix(1_700_000_000, 0)
	realWait := Clock{
		Now:   func() (time.Time, error) { return wholeSec, nil },
		Sleep: sleepContext,
	}
	start := time.Now()
	if _, err := settle(deadlineCtx, realWait, observed(t, wholeSec)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline during wait: err=%v, want DeadlineExceeded", err)
	}
	if elapsed := time.Since(start); elapsed >= time.Second {
		t.Fatalf("deadline wait slept %v instead of stopping near 20ms", elapsed)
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
	if pollStep <= 0 || pollStep > time.Second {
		t.Fatalf("implausible stamping-clock step %v", pollStep)
	}
	t.Logf("stamping-clock step on this host: %v", pollStep)
}

func TestFilesystemGranuleAvoidsBoundaryOverWaitAndCachesPerDevice(t *testing.T) {
	baseInfo, err := os.Lstat(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	probes := map[uint64]int{}
	cache := newGranuleCache(func(dev uint64) fsGranuleResult {
		probes[dev]++
		switch dev {
		case 10:
			return fsGranuleResult{mode: fsGranuleFixed, granule: time.Nanosecond}
		case 11:
			return fsGranuleResult{mode: fsGranuleFixed, granule: time.Second}
		case 12:
			return fsGranuleResult{mode: fsGranuleSubsecondProvesNano, granule: time.Second}
		case 13:
			return fsGranuleResult{mode: fsGranuleObserved}
		default:
			return fsGranuleResult{mode: fsGranuleFallback}
		}
	})

	wholeSec := time.Unix(1_700_000_000, 0)
	hundredMs := time.Unix(1_700_000_000, 100_000_000)
	oneMs := time.Unix(1_700_000_000, 123_000_000)

	// Fixed 1ns filesystem (e.g. APFS, tmpfs, xfs, ext4-256B): a stamp landing
	// on an exact second or 100ms boundary never over-waits 2s/100ms, and the
	// filesystem is probed only once.
	fixedFile := withDevice(baseInfo, 10)
	for _, ts := range []time.Time{wholeSec, hundredMs, oneMs} {
		if got := cache.forFile(fixedFile, ts); got != minGranule {
			t.Fatalf("fixed 1ns fs at %v: got %v, want %v", ts, got, minGranule)
		}
	}
	if probes[10] != 1 {
		t.Fatalf("fixed fs probed %d times, want 1", probes[10])
	}

	// Settle on that fixed filesystem with a whole-second ctime waits only one
	// poll step, not wholeSecondGranule (2s).
	fc := &fakeClock{now: []time.Time{wholeSec, wholeSec, wholeSec.Add(time.Millisecond)}}
	clk := fc.clock()
	clk.granules = cache
	if _, err := settle(context.Background(), clk, func() (fs.FileInfo, error) {
		return withChangeTime(fixedFile, wholeSec), nil
	}); err != nil {
		t.Fatalf("settle on fixed fs at second boundary: %v", err)
	}
	if len(fc.sleeps) != 1 || fc.sleeps[0] != max(minGranule, pollStep) {
		t.Fatalf("fixed fs at second boundary slept %v, want [%v]", fc.sleeps, max(minGranule, pollStep))
	}

	// Fixed 1s filesystem (HFS+/ext3) keeps its 1s granule even for sub-second synthetic stamps.
	if got := cache.forFile(withDevice(baseInfo, 11), oneMs); got != time.Second {
		t.Fatalf("fixed 1s fs: got %v, want 1s", got)
	}

	// SubsecondProvesNano (ext4 with whole-second mountpoint): starts at 1s,
	// promotes to 1ns once any kernel-stamped ctime carries non-zero nanoseconds.
	ext4File := withDevice(baseInfo, 12)
	if got := cache.forFile(ext4File, wholeSec); got != time.Second {
		t.Fatalf("unproven ext4 at whole-second: got %v, want 1s", got)
	}
	if got := cache.forFile(ext4File, oneMs); got != minGranule {
		t.Fatalf("ext4 on first sub-second stamp: got %v, want %v", got, minGranule)
	}
	if got := cache.forFile(ext4File, wholeSec); got != minGranule {
		t.Fatalf("proven ext4 at subsequent whole-second: got %v, want %v", got, minGranule)
	}

	// Observed (unlisted local overlay layer on a 1ms-tick kernel): once a 1ms
	// stamp is observed, subsequent 100ms and whole-second stamps on the same
	// device use 1ms instead of 100ms or 2s.
	obsFile := withDevice(baseInfo, 13)
	if got := cache.forFile(obsFile, oneMs); got != max(minGranule, time.Millisecond) {
		t.Fatalf("observed fs at 1ms stamp: got %v", got)
	}
	if got := cache.forFile(obsFile, hundredMs); got != max(minGranule, time.Millisecond) {
		t.Fatalf("observed fs at 100ms boundary: got %v, want 1ms", got)
	}
	if got := cache.forFile(obsFile, wholeSec); got != max(minGranule, time.Millisecond) {
		t.Fatalf("observed fs at second boundary: got %v, want 1ms", got)
	}

	// Fallback (remote/unclassified filesystem) never narrows across files.
	fbFile := withDevice(baseInfo, 14)
	if got := cache.forFile(fbFile, ctime); got != minGranule {
		t.Fatalf("fallback fs at ns stamp: got %v", got)
	}
	if got := cache.forFile(fbFile, wholeSec); got != wholeSecondGranule {
		t.Fatalf("fallback fs narrowed across files: got %v, want %v", got, wholeSecondGranule)
	}

	// Missing Stat_t or dev==0 falls back without probing.
	if got := cache.forFile(fakeInfo{baseInfo}, wholeSec); got != wholeSecondGranule {
		t.Fatalf("missing Stat_t: got %v, want %v", got, wholeSecondGranule)
	}
	if got := cache.forFile(withDevice(baseInfo, 0), wholeSec); got != wholeSecondGranule {
		t.Fatalf("dev 0: got %v, want %v", got, wholeSecondGranule)
	}
	if probes[0] != 0 {
		t.Fatalf("dev 0 was probed %d times", probes[0])
	}

	// Concurrent lookups on the same device are race-free.
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, ts := range []time.Time{oneMs, hundredMs, wholeSec} {
				_ = cache.forFile(obsFile, ts)
			}
		}()
	}
	wg.Wait()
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
