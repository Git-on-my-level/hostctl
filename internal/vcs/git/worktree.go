// Package git answers the version-control facts the worktree candidate kind
// gates on (SPEC §11.1).
//
// It is one VCS adapter behind facts stated VCS-neutrally: registered to an
// identified repository, clean, and head contained in a named remote's
// advertised ref. Nothing here is prescription-visible, so a second VCS adds an
// adapter rather than a schema change.
//
// Every probe fails closed. An adapter that cannot enumerate what removal would
// destroy answers indeterminate: "I could not look" and "there is nothing
// there" are different answers, and this package never collapses them.
package git

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"hostctl/internal/vcs/gittool"
)

// Verdict is a probe outcome. Only Clean and Registered are affirmative; every
// other value means the gate did not pass.
type Verdict string

const (
	// Yes is the affirmative answer to the probe's question.
	Yes Verdict = "yes"
	// No is a definite negative: the probe looked and the answer is no.
	No Verdict = "no"
	// Indeterminate means the probe could not establish the fact.
	Indeterminate Verdict = "indeterminate"
)

// Answer carries a verdict, the reason in operator-readable terms, and the
// evidence string identifying how it was established.
type Answer struct {
	Verdict  Verdict
	Reason   string
	Evidence string
}

func indeterminate(reason string) Answer {
	return Answer{Verdict: Indeterminate, Reason: reason, Evidence: "git-worktree-probe@1"}
}

// Registration is what the registry says about a candidate path.
type Registration struct {
	// RepositoryDir is the shared repository the worktree belongs to.
	RepositoryDir string
	// AdminDir is the worktree's private administrative directory inside that
	// repository. Deregistration removes it, and everything it holds is
	// destroyed with it -- which is why vcs_clean must inspect it.
	AdminDir string
}

const probeTimeout = 20 * time.Second

func run(dir string, args ...string) (string, error) {
	command := exec.Command(gittool.Path, args...)
	command.Dir = dir
	// A repository hook or config that prompts would hang an unattended run.
	command.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0")
	done := make(chan struct{})
	var out []byte
	var err error
	go func() {
		out, err = command.Output()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(probeTimeout):
		_ = command.Process.Kill()
		return "", fmt.Errorf("git %s timed out after %s", strings.Join(args, " "), probeTimeout)
	}
	if err != nil {
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(out)), nil
}

// Registered reports whether path is a linked worktree the repository knows,
// and where its administrative directory lives.
//
// A worktree-shaped directory the registry does not know is No, never Yes: by
// SPEC §11.1 such a directory can never satisfy worktree_registered, and
// reporting it as registered would let the class destroy something no registry
// is tracking.
func Registered(path string) (Registration, Answer) {
	info, err := os.Lstat(path)
	if err != nil {
		return Registration{}, indeterminate(fmt.Sprintf("%s could not be examined: %v", path, err))
	}
	if !info.IsDir() {
		return Registration{}, Answer{Verdict: No, Reason: fmt.Sprintf("%s is not a directory, so it is not a worktree", path), Evidence: "git-worktree-probe@1"}
	}
	// A linked worktree carries a .git *file* pointing at its admin directory;
	// a primary worktree carries a .git directory. This class is about linked
	// worktrees, so the file is the marker.
	marker := filepath.Join(path, ".git")
	markerInfo, err := os.Lstat(marker)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Registration{}, Answer{Verdict: No, Reason: fmt.Sprintf("%s has no .git marker", path), Evidence: "git-worktree-probe@1"}
		}
		return Registration{}, indeterminate(fmt.Sprintf("%s/.git could not be examined: %v", path, err))
	}
	if markerInfo.IsDir() {
		return Registration{}, Answer{Verdict: No, Reason: fmt.Sprintf("%s holds a repository rather than being a linked worktree of one", path), Evidence: "git-worktree-probe@1"}
	}

	adminDir, err := run(path, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return Registration{}, indeterminate("the worktree's administrative directory could not be resolved: " + err.Error())
	}
	commonDir, err := run(path, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return Registration{}, indeterminate("the shared repository directory could not be resolved: " + err.Error())
	}
	if adminDir == commonDir {
		return Registration{}, Answer{Verdict: No, Reason: fmt.Sprintf("%s is the repository's primary worktree, not a linked one", path), Evidence: "git-worktree-probe@1"}
	}
	return Registration{RepositoryDir: commonDir, AdminDir: adminDir},
		Answer{Verdict: Yes, Reason: fmt.Sprintf("%s is a linked worktree registered at %s", path, adminDir), Evidence: "git-worktree-probe@1"}
}

