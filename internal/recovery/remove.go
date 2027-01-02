package recovery

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/boundedexec"
	"github.com/Git-on-my-level/hostctl/internal/vcs"
	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
)

// RecoveryRoot returns the recovery that contains path (or is path), found by
// structure: a directory named "worktree" whose parent holds the retained
// recovery marker. ok is false when path is in no recovery.
func RecoveryRoot(path string) (string, bool) {
	for dir := filepath.Clean(path); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if filepath.Base(dir) != "worktree" {
			continue
		}
		if info, err := os.Lstat(filepath.Join(filepath.Dir(dir), vcs.RetainedRecoveryMarker)); err == nil && info.Mode().IsRegular() {
			return dir, true
		}
	}
	return "", false
}

// CheckTarget is the retained-recovery protection for an authorised action.
// Removing the recovery itself requires the marker exactly at its bundle;
// stripping requires the target to lie strictly inside the recovery. Both
// refuse any further marker at or below the target, and fail closed on an
// unreadable path.
func CheckTarget(ctx context.Context, target, recovery string, whole bool) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if !canonicalAbsolute(target) || !canonicalAbsolute(recovery) {
		return errors.New("recovery target and root must be canonical absolute paths")
	}
	if whole {
		if target != recovery {
			return errors.New("recovery removal target is not the recovery itself")
		}
	} else {
		rel, err := filepath.Rel(recovery, target)
		if err != nil || rel == "." || !filepath.IsLocal(rel) {
			return errors.New("recovery artifact target is not inside its recovery")
		}
	}
	root, ok := RecoveryRoot(target)
	if !ok || root != recovery {
		return errors.New("target is not inside the authorised recovery")
	}
	walkErr := walkForMarker(ctx, target)
	if walkErr != nil {
		return walkErr
	}
	return nil
}

func walkForMarker(ctx context.Context, target string) error {
	return filepath.WalkDir(target, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if entry.Name() == vcs.RetainedRecoveryMarker {
			return errors.New("another retained recovery lies below the target")
		}
		return nil
	})
}

