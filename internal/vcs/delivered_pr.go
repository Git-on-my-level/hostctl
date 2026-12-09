package vcs

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"hostctl/internal/vcs/githubproof"
)

type deliveryEvidence struct {
	SyncVerdict
	repo   string
	number int
	head   string
}

func (p deliveryEvidence) pinMessage() string {
	if p.number > 0 {
		return fmt.Sprintf("hostctl reclaim: initial HEAD %s preserved by merged GitHub PR %s#%d refs/pull/%d/head", p.head, p.repo, p.number, p.number)
	}
	return "hostctl reclaim: " + p.Reason
}

// DeliveredContext proves either native Git preservation or an exact recorded
// merged GitHub head independently of later changes to the default tip.
func DeliveredContext(ctx context.Context, path, remote string) SyncVerdict {
	return deliveryContext(ctx, path, remote).SyncVerdict
}

func deliveryContext(ctx context.Context, path, remote string) deliveryEvidence {
	return deliveryContextWith(ctx, path, remote, gitOutContext)
}

func deliveryContextWith(ctx context.Context, path, remote string, readGit func(context.Context, string, ...string) (string, error)) deliveryEvidence {
	verdict := deliveredGitContext(ctx, path, remote)
	if verdict.Status != SyncFailed {
		return deliveryEvidence{SyncVerdict: verdict}
	}
	head, err := HeadCommitContext(ctx, path)
	if err != nil {
		return deliveryEvidence{SyncVerdict: SyncVerdict{SyncIndeterminate, "HEAD unavailable"}}
	}
	identity, err := readGit(ctx, path, "remote", "get-url", remote)
	if err != nil {
		return deliveryEvidence{SyncVerdict: SyncVerdict{SyncIndeterminate, "prescribed remote identity unavailable"}}
	}
	repo, supported := githubproof.Repository(identity)
	if !supported {
		return deliveryEvidence{SyncVerdict: verdict}
	}
	proofs, err := githubproof.PullRequests(ctx, repo, head)
	if githubproof.UnknownCommit(err) {
		// A 422 from the commits lookup is not proof that no open request
		// preserves HEAD. Fork heads are invisible to that lookup until the
		// base repository holds them. Examine open requests before treating
		// the tree as not delivered; an unfinished examination stays
		// indeterminate so salvage cannot proceed.
		number, absent, examErr := githubproof.ExamineOpenRequests(ctx, repo, head, func(headSHA string) (bool, error) {
			_, ancErr := readGit(ctx, path, "merge-base", "--is-ancestor", head, headSHA)
			if ancErr == nil {
				return true, nil
			}
			var exit *exec.ExitError
			if errors.As(ancErr, &exit) && exit.ExitCode() == 1 {
				return false, nil
			}
			return false, ancErr
		})
		if examErr != nil || (!absent && number == 0) {
			reason := "open pull request evidence unavailable"
			if examErr != nil {
				reason = examErr.Error()
			}
			return deliveryEvidence{SyncVerdict: SyncVerdict{SyncIndeterminate, "merged GitHub proof unavailable: " + reason}}
		}
		if number > 0 {
			return deliveryEvidence{SyncVerdict: SyncVerdict{SyncFailed, "open GitHub task keeps this tree"}}
		}
		return deliveryEvidence{SyncVerdict: SyncVerdict{SyncFailed, "prescribed repository answered that HEAD is an unknown commit; no open pull request head equals or contains it"}}
	}
	if err != nil {
		return deliveryEvidence{SyncVerdict: SyncVerdict{SyncIndeterminate, "merged GitHub proof unavailable: " + err.Error()}}
	}
	// Retain the existing open-task veto, including an open descendant head.
	for _, p := range proofs {
		if p.State != "open" {
			continue
		}
		matches := p.HeadSHA == head
		if !matches {
			_, err := readGit(ctx, path, "merge-base", "--is-ancestor", head, p.HeadSHA)
			var exit *exec.ExitError
			if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1) {
				return deliveryEvidence{SyncVerdict: SyncVerdict{SyncIndeterminate, "open PR ancestry unavailable"}}
			}
			matches = err == nil
		}
		if matches {
			return deliveryEvidence{SyncVerdict: SyncVerdict{SyncFailed, "open GitHub task keeps this tree"}}
		}
	}
	for _, p := range proofs {
		if p.State != "closed" || p.MergedAt == "" || p.HeadSHA != head {
			continue
		}
		if _, err := time.Parse(time.RFC3339, p.MergedAt); err != nil {
			continue
		}
		ref := fmt.Sprintf("refs/pull/%d/head", p.Number)
		advertised, err := readGit(ctx, path, "ls-remote", "--quiet", remote, ref)
		if err != nil {
			return deliveryEvidence{SyncVerdict: SyncVerdict{SyncIndeterminate, "merged PR head advertisement unavailable"}}
		}
		fields := strings.Fields(advertised)
		if len(fields) != 2 || fields[0] != head || fields[1] != ref {
			continue
		}
		return deliveryEvidence{SyncVerdict: SyncVerdict{SyncPassed, fmt.Sprintf("exact HEAD preserved by merged GitHub PR %s#%d", repo, p.Number)}, repo: repo, number: p.Number, head: head}
	}
	return deliveryEvidence{SyncVerdict: SyncVerdict{SyncFailed, "no merged GitHub PR with exact recorded and advertised HEAD"}}
}
