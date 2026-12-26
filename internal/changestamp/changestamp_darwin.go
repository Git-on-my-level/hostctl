//go:build darwin

package changestamp

import (
	"io/fs"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Darwin offers no query for the clock file times are stamped from, so the
// wall clock stands in for it. On APFS every change time was measured later
// than a wall-clock reading taken before the change (by at least ~9µs over
// 20000 changes) and back-to-back changes carry distinct stamps, so the
// stamping clock is the precise one. A 1ms floor on the granule leaves a wide
// margin over that measurement; coarser local volumes (HFS+, FAT) are derived
// once from the mount table and unclassified volumes fall back to the
// trailing-zero heuristic.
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

func deviceOf(info fs.FileInfo) (uint64, bool) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Dev == 0 {
		return 0, false
	}
	return uint64(uint32(stat.Dev)), true
}

func probeFilesystemGranule(dev uint64) fsGranuleResult {
	count, err := unix.Getfsstat(nil, unix.MNT_NOWAIT)
	if err != nil || count <= 0 {
		return fsGranuleResult{mode: fsGranuleFallback}
	}
	buf := make([]unix.Statfs_t, count+4)
	n, err := unix.Getfsstat(buf, unix.MNT_NOWAIT)
	if err != nil || n <= 0 {
		return fsGranuleResult{mode: fsGranuleFallback}
	}
	return darwinFilesystemGranuleFromStats(buf[:n], dev)
}

func darwinFilesystemGranuleFromStats(stats []unix.Statfs_t, dev uint64) fsGranuleResult {
	var fsType string
	found := false
	for i := range stats {
		if uint64(uint32(stats[i].Fsid.Val[0])) != dev {
			continue
		}
		kind := unix.ByteSliceToString(stats[i].Fstypename[:])
		if found && kind != fsType {
			return fsGranuleResult{mode: fsGranuleFallback}
		}
		fsType = kind
		found = true
	}
	if !found {
		return fsGranuleResult{mode: fsGranuleFallback}
	}
	return darwinFilesystemGranule(fsType)
}

func darwinFilesystemGranule(fsType string) fsGranuleResult {
	switch fsType {
	case "apfs", "devfs":
		return fsGranuleResult{mode: fsGranuleFixed, granule: time.Nanosecond}
	case "hfs":
		return fsGranuleResult{mode: fsGranuleFixed, granule: time.Second}
	case "msdos":
		return fsGranuleResult{mode: fsGranuleFixed, granule: 2 * time.Second}
	default:
		return fsGranuleResult{mode: fsGranuleFallback}
	}
}
