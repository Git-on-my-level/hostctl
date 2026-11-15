package recovery

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"hostctl/internal/boundedexec"
	"hostctl/internal/boundedfs"
	"hostctl/internal/vcs"
	"hostctl/internal/vcs/gittool"
)

// DecisionCompact releases a retained recovery's worktree/ on the
// prescription's own authority, because its bundle provably holds everything
// the tree would lose. It is recorded in plans, never in review documents.
const DecisionCompact = "compact"

// CompactDecider names the authority behind an automatic compaction.
const CompactDecider = "prescription:compact_after_hours"

// inProgressState names admin-directory entries that record an operation a
// patch cannot carry: a merge, rebase, cherry-pick, revert or bisect.
var inProgressState = []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "BISECT_LOG", "rebase-merge", "rebase-apply", "sequencer"}

// ProveLossless proves that removing rec's worktree loses nothing its bundle
// and a HEAD pin do not keep. It requires, from live reads:
//   - the salvage is at least minAge old;
//   - no merge, rebase, cherry-pick, revert or bisect is in progress, and
//     the worktree has no per-worktree refs;
//   - HEAD, the tracked patch, the deleted paths and every untracked file are
//     exactly what the bundle holds, and the bundle's copies read back;
//   - every ignored regular file outside a regenerable artifact directory is
//     in the manifest with the live file's digest, and its bundle copy reads
//     back. Any other ignored entry (a symlink, socket, nested repository
//     file or file salvage chose not to copy) keeps the recovery.
//
// Any unreadable fact is an error. A nil error is the only proof.
func ProveLossless(ctx context.Context, rec Recovery, regenerableNames []string, now time.Time, minAge time.Duration) error {
	if minAge <= 0 {
		return errors.New("compaction is not prescribed")
	}
	created, err := time.Parse(time.RFC3339Nano, rec.Manifest.CreatedAt)
	if err != nil {
		return fmt.Errorf("salvage time is unreadable: %w", err)
	}
	if now.Sub(created) < minAge {
		return errors.New("salvage is younger than compact_after_hours")
	}
	admin, err := vcs.AdminDirContext(ctx, rec.Path)
	if err != nil {
		return fmt.Errorf("recovery registration could not be read: %w", err)
	}
	for _, name := range inProgressState {
		if _, err := os.Lstat(filepath.Join(admin, name)); err == nil {
			return fmt.Errorf("an operation is in progress (%s)", name)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("operation state %s could not be read: %w", name, err)
		}
	}
	refs, err := boundedexec.RunWithOutputLimit(ctx, "", gittool.ReadEnv(), 30*time.Second, 4096, gittool.Path,
		gittool.ReadArgs("-C", rec.Path, "for-each-ref", "--count=1", "--format=%(refname)", "refs/worktree", "refs/bisect", "refs/rewritten")...)
	if err != nil {
		return fmt.Errorf("per-worktree refs could not be read: %w", err)
	}
	if len(bytes.TrimSpace(refs)) != 0 {
		return errors.New("the worktree has per-worktree refs")
	}
	if err := vcs.VerifySalvageCoversContext(ctx, rec.Path, rec.Bundle, rec.Manifest); err != nil {
		return err
	}
	return proveIgnoredCovered(ctx, rec, regenerableNames)
}

