// Package vcs answers SPEC §11.1's broadened vcs_clean question: a clean
// working tree is not an absence of local work.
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

// State is the recoverable-local-work verdict for one worktree.
type State struct {
	Clean  bool
	Reason string
	GitDir string
	// Untracked reports files git knows nothing about. They do not make the
	// worktree unclean for artifact reclaim — deleting a build tree does not
	// touch them — but destroying the worktree itself would, so destroy-scope
	// callers must block on this independently of Clean.
	Untracked bool
}

var inProgressMarkers = []string{
	"rebase-merge",
	"rebase-apply",
	"MERGE_HEAD",
	"CHERRY_PICK_HEAD",
	"REVERT_HEAD",
	"BISECT_LOG",
	"sequencer",
}

// Inspect walks from path to the enclosing Git directory and reports whether
// removal would destroy private recorded state. A mid-rebase worktree with an
// empty status is not clean.
func Inspect(path string) State { return InspectContext(context.Background(), path) }

// InspectContext is Inspect with a caller-owned class or invocation context.
// The git status subprocess also has its own shorter authority bound.
func InspectContext(ctx context.Context, path string) State {
	return inspectContext(ctx, path, true)
}

// TrackedState deliberately has no Untracked field: this probe does not
// observe untracked content and must not report its absence.
type TrackedState struct {
	Clean  bool
	Reason string
	GitDir string
}

// InspectTrackedContext preserves private-operation and tracked-change checks
// for artifact reclamation, whose policy does not depend on untracked files.
func InspectTrackedContext(ctx context.Context, path string) TrackedState {
	state := inspectContext(ctx, path, false)
	return TrackedState{Clean: state.Clean, Reason: state.Reason, GitDir: state.GitDir}
}

func inspectContext(ctx context.Context, path string, includeUntracked bool) State {
	if ctx == nil {
		ctx = context.Background()
	}
	gitDir, err := resolveGitDirContext(ctx, path)
	if err != nil {
		return State{Clean: false, Reason: "vcs_indeterminate:" + err.Error()}
	}
	for _, marker := range inProgressMarkers {
		if err := ctx.Err(); err != nil {
			return State{Clean: false, Reason: "vcs_indeterminate:vcs probe cancelled: " + err.Error(), GitDir: gitDir}
		}
		present, inspectErr := entryPresent(filepath.Join(gitDir, marker))
		if inspectErr != nil {
			return State{Clean: false, Reason: "vcs_indeterminate:" + inspectErr.Error(), GitDir: gitDir}
		}
		if present {
			return State{Clean: false, Reason: "operation_in_progress:" + marker, GitDir: gitDir}
		}
	}
	untrackedMode := "--untracked-files=no"
	if includeUntracked {
		untrackedMode = "--untracked-files=normal"
	}
	out, err := boundedexec.Run(ctx, "", append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0"), 10*time.Second, gittool.Path, "-C", path, "status", "--porcelain", untrackedMode)
	if err != nil {
		return State{Clean: false, Reason: fmt.Sprintf("vcs_indeterminate:git status: %v", err), GitDir: gitDir}
	}
	untracked := false
	for _, line := range strings.Split(string(out), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if strings.HasPrefix(line, "??") {
			untracked = true
			continue
		}
		return State{Clean: false, Reason: "tracked_modifications", GitDir: gitDir, Untracked: untracked}
	}
	return State{Clean: true, Reason: "clean", GitDir: gitDir, Untracked: untracked}
}

func entryPresent(path string) (bool, error) {
	_, err := os.Lstat(path)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return false, fmt.Errorf("inspect %s: %w", path, err)
}

func resolveGitDir(path string) (string, error) {
	return resolveGitDirContext(context.Background(), path)
}

func resolveGitDirContext(ctx context.Context, path string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	start := path
	if !info.IsDir() {
		start = filepath.Dir(path)
	}
	dir := start
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		gitPath := filepath.Join(dir, ".git")
		st, err := os.Stat(gitPath)
		if err == nil {
			if st.IsDir() {
				return gitPath, nil
			}
			data, err := os.ReadFile(gitPath)
			if err != nil {
				return "", err
			}
			line := strings.TrimSpace(string(data))
			const prefix = "gitdir: "
			if !strings.HasPrefix(line, prefix) {
				return "", fmt.Errorf("unreadable gitdir pointer at %s", gitPath)
			}
			pointed := strings.TrimSpace(strings.TrimPrefix(line, prefix))
			if !filepath.IsAbs(pointed) {
				pointed = filepath.Join(dir, pointed)
			}
			return pointed, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("no git directory above %s", path)
		}
		dir = parent
	}
}
