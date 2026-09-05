// Package boundedfs measures directory units with explicit traversal limits.
// It is cooperative host safety, not protection against a hostile same-user
// filesystem mutator. Kernel I/O itself may not be interruptible by a deadline.
package boundedfs

import (
	"context"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"syscall"
)

const MaxEntries = 100000
const MaxDepth = 128

var ErrLimit = errors.New("directory measurement exceeded traversal limit")

func Measure(ctx context.Context, path string, maxEntries int) (int64, error) {
	if maxEntries <= 0 || maxEntries > MaxEntries {
		return 0, ErrLimit
	}
	total, count := int64(0), 0
	var walk func(string, int) error
	walk = func(path string, depth int) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if depth > MaxDepth {
			return ErrLimit
		}
		fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
		if err != nil {
			return err
		}
		dir := os.NewFile(uintptr(fd), path)
		defer dir.Close()
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			entries, err := dir.ReadDir(128)
			for _, entry := range entries {
				count++
				if count > maxEntries {
					return ErrLimit
				}
				if err := ctx.Err(); err != nil {
					return err
				}
				info, err := entry.Info()
				if err != nil {
					return err
				}
				if info.IsDir() {
					if err := walk(filepath.Join(path, entry.Name()), depth+1); err != nil {
						return err
					}
				} else if info.Mode().IsRegular() {
					if info.Size() < 0 || total > math.MaxInt64-info.Size() {
						return ErrLimit
					}
					total += info.Size()
				}
			}
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return err
			}
		}
	}
	err := walk(path, 0)
	return total, err
}
