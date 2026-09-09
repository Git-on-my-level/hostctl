// Package boundedfs measures directory units with explicit traversal limits.
// It is cooperative host safety, not protection against a hostile same-user
// filesystem mutator. Kernel I/O itself may not be interruptible by a deadline.
package boundedfs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const MaxEntries = 100000
const MaxDepth = 128

var ErrLimit = errors.New("directory measurement exceeded traversal limit")

// EntryLimit reports a descendant-count overflow. Depth overflow is still a
// hard refusal: a 128-deep tree is a loop or a malformed layout, not landfill.
func EntryLimit(err error) bool {
	return errors.Is(err, ErrLimit) && strings.Contains(err.Error(), "max entries")
}

// ImmediateEmpty is a one-ReadDir emptiness check. It does not measure the
// tree: a directory inode's st_blocks is not the reclaimable size.
func ImmediateEmpty(path string) (bool, error) {
	directory, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer directory.Close()
	entries, err := directory.ReadDir(1)
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	return len(entries) == 0, nil
}

// WalkFunc is the callback used by Walk. It has the same control values as
// fs.WalkDir: SkipDir prunes one directory and SkipAll stops the whole walk.
// Unlike filepath.WalkDir, Walk checks the context between directory batches
// and refuses to follow symlink entries.
type WalkFunc = fs.WalkDirFunc

// Walk traverses path with explicit entry and depth limits. The configured
// maxDepth is a caller's pruning policy; MaxDepth remains a hard safety bound.
// Reaching either hard limit is an error, never a successful partial walk.
func Walk(ctx context.Context, path string, maxEntries, maxDepth int, fn WalkFunc) error {
	if maxEntries <= 0 || maxEntries > MaxEntries {
		return fmt.Errorf("max entries %d is outside boundedfs limit: %w", maxEntries, ErrLimit)
	}
	if maxDepth < 0 || maxDepth > MaxDepth {
		return fmt.Errorf("max depth %d is outside boundedfs limit: %w", maxDepth, ErrLimit)
	}
	if fn == nil {
		return errors.New("nil boundedfs walk callback")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	rootInfo, err := os.Lstat(path)
	if err != nil {
		walkErr := fn(path, nil, err)
		if errors.Is(walkErr, fs.SkipAll) {
			return nil
		}
		if walkErr == nil {
			return err
		}
		return walkErr
	}
	root := fs.FileInfoToDirEntry(rootInfo)
	count := 0
	var walk func(string, fs.DirEntry, int) error
	walk = func(current string, entry fs.DirEntry, depth int) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if depth > MaxDepth {
			return fmt.Errorf("path %q exceeded max depth %d: %w", current, MaxDepth, ErrLimit)
		}
		callbackErr := fn(current, entry, nil)
		if callbackErr != nil {
			switch {
			case errors.Is(callbackErr, fs.SkipAll):
				return fs.SkipAll
			case errors.Is(callbackErr, fs.SkipDir) && entry.IsDir():
				return nil
			default:
				return callbackErr
			}
		}
		if !entry.IsDir() {
			return nil
		}
		if depth >= maxDepth && depth < MaxDepth {
			return nil
		}
		fd, err := syscall.Open(current, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
		if err != nil {
			callbackErr := fn(current, entry, err)
			if errors.Is(callbackErr, fs.SkipAll) {
				return fs.SkipAll
			}
			if callbackErr == nil && errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if callbackErr == nil {
				return err
			}
			return callbackErr
		}
		dir := os.NewFile(uintptr(fd), current)
		defer dir.Close()
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			entries, readErr := dir.ReadDir(128)
			if depth == MaxDepth && len(entries) > 0 {
				return fmt.Errorf("path %q exceeded max depth %d: %w", current, MaxDepth, ErrLimit)
			}
			for _, child := range entries {
				count++
				if count > maxEntries {
					return fmt.Errorf("path %q exceeded max entries %d: %w", current, maxEntries, ErrLimit)
				}
				if err := ctx.Err(); err != nil {
					return err
				}
				childPath := filepath.Join(current, child.Name())
				childErr := walk(childPath, child, depth+1)
				if errors.Is(childErr, fs.SkipAll) {
					return fs.SkipAll
				}
				if childErr != nil {
					return childErr
				}
			}
			if readErr == io.EOF {
				return nil
			}
			if readErr != nil {
				callbackErr := fn(current, entry, readErr)
				if errors.Is(callbackErr, fs.SkipAll) {
					return fs.SkipAll
				}
				if callbackErr == nil && errors.Is(readErr, fs.ErrNotExist) {
					return nil
				}
				if callbackErr == nil {
					return readErr
				}
				return callbackErr
			}
		}
	}
	err = walk(path, root, 0)
	if errors.Is(err, fs.SkipAll) {
		return nil
	}
	return err
}

func Measure(ctx context.Context, path string, maxEntries int) (int64, error) {
	total := int64(0)
	err := Walk(ctx, path, maxEntries, MaxDepth, func(_ string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry == nil {
			return errors.New("boundedfs root entry is missing")
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			if info.Size() < 0 || total > math.MaxInt64-info.Size() {
				return ErrLimit
			}
			total += info.Size()
		}
		return nil
	})
	return total, err
}
