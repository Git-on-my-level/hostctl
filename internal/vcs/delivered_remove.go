package vcs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"hostctl/internal/boundedexec"
	vcsgit "hostctl/internal/vcs/git"
	"hostctl/internal/vcs/gittool"
)

// DeliveredContext proves exact pushed-branch preservation or delivery to the
// live default branch. It never fetches, trusts tracking refs, or rewrites graphs.
func DeliveredContext(ctx context.Context, path, remote string) SyncVerdict {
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
		if len(fields) == 2 {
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
// cannot update detached HEAD. Pins are never overwritten or pruned here.
func removeDelivered(ctx context.Context, path string, opts SalvageOptions, captured *salvageCapture, bundle string) (string, error) {
	reg, answer := vcsgit.RegisteredContext(ctx, path)
	if answer.Verdict != vcsgit.Yes {
		return "", errors.New(answer.Reason)
	}
	if answer := vcsgit.JudgedPrivateStateContext(ctx, reg); answer.Verdict != vcsgit.Yes {
		return "", errors.New(answer.Reason)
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
		return "", fmt.Errorf("native HEAD lock unavailable; tree kept: %w", err)
	}
	identity, err := held.Stat()
	if err != nil {
		held.Close()
		return "", err
	}
	defer func() {
		held.Close()
		if current, err := os.Lstat(lockPath); err == nil && os.SameFile(identity, current) {
			_ = os.Remove(lockPath)
		}
	}()
	head, err := HeadCommitContext(ctx, path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(reg.AdminDir + "\x00" + head))
	pin := "refs/hostctl/reclaimed/" + hex.EncodeToString(sum[:])
	if _, err := gitOutContext(ctx, path, "-c", "core.fsync=reference", "update-ref", pin, head, strings.Repeat("0", len(head))); err != nil {
		existing, readErr := gitOutContext(ctx, path, "rev-parse", "--verify", pin)
		if readErr != nil || existing != head {
			return "", fmt.Errorf("recovery pin publication failed; tree kept: %w", err)
		}
	}
	pinned, err := gitOutContext(ctx, path, "rev-parse", "--verify", pin)
	if err != nil || pinned != head {
		return "", errors.New("recovery pin verification failed; tree kept")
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
	if err := ctx.Err(); err != nil {
		return pin, err
	}
	out, err := boundedexec.Run(ctx, "", gittool.ReadEnv(), nativeRemovalTimeout(ctx), gittool.Path, gittool.ReadArgs("--git-dir", reg.RepositoryDir, "worktree", "remove", "--", path)...)
	if err != nil {
		return pin, nativeRemovalFailure(fmt.Errorf("non-force worktree removal refused: %w\n%s", err, strings.TrimSpace(string(out))))
	}
	return pin, nil
}

// RemoveLinkedDeliveredContext deletes only a delivered status-clean tree.
func RemoveLinkedDeliveredContext(ctx context.Context, path string, opts SalvageOptions) (SalvageResult, error) {
	if opts.Remote == "" {
		opts.Remote = "origin"
	}
	if err := CheckPatchPreservabilityContext(ctx, path); err != nil {
		return SalvageResult{}, err
	}
	proof := DeliveredContext(ctx, path, opts.Remote)
	if proof.Status != SyncPassed {
		return SalvageResult{}, errors.New(proof.Reason)
	}
	status, err := salvageGit(ctx, path, "status", "--porcelain=v1", "--untracked-files=all")
	if err != nil {
		return SalvageResult{}, err
	}
	if len(strings.TrimSpace(string(status))) != 0 {
		return SalvageResult{}, errors.New("unique local content; non-force deletion withheld")
	}
	pin, err := removeDelivered(ctx, path, opts, nil, "")
	return SalvageResult{Removed: err == nil, Pin: pin}, err
}