// operationMarkers are the administrative entries whose presence means an
// operation is paused inside this worktree. Each holds progress that exists
// nowhere else: a paused interactive rebase keeps its rewritten commits here,
// and deregistration destroys them.
//
// This list is why vcs_clean cannot be a status check. A worktree paused at a
// rebase step reports an entirely empty status while holding commits reachable
// from nothing else -- verified on a real repository, not reasoned about.
var operationMarkers = []string{
	"rebase-merge", "rebase-apply", "MERGE_HEAD", "CHERRY_PICK_HEAD",
	"REVERT_HEAD", "BISECT_LOG", "sequencer",
}

// Clean reports whether removing the worktree would destroy no local-only work.
//
// It requires all of: no tracked modifications, no operation in progress, and
// no worktree-private recorded refs beyond HEAD. Untracked handling is the
// caller's policy, so untracked entries are reported rather than judged here.
func Clean(path string, registration Registration, blockUntracked bool) Answer {
	status, err := run(path, "status", "--porcelain=v1", "--untracked-files=normal")
	if err != nil {
		return indeterminate("the working tree state could not be read: " + err.Error())
	}
	tracked, untracked := 0, 0
	for _, line := range strings.Split(status, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if strings.HasPrefix(line, "??") {
			untracked++
			continue
		}
		tracked++
	}
	if tracked > 0 {
		return Answer{Verdict: No, Reason: fmt.Sprintf("%d tracked path(s) are modified", tracked), Evidence: "git-worktree-probe@1"}
	}
	if untracked > 0 && blockUntracked {
		return Answer{Verdict: No, Reason: fmt.Sprintf("%d untracked path(s) are present and this class blocks on untracked content", untracked), Evidence: "git-worktree-probe@1"}
	}

	if registration.AdminDir == "" {
		return indeterminate("the worktree's administrative directory is unknown, so what removal would destroy cannot be enumerated")
	}
	for _, marker := range operationMarkers {
		markerPath := filepath.Join(registration.AdminDir, marker)
		if _, err := os.Lstat(markerPath); err == nil {
			return Answer{
				Verdict:  No,
				Reason:   fmt.Sprintf("an operation is paused in this worktree (%s); its progress exists only here and deregistration would destroy it", marker),
				Evidence: "git-worktree-probe@1",
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			return indeterminate(fmt.Sprintf("%s could not be examined: %v", markerPath, err))
		}
	}

	// Worktree-private refs -- refs/worktree/* and refs/rewritten/* -- live in
	// the admin directory and are destroyed with it. HEAD is expected; anything
	// else recorded here is state the shared repository does not hold.
	privateRefs := filepath.Join(registration.AdminDir, "refs")
	entries, err := os.ReadDir(privateRefs)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return indeterminate(fmt.Sprintf("%s could not be enumerated, so what removal would destroy is unknown: %v", privateRefs, err))
	}
	for _, entry := range entries {
		nested, err := os.ReadDir(filepath.Join(privateRefs, entry.Name()))
		if err != nil {
			return indeterminate(fmt.Sprintf("%s could not be enumerated: %v", filepath.Join(privateRefs, entry.Name()), err))
		}
		if len(nested) > 0 {
			return Answer{
				Verdict:  No,
				Reason:   fmt.Sprintf("this worktree holds private refs under refs/%s that the shared repository does not", entry.Name()),
				Evidence: "git-worktree-probe@1",
			}
		}
	}

	return Answer{Verdict: Yes, Reason: "no tracked modifications, no paused operation, and no worktree-private refs", Evidence: "git-worktree-probe@1"}
}

// StashesAreShared reports whether this VCS keeps stashes in the shared
// repository rather than in the worktree.
//
// For git they are shared, so they survive removal and need no gate. That is a
// fact about this VCS, not a general truth, and SPEC §11.1 requires an adapter
// to report it as an implementation-basis fact rather than leaving it implicit:
// a VCS with worktree-local stashes MUST treat them as blocking private state.
func StashesAreShared() bool { return true }
