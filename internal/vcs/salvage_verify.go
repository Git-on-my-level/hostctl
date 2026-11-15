package vcs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
)

// VerifySalvageCoversContext proves that a bundle still holds everything
// salvage would capture from worktree now. It re-captures the tree exactly as
// salvage does and requires the same HEAD, a byte-identical tracked patch,
// the same deleted paths and the same untracked files with the same digests;
// the bundle's copies of the patch and of every untracked file must read back
// with the manifest's digests. Any difference, unreadable fact or capture
// refusal is an error. Ignored content is the caller's to prove.
func VerifySalvageCoversContext(ctx context.Context, worktree, bundle string, manifest SalvageManifest) error {
	if manifest.Schema != SalvageSchema {
		return errors.New("bundle manifest schema is not salvage's")
	}
	capture, err := captureLocalContent(ctx, worktree)
	if err != nil {
		return fmt.Errorf("worktree could not be re-captured: %w", err)
	}
	if capture.head != manifest.Head {
		return errors.New("HEAD moved since salvage")
	}
	if int64(len(capture.patch)) != manifest.PatchSize || digestHex(capture.patch) != manifest.PatchSHA256 {
		return errors.New("tracked changes differ from the bundled patch")
	}
	deleted := manifest.Deleted
	if deleted == nil {
		deleted = []string{}
	}
	live := capture.deleted
	if live == nil {
		live = []string{}
	}
	if !slices.Equal(live, deleted) {
		return errors.New("deleted paths differ from the bundle")
	}
	seen := make(map[string]bool, len(manifest.Untracked))
	for _, file := range manifest.Untracked {
		if seen[file.Path] {
			return fmt.Errorf("manifest lists untracked %s twice", file.Path)
		}
		seen[file.Path] = true
	}
	if len(capture.order) != len(seen) {
		return errors.New("untracked files differ from the bundle")
	}
	for _, rel := range capture.order {
		if !seen[rel] {
			return fmt.Errorf("untracked %s is not in the bundle", rel)
		}
		info, err := os.Lstat(filepath.Join(worktree, filepath.FromSlash(rel)))
		if err != nil {
			return fmt.Errorf("untracked %s could not be read: %w", rel, err)
		}
		if info.Mode().Perm()&0o111 != 0 {
			// The bundle stores bytes, not modes: a restore would lose the bit.
			return fmt.Errorf("untracked %s is executable; the bundle cannot restore its mode", rel)
		}
	}
	for _, file := range manifest.Untracked {
		data, ok := capture.untracked[file.Path]
		if !ok || int64(len(data)) != file.Size || digestHex(data) != file.SHA256 {
			return fmt.Errorf("untracked file %s differs from the bundle", file.Path)
		}
		if err := verifySalvageFile(ctx, bundle, filepath.Join("untracked", filepath.FromSlash(file.Path)), file.SHA256, file.Size); err != nil {
			return fmt.Errorf("bundled copy of %s: %w", file.Path, err)
		}
	}
	if err := verifySalvageFile(ctx, bundle, "tracked.patch", manifest.PatchSHA256, manifest.PatchSize); err != nil {
		return fmt.Errorf("bundled patch: %w", err)
	}
	return nil
}

// VerifySalvageIgnoredCopyContext proves that the bundle's ignored/ copy of
// rel reads back with the manifest digest and size.
func VerifySalvageIgnoredCopyContext(ctx context.Context, bundle string, file SalvageFile) error {
	return verifySalvageFile(ctx, bundle, filepath.Join("ignored", filepath.FromSlash(file.Path)), file.SHA256, file.Size)
}
