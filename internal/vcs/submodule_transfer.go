package vcs

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"time"

	"hostctl/internal/boundedexec"
	"hostctl/internal/vcs/gittool"
)

// submoduleTransferRefusal is the Git refusal hostctl can clear without
// discarding unique submodule work. Any other refusal stays a refusal.
const submoduleTransferRefusal = "submodules cannot be moved or removed"

// RetryWorktreeGit runs a worktree move or remove. If Git refuses only
// because populated submodules are present, and every submodule is clean or
// uninitialized, it deinits them and retries once. A dirty submodule is
// unique work the patch capture may not hold, so the original refusal stands.
func RetryWorktreeGit(ctx context.Context, gitDir, verb, path, dest string, timeout time.Duration) ([]byte, error) {
	run := func() ([]byte, error) {
		args := []string{"--git-dir", gitDir, "worktree", verb, "--", path}
		if dest != "" {
			args = append(args, dest)
		}
		return boundedexec.Run(ctx, "", gittool.ReadEnv(), timeout, gittool.Path, gittool.ReadArgs(args...)...)
	}
	out, err := run()
	if err == nil || !bytes.Contains(out, []byte(submoduleTransferRefusal)) {
		return out, err
	}
	if derr := deinitCleanSubmodules(ctx, path); derr != nil {
		return out, err
	}
	return run()
}

// submoduleStatusSafe reports whether `git submodule status` shows only clean
// or uninitialized submodules. A '+' or 'U' prefix is local submodule state.
func submoduleStatusSafe(status string) error {
	for _, line := range strings.Split(status, "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			continue
		}
		switch line[0] {
		case ' ', '-':
			continue
		default:
			return errors.New("submodule has local changes; transfer kept")
		}
	}
	return nil
}

func deinitCleanSubmodules(ctx context.Context, path string) error {
	status, err := boundedexec.Run(ctx, "", gittool.ReadEnv(), 60*time.Second, gittool.Path,
		gittool.ReadArgs("-C", path, "submodule", "status", "--recursive")...)
	if err != nil {
		return err
	}
	if err := submoduleStatusSafe(string(status)); err != nil {
		return err
	}
	_, err = boundedexec.Run(ctx, "", gittool.ReadEnv(), 2*time.Minute, gittool.Path,
		gittool.ReadArgs("-C", path, "submodule", "deinit", "--all", "--force")...)
	return err
}
