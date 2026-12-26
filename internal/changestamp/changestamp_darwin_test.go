//go:build darwin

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
	stat.Ctimespec = syscall.NsecToTimespec(ctime.UnixNano())
	return statInfo{info, &stat}
}

func withDevice(info fs.FileInfo, dev uint64) fs.FileInfo {
	stat := *info.Sys().(*syscall.Stat_t)
	stat.Dev = int32(dev)
	return statInfo{info, &stat}
}

func statfsEntry(dev int32, fsType string) unix.Statfs_t {
	var st unix.Statfs_t
	st.Fsid.Val[0] = dev
	copy(st.Fstypename[:], fsType)
	return st
}

func TestDarwinFilesystemGranuleClassification(t *testing.T) {
	stats := []unix.Statfs_t{
		statfsEntry(101, "apfs"),
		statfsEntry(102, "hfs"),
		statfsEntry(103, "msdos"),
		statfsEntry(104, "smbfs"),
		statfsEntry(105, "apfs"),
		statfsEntry(105, "hfs"),
	}
	if got := darwinFilesystemGranuleFromStats(stats, 101); got.mode != fsGranuleFixed || got.granule != time.Nanosecond {
		t.Fatalf("apfs: got %+v", got)
	}
	if got := darwinFilesystemGranuleFromStats(stats, 102); got.mode != fsGranuleFixed || got.granule != time.Second {
		t.Fatalf("hfs: got %+v", got)
	}
	if got := darwinFilesystemGranuleFromStats(stats, 103); got.mode != fsGranuleFixed || got.granule != 2*time.Second {
		t.Fatalf("msdos: got %+v", got)
	}
	if got := darwinFilesystemGranuleFromStats(stats, 104); got.mode != fsGranuleFallback {
		t.Fatalf("smbfs: got %+v, want fallback", got)
	}
	if got := darwinFilesystemGranuleFromStats(stats, 105); got.mode != fsGranuleFallback {
		t.Fatalf("ambiguous dev: got %+v, want fallback", got)
	}
	if got := darwinFilesystemGranuleFromStats(stats, 999); got.mode != fsGranuleFallback {
		t.Fatalf("missing dev: got %+v, want fallback", got)
	}
}
