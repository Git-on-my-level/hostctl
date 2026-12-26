//go:build darwin || linux

package vcs

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// artifactParent returns a directory descriptor after rooted, no-symlink
// traversal. The returned descriptor remains anchored if a parent is renamed.
func artifactParent(ctx context.Context, base, rel string, expected fs.FileInfo) (*os.File, error) {
	if !filepath.IsLocal(rel) || filepath.Clean(rel) != rel {
		return nil, errors.New("invalid artifact path")
	}
	parent, err := os.OpenRoot(base)
	if err != nil {
		return nil, err
	}
	defer func() {
		if parent != nil {
			_ = parent.Close()
		}
	}()
	info, err := parent.Stat(".")
	if err != nil || expected != nil && !os.SameFile(info, expected) {
		return nil, errors.New("artifact root identity changed")
	}
	for _, part := range strings.Split(filepath.Dir(rel), string(filepath.Separator)) {
		if part == "." {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		before, err := parent.Lstat(part)
		if err != nil || !before.IsDir() {
			return nil, errors.New("artifact parent is not a directory")
		}
		next, err := parent.OpenRoot(part)
		if err != nil {
			return nil, err
		}
		after, err := next.Stat(".")
		if err != nil || !os.SameFile(before, after) {
			_ = next.Close()
			return nil, errors.New("artifact parent identity changed")
		}
		_ = parent.Close()
		parent = next
	}
	return parent.Open(".")
}

func archiveArtifact(ctx context.Context, path, bundle, rel string, captured salvageCapture) error {
	source, err := artifactParent(ctx, path, rel, captured.candidateInfo)
	if err != nil {
		return err
	}
	defer source.Close()
	root, err := os.OpenRoot(bundle)
	if err != nil {
		return err
	}
	defer root.Close()
	info, err := root.Stat(".")
	if err != nil || !os.SameFile(info, captured.bundleInfo) {
		return errors.New("artifact bundle identity changed")
	}
	archivedRel := filepath.Join("removed-artifacts", rel)
	if err := root.MkdirAll(filepath.Dir(archivedRel), 0700); err != nil {
		return err
	}
	destination, err := artifactParent(ctx, bundle, archivedRel, captured.bundleInfo)
	if err != nil {
		return err
	}
	defer destination.Close()
	leaf := filepath.Base(rel)
	if err := ctx.Err(); err != nil {
		return err
	}
	// Destination is a fresh leaf in the private verified bundle. Preserve the
	// source inode atomically; never unlink a pathname after a separate check.
	if _, err := root.Lstat(archivedRel); !errors.Is(err, fs.ErrNotExist) {
		return errors.New("artifact archive leaf is not absent")
	}
	if err := unix.Renameat(int(source.Fd()), leaf, int(destination.Fd()), leaf); err != nil {
		return err
	}
	data, err := readSalvageFile(ctx, filepath.Join(bundle, "removed-artifacts"), rel, MaxSalvageBytes, nil)
	if err != nil || !bytes.Equal(data, captured.untracked[filepath.ToSlash(rel)]) {
		// Restore without clobbering an entry created at the old name. The archived
		// inode remains protected even when restoration is refused.
		_ = unix.Linkat(int(destination.Fd()), leaf, int(source.Fd()), leaf, 0)
		return errors.New("artifact changed during archive; tree kept and inode retained")
	}
	// The snapshot is already durable; also persist the archived inode and
	// directory entries before native removal can erase the source directory.
	archived, err := root.Open(archivedRel)
	if err != nil {
		return err
	}
	err = archived.Sync()
	closeErr := archived.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err := source.Sync(); err != nil {
		return err
	}
	for dir := filepath.Dir(archivedRel); ; dir = filepath.Dir(dir) {
		directory, err := root.Open(dir)
		if err != nil {
			return err
		}
		err = directory.Sync()
		closeErr := directory.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
		if dir == "." {
			break
		}
	}
	return nil
}