// Remove deletes a whole recovery the way salvage would have, had its work
// been preserved: untracked files are deleted only where the bundle holds a
// verified copy, the tree must then be clean, and native Git removes it
// without force. The bundle keeps its marker: with no worktree/ left it is an
// ordinary patch bundle, still protected from every class except one
// prescribed to expire bundles by age.
func Remove(ctx context.Context, recovery string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	bundle := filepath.Dir(recovery)
	rec, ok, err := readBundle(bundle)
	if err != nil {
		return err
	}
	if !ok || rec.Path != recovery {
		return errors.New("recovery bundle is not intact; recovery kept")
	}
	if err := pinHead(ctx, recovery, bundle); err != nil {
		return err
	}
	if err := removeCopied(bundle, recovery, rec.Manifest.Untracked...); err != nil {
		return err
	}
	status, err := boundedexec.RunWithOutputLimit(ctx, "", gittool.ReadEnv(), 30*time.Second, 64<<10, gittool.Path,
		gittool.ReadArgs("-C", recovery, "status", "--porcelain=v1", "--untracked-files=all", "--ignore-submodules=none")...)
	if err != nil {
		return fmt.Errorf("recovery status could not be read; recovery kept: %w", err)
	}
	if len(strings.TrimSpace(string(status))) != 0 {
		return errors.New("recovery still has tracked changes or files its bundle does not hold; recovery kept")
	}
	common, err := commonDir(ctx, recovery)
	if err != nil {
		return err
	}
	if out, err := boundedexec.Run(ctx, "", gittool.ReadEnv(), 5*time.Minute, gittool.Path,
		gittool.ReadArgs("--git-dir", common, "worktree", "remove", "--", recovery)...); err != nil {
		return fmt.Errorf("git worktree remove refused; recovery kept: %w\n%s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// pinHead keeps a recovery's HEAD reachable after its worktree is gone: from
// a branch, tag, remote ref or hostctl's own preservation pin. When none
// contains it, HEAD is pinned as refs/hostctl/recovered/<bundle>, creation
// only, so an existing ref is never moved.
func pinHead(ctx context.Context, recovery, bundle string) error {
	refs, err := boundedexec.RunWithOutputLimit(ctx, "", gittool.ReadEnv(), 30*time.Second, 4096, gittool.Path,
		gittool.ReadArgs("-C", recovery, "for-each-ref", "--contains", "HEAD", "--count=1", "--format=%(refname)", "refs/heads", "refs/tags", "refs/remotes", "refs/hostctl")...)
	if err != nil {
		return fmt.Errorf("recovery HEAD reachability could not be read; recovery kept: %w", err)
	}
	if len(strings.TrimSpace(string(refs))) != 0 {
		return nil
	}
	pin := "refs/hostctl/recovered/" + filepath.Base(bundle)
	if out, err := boundedexec.Run(ctx, "", gittool.ReadEnv(), 30*time.Second, gittool.Path,
		gittool.ReadArgs("-C", recovery, "update-ref", "--create-reflog", pin, "HEAD", "")...); err != nil {
		return fmt.Errorf("recovery HEAD could not be pinned; recovery kept: %w\n%s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

var testBeforeQuarantine func(rel string)

// removeCopied deletes untracked files only when every one of them has a
// bundle copy and both match the manifest digest. All are verified before the
// first unlink, each file is quarantined and inode-checked before unlinking so
// a replacement inode is never removed, and a failed unlink restores the ones
// already removed.
func removeCopied(bundle, recovery string, files ...vcs.SalvageFile) error {
	if len(files) == 0 {
		return nil
	}
	recRoot, err := os.OpenRoot(recovery)
	if err != nil {
		return err
	}
	defer recRoot.Close()
	type verified struct {
		path, rel, sha256 string
		info              fs.FileInfo
	}
	var live []verified
	for _, file := range files {
		rel, info, err := verifyCopied(bundle, recRoot, file)
		if err != nil {
			return fmt.Errorf("untracked %s: %w; recovery kept", file.Path, err)
		}
		if info != nil {
			live = append(live, verified{file.Path, rel, file.SHA256, info})
		}
	}
	for i, file := range live {
		if testBeforeQuarantine != nil {
			testBeforeQuarantine(file.rel)
		}
		err := removeVerifiedInode(recRoot, file.rel, file.info, file.sha256, i)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			err = fmt.Errorf("untracked %s: %w; recovery kept", file.path, err)
			for _, removed := range live[:i] {
				if restoreErr := restoreCopied(bundle, recRoot, removed.rel, removed.info.Mode().Perm()); restoreErr != nil {
					err = errors.Join(err, fmt.Errorf("untracked %s was not restored, its copy is in the bundle: %w", removed.path, restoreErr))
				}
			}
			return err
		}
	}
	return nil
}

// removeVerifiedInode moves rel to a private sibling quarantine name, verifies
// the moved file is still the exact verified inode AND still hashes to the
// salvaged digest, and only then unlinks it. If another file raced into place
// or the file was edited in place before the rename, it is moved back intact.
func removeVerifiedInode(recRoot *os.Root, rel string, expected fs.FileInfo, expectedSHA256 string, index int) error {
	dir := filepath.Dir(rel)
	name := fmt.Sprintf(".hostctl-remove-%d-%d-%d", os.Getpid(), time.Now().UnixNano(), index)
	quarantine := name
	if dir != "." {
		quarantine = filepath.Join(dir, name)
	}
	if err := recRoot.Rename(rel, quarantine); err != nil {
		return err
	}
	info, err := recRoot.Lstat(quarantine)
	if err != nil {
		_ = recRoot.Rename(quarantine, rel)
		return err
	}
	changed := !os.SameFile(info, expected)
	if !changed {
		digest, opened, digestErr := rootFileDigest(recRoot, quarantine)
		if digestErr != nil || !os.SameFile(opened, expected) || digest != expectedSHA256 {
			changed = true
		}
	}
	if changed {
		if restoreErr := recRoot.Rename(quarantine, rel); restoreErr != nil {
			return errors.Join(errors.New("live file changed since salvage"), fmt.Errorf("restore replaced file from %s: %w", quarantine, restoreErr))
		}
		return errors.New("live file changed since salvage")
	}
	return recRoot.Remove(quarantine)
}

// verifyCopied returns the live file's identity, or nil when it is already gone.
func verifyCopied(bundle string, recRoot *os.Root, file vcs.SalvageFile) (string, fs.FileInfo, error) {
	rel := filepath.Clean(filepath.FromSlash(file.Path))
	if filepath.IsAbs(rel) || rel == "." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || rel == ".." {
		return "", nil, errors.New("manifest path is not relative to the recovery")
	}
	bundleRoot, err := os.OpenRoot(filepath.Join(bundle, "untracked"))
	if err != nil {
		return "", nil, errors.New("bundle copy is missing or differs from the manifest")
	}
	defer bundleRoot.Close()
	copyDigest, _, err := rootFileDigest(bundleRoot, rel)
	if err != nil || copyDigest != file.SHA256 {
		return "", nil, errors.New("bundle copy is missing or differs from the manifest")
	}
	info, err := recRoot.Lstat(rel)
	if errors.Is(err, fs.ErrNotExist) {
		return rel, nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	if !info.Mode().IsRegular() {
		return "", nil, errors.New("live file is not a regular file")
	}
	liveDigest, opened, err := rootFileDigest(recRoot, rel)
	if err != nil || liveDigest != file.SHA256 {
		return "", nil, errors.New("live file changed since salvage")
	}
	return rel, opened, nil
}

func restoreCopied(bundle string, recRoot *os.Root, rel string, mode fs.FileMode) error {
	bundleRoot, err := os.OpenRoot(filepath.Join(bundle, "untracked"))
	if err != nil {
		return err
	}
	defer bundleRoot.Close()
	source, err := bundleRoot.Open(rel)
	if err != nil {
		return err
	}
	defer source.Close()
	target, err := recRoot.OpenFile(rel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(target, source)
	return errors.Join(copyErr, target.Close())
}

func rootFileDigest(root *os.Root, rel string) (string, fs.FileInfo, error) {
	info, err := root.Lstat(rel)
	if err != nil {
		return "", nil, err
	}
	if !info.Mode().IsRegular() {
		return "", nil, errors.New("not a regular file")
	}
	f, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) || !opened.Mode().IsRegular() {
		return "", nil, errors.New("file identity changed before digest")
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, info.Size()+1))
	if err != nil {
		return "", nil, err
	}
	if n != info.Size() {
		return "", nil, errors.New("file size changed during digest")
	}
	return hex.EncodeToString(h.Sum(nil)), opened, nil
}

func fileDigest(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("not a regular file")
	}
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return "", err
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) || !opened.Mode().IsRegular() {
		return "", errors.New("file identity changed before digest")
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, info.Size()+1))
	if err != nil {
		return "", err
	}
	if n != info.Size() {
		return "", errors.New("file size changed during digest")
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func commonDir(ctx context.Context, worktree string) (string, error) {
	out, err := boundedexec.RunWithOutputLimit(ctx, "", gittool.ReadEnv(), 30*time.Second, 4096, gittool.Path,
		gittool.ReadArgs("-C", worktree, "rev-parse", "--path-format=absolute", "--git-common-dir")...)
	if err != nil {
		return "", fmt.Errorf("recovery repository could not be resolved; recovery kept: %w", err)
	}
	common := strings.TrimRight(string(out), "\r\n")
	if !filepath.IsAbs(common) {
		return "", errors.New("recovery repository path is not absolute; recovery kept")
	}
	return common, nil
}
