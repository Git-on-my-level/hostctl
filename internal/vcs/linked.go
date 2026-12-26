package vcs

import (
	"context"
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
	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
)

func IsLinkedWorktreeContext(ctx context.Context, path string) (bool, error) {
	linked, _, err := WorktreeGitFileContext(ctx, path)
	return linked, err
}

// WorktreeGitFileContext distinguishes linked worktree markers from Git's
// absorbed submodule markers. A stale or malformed non-submodule marker still
// represents a possible worktree leftover.
func WorktreeGitFileContext(ctx context.Context, path string) (linked, submodule bool, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return false, false, err
	}
	marker := filepath.Join(path, ".git")
	info, err := os.Lstat(marker)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, false, nil
		}
		return false, false, err
	}
	if !info.Mode().IsRegular() {
		return false, false, nil
	}
	// Git paths fit well within this bound. Leave malformed oversized files
	// to the existing leftover classification.
	const maxGitFileBytes = 64 << 10
	if info.Size() > maxGitFileBytes {
		return true, false, nil
	}
	fd, openErr := syscall.Open(marker, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if openErr != nil {
		if errors.Is(openErr, syscall.ENOENT) {
			return false, false, nil
		}
		return false, false, openErr
	}
	f := os.NewFile(uintptr(fd), marker)
	fst, fstatErr := f.Stat()
	if fstatErr != nil {
		_ = f.Close()
		return false, false, fstatErr
	}
	if !fst.Mode().IsRegular() {
		_ = f.Close()
		return false, false, nil
	}
	if fst.Size() > maxGitFileBytes {
		_ = f.Close()
		return true, false, nil
	}
	data, readErr := io.ReadAll(io.LimitReader(f, maxGitFileBytes+1))
	_ = f.Close()
	if readErr != nil {
		return false, false, readErr
	}
	if len(data) > maxGitFileBytes {
		return true, false, nil
	}
	line := strings.TrimRight(string(data), "\r\n")
	gitdir, ok := strings.CutPrefix(line, "gitdir:")
	if !ok {
		return true, false, nil
	}
	gitdir = strings.TrimLeft(gitdir, " \t")
	if gitdir == "" {
		return true, false, nil
	}
	if !filepath.IsAbs(gitdir) {
		gitdir = filepath.Join(path, gitdir)
	}
	if submoduleGitDir(gitdir) {
		return false, true, nil
	}
	if resolved, err := filepath.EvalSymlinks(gitdir); err == nil && submoduleGitDir(resolved) {
		return false, true, nil
	}
	return true, false, nil
}

func submoduleGitDir(path string) bool {
	clean := filepath.ToSlash(filepath.Clean(path))
	idx := strings.LastIndex(clean, "/.git/")
	if idx < 0 {
		return false
	}
	rest := "/" + strings.Trim(clean[idx+len("/.git/"):], "/") + "/"
	lastMod := strings.LastIndex(rest, "/modules/")
	if lastMod < 0 {
		return false
	}
	lastWt := -1
	if wt := strings.LastIndex(rest, "/worktrees/"); wt >= 0 {
		if strings.Trim(rest[wt+len("/worktrees/"):], "/") != "" {
			lastWt = wt
		}
	}
	return lastMod > lastWt
}

// IsRegisteredLinked asks the repository named by path's .git pointer whether
// this exact path is a registered linked worktree. An unreadable pointer or
// missing gitdir is unregistered, not an error: that is worktree_unregistered.
// A failure to enumerate a readable registry is an error (indeterminate).
func IsRegisteredLinked(path string) (bool, error) {
	return IsRegisteredLinkedContext(context.Background(), path)
}

// IsRegisteredLinkedContext performs the registry probe under the caller's
// class or invocation context and the bounded Git subprocess limit.
func IsRegisteredLinkedContext(ctx context.Context, path string) (bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	gitDir, err := resolveGitDirContext(ctx, path)
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		return false, nil
	}
	present, err := statGitDir(ctx, gitDir)
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		return false, err
	}
	if !present {
		return false, nil
	}
	set, err := enumerateRegistry(ctx, gitDir)
	if err != nil {
		return false, err
	}
	return registryContains(set, path), nil
}

