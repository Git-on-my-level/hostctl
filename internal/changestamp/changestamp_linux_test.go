//go:build linux

package changestamp

import (
	"io/fs"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func withChangeTime(info fs.FileInfo, ctime time.Time) fs.FileInfo {
	stat := *info.Sys().(*syscall.Stat_t)
	stat.Ctim = syscall.NsecToTimespec(ctime.UnixNano())
	return statInfo{info, &stat}
}

func withDevice(info fs.FileInfo, dev uint64) fs.FileInfo {
	stat := *info.Sys().(*syscall.Stat_t)
	stat.Dev = dev
	return statInfo{info, &stat}
}

func TestLinuxMountForDeviceAndGranuleClassification(t *testing.T) {
	mountinfo := []byte("" +
		"24 29 0:22 / /run rw,relatime - tmpfs tmpfs rw\n" +
		"26 29 254:0 / /mnt/data\\040dir rw,relatime - ext4 /dev/vda rw\n" +
		"32 29 254:0 /sub /var/lib/docker rw,relatime - ext4 /dev/vda rw\n" +
		"40 29 8:1 / /boot/efi rw - vfat /dev/sda1 rw\n" +
		"50 29 0:42 / /mnt/remote rw - nfs4 server:/export rw\n" +
		"60 29 9:1 / /mnt/conflict1 rw - ext4 /dev/md0 rw\n" +
		"61 29 9:1 / /mnt/conflict2 rw - xfs /dev/md0 rw\n")

	if fsType, mps, found, amb := linuxMountForDevice(mountinfo, unix.Mkdev(254, 0)); !found || amb || fsType != "ext4" || len(mps) != 2 || mps[0] != "/mnt/data dir" || mps[1] != "/var/lib/docker" {
		t.Fatalf("ext4 mountinfo parse: fsType=%q mps=%v found=%t amb=%t", fsType, mps, found, amb)
	}
	if _, _, found, amb := linuxMountForDevice(mountinfo, unix.Mkdev(9, 1)); found || !amb {
		t.Fatalf("conflicting fstypes were not marked ambiguous: found=%t amb=%t", found, amb)
	}

	// Fixed-granule filesystems.
	for _, tc := range []struct {
		fsType string
		want   time.Duration
	}{
		{"tmpfs", time.Nanosecond},
		{"btrfs", time.Nanosecond},
		{"xfs", time.Nanosecond},
		{"zfs", time.Nanosecond},
		{"ntfs3", 100 * time.Nanosecond},
		{"ext2", time.Second},
		{"ext3", time.Second},
		{"vfat", 2 * time.Second},
		{"msdos", 2 * time.Second},
	} {
		got := linuxFilesystemGranule(tc.fsType, true, false, unix.Mkdev(8, 1), nil)
		if got.mode != fsGranuleFixed || got.granule != tc.want {
			t.Errorf("%s: got %+v, want fixed %v", tc.fsType, got, tc.want)
		}
	}

	// ext4 with sub-second mountpoint ctime proves 1ns immediately; zero-ns defers to first sub-second file.
	ext4Nano := linuxFilesystemGranule("ext4", true, false, unix.Mkdev(254, 0), func() (time.Time, bool) {
		return time.Unix(1_700_000_000, 1_000_000), true
	})
	if ext4Nano.mode != fsGranuleFixed || ext4Nano.granule != time.Nanosecond {
		t.Fatalf("ext4 with sub-second mountpoint: got %+v", ext4Nano)
	}
	ext4Zero := linuxFilesystemGranule("ext4", true, false, unix.Mkdev(254, 0), func() (time.Time, bool) {
		return time.Time{}, false
	})
	if ext4Zero.mode != fsGranuleSubsecondProvesNano || ext4Zero.granule != time.Second {
		t.Fatalf("ext4 without sub-second mountpoint: got %+v", ext4Zero)
	}

	// Network, FUSE, ambiguous, and unlisted non-anonymous devices stay on fallback.
	for _, fsType := range []string{"nfs4", "cifs", "fuse.sshfs", "overlay"} {
		if got := linuxFilesystemGranule(fsType, true, false, unix.Mkdev(0, 42), nil); got.mode != fsGranuleFallback {
			t.Errorf("%s: got %+v, want fallback", fsType, got)
		}
	}
	if got := linuxFilesystemGranule("", false, true, unix.Mkdev(9, 1), nil); got.mode != fsGranuleFallback {
		t.Fatalf("ambiguous mount: got %+v, want fallback", got)
	}
	if got := linuxFilesystemGranule("", false, false, unix.Mkdev(8, 9), nil); got.mode != fsGranuleFallback {
		t.Fatalf("unlisted block device: got %+v, want fallback", got)
	}
	// Unlisted anonymous kernel layer (major 0, e.g. overlayfs upperdir pseudo-dev) uses observed narrowing.
	if got := linuxFilesystemGranule("", false, false, unix.Mkdev(0, 24), nil); got.mode != fsGranuleObserved {
		t.Fatalf("unlisted anonymous device: got %+v, want observed", got)
	}
}
