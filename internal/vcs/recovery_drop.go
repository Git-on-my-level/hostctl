package vcs

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"hostctl/internal/boundedexec"
	"hostctl/internal/vcs/gittool"
)

// dropMatchingRecoveryCheckout removes a relocated checkout when it still
// matches the capture that was bundled. A difference is a late write: the
// recovery stays and the error is not a removal failure.
func dropMatchingRecoveryCheckout(ctx context.Context, recovery, common string, captured salvageCapture) error {
	again, err := captureLocalContent(ctx, recovery)
	if err != nil {
		return err
	}
	again.commits = captured.commits
	if !again.equal(captured) {
		return errors.New("recovery differs from the verified bundle")
	}
	if busy, err := recoveryBusy(ctx, recovery); err != nil || busy {
		return errors.New("recovery has an open handle or the probe failed")
	}
	if out, err := salvageGit(ctx, recovery, "for-each-ref", "--contains", "HEAD", "--count=1", "--format=%(refname)", "refs/heads", "refs/tags", "refs/remotes", "refs/hostctl"); err != nil {
		return err
	} else if strings.TrimSpace(string(out)) == "" {
		pin := "refs/hostctl/reclaimed/" + shortHead(captured.head)
		if _, err := salvageGit(ctx, recovery, "update-ref", "--create-reflog", pin, "HEAD", ""); err != nil {
			return err
		}
	}
	if len(captured.patch) != 0 || len(captured.deleted) != 0 {
		if _, err := salvageGit(ctx, recovery, "reset", "--hard", "HEAD"); err != nil {
			return err
		}
	}
	for _, rel := range captured.order {
		live := filepath.Join(recovery, filepath.FromSlash(rel))
		if err := os.Remove(live); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	status, err := salvageGit(ctx, recovery, "status", "--porcelain=v1", "--untracked-files=all", "--ignore-submodules=none")
	if err != nil || len(bytes.TrimSpace(status)) != 0 {
		return errors.New("recovery not clean after releasing captured content")
	}
	out, err := RetryWorktreeGit(ctx, common, "remove", recovery, "", nativeRemovalTimeout(ctx))
	if err != nil {
		return errors.New(strings.TrimSpace(string(out)))
	}
	return nil
}

// recoveryBusy is true when a descriptor may still write into the recovery.
// A failed probe is treated as busy so a late write is never dropped.
func recoveryBusy(ctx context.Context, path string) (bool, error) {
	lsof := "/usr/sbin/lsof"
	if _, err := os.Stat(lsof); err != nil {
		lsof = "/usr/bin/lsof"
	}
	out, err := boundedexec.Run(ctx, "", gittool.ReadEnv(), 30*time.Second, lsof, "-nP", "-F0", "+D", path)
	if err != nil {
		var exit interface{ ExitCode() int }
		if errors.As(err, &exit) && exit.ExitCode() == 1 && len(bytes.TrimSpace(out)) == 0 {
			return false, nil
		}
		return true, err
	}
	return len(bytes.TrimSpace(out)) > 0, nil
}
