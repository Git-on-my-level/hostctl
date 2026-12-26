package vcs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/Git-on-my-level/hostctl/internal/removalrefusal"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/Git-on-my-level/hostctl/internal/boundedexec"
	vcsgit "github.com/Git-on-my-level/hostctl/internal/vcs/git"
	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
)

// DeliveredContext proves exact pushed-branch preservation or delivery to the
// live default branch. It never fetches, trusts tracking refs, or rewrites graphs.
func deliveredGitContext(ctx context.Context, path, remote string) SyncVerdict {
	head, err := HeadCommitContext(ctx, path)
	if err != nil {
		return SyncVerdict{SyncIndeterminate, "HEAD unavailable: " + err.Error()}
	}
	advertisement, err := gitOutContext(ctx, path, "ls-remote", "--symref", "--quiet", remote, "HEAD", "refs/heads/*")
	if err != nil {
		return SyncVerdict{SyncIndeterminate, "live delivery advertisement unavailable: " + err.Error()}
	}
	tips := map[string]string{}
	for _, line := range strings.Split(advertisement, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && isHexOID(fields[0]) {
			tips[fields[1]] = fields[0]
		}
	}
	for ref, tip := range tips {
		if strings.HasPrefix(ref, "refs/heads/") && tip == head {
			return SyncVerdict{SyncPassed, "HEAD exactly equals a live pushed branch"}
		}
	}
	tip := tips["HEAD"]
	if tip == "" {
		return SyncVerdict{SyncIndeterminate, "remote did not advertise a default tip"}
	}
	_, err = gitOutContext(ctx, path, "merge-base", "--is-ancestor", head, tip)
	if err == nil {
		return SyncVerdict{SyncPassed, "HEAD is contained in the live default branch"}
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		return SyncVerdict{SyncIndeterminate, "live default ancestry unavailable: " + err.Error()}
	}
	localTree, err := gitOutContext(ctx, path, "rev-parse", "--verify", head+"^{tree}")
	if err != nil {
		return SyncVerdict{SyncIndeterminate, "HEAD tree unavailable: " + err.Error()}
	}
	tipTree, err := gitOutContext(ctx, path, "rev-parse", "--verify", tip+"^{tree}")
	if err != nil {
		return SyncVerdict{SyncIndeterminate, "default tip tree unavailable: " + err.Error()}
	}
	if localTree == tipTree {
		return SyncVerdict{SyncPassed, "HEAD tree exactly equals the live default tip tree"}
	}
	return SyncVerdict{SyncFailed, "HEAD is neither delivered nor an exact pushed branch"}
}

