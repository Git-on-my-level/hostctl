//go:build darwin || linux

package boundedfs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestRemoveTreeReadOnlyAndSymlinks(t *testing.T) {
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	tree := filepath.Join(parent, "tree")
	nested := filepath.Join(tree, "nested")
	if err := os.MkdirAll(nested, 0700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(parent, "outside")
	for _, path := range []string{filepath.Join(nested, "file"), outside} {
		if err := os.WriteFile(path, []byte("keep"), 0444); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(parent, filepath.Join(nested, "escape")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(tree, "file-link")); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{nested, tree} {
		if err := os.Chmod(dir, 0555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
	}
	info, err := os.Lstat(tree)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := RemoveTree(context.Background(), tree, info); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Lstat(tree); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("tree still present: %v", err)
	}
	info, err = os.Stat(outside)
	if err != nil || info.Mode().Perm() != 0444 {
		t.Fatalf("target permissions changed: %v %v", info, err)
	}
}

func TestRemoveTreeRefusesReplacementAndSymlinkAncestor(t *testing.T) {
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(parent, "tree")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(parent, "renamed")
	if err := os.Rename(path, outside); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, path); err != nil {
		t.Fatal(err)
	}
	if err := RemoveTree(context.Background(), path, info); !errors.Is(err, unix.ESTALE) {
		t.Fatalf("substituted entry: %v", err)
	}
	if err := RemoveTree(context.Background(), filepath.Join(path, "child"), nil); err == nil {
		t.Fatal("symlink ancestor was followed")
	}
}

func TestRemoveTreeRetriesUnreadableDirectory(t *testing.T) {
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	tree := filepath.Join(parent, "tree")
	if err := os.Mkdir(tree, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tree, "entry"), nil, 0444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(tree, 0000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(tree, 0700) })
	info, err := os.Lstat(tree)
	if err != nil {
		t.Fatal(err)
	}
	if err := RemoveTree(context.Background(), tree, info); err != nil {
		t.Fatal(err)
	}
}

func TestRemoveTreeHandlesMultipleDirectoryBatches(t *testing.T) {
	tree, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for range 1100 {
		f, err := os.CreateTemp(tree, "entry-")
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	info, err := os.Lstat(tree)
	if err != nil {
		t.Fatal(err)
	}
	if err := RemoveTree(context.Background(), tree, info); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(tree); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("large directory remains: %v", err)
	}
}

func TestPermissionRepairRefusesSubstitutedDirectory(t *testing.T) {
	parent := t.TempDir()
	for _, name := range []string{"original", "replacement"} {
		if err := os.Mkdir(filepath.Join(parent, name), 0555); err != nil {
			t.Fatal(err)
		}
	}
	fd, err := unix.Open(parent, directoryFlags, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	var original unix.Stat_t
	if err := unix.Fstatat(fd, "original", &original, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		t.Fatal(err)
	}
	mount, err := directoryMount(fd, "original")
	if err != nil {
		t.Fatal(err)
	}
	if err := chmodRemovalEntry(fd, "replacement", original, mount, 0700); !errors.Is(err, unix.ESTALE) {
		t.Fatalf("substituted directory reached permission repair: %v", err)
	}
	if replacement, err := os.Stat(filepath.Join(parent, "replacement")); err != nil || replacement.Mode().Perm() != 0555 {
		t.Fatalf("replacement permissions changed: %v, %v", replacement, err)
	}
}
