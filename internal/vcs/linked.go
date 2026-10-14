package vcs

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
	"hostctl/internal/vcs/gittool"
)

// IsLinkedWorktree reports whether path is a linked-worktree working copy:
// a directory whose .git entry is a file, not a repository directory.
func IsLinkedWorktree(path string) (bool, error) {
	return IsLinkedWorktreeContext(context.Background(), path)
}

func IsLinkedWorktreeContext(ctx context.Context, path string) (bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	info, err := os.Lstat(filepath.Join(path, ".git"))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	return info.Mode().IsRegular(), nil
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

// RemoveLinked deregisters and deletes a registered linked worktree through
// Git. It never uses --force: dirty, locked, or in-use trees must fail closed.
func RemoveLinked(path string) error { return RemoveLinkedContext(context.Background(), path) }
func RemoveLinkedContext(ctx context.Context, path string) error {
	return removeLinked(ctx, path, false)
}

// RemoveLinkedJudgedContext is the judged-admission remover. --force is used
// only when Git reports no tracked modifications, so untracked/ignored agent
// leftovers can leave. Tracked dirty trees still fail closed without --force.
func RemoveLinkedJudgedContext(ctx context.Context, path string) error {
	return removeLinked(ctx, path, true)
}

func removeLinked(ctx context.Context, path string, judged bool) error {
	gitDir, err := resolveGitDirContext(ctx, path)
	if err != nil {
		return fmt.Errorf("worktree gitdir: %w", err)
	}
	common, err := commonGitDirContext(ctx, gitDir)
	if err != nil {
		return fmt.Errorf("worktree common gitdir: %w", err)
	}
	if err := CheckPatchPreservabilityContext(ctx, path); err != nil {
		return err
	}
	args := []string{"-c", "core.fsmonitor=false", "--git-dir", common, "worktree", "remove"}
	if judged {
		tracked, err := trackedModifications(ctx, path)
		if err != nil {
			return err
		}
		if !tracked {
			args = append(args, "--force")
		}
	}
	args = append(args, "--", path)
	out, err := boundedexec.Run(ctx, "", append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0"), nativeRemovalTimeout(ctx), gittool.Path, args...)
	if err != nil {
		return nativeRemovalFailure(fmt.Errorf("git worktree remove -- %s: %w\n%s", path, err, strings.TrimSpace(string(out))))
	}
	return nil
}

func trackedModifications(ctx context.Context, path string) (bool, error) {
	out, err := salvageGit(ctx, path, "status", "--porcelain=v1", "--untracked-files=no")
	if err != nil {
		return false, fmt.Errorf("git status -- %s: %w\n%s", path, err, strings.TrimSpace(string(out)))
	}
	return len(bytes.TrimSpace(out)) > 0, nil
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
