//go:build linux

package changestamp

import (
	"io"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Linux stamps file times from the coarse real-time clock (truncated to the
// filesystem's granule), and multigrain kernels never stamp a change below
// it. Reading that same clock makes the racy comparison exact instead of
// assuming how far it trails the wall clock: any change after the reading is
// stamped at or after it. A 1ns floor keeps the comparison strict.
const minGranule = time.Nanosecond

// pollStep is the coarse clock's own resolution (the kernel tick), measured
// rather than assumed: kernels are built with HZ 100, 250, 300 or 1000. If the
// kernel will not answer, 10ms is the slowest standard tick.
var pollStep = func() time.Duration {
	var res unix.Timespec
	if err := unix.ClockGetres(unix.CLOCK_REALTIME_COARSE, &res); err != nil || res.Nano() <= 0 {
		return 10 * time.Millisecond
	}
	return time.Duration(res.Nano())
}()

// StampNow reads the clock Linux stamps file times from.
func StampNow() (time.Time, error) {
	var now unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_REALTIME_COARSE, &now); err != nil {
		return time.Time{}, err
	}
	return time.Unix(now.Unix()), nil
}

// ChangeTime returns info's status-change time, or the zero time when the
// platform did not report one.
func ChangeTime(info fs.FileInfo) time.Time {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return time.Time{}
	}
	return time.Unix(stat.Ctim.Sec, stat.Ctim.Nsec)
}

func deviceOf(info fs.FileInfo) (uint64, bool) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Dev == 0 {
		return 0, false
	}
	return uint64(stat.Dev), true
}

const maxMountInfoBytes = 8 << 20

func probeFilesystemGranule(dev uint64) fsGranuleResult {
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return fsGranuleResult{mode: fsGranuleFallback}
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxMountInfoBytes+1))
	if err != nil || len(data) > maxMountInfoBytes {
		return fsGranuleResult{mode: fsGranuleFallback}
	}
	fsType, mountPoints, found, ambiguous := linuxMountForDevice(data, dev)
	return linuxFilesystemGranule(fsType, found, ambiguous, dev, func() (time.Time, bool) {
		for _, mp := range mountPoints {
			info, err := os.Lstat(mp)
			if err != nil {
				continue
			}
			gotDev, ok := deviceOf(info)
			if !ok || gotDev != dev {
				continue
			}
			if ct := ChangeTime(info); !ct.IsZero() && ct.Nanosecond() != 0 {
				return ct, true
			}
		}
		return time.Time{}, false
	})
}

func linuxMountForDevice(data []byte, dev uint64) (fsType string, mountPoints []string, found, ambiguous bool) {
	for _, line := range strings.Split(string(data), "\n") {
		if line == "" {
			continue
		}
		left, right, ok := strings.Cut(line, " - ")
		if !ok {
			continue
		}
		lfields := strings.Fields(left)
		rfields := strings.Fields(right)
		if len(lfields) < 5 || len(rfields) < 1 {
			continue
		}
		majStr, minStr, ok := strings.Cut(lfields[2], ":")
		if !ok {
			continue
		}
		maj, err1 := strconv.ParseUint(majStr, 10, 32)
		min, err2 := strconv.ParseUint(minStr, 10, 32)
		if err1 != nil || err2 != nil {
			continue
		}
		if unix.Mkdev(uint32(maj), uint32(min)) != dev {
			continue
		}
		kind := rfields[0]
		if found && kind != fsType {
			return "", nil, false, true
		}
		fsType = kind
		mountPoints = append(mountPoints, unescapeMountPath(lfields[4]))
		found = true
	}
	return fsType, mountPoints, found, false
}

func unescapeMountPath(raw string) string {
	if !strings.ContainsRune(raw, '\\') {
		return raw
	}
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw); i++ {
		if raw[i] == '\\' && i+3 < len(raw) {
			if v, err := strconv.ParseUint(raw[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		b.WriteByte(raw[i])
	}
	return b.String()
}

func linuxFilesystemGranule(fsType string, found, ambiguous bool, dev uint64, probeMount func() (time.Time, bool)) fsGranuleResult {
	if ambiguous {
		return fsGranuleResult{mode: fsGranuleFallback}
	}
	if !found {
		// Every network and FUSE mount is listed in /proc/self/mountinfo.
		// Anonymous kernel sub-devices (major 0) absent from mountinfo are
		// per-layer pseudo-devices such as overlayfs upperdir or btrfs
		// subvolumes, whose ctimes are stamped by one local filesystem.
		if unix.Major(dev) == 0 {
			return fsGranuleResult{mode: fsGranuleObserved}
		}
		return fsGranuleResult{mode: fsGranuleFallback}
	}
	switch fsType {
	case "tmpfs", "btrfs", "xfs", "zfs", "ramfs":
		return fsGranuleResult{mode: fsGranuleFixed, granule: time.Nanosecond}
	case "ntfs3":
		return fsGranuleResult{mode: fsGranuleFixed, granule: 100 * time.Nanosecond}
	case "ext2", "ext3":
		return fsGranuleResult{mode: fsGranuleFixed, granule: time.Second}
	case "vfat", "msdos":
		return fsGranuleResult{mode: fsGranuleFixed, granule: 2 * time.Second}
	case "ext4":
		// ext4 uses 1ns timestamps for 256-byte+ inodes and 1s for legacy
		// 128-byte inodes. One sub-second kernel-stamped ctime proves 1ns.
		if probeMount != nil {
			if ct, ok := probeMount(); ok && !ct.IsZero() && ct.Nanosecond() != 0 {
				return fsGranuleResult{mode: fsGranuleFixed, granule: time.Nanosecond}
			}
		}
		return fsGranuleResult{mode: fsGranuleSubsecondProvesNano, granule: time.Second}
	default:
		return fsGranuleResult{mode: fsGranuleFallback}
	}
}
