package vcs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/Git-on-my-level/hostctl/internal/boundedfs"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// RetainedRecoveryMarker is derived preservation evidence, not desired state.
// Salvage writes it into every published bundle. A marked bundle that holds a
// worktree/ child is a retained recovery; one without is a patch bundle. Both
// are protected even if a different class selects their parent.
const RetainedRecoveryMarker = ".hostctl-retained-worktree"

// retainedRecoveryMarkerContent is the exact marker salvage writes.
var retainedRecoveryMarkerContent = []byte("hostctl-retained-worktree/1\n")

// Tests lower the complete safety scope budget to exercise fail-closed overflow.
var recoveryEntryLimit = boundedfs.MaxWorktreeEntries

// RecoveryCheck selects how much a removal may touch salvage.
type RecoveryCheck struct {
	// ExpireBundle admits removing a target that is exactly one whole patch
	// bundle: correctly marked, with no worktree/ entry of any kind. The
	// caller sets it only for an action of a class prescribed to expire
	// bundles by age. It never admits a retained recovery, anything inside a
	// bundle, or a directory containing one.
	ExpireBundle bool
}

// CheckRetainedRecoveryContext refuses deleting a salvage bundle (a retained
// recovery or a patch bundle), anything within one, or a directory containing
// one. Unknown filesystem state fails closed.
func CheckRetainedRecoveryContext(ctx context.Context, path string) error {
	return CheckRetainedRecoveryWithContext(ctx, path, RecoveryCheck{})
}

// CheckRetainedRecoveryWithContext is CheckRetainedRecoveryContext with the
// narrow bundle-expiry admission of check.
func CheckRetainedRecoveryWithContext(ctx context.Context, path string, check RecoveryCheck) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	current, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	expiringBundle := false
	for dir := current; ; dir = filepath.Dir(dir) {
		info, err := os.Lstat(dir)
		if err != nil {
			return fmt.Errorf("recovery protection cannot examine %s: %w", dir, err)
		}
		if info.IsDir() {
			_, err := os.Lstat(filepath.Join(dir, RetainedRecoveryMarker))
			if err == nil {
				if dir != current || !check.ExpireBundle {
					return errors.New("retained recovery is protected from automatic deletion")
				}
				if err := checkExpirablePatchBundle(dir); err != nil {
					return err
				}
				expiringBundle = true
			} else if !errors.Is(err, fs.ErrNotExist) {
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
	ownMarker := filepath.Join(current, RetainedRecoveryMarker)
	return boundedfs.Walk(ctx, current, recoveryEntryLimit, boundedfs.MaxDepth, func(entryPath string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Name() == RetainedRecoveryMarker && !(expiringBundle && entryPath == ownMarker) {
			return errors.New("retained recovery below target is protected from automatic deletion")
		}
		return nil
	})
}

// checkExpirablePatchBundle proves bundle is a patch bundle exactly as salvage
// writes it: a regular marker with the salvage content and no worktree/ entry.
// Every other answer, including an unreadable bundle, is a refusal.
func checkExpirablePatchBundle(bundle string) error {
	marker := filepath.Join(bundle, RetainedRecoveryMarker)
	info, err := os.Lstat(marker)
	if err != nil {
		return fmt.Errorf("salvage bundle marker cannot be examined: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() != int64(len(retainedRecoveryMarkerContent)) {
		return errors.New("salvage bundle marker is not as salvage writes it; bundle kept")
	}
	f, err := os.OpenFile(marker, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return fmt.Errorf("salvage bundle marker cannot be read: %w", err)
	}
	opened, statErr := f.Stat()
	if statErr != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		_ = f.Close()
		return errors.New("salvage bundle marker is not as salvage writes it; bundle kept")
	}
	content, err := io.ReadAll(io.LimitReader(f, int64(len(retainedRecoveryMarkerContent))+1))
	_ = f.Close()
	if err != nil || !bytes.Equal(content, retainedRecoveryMarkerContent) {
		return errors.New("salvage bundle marker is not as salvage writes it; bundle kept")
	}
	for _, held := range []string{"worktree", CompactingWorktreeName} {
		_, err = os.Lstat(filepath.Join(bundle, held))
		if err == nil {
			return errors.New("salvage bundle holds a retained recovery or an interrupted compaction; bundle kept")
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("salvage bundle recovery probe failed; bundle kept: %w", err)
		}
	}
	return nil
}

// CompactingWorktreeName is where compaction moves a recovery's worktree/
// inside its bundle before the final proof and removal. A bundle holding it
// records an interrupted compaction and is never expired.
const CompactingWorktreeName = ".compacting-worktree"
