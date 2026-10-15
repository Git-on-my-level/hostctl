package vcs

import (
	"context"
	"errors"
	"fmt"
	"hostctl/internal/boundedfs"
	"io/fs"
	"os"
	"path/filepath"
)

// RetainedRecoveryMarker is derived preservation evidence, not desired state.
// It protects published salvage even if a different class selects its parent.
const RetainedRecoveryMarker = ".hostctl-retained-worktree"

// Tests lower the complete safety scope budget to exercise fail-closed overflow.
var recoveryEntryLimit = boundedfs.MaxWorktreeEntries

// CheckRetainedRecoveryContext refuses deleting a recovery, anything within
// it, or a directory containing one. Unknown filesystem state fails closed.
func CheckRetainedRecoveryContext(ctx context.Context, path string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	current, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	for dir := current; ; dir = filepath.Dir(dir) {
		info, err := os.Lstat(dir)
		if err != nil {
			return fmt.Errorf("recovery protection cannot examine %s: %w", dir, err)
		}
		if info.IsDir() {
			_, err := os.Lstat(filepath.Join(dir, RetainedRecoveryMarker))
			if err == nil {
				return errors.New("retained recovery is protected from automatic deletion")
			}
			if !errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("recovery marker probe failed: %w", err)
			}
		}
		if filepath.Dir(dir) == dir {
			break
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return nil
	}
	return boundedfs.Walk(ctx, path, recoveryEntryLimit, boundedfs.MaxDepth, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Name() == RetainedRecoveryMarker {
			return errors.New("retained recovery below target is protected from automatic deletion")
		}
		return nil
	})
}
