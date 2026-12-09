//go:build darwin

package boundedfs

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestDarwinPermissionRepairRejectsReplacedNonDirectory(t *testing.T) {
	outside := t.TempDir()
	root := t.TempDir()
	file := filepath.Join(outside, "file")
	if err := os.WriteFile(file, nil, 0444); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(file, filepath.Join(root, "hard-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "symlink")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(outside, 0555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(outside, 0700) })
	fd, err := unix.Open(root, directoryFlags, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	if err := chmodDirectoryAt(fd, "hard-link", 0700); !errors.Is(err, unix.ENOTDIR) {
		t.Fatalf("hard-link replacement reached chmod: %v", err)
	}
	if err := chmodDirectoryAt(fd, "symlink", 0700); !errors.Is(err, unix.ELOOP) {
		t.Fatalf("symlink replacement reached chmod: %v", err)
	}
	for path, permission := range map[string]os.FileMode{file: 0444, outside: 0555} {
		st, err := os.Lstat(path)
		if err != nil || st.Mode().Perm() != permission {
			t.Fatalf("outside permissions changed for %q: %v, %v", path, st, err)
		}
	}
}
