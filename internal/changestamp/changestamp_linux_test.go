//go:build linux

package changestamp

import (
	"io/fs"
	"syscall"
	"time"
)

func withChangeTime(info fs.FileInfo, ctime time.Time) fs.FileInfo {
	stat := *info.Sys().(*syscall.Stat_t)
	stat.Ctim = syscall.NsecToTimespec(ctime.UnixNano())
	return statInfo{info, &stat}
}