func proveIgnoredCovered(ctx context.Context, rec Recovery, regenerableNames []string) error {
	regenerable, err := Regenerable(ctx, rec.Path, regenerableNames)
	if err != nil {
		return fmt.Errorf("regenerable artifacts could not be listed: %w", err)
	}
	skip := map[string]bool{}
	for _, path := range regenerable {
		skip[path] = true
	}
	archived := map[string]vcs.SalvageFile{}
	for _, file := range rec.Manifest.Ignored {
		archived[file.Path] = file
	}
	out, err := boundedexec.RunWithOutputLimit(ctx, "", gittool.ReadEnv(), 2*time.Minute, 4<<20, gittool.Path,
		gittool.ReadArgs("-C", rec.Path, "ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--directory")...)
	if err != nil {
		return fmt.Errorf("ignored entries could not be listed: %w", err)
	}
	check := func(path string, info fs.FileInfo) error {
		rel, err := filepath.Rel(rec.Path, path)
		if err != nil || !filepath.IsLocal(rel) {
			return fmt.Errorf("ignored path %s escapes the recovery", path)
		}
		rel = filepath.ToSlash(rel)
		if !info.Mode().IsRegular() {
			return fmt.Errorf("ignored %s is not a regular file", rel)
		}
		file, ok := archived[rel]
		if !ok {
			return fmt.Errorf("ignored %s is not in the bundle", rel)
		}
		if info.Size() != file.Size {
			return fmt.Errorf("ignored %s changed since salvage", rel)
		}
		digest, err := fileDigest(path)
		if err != nil || digest != file.SHA256 {
			return fmt.Errorf("ignored %s changed since salvage", rel)
		}
		if err := vcs.VerifySalvageIgnoredCopyContext(ctx, rec.Bundle, file); err != nil {
			return fmt.Errorf("bundled copy of ignored %s: %w", rel, err)
		}
		return nil
	}
	for _, record := range bytes.Split(out, []byte{0}) {
		entry := strings.TrimSuffix(string(record), "/")
		if entry == "" {
			continue
		}
		path := filepath.Join(rec.Path, filepath.FromSlash(entry))
		if !strings.HasPrefix(path, rec.Path+string(os.PathSeparator)) {
			return fmt.Errorf("ignored entry %q escapes the recovery", entry)
		}
		if insideAny(path, skip) {
			continue
		}
		info, err := os.Lstat(path)
		if err != nil {
			return fmt.Errorf("ignored %s could not be read: %w", entry, err)
		}
		if !info.IsDir() {
			if err := check(path, info); err != nil {
				return err
			}
			continue
		}
		err = boundedfs.Walk(ctx, path, boundedfs.MaxWorktreeEntries, boundedfs.MaxDepth, func(walked string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				if skip[walked] {
					return fs.SkipDir
				}
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			return check(walked, info)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func insideAny(path string, dirs map[string]bool) bool {
	for dir := path; ; dir = filepath.Dir(dir) {
		if dirs[dir] {
			return true
		}
		if filepath.Dir(dir) == dir {
			return false
		}
	}
}

// Compact removes a retained recovery's worktree/ after re-proving, under the
// same live reads, that it is lossless. HEAD is pinned exactly as Remove pins
// it, then native Git removes the registration and the tree with force: the
// proof, not a clean status, is what licenses discarding the local changes.
// The bundle keeps its marker, patch, copies and manifest; with no worktree/
// it is an ordinary patch bundle.
func Compact(ctx context.Context, recovery string, regenerableNames []string, now time.Time, minAge time.Duration) error {
	bundle := filepath.Dir(recovery)
	rec, ok, err := readBundle(bundle)
	if err != nil {
		return err
	}
	if !ok || rec.Path != recovery {
		return errors.New("recovery bundle is not intact; recovery kept")
	}
	if err := ProveLossless(ctx, rec, regenerableNames, now, minAge); err != nil {
		return fmt.Errorf("compaction is not provably lossless; recovery kept: %w", err)
	}
	if err := pinHead(ctx, recovery, bundle); err != nil {
		return err
	}
	common, err := commonDir(ctx, recovery)
	if err != nil {
		return err
	}
	if out, err := boundedexec.Run(ctx, "", gittool.ReadEnv(), 5*time.Minute, gittool.Path,
		gittool.ReadArgs("--git-dir", common, "worktree", "remove", "--force", "--force", "--", recovery)...); err != nil {
		return fmt.Errorf("git worktree remove refused; recovery kept: %w\n%s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
