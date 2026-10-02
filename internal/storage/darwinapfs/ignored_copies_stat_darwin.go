//go:build darwin

package darwinapfs

import (
	"io/fs"
	"syscall"
	"time"
)

func ignoredCopyChangeTime(info fs.FileInfo) time.Time {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return time.Time{}
	}
	return time.Unix(stat.Ctimespec.Sec, stat.Ctimespec.Nsec)
}
