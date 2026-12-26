// Package changestamp decides when a file's status-change time (ctime) can be
// trusted to reveal a later change.
//
// Several descriptor-rooted readers bind a file's identity, size, mode, mtime
// and ctime before reading and recheck them afterwards. mtime is caller
// settable, so ctime is the only signal for a same-size rewrite whose mtime was
// restored. ctime only advances when the clock that stamps it has moved on: a
// kernel stamping from a coarse clock (Linux before multigrain timestamps) or a
// filesystem with a coarse timestamp granule gives an edit made before that
// clock advances an identical ctime. A recheck that compares equal therefore
// proves nothing about a file whose ctime the stamping clock has not yet left
// behind at the moment it was first observed.
//
// Settle applies the racy-timestamp rule in the spirit of Git's racy-git
// handling, against the clock the platform stamps file times from (StampNow):
// an observation is trusted only when, read before the stat, that clock is at
// least one timestamp granule past the file's ctime. Any change made after
// that reading is then stamped strictly later than the bound ctime and every
// equality recheck detects it. A too-young observation is re-observed once
// after waiting, on that same clock, for it to leave the granule; the wait is
// bounded. A file still too young after the wait, or whose ctime stays ahead
// of the stamping clock, is indeterminate and refused. Quiescent files pay
// nothing.
package changestamp

import (
	"context"
	"errors"
	"io/fs"
	"sync"
	"time"
)

// ErrUnsettled means the file changed within the current timestamp granule
// (or its change time is ahead of the clock that stamps it), so a later
// equality recheck of its status could not detect a concurrent change.
var ErrUnsettled = errors.New("file status changed within one timestamp granule; a concurrent change could not be detected")

// ErrNoChangeTime means the platform returned no change time to bind.
var ErrNoChangeTime = errors.New("file change time is unavailable")

// wholeSecondGranule covers filesystems that store whole-second (HFS+, ext3)
// or two-second (FAT) timestamps. Their change times carry zero nanoseconds.
const wholeSecondGranule = 2 * time.Second

// waitSlack bounds, beyond the granule itself, how long Settle waits for the
// stamping clock to leave a young file's granule. The stamping clock can trail
// the wall clock: on a loaded Linux VM with a 1ms tick the coarse clock was
// measured up to 2.1ms behind. 50ms is over twenty times that, and is paid
// only by a file changed within that window; beyond it the file is refused.
const waitSlack = 50 * time.Millisecond

type fsGranuleMode uint8

const (
	// fsGranuleFallback means the filesystem could not be classified safely
	// (e.g. network/FUSE mount or unreadable mount table), so each observation
	// falls back to the trailing-zero heuristic on its own ctime.
	fsGranuleFallback fsGranuleMode = iota
	// fsGranuleFixed means the filesystem type (or a proven local superblock
	// property) unconditionally determines its timestamp granule.
	fsGranuleFixed
	// fsGranuleSubsecondProvesNano covers local filesystems with only two
	// possible granules — 1s or 1ns (specifically Linux ext4 with 128-byte vs
	// 256-byte inodes). Any non-zero nanosecond kernel-stamped ctime on the
	// device proves 1ns.
	fsGranuleSubsecondProvesNano
	// fsGranuleObserved covers an unlisted local per-layer device (e.g. a
	// Linux overlayfs upperdir pseudo-device). Kernel-stamped ctimes observed
	// on that device monotonically narrow its upper-bound granule.
	fsGranuleObserved
)

type fsGranuleResult struct {
	mode    fsGranuleMode
	granule time.Duration
}

type granuleCache struct {
	probe   func(dev uint64) fsGranuleResult
	mu      sync.Mutex
	entries map[uint64]fsGranuleResult
}

func newGranuleCache(probe func(dev uint64) fsGranuleResult) *granuleCache {
	return &granuleCache{probe: probe, entries: map[uint64]fsGranuleResult{}}
}

func (c *granuleCache) forFile(info fs.FileInfo, ctime time.Time) time.Duration {
	if c == nil || c.probe == nil {
		return granuleOf(ctime)
	}
	dev, ok := deviceOf(info)
	if !ok {
		return granuleOf(ctime)
	}
	c.mu.Lock()
	entry, cached := c.entries[dev]
	if cached {
		granule := c.resolveLocked(dev, entry, ctime)
		c.mu.Unlock()
		return granule
	}
	c.mu.Unlock()

	probed := c.probe(dev)

	c.mu.Lock()
	defer c.mu.Unlock()
	if existing, ok := c.entries[dev]; ok {
		entry = existing
	} else {
		entry = probed
		c.entries[dev] = entry
	}
	return c.resolveLocked(dev, entry, ctime)
}