// removeDelivered pins the current HEAD while holding its native ref lock.
// A racing commit before lock acquisition is pinned; commits after acquisition
// cannot update detached HEAD. Pin identity includes its recovery citation, so a
// later PR proof never overwrites an earlier pin or its metadata. Pins never expire here.
func removeDelivered(ctx context.Context, path string, opts SalvageOptions, captured *salvageCapture, bundle string) (string, error) {
	reg, answer := vcsgit.RegisteredContext(ctx, path)
	if answer.Verdict != vcsgit.Yes {
		return "", errors.New(answer.Reason)
	}
	if answer := vcsgit.JudgedPrivateStateContext(ctx, reg); answer.Verdict != vcsgit.Yes {
		return "", errors.New(answer.Reason)
	}
	// Git refuses a worktree carrying per-worktree submodule state. Its
	// release proof reads each module's remotes live, so it runs here, read
	// only, before every later gate: host claims and completion
	// (BeforeRemove), the HEAD pin and the final local content and activity
	// checks all follow it, and no remote IO separates them from deletion.
	// BeforeRemove cannot instead be repeated after the refusal: its private
	// state probe rejects the HEAD.lock held from here on. Release itself
	// still happens only after Git refuses for submodules alone.
	var release *SubmoduleRelease
	proofErr := errors.New("no per-worktree submodule state was present when the proof ran")
	if hasSubmoduleState(reg.AdminDir, path) {
		release, proofErr = PrepareSubmoduleReleaseContext(ctx, path)
		if opts.afterSubmoduleProof != nil {
			if err := opts.afterSubmoduleProof(path); err != nil {
				return "", err
			}
		}
	}
	if opts.BeforeRemove != nil {
		if err := opts.BeforeRemove(ctx, path); err != nil {
			return "", err
		}
	}
	if opts.beforeRemove != nil {
		if err := opts.beforeRemove(path); err != nil {
			return "", err
		}
	}
	lockPath := filepath.Join(reg.AdminDir, "HEAD.lock")
	held, err := os.OpenFile(lockPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		code := "authority_unavailable"
		if errors.Is(err, os.ErrExist) {
			code = "in_use"
		}
		return "", removalrefusal.Wrap(code, fmt.Errorf("native HEAD lock unavailable; tree kept: %w", err))
	}
	identity, err := held.Stat()
	if err != nil {
		_ = held.Close()
		_ = os.Remove(lockPath)
		return "", err
	}
	if err := held.Close(); err != nil {
		_ = os.Remove(lockPath)
		return "", err
	}
	defer func() {
		if current, err := os.Lstat(lockPath); err == nil && os.SameFile(identity, current) {
			_ = os.Remove(lockPath)
		}
	}()
	head, err := HeadCommitContext(ctx, path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(reg.AdminDir + "\x00" + head + "\x00" + opts.pinMessage))
	pin := "refs/hostctl/reclaimed/" + hex.EncodeToString(sum[:])
	if _, err := gitOutContext(ctx, path, "-c", "core.fsync=reference", "update-ref", "--create-reflog", "-m", opts.pinMessage, pin, head, strings.Repeat("0", len(head))); err != nil {
		existing, readErr := gitOutContext(ctx, path, "rev-parse", "--verify", pin)
		if readErr != nil || existing != head {
			return "", fmt.Errorf("recovery pin publication failed; tree kept: %w", err)
		}
	}
	pinned, err := gitOutContext(ctx, path, "rev-parse", "--verify", pin)
	if err != nil || pinned != head {
		return "", errors.New("recovery pin verification failed; tree kept")
	}
	logMessage, err := gitOutContext(ctx, path, "reflog", "show", "-1", "--format=%gs", pin)
	if err != nil || logMessage != opts.pinMessage {
		return pin, errors.New("recovery pin metadata verification failed; tree kept")
	}
	if opts.afterPin != nil {
		if err := opts.afterPin(path); err != nil {
			return pin, err
		}
	}
	if captured != nil {
		for _, rel := range captured.order {
			if err := archiveArtifact(ctx, path, bundle, filepath.FromSlash(rel), *captured); err != nil {
				return pin, err
			}
		}
	}

	// Re-read the selected ignored set even when the caller has no adapter
	// callback. Admission cannot stand in for a post-publication snapshot.
	if captured != nil && opts.CaptureIgnored != nil {
		current, err := opts.CaptureIgnored(ctx, path)
		if err != nil || !sameIgnoredPayload(current, captured.ignored) {
			return pin, errors.New("ignored content changed after archival; tree kept")
		}
	}
	// No archive, fsync or remote IO follows this final local gate.
	if opts.FinalContentActivity != nil {
		if err := opts.FinalContentActivity(ctx, path); err != nil {
			return pin, err
		}
	}
	// Re-verify the published recovery bytes after the final callback as well:
	// source agreement with an in-memory capture does not prove its archive exists.
	if captured != nil {
		if err := verifyPublishedIgnoredCapture(ctx, path, bundle, *captured); err != nil {
			return pin, err
		}
	}
	if err := ctx.Err(); err != nil {
		return pin, err
	}
	removeArgs := gittool.ReadArgs("--git-dir", reg.RepositoryDir, "worktree", "remove", "--", path)
	out, err := boundedexec.Run(ctx, "", nativeWorktreeEnv(), nativeRemovalTimeout(ctx), gittool.Path, removeArgs...)
	if err == nil {
		return pin, nil
	}
	refused := fmt.Errorf("non-force worktree removal refused: %w\n%s", err, strings.TrimSpace(string(out)))
	if !IsSubmoduleRefusal(out, err) {
		return pin, nativeRemovalFailure(refused)
	}
	// Git refused only because the tree carries submodules, before touching
	// anything. Release the state proven regenerable above, then ask Git once
	// more without force. A failed proof leaves the original refusal standing.
	if release == nil {
		return pin, nativeRemovalFailure(fmt.Errorf("%w\nsubmodule release withheld, nothing changed: %v", refused, proofErr))
	}
	if mutated, err := release.Release(ctx); err != nil {
		if !mutated {
			return pin, nativeRemovalFailure(fmt.Errorf("%w\nsubmodule release withheld, nothing changed: %v", refused, err))
		}
		return pin, submoduleReleaseIncomplete(err)
	}
	out, err = boundedexec.Run(ctx, "", nativeWorktreeEnv(), nativeRemovalTimeout(ctx), gittool.Path, removeArgs...)
	if err != nil {
		return pin, nativeRemovalFailureCode("git_worktree_remove_refused_after_submodule_release", fmt.Errorf("non-force worktree removal refused after submodule release; %s: %w\n%s", submoduleReleasedState, err, strings.TrimSpace(string(out))))
	}
	return pin, nil
}

// hasSubmoduleState reports whether Git may refuse removal for submodules:
// a per-worktree module store or a submodule declaration exists. A probe
// error counts as present, so the proof runs and decides.
func hasSubmoduleState(admin, path string) bool {
	for _, candidate := range []string{filepath.Join(admin, "modules"), filepath.Join(path, ".gitmodules")} {
		if _, err := os.Lstat(candidate); !errors.Is(err, fs.ErrNotExist) {
			return true
		}
	}
	return false
}

// RemoveLinkedDeliveredContext deletes only a delivered status-clean tree.
func RemoveLinkedDeliveredContext(ctx context.Context, path string, opts SalvageOptions) (result SalvageResult, err error) {
	defer func() { err = removalrefusal.Wrap(removalrefusal.Unknown, err) }()
	return removeLinkedDeliveredWithProof(ctx, path, opts, deliveryContext)
}

func removeLinkedDeliveredWithProof(ctx context.Context, path string, opts SalvageOptions, readProof func(context.Context, string, string) deliveryEvidence) (SalvageResult, error) {
	if opts.Remote == "" {
		opts.Remote = "origin"
	}
	if err := CheckPatchPreservabilityContext(ctx, path); err != nil {
		return SalvageResult{}, err
	}
	proof := readProof(ctx, path, opts.Remote)
	if proof.Status != SyncPassed {
		code := "delivery_not_proven"
		if proof.Status == SyncIndeterminate {
			code = "authority_unavailable"
		}
		return SalvageResult{}, removalrefusal.New(code, proof.Reason)
	}
	opts.pinMessage = proof.pinMessage()
	status, err := salvageGit(ctx, path, "status", "--porcelain=v1", "--untracked-files=all")
	if err != nil {
		return SalvageResult{}, err
	}
	if len(strings.TrimSpace(string(status))) != 0 {
		return SalvageResult{}, removalrefusal.New("unique_local_content", "unique local content; non-force deletion withheld")
	}
	pin, err := removeDelivered(ctx, path, opts, nil, "")
	return SalvageResult{Removed: err == nil, Pin: pin}, err
}
