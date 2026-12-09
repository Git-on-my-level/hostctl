package vcs

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"hostctl/internal/boundedexec"
	"hostctl/internal/vcs/gittool"
)

// IsLinkedWorktree reports whether path is a linked-worktree working copy:
// a directory whose .git entry is a file, not a repository directory.
func IsLinkedWorktree(path string) (bool, error) {
	return IsLinkedWorktreeContext(context.Background(), path)
}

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
	if info.Size() > 64<<10 {
		return true, false, nil
	}
	data, err := os.ReadFile(marker)
	if err != nil {
		return false, false, err
	}
	gitdir, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir:")
	if !ok {
		return true, false, nil
	}
	gitdir = strings.TrimSpace(gitdir)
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
		return false, nil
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
	out, err := boundedexec.Run(ctx, "", append(os.Environ(), "GIT_TERMINAL_PROMPT=0"), 10*time.Second, gittool.Path, "--git-dir", dir, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	set := map[string]struct{}{}
	for _, line := range strings.Split(string(out), "\n") {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		const prefix = "worktree "
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		set[filepath.Clean(strings.TrimPrefix(line, prefix))] = struct{}{}
	}
	return set, nil
}

func cleanPath(path string) string            { return filepath.Clean(path) }
func resolvePath(path string) (string, error) { return filepath.EvalSymlinks(path) }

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

// CommonGitDir resolves the shared repository git directory from a worktree
// gitdir so one registry is enumerated once per repository.
func CommonGitDir(gitDir string) (string, error) {
	return CommonGitDirContext(context.Background(), gitDir)
}
func CommonGitDirContext(ctx context.Context, gitDir string) (string, error) {
	return commonGitDirContext(ctx, gitDir)
}
func commonGitDirContext(ctx context.Context, gitDir string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	out, err := boundedexec.Run(ctx, "", append(os.Environ(), "GIT_TERMINAL_PROMPT=0"), 10*time.Second, gittool.Path, "--git-dir", gitDir, "rev-parse", "--git-common-dir")
	if err != nil {
		return "", err
	}
	common := strings.TrimSpace(string(out))
	if common == "" {
		return "", fmt.Errorf("empty git-common-dir")
	}
	if !filepath.IsAbs(common) {
		common = filepath.Join(gitDir, common)
	}
	return filepath.Clean(common), nil
}

// RemoveLinked keeps the legacy API and removes only status-clean trees whose
// HEAD is preserved by the live remote. Native non-force removal checks content.
func RemoveLinked(path string) error { return RemoveLinkedContext(context.Background(), path) }
func RemoveLinkedContext(ctx context.Context, path string) error {
	_, err := RemoveLinkedDeliveredContext(ctx, path, SalvageOptions{Remote: "origin"})
	return err
}

// Judged admission never authorizes force-removal of an unbundled tree.
func RemoveLinkedJudgedContext(ctx context.Context, path string) error {
	return RemoveLinkedContext(ctx, path)
}

// ListRegistered returns every worktree path the repository currently claims.
func ListRegistered(gitDir string) ([]string, error) {
	return ListRegisteredContext(context.Background(), gitDir)
}

func ListRegisteredContext(ctx context.Context, gitDir string) ([]string, error) {
	common, err := CommonGitDirContext(ctx, gitDir)
	if err != nil {
		common = gitDir
	}
	out, err := boundedexec.Run(ctx, "", append(os.Environ(), "GIT_TERMINAL_PROMPT=0"), 10*time.Second, gittool.Path, "--git-dir", common, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, line := range strings.Split(string(out), "\n") {
		const prefix = "worktree "
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		paths = append(paths, filepath.Clean(strings.TrimPrefix(line, prefix)))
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
