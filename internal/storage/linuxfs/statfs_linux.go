//go:build linux

package linuxfs

import (
	"fmt"
	"syscall"
)

func statFilesystem(path string) (FSStat, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return FSStat{}, err
	}
	unit := int64(stat.Frsize)
	if unit <= 0 {
		unit = int64(stat.Bsize)
	}
	if unit <= 0 || stat.Bfree > stat.Blocks || stat.Bavail > stat.Blocks {
		return FSStat{}, fmt.Errorf("statfs returned inconsistent block counts")
	}
	maxBlocks := uint64(^uint64(0)>>1) / uint64(unit)
	if stat.Blocks > maxBlocks || stat.Bavail > maxBlocks || stat.Blocks-stat.Bfree > maxBlocks {
		return FSStat{}, fmt.Errorf("statfs capacity overflows int64 bytes")
	}
	return FSStat{
		TotalBytes:     int64(stat.Blocks) * unit,
		FreeBytes:      int64(stat.Bavail) * unit,
		UsedBytes:      int64(stat.Blocks-stat.Bfree) * unit,
		AllocationUnit: unit,
	}, nil
}
