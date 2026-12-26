// vcs_synced is the second half of "remotely recoverable" (design §5.3):
// vcs_clean proves nothing uncommitted would be lost; this gate proves
// everything committed here exists somewhere that survives the deletion.
package vcs

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strings"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/boundedexec"
	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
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

// HeadCommitContext resolves the commit HEAD points at, under the caller's
// bound. Read-only; detached and attached heads answer identically.
func HeadCommitContext(ctx context.Context, path string) (string, error) {
	return gitOutContext(ctx, path, "rev-parse", "--verify", "HEAD^{commit}")
}

// Synced reports whether the worktree's head is contained in a ref the named
// remote serves now. Verification is live: the remote's advertised refs are
// queried, and a ref passes only when, resolved in the local object store, it
// is equal to or a descendant of the local head. A remote-tracking ref is a
// cached prior answer and never consulted. If no advertised ref contains the
// head and at least one advertised ref cannot be resolved locally, the
// question is unanswerable without fetching — and a gate that mutates the
// repository it is judging is not a read — so the verdict is indeterminate.
func Synced(path, remote string) SyncVerdict {
	return SyncedContext(context.Background(), path, remote)
}

// SyncedContext carries the class or invocation deadline through every local
// and remote Git query. Each query retains its own authority bound as well.
func SyncedContext(ctx context.Context, path, remote string) SyncVerdict {
	if strings.TrimSpace(remote) == "" {
		return SyncVerdict{SyncIndeterminate, "no remote was named"}
	}
	detached := false
	if _, err := gitOutContext(ctx, path, "symbolic-ref", "-q", "HEAD"); err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return SyncVerdict{SyncIndeterminate, "the symbolic-ref probe did not complete before the deadline"}
		}
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			return SyncVerdict{SyncIndeterminate, "the symbolic-ref probe failed: " + err.Error()}
		}
		// A detached head is still a commit whose remote preservation containment
		// can prove: review worktrees sit at exactly such commits. Only a head
		// that no advertised ref contains is unrecoverable.
		detached = true
	}
	head, err := gitOutContext(ctx, path, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return SyncVerdict{SyncIndeterminate, "the head probe did not complete before the deadline"}
		}
		return SyncVerdict{SyncFailed, "head does not resolve to a commit"}
	}
	advertised, err := gitOutContext(ctx, path, "ls-remote", "--quiet", remote)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return SyncVerdict{SyncIndeterminate, fmt.Sprintf("remote %s did not answer before the deadline", remote)}
		}
		return SyncVerdict{SyncIndeterminate, fmt.Sprintf("remote %s could not be queried: %v", remote, err)}
	}
	tips := map[string]struct{}{}
	for _, line := range strings.Split(advertised, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || !isHexOID(fields[0]) {
			continue
		}
		tips[fields[0]] = struct{}{}
	}
	if len(tips) == 0 {
		return SyncVerdict{SyncFailed, fmt.Sprintf("remote %s advertises no refs", remote)}
	}
	if _, ok := tips[head]; ok {
		if detached {
			return SyncVerdict{SyncPassed, "detached head is an advertised remote tip"}
		}
		return SyncVerdict{SyncPassed, "head is an advertised remote tip"}
	}
	resolvable, unresolvable, err := resolvableCommitsContext(ctx, path, tips)
	if err != nil {
		return SyncVerdict{SyncIndeterminate, fmt.Sprintf("advertised refs could not be resolved locally: %v", err)}
	}
	if len(resolvable) > 0 {
		out, err := revListUncontained(ctx, path, true, resolvable)
		if err != nil {
			return SyncVerdict{SyncIndeterminate, fmt.Sprintf("containment could not be computed: %v", err)}
		}
		if strings.TrimSpace(out) == "" {
			if detached {
				return SyncVerdict{SyncPassed, "detached head is contained in an advertised remote ref"}
			}
			return SyncVerdict{SyncPassed, "head is contained in an advertised remote ref"}
		}
	}
	if unresolvable > 0 {
		return SyncVerdict{SyncIndeterminate, fmt.Sprintf("%d advertised refs are absent from the local object store; containment is unanswerable without fetching", unresolvable)}
	}
	if detached {
		return SyncVerdict{SyncFailed, "detached head is not present in any advertised remote ref"}
	}
	return SyncVerdict{SyncFailed, "no advertised remote ref contains the head"}
}

func resolvableCommitsContext(ctx context.Context, path string, tips map[string]struct{}) ([]string, int, error) {
	if len(tips) == 0 {
		return nil, 0, nil
	}
	ordered := make([]string, 0, len(tips))
	for tip := range tips {
		ordered = append(ordered, tip)
	}
	sort.Strings(ordered)
	queries := strings.Builder{}
	for _, tip := range ordered {
		queries.WriteString(tip + "^{commit}\n")
	}
	// The query set is derived from one bounded ls-remote response, and the
	// shared runner bounds both its input-driven execution and output.
	out, err := boundedexec.RunWithInput(ctx, "", gittool.ReadEnv(), remoteQueryTimeout, boundedexec.MaxOutput, strings.NewReader(queries.String()), gittool.Path, gittool.ReadArgs("-C", path, "cat-file", "--batch-check", "--buffer")...)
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

func isHexOID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

// revListUncontained feeds exclusion commits on stdin so repositories with
// thousands of advertised refs never hit OS ARG_MAX (E2BIG).
func revListUncontained(ctx context.Context, path string, maxOne bool, exclude []string) (string, error) {
	var input strings.Builder
	input.WriteString("HEAD\n")
	for _, oid := range exclude {
		input.WriteByte('^')
		input.WriteString(oid)
		input.WriteByte('\n')
	}
	args := []string{"-C", path, "rev-list"}
	if maxOne {
		args = append(args, "--max-count=1")
	}
	args = append(args, "--stdin")
	out, err := boundedexec.RunWithInput(ctx, "", gittool.ReadEnv(), remoteQueryTimeout, boundedexec.MaxOutput, strings.NewReader(input.String()), gittool.Path, gittool.ReadArgs(args...)...)
	if err != nil {
		detail := strings.TrimSpace(string(out))
		if detail == "" {
			return "", fmt.Errorf("git rev-list: %w", err)
		}
		return "", fmt.Errorf("git rev-list: %s: %w", detail, err)
	}
	return strings.TrimSpace(string(out)), nil
}

func gitOutContext(ctx context.Context, path string, args ...string) (string, error) {
	out, err := boundedexec.Run(ctx, "", append(gittool.ReadEnv(), "GIT_SSH_COMMAND=ssh -oBatchMode=yes"), remoteQueryTimeout, gittool.Path, gittool.ReadArgs(append([]string{"-C", path}, args...)...)...)
	if err != nil {
		detail := strings.TrimSpace(string(out))
		if detail == "" {
			return "", fmt.Errorf("git %s: %w", args[0], err)
		}
		return "", fmt.Errorf("git %s: %s: %w", args[0], detail, err)
	}
	return strings.TrimSpace(string(out)), nil
}
