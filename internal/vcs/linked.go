package vcs

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// IsLinkedWorktree reports whether path is a linked-worktree working copy:
// a directory whose .git entry is a file, not a repository directory.
func IsLinkedWorktree(path string) (bool, error) {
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
	gitDir, err := resolveGitDir(path)
	if err != nil {
		return false, nil
	}
	if _, err := os.Stat(gitDir); err != nil {
		return false, nil
	}
	out, err := exec.Command("git", "--git-dir", gitDir, "worktree", "list", "--porcelain").CombinedOutput()
	if err != nil {
		return false, err
	}
	want := filepath.Clean(path)
	wantResolved, err := filepath.EvalSymlinks(want)
	if err != nil {
		wantResolved = want
	}
	for _, line := range strings.Split(string(out), "\n") {
		const prefix = "worktree "
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		got := filepath.Clean(strings.TrimPrefix(line, prefix))
		gotResolved, err := filepath.EvalSymlinks(got)
		if err != nil {
			gotResolved = got
		}
		if got == want || gotResolved == wantResolved {
			return true, nil
		}
	}
	return false, nil
}

// AdminDir is the worktree-private administrative directory named by path's
// .git pointer. Plan expands it after the working tree.
func AdminDir(path string) (string, error) {
	return resolveGitDir(path)
}
