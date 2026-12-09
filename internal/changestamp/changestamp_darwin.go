//go:build darwin

package changestamp

import (
	"io/fs"
	"syscall"
	"time"
)

// Darwin offers no query for the clock file times are stamped from, so the
// wall clock stands in for it. On APFS every change time was measured later
// than a wall-clock reading taken before the change (by at least ~9µs over
// 20000 changes) and back-to-back changes carry distinct stamps, so the
// stamping clock is the precise one. A 1ms floor on the granule leaves a wide
// margin over that measurement; whole-second volumes (HFS+, FAT, some network
// shares) are widened per file by GranuleFor.
const minGranule = time.Millisecond

const pollStep = time.Millisecond

// StampNow reads the clock Darwin stamps file times from.
func StampNow() (time.Time, error) { return time.Now(), nil }

// ChangeTime returns info's status-change time, or the zero time when the
// platform did not report one.
func ChangeTime(info fs.FileInfo) time.Time {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return time.Time{}
	}
	return time.Unix(stat.Ctimespec.Sec, stat.Ctimespec.Nsec)
}
