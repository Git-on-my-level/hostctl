//go:build darwin || linux

package boundedfs

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

const directoryFlags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC

// RemoveTree removes an exact, previously inspected tree. Missing entries are
// already removed. Ancestors are opened without following symlinks and never
// chmodded. Once inside the tree, each operation uses a directory descriptor.
func RemoveTree(ctx context.Context, path string, expected os.FileInfo) error {
	path = filepath.Clean(path)
	if !filepath.IsAbs(path) || path == "/" {
		return &os.PathError{Op: "remove tree", Path: path, Err: unix.EINVAL}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	parent, err := openRemovalParent(filepath.Dir(path))
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	if err != nil {
		return &os.PathError{Op: "open removal parent", Path: path, Err: err}
	}
	defer unix.Close(parent)

	var parentStat unix.Stat_t
	if err := unix.Fstat(parent, &parentStat); err != nil {
		return &os.PathError{Op: "stat removal parent", Path: path, Err: err}
	}
	mount, err := directoryMount(parent, "")
	if err != nil {
		return &os.PathError{Op: "identify removal mount", Path: path, Err: err}
	}
	return removeEntry(ctx, &removalDir{fd: parent, stat: parentStat, mount: mount}, filepath.Base(path), path, 0, expected)
}

func openRemovalParent(path string) (int, error) {
	fd, err := unix.Open("/", directoryFlags, 0)
	if err != nil || path == "/" {
		return fd, err
	}
	for part := range strings.SplitSeq(strings.TrimPrefix(path, "/"), "/") {
		next, err := unix.Openat(fd, part, directoryFlags, 0)
		unix.Close(fd)
		if err != nil {
			return -1, err
		}
		fd = next
	}
	return fd, nil
}

type removalDir struct {
	fd      int
	stat    unix.Stat_t
	mount   uint64
	owned   bool // Only directories inside the authorized tree may change mode.
	changed bool
}

func removeEntry(ctx context.Context, parent *removalDir, name, path string, depth int, expected os.FileInfo) error {
	err := removeEntryAt(ctx, parent, name, path, depth, expected)
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	if err != nil {
		return &os.PathError{Op: "remove tree entry", Path: path, Err: err}
	}
	return nil
}

func removeEntryAt(ctx context.Context, parent *removalDir, name, path string, depth int, expected os.FileInfo) (result error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	if depth > MaxDepth {
		return &LimitError{Kind: "depth", Limit: MaxDepth, Consumed: depth, TraversalUnit: "directory removal", StoppedPath: path}
	}
	var entry unix.Stat_t
	if err := parent.statEntry(name, &entry); err != nil {
		return err
	}
	if expected != nil {
		st, ok := expected.Sys().(*syscall.Stat_t)
		if !ok || st.Dev != entry.Dev || st.Ino != entry.Ino || uint32(st.Mode)&unix.S_IFMT != uint32(entry.Mode)&unix.S_IFMT {
			return unix.ESTALE
		}
	}
	if entry.Dev != parent.stat.Dev {
		return unix.EXDEV
	}
	if entry.Mode&unix.S_IFMT != unix.S_IFDIR {
		return parent.unlink(name, 0)
	}
	mount, err := directoryMount(parent.fd, name)
	if err != nil {
		return err
	}
	if mount != parent.mount {
		return unix.EXDEV
	}

	fd, err := unix.Openat(parent.fd, name, directoryFlags, 0)
	modeChanged := false
	if permissionError(err) && entry.Uid == uint32(os.Geteuid()) {
		if err := chmodRemovalEntry(parent.fd, name, entry, mount, 0700); err != nil {
			return err
		}
		modeChanged = true
		defer func() {
			// The reopened descriptor takes over restoration after its
			// identity is verified. Before that, touch only the same entry.
			if result != nil && modeChanged {
				restoreErr := chmodRemovalEntry(parent.fd, name, entry, mount, uint32(entry.Mode)&07777)
				if !errors.Is(restoreErr, unix.ENOENT) {
					result = errors.Join(result, restoreErr)
				}
			}
		}()
		fd, err = unix.Openat(parent.fd, name, directoryFlags, 0)
	}
	if err != nil {
		return err
	}
	dir := os.NewFile(uintptr(fd), path)
	defer dir.Close()
	var opened unix.Stat_t
	if err := unix.Fstat(fd, &opened); err != nil {
		return err
	}
	openedMount, err := directoryMount(fd, "")
	if err != nil {
		return err
	}
	if !sameEntry(entry, opened) || openedMount != mount {
		return unix.ESTALE
	}
	childParent := &removalDir{fd: fd, stat: opened, mount: mount, owned: opened.Uid == uint32(os.Geteuid()), changed: modeChanged}
	modeChanged = false // The verified descriptor now owns restoration.
	defer func() {
		// A completed unlink leaves no visible inode to restore. On partial
		// failure, restore original permissions through the pinned descriptor.
		if result != nil && childParent.changed {
			result = errors.Join(result, unix.Fchmod(fd, uint32(entry.Mode)&07777))
		}
	}()
	const batchSize = 1024
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		names, readErr := dir.Readdirnames(batchSize)
		if readErr != nil && readErr != io.EOF {
			return readErr
		}
		for _, child := range names {
			if err := removeEntry(ctx, childParent, child, filepath.Join(path, child), depth+1, nil); err != nil {
				return err
			}
		}
		if len(names) < batchSize {
			break
		}
		// Removing entries can invalidate directory offsets. Restart the
		// enumeration at the beginning without resolving the name again.
		if _, err := dir.Seek(0, io.SeekStart); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var named unix.Stat_t
	if err := unix.Fstatat(parent.fd, name, &named, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	if !sameEntry(entry, named) {
		return unix.ESTALE
	}
	return parent.unlink(name, unix.AT_REMOVEDIR)
}

func sameEntry(a, b unix.Stat_t) bool {
	return a.Dev == b.Dev && a.Ino == b.Ino && a.Mode&unix.S_IFMT == b.Mode&unix.S_IFMT
}

func permissionError(err error) bool {
	return errors.Is(err, unix.EACCES) || errors.Is(err, unix.EPERM)
}

func (d *removalDir) statEntry(name string, stat *unix.Stat_t) error {
	err := unix.Fstatat(d.fd, name, stat, unix.AT_SYMLINK_NOFOLLOW)
	if permissionError(err) && d.owned && d.stat.Mode&0100 == 0 {
		if err := d.makeWritable(); err != nil {
			return err
		}
		return unix.Fstatat(d.fd, name, stat, unix.AT_SYMLINK_NOFOLLOW)
	}
	return err
}

func (d *removalDir) unlink(name string, flags int) error {
	err := unix.Unlinkat(d.fd, name, flags)
	if !permissionError(err) || !d.owned {
		return err
	}
	// Unlink requires write/search access to the parent. Changing the entry
	// itself would do nothing for read-only parents and could alter a hard link.
	if err := d.makeWritable(); err != nil {
		return err
	}
	return unix.Unlinkat(d.fd, name, flags)
}

func (d *removalDir) makeWritable() error {
	if err := chmodRemovalDirectory(d.fd); err != nil {
		return err
	}
	d.changed = true
	return nil
}