// statGitDir is the readable-registry existence check shared by every
// registration probe; a missing gitdir is unregistered, not an error.
func statGitDir(ctx context.Context, gitDir string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if _, err := os.Stat(gitDir); err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			return false, nil
		}
		return false, fmt.Errorf("inspect gitdir %s: %w", gitDir, err)
	}
	return true, nil
}

// enumerateRegistry lists the worktree paths one repository registry claims.
// The common git directory is preferred so every linked worktree of one
// repository maps to one enumeration; a repository that cannot resolve one
// still answers from its worktree-private git directory.
func enumerateRegistry(ctx context.Context, gitDir string) (map[string]struct{}, error) {
	dir, err := commonGitDirContext(ctx, gitDir)
	if err != nil {
		dir = gitDir
	}
	return enumerateRegistryAt(ctx, dir)
}

func enumerateRegistryAt(ctx context.Context, dir string) (map[string]struct{}, error) {
	out, err := boundedexec.Run(ctx, "", gittool.ReadEnv(), 10*time.Second, gittool.Path, gittool.ReadArgs("--git-dir", dir, "worktree", "list", "--porcelain", "-z")...)
	if err != nil {
		return nil, err
	}
	set := map[string]struct{}{}
	for _, record := range strings.Split(string(out), "\x00") {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		const prefix = "worktree "
		if !strings.HasPrefix(record, prefix) {
			continue
		}
		set[filepath.Clean(strings.TrimPrefix(record, prefix))] = struct{}{}
	}
	return set, nil
}

// UnregisteredLeftover is a linked-worktree-shaped directory (`.git` is a
// file) that the live registry does not claim. A nested clone whose `.git`
// is a directory is not a leftover and must not be destroyed by this path.
func UnregisteredLeftover(path string) (bool, error) {
	return UnregisteredLeftoverContext(context.Background(), path)
}

func UnregisteredLeftoverContext(ctx context.Context, path string) (bool, error) {
	linked, err := IsLinkedWorktreeContext(ctx, path)
	if err != nil || !linked {
		return false, err
	}
	registered, err := IsRegisteredLinkedContext(ctx, path)
	if err != nil {
		return false, err
	}
	return !registered, nil
}

// AdminDir is the worktree-private administrative directory named by path's
// .git pointer. Plan expands it after the working tree.
func AdminDir(path string) (string, error) {
	return AdminDirContext(context.Background(), path)
}

func AdminDirContext(ctx context.Context, path string) (string, error) {
	return resolveGitDirContext(ctx, path)
}

func CommonGitDirContext(ctx context.Context, gitDir string) (string, error) {
	return commonGitDirContext(ctx, gitDir)
}
func commonGitDirContext(ctx context.Context, gitDir string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	out, err := boundedexec.Run(ctx, "", gittool.ReadEnv(), 10*time.Second, gittool.Path, gittool.ReadArgs("--git-dir", gitDir, "rev-parse", "--git-common-dir")...)
	if err != nil {
		return "", err
	}
	common := strings.TrimRight(string(out), "\r\n")
	if common == "" {
		return "", fmt.Errorf("empty git-common-dir")
	}
	if !filepath.IsAbs(common) {
		common = filepath.Join(gitDir, common)
	}
	return filepath.Clean(common), nil
}

func ListRegisteredContext(ctx context.Context, gitDir string) ([]string, error) {
	common, err := CommonGitDirContext(ctx, gitDir)
	if err != nil {
		common = gitDir
	}
	out, err := boundedexec.Run(ctx, "", gittool.ReadEnv(), 10*time.Second, gittool.Path, gittool.ReadArgs("--git-dir", common, "worktree", "list", "--porcelain", "-z")...)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, record := range strings.Split(string(out), "\x00") {
		const prefix = "worktree "
		if !strings.HasPrefix(record, prefix) {
			continue
		}
		paths = append(paths, filepath.Clean(strings.TrimPrefix(record, prefix)))
	}
	return paths, nil
}

// UnderAnyRoot reports whether path is at or below any configured root.
func UnderAnyRoot(path string, roots []string) bool {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		resolved = filepath.Clean(path)
	}
	for _, root := range roots {
		rootResolved, err := filepath.EvalSymlinks(root)
		if err != nil {
			rootResolved = filepath.Clean(root)
		}
		if resolved == rootResolved || strings.HasPrefix(resolved, strings.TrimSuffix(rootResolved, string(filepath.Separator))+string(filepath.Separator)) {
			return true
		}
	}
	return false
}