func (c *granuleCache) resolveLocked(dev uint64, entry fsGranuleResult, ctime time.Time) time.Duration {
	switch entry.mode {
	case fsGranuleFixed:
		if entry.granule > 0 {
			return max(minGranule, entry.granule)
		}
		return granuleOf(ctime)
	case fsGranuleSubsecondProvesNano:
		if ctime.Nanosecond() != 0 {
			c.entries[dev] = fsGranuleResult{mode: fsGranuleFixed, granule: time.Nanosecond}
			return max(minGranule, time.Nanosecond)
		}
		if entry.granule > 0 {
			return max(minGranule, entry.granule)
		}
		return granuleOf(ctime)
	case fsGranuleObserved:
		g := granuleOf(ctime)
		if entry.granule == 0 || g < entry.granule {
			entry.granule = g
			c.entries[dev] = entry
		}
		return max(minGranule, entry.granule)
	default:
		return granuleOf(ctime)
	}
}

// Clock is the time source Settle reads. Tests replace it to force the racy
// case deterministically.
type Clock struct {
	// Now reads the clock the platform stamps file times from.
	Now      func() (time.Time, error)
	Sleep    func(context.Context, time.Duration) error
	granules *granuleCache
}

var systemGranules = newGranuleCache(probeFilesystemGranule)

var systemClock = Clock{Now: StampNow, Sleep: sleepContext, granules: systemGranules}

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

func granuleOf(ctime time.Time) time.Duration {
	nsec := ctime.Nanosecond()
	if nsec == 0 {
		return max(minGranule, wholeSecondGranule)
	}
	granule := time.Duration(1)
	for nsec%10 == 0 {
		nsec /= 10
		granule *= 10
	}
	return max(minGranule, granule)
}

func (c Clock) granuleFor(info fs.FileInfo, ctime time.Time) time.Duration {
	if c.granules != nil {
		return c.granules.forFile(info, ctime)
	}
	return granuleOf(ctime)
}

// Settle observes a file with stat and returns that observation only when the
// stamping clock, read before the stat, is at least one granule past the
// file's change time. A stat error is returned unchanged so callers keep their
// own not-exist handling. A too-young observation is re-observed once after a
// bounded wait; a second too-young observation, a change time that stays
// ahead of the stamping clock, an unreadable clock or a missing change time
// fails closed.
func Settle(ctx context.Context, stat func() (fs.FileInfo, error)) (fs.FileInfo, error) {
	return settle(ctx, systemClock, stat)
}

func settle(ctx context.Context, clock Clock, stat func() (fs.FileInfo, error)) (fs.FileInfo, error) {
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		observedAt, err := clock.Now()
		if err != nil {
			return nil, ErrUnsettled
		}
		info, err := stat()
		if err != nil {
			return nil, err
		}
		ctime := ChangeTime(info)
		if ctime.IsZero() {
			return nil, ErrNoChangeTime
		}
		granule := clock.granuleFor(info, ctime)
		settledAt := ctime.Add(granule)
		if !observedAt.Before(settledAt) {
			return info, nil
		}
		if attempt > 0 {
			return nil, ErrUnsettled
		}
		if err := waitUntil(ctx, clock, settledAt, granule+waitSlack); err != nil {
			return nil, err
		}
	}
}

// waitUntil sleeps until the stamping clock reaches at, polling at the
// platform step. It refuses at once when at is further away than budget (a
// change time ahead of the clock) and gives up when budget is spent.
func waitUntil(ctx context.Context, clock Clock, at time.Time, budget time.Duration) error {
	var waited time.Duration
	for {
		now, err := clock.Now()
		if err != nil {
			return ErrUnsettled
		}
		remaining := at.Sub(now)
		if remaining <= 0 {
			return nil
		}
		if remaining > budget-waited {
			return ErrUnsettled
		}
		step := max(remaining, pollStep)
		if err := clock.Sleep(ctx, step); err != nil {
			return err
		}
		waited += step
	}
}
