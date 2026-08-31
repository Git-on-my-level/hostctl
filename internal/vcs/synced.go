// vcs_synced is the second half of "remotely recoverable" (design §5.3):
// vcs_clean proves nothing uncommitted would be lost; this gate proves
// everything committed here exists somewhere that survives the deletion.
package vcs

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"hostctl/internal/vcs/gittool"
)

// SyncStatus is a three-valued verdict: a gate that could not be evaluated is
// not a gate that passed, and not evidence the candidate is unsafe either.
type SyncStatus string

const (
	SyncPassed        SyncStatus = "passed"
	SyncFailed        SyncStatus = "failed"
	SyncIndeterminate SyncStatus = "indeterminate"
)

type SyncVerdict struct {
	Status SyncStatus
	Reason string
}

// remoteQueryTimeout bounds the one network read this package performs.
// Timeout is indeterminate, never passed.
const remoteQueryTimeout = 30 * time.Second

// Synced reports whether the worktree's head is contained in a ref the named
// remote serves now. Verification is live: the remote's advertised refs are
// queried, and a ref passes only when, resolved in the local object store, it
// is equal to or a descendant of the local head. A remote-tracking ref is a
// cached prior answer and never consulted. If no advertised ref contains the
// head and at least one advertised ref cannot be resolved locally, the
// question is unanswerable without fetching — and a gate that mutates the
// repository it is judging is not a read — so the verdict is indeterminate.
func Synced(path, remote string) SyncVerdict {
	if strings.TrimSpace(remote) == "" {
		return SyncVerdict{SyncIndeterminate, "no remote was named"}
	}
	if _, err := gitOut(path, "symbolic-ref", "-q", "HEAD"); err != nil {
		return SyncVerdict{SyncFailed, "detached head identifies no line of work"}
	}
	head, err := gitOut(path, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return SyncVerdict{SyncFailed, "head does not resolve to a commit"}
	}
	advertised, err := gitOut(path, "ls-remote", "--quiet", remote)
	if err != nil {
		if strings.Contains(err.Error(), "deadline") {
			return SyncVerdict{SyncIndeterminate, fmt.Sprintf("remote %s did not answer before the deadline", remote)}
		}
		return SyncVerdict{SyncIndeterminate, fmt.Sprintf("remote %s could not be queried: %v", remote, err)}
	}
	tips := map[string]struct{}{}
	for _, line := range strings.Split(advertised, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		tips[fields[0]] = struct{}{}
	}
	if len(tips) == 0 {
		return SyncVerdict{SyncFailed, fmt.Sprintf("remote %s advertises no refs", remote)}
	}
	if _, ok := tips[head]; ok {
		return SyncVerdict{SyncPassed, "head is an advertised remote tip"}
	}
	resolvable, unresolvable, err := resolvableCommits(path, tips)
	if err != nil {
		return SyncVerdict{SyncIndeterminate, fmt.Sprintf("advertised refs could not be resolved locally: %v", err)}
	}
	if len(resolvable) > 0 {
		args := append([]string{"rev-list", "--max-count=1", "HEAD", "--not"}, resolvable...)
		out, err := gitOut(path, args...)
		if err != nil {
			return SyncVerdict{SyncIndeterminate, fmt.Sprintf("containment could not be computed: %v", err)}
		}
		if strings.TrimSpace(out) == "" {
			return SyncVerdict{SyncPassed, "head is contained in an advertised remote ref"}
		}
	}
	if unresolvable > 0 {
		return SyncVerdict{SyncIndeterminate, fmt.Sprintf("%d advertised refs are absent from the local object store; containment is unanswerable without fetching", unresolvable)}
	}
	return SyncVerdict{SyncFailed, "no advertised remote ref contains the head"}
}

// resolvableCommits partitions advertised tips into those the local object
// store can resolve to commits and those it cannot, with one git process.
func resolvableCommits(path string, tips map[string]struct{}) ([]string, int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), remoteQueryTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, gittool.Path, "-C", path, "cat-file", "--batch-check", "--buffer")
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0")
	ordered := make([]string, 0, len(tips))
	var stdin strings.Builder
	for tip := range tips {
		ordered = append(ordered, tip)
		stdin.WriteString(tip + "^{commit}\n")
	}
	cmd.Stdin = strings.NewReader(stdin.String())
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, 0, fmt.Errorf("git cat-file: deadline exceeded")
	}
	if err != nil {
		return nil, 0, fmt.Errorf("git cat-file: %w", err)
	}
	lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	if len(lines) != len(ordered) {
		return nil, 0, fmt.Errorf("git cat-file answered %d of %d queries", len(lines), len(ordered))
	}
	resolvable := make([]string, 0, len(ordered))
	unresolvable := 0
	for i, line := range lines {
		if strings.Contains(line, " missing") || strings.Contains(line, "ambiguous") {
			unresolvable++
			continue
		}
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[1] == "commit" {
			resolvable = append(resolvable, ordered[i])
		}
		// A tip that resolves locally to a non-commit answered definitively:
		// it cannot contain the head, and it is not evidence the remote is
		// ahead, so it counts toward neither set.
	}
	return resolvable, unresolvable, nil
}

func gitOut(path string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), remoteQueryTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, gittool.Path, append([]string{"-C", path}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
		"GIT_OPTIONAL_LOCKS=0",
		"GIT_SSH_COMMAND=ssh -oBatchMode=yes",
	)
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return "", fmt.Errorf("git %s: deadline exceeded", args[0])
	}
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok && len(exitErr.Stderr) > 0 {
			return "", fmt.Errorf("git %s: %s", args[0], strings.TrimSpace(string(exitErr.Stderr)))
		}
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	return strings.TrimSpace(string(out)), nil
}
