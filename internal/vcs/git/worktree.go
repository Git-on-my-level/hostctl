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
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/boundedexec"
	"github.com/Git-on-my-level/hostctl/internal/boundedfs"
	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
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

func runContext(ctx context.Context, dir string, args ...string) (string, error) {
	// A repository hook or config that prompts would hang an unattended run.
	out, err := boundedexec.Run(ctx, dir, gittool.ReadEnv(), probeTimeout, gittool.Path, gittool.ReadArgs(args...)...)
	if err != nil {
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return strings.TrimRight(string(out), "\r\n"), nil
}

// Registered reports whether path is a linked worktree the repository knows,
// and where its administrative directory lives.
//
// A worktree-shaped directory the registry does not know is No, never Yes: by
// SPEC §11.1 such a directory can never satisfy worktree_registered, and
// reporting it as registered would let the class destroy something no registry
// is tracking.
func Registered(path string) (Registration, Answer) {
	return RegisteredContext(context.Background(), path)
}

func RegisteredContext(ctx context.Context, path string) (Registration, Answer) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return Registration{}, indeterminate("the worktree registration probe was cancelled: " + err.Error())
	}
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
	if !markerInfo.Mode().IsRegular() {
		return Registration{}, Answer{Verdict: No, Reason: fmt.Sprintf("%s/.git is not a regular linked-worktree pointer file", path), Evidence: "git-worktree-probe@1"}
	}

	adminDir, err := runContext(ctx, path, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return Registration{}, indeterminate("the worktree's administrative directory could not be resolved: " + err.Error())
	}
	commonDir, err := runContext(ctx, path, "rev-parse", "--path-format=absolute", "--git-common-dir")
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
	return CleanContext(context.Background(), path, registration, blockUntracked)
}

func CleanContext(ctx context.Context, path string, registration Registration, blockUntracked bool) Answer {
	if ctx == nil {
		ctx = context.Background()
	}
	status, err := runContext(ctx, path, "status", "--porcelain=v1", "--untracked-files=normal")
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

	answer := PrivateStateContext(ctx, registration)
	if answer.Verdict == Yes {
		answer.Reason = "no tracked modifications, no paused operation, and no worktree-private refs"
	}
	return answer
}

// PrivateStateContext never relaxes locks, paused operations, or private refs.
//
// Stashes are not probed. Git keeps them in the shared repository, so they
// survive removal of a linked worktree. That is a fact about git, not a general
// truth: SPEC §11.1 requires a VCS with worktree-local stashes to treat them as
// blocking private state, and requires an adapter to report which case holds.
// Nothing reports it in the capability projection yet.
func PrivateStateContext(ctx context.Context, registration Registration) Answer {
	if ctx == nil {
		ctx = context.Background()
	}
	if registration.AdminDir == "" {
		return indeterminate("the worktree's administrative directory is unknown, so what removal would destroy cannot be enumerated")
	}
	for _, marker := range operationMarkers {
		if err := ctx.Err(); err != nil {
			return indeterminate("the worktree safety probe was cancelled: " + err.Error())
		}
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
	rootMissing := false
	privateRefFound := ""
	walkErr := boundedfs.Walk(ctx, privateRefs, boundedfs.MaxEntries, 2, func(current string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if current == privateRefs && errors.Is(walkErr, fs.ErrNotExist) {
				rootMissing = true
				return fs.SkipAll
			}
			return walkErr
		}
		if current == privateRefs {
			return nil
		}
		rel, err := filepath.Rel(privateRefs, current)
		if err != nil {
			return err
		}
		if filepath.Dir(rel) == "." {
			if !entry.IsDir() {
				return fmt.Errorf("%s is not a private ref directory", current)
			}
			return nil
		}
		privateRefFound = rel
		return fs.SkipAll
	})
	if walkErr != nil {
		return indeterminate(fmt.Sprintf("%s could not be enumerated, so what removal would destroy is unknown: %v", privateRefs, walkErr))
	}
	if !rootMissing && privateRefFound != "" {
		return Answer{
			Verdict:  No,
			Reason:   fmt.Sprintf("this worktree holds private refs under refs/%s that the shared repository does not", filepath.Dir(privateRefFound)),
			Evidence: "git-worktree-probe@1",
		}
	}

	return Answer{Verdict: Yes, Reason: "no paused operation, lock, or worktree-private refs", Evidence: "git-worktree-probe@1"}
}

// JudgedPrivateStateContext adds explicit administrative lock checks for the
// admission path that is allowed to bypass clean/synced predicates.
func JudgedPrivateStateContext(ctx context.Context, registration Registration) Answer {
	if ctx == nil {
		ctx = context.Background()
	}
	if registration.AdminDir == "" {
		return indeterminate("worktree administrative directory is unknown")
	}
	for _, name := range []string{"locked", "index.lock", "HEAD.lock"} {
		if _, err := os.Lstat(filepath.Join(registration.AdminDir, name)); err == nil {
			return Answer{Verdict: No, Reason: "worktree administrative lock is present", Evidence: "git-worktree-probe@1"}
		} else if !errors.Is(err, fs.ErrNotExist) {
			return indeterminate("worktree administrative lock cannot be inspected")
		}
	}
	return PrivateStateContext(ctx, registration)
}

// PrimaryWorktreeContext returns the directory that holds a linked
// worktree's shared repository as its `.git` directory: the primary checkout.
// It is the reference an ignored file in the linked worktree is compared
// against when a prescription declares that a byte-identical copy there is not
// unique content. What matters is that the directory is durable and outside
// the candidate, not whether Git currently treats it as a work tree, so a
// primary whose config sets core.bare is still recognised. A repository that
// is not the `.git` child of a directory (a `name.git` bare repository, a
// separated git dir) is indeterminate, never a guess.
func PrimaryWorktreeContext(ctx context.Context, registration Registration) (string, Answer) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return "", indeterminate("the primary checkout probe was cancelled: " + err.Error())
	}
	common := filepath.Clean(registration.RepositoryDir)
	if common == "." || !filepath.IsAbs(common) || filepath.Base(common) != ".git" {
		return "", indeterminate(fmt.Sprintf("shared repository %q is not the .git directory of a primary checkout", registration.RepositoryDir))
	}
	info, err := os.Lstat(common)
	if err != nil || !info.IsDir() {
		return "", indeterminate(fmt.Sprintf("shared repository %q is not an inspectable directory: %v", common, err))
	}
	primary := filepath.Dir(common)
	primaryInfo, err := os.Lstat(primary)
	if err != nil || !primaryInfo.IsDir() {
		return "", indeterminate(fmt.Sprintf("primary checkout %q is not an inspectable directory: %v", primary, err))
	}
	gitDir, err := runContext(ctx, primary, "--git-dir="+common, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return "", indeterminate("the primary checkout's repository could not be resolved: " + err.Error())
	}
	if !samePath(gitDir, common) {
		return "", indeterminate(fmt.Sprintf("%s resolves to repository %q, not %q", primary, gitDir, common))
	}
	return primary, Answer{Verdict: Yes, Reason: fmt.Sprintf("%s holds the shared repository %s", primary, common), Evidence: "git-primary-worktree-probe@2"}
}

func samePath(a, b string) bool {
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	return errA == nil && errB == nil && filepath.Clean(ra) == filepath.Clean(rb)
}
