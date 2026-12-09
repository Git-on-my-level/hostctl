package judgment

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"hostctl/internal/vcs/githubproof"
)

// UnknownCommitCompletionReason records that the commits lookup did not find
// HEAD and a separate read of open requests, including fork heads, found none
// whose head equals or contains it. It is not the answer of a failed read.
const UnknownCommitCompletionReason = "prescribed repository answered that HEAD is an unknown commit (HTTP 422 no commit found); no open pull request head equals or contains HEAD"

// collectCompletion proves either default-branch delivery or exact live pushed
// preservation. Both still require local-content, idle, and activity gates.
// This metadata-only proof also runs in admission/apply; only the explicit
// writable judge fetches objects.
func collectCompletion(ctx context.Context, path string, e *Evidence) {
	collectCompletionWith(ctx, path, "origin", e, git, githubPullRequests)
}

func collectCompletionWith(ctx context.Context, path, remote string, e *Evidence, readGit func(context.Context, string, ...string) (string, error), readPulls func(context.Context, string, string) ([]pullRequestProof, error)) {
	collectCompletionOpts(ctx, path, remote, e, readGit, readPulls, CompletionOptions{PatchEquivalence: true, GitHubPulls: true})
}

func collectCompletionOpts(ctx context.Context, path, remote string, e *Evidence, readGit func(context.Context, string, ...string) (string, error), readPulls func(context.Context, string, string) ([]pullRequestProof, error), opts CompletionOptions) {
	e.Completion = "unresolved"
	e.CompletionReason = "HEAD is not in the live prescribed remote default branch and no supported concluded-work proof is available"
	advertised, err := readGit(ctx, path, "ls-remote", "--symref", "--quiet", remote, "refs/heads/*", "HEAD")
	if err != nil {
		e.Problem = "prescribed remote default branch evidence unavailable"
		return
	}
	var defaultRef, defaultHead string
	for _, line := range strings.Split(advertised, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 3 && fields[0] == "ref:" && fields[2] == "HEAD" && strings.HasPrefix(fields[1], "refs/heads/") {
			defaultRef = fields[1]
		}
		if len(fields) == 2 && fields[1] == "HEAD" && objectID(fields[0]) {
			defaultHead = fields[0]
		}
	}
	if defaultRef == "" || defaultHead == "" {
		e.Problem = "prescribed remote did not identify a live default branch"
		return
	}
	// An exact live pushed branch preserves this HEAD even when the default
	// branch has not incorporated it. Idle/claim and local-content gates remain.
	for _, line := range strings.Split(advertised, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == e.Head && strings.HasPrefix(fields[1], "refs/heads/") {
			e.Completion = "concluded"
			e.CompletionReason = "HEAD exactly equals a live prescribed remote branch"
			e.RemoteEvidence = append(e.RemoteEvidence, fmt.Sprintf("%s exact pushed branch %s preserves HEAD %s", remote, fields[1], e.Head))
			return
		}
	}
	// Resolving the live tip locally prevents a cached default branch from
	// satisfying completion after a remote movement or failed fetch.
	contained, err := ancestorWith(ctx, path, e.Head, defaultHead, readGit)
	if err != nil {
		e.Problem = "live prescribed remote default branch ancestry unavailable"
		return
	}
	if contained {
		e.Completion = "concluded"
		e.CompletionReason = "HEAD is contained in the live prescribed remote default branch"
		e.RemoteEvidence = append(e.RemoteEvidence, fmt.Sprintf("%s default branch %s %s contains %s", remote, defaultRef, defaultHead, e.Head))
		return
	}
	// History patch IDs do not prove delivery at the current tip: they ignore
	// whitespace, skip merge resolutions, and survive reverts. Conservatively
	// admit rewritten history only when the complete trees are byte-identical.
	if opts.PatchEquivalence {
		equivalent, citation, err := tipTreeEquivalent(ctx, path, remote, defaultRef, defaultHead, e.Head, readGit)
		if err != nil {
			e.Problem = "live default branch tip-tree evidence unavailable: " + err.Error()
			return
		}
		if equivalent {
			e.Completion = "concluded"
			e.CompletionReason = "HEAD tree is identical to the live prescribed remote default branch tip tree"
			e.RemoteEvidence = append(e.RemoteEvidence, citation)
			return
		}
	}
	remoteURL, err := readGit(ctx, path, "remote", "get-url", remote)
	if err != nil {
		e.Problem = "prescribed remote identity unavailable"
		return
	}
	repo, supported := githubRepository(remoteURL)
	if !supported || !opts.GitHubPulls {
		return
	}
	proofs, err := readPulls(ctx, repo, e.Head)
	if githubproof.UnknownCommit(err) {
		// The commits lookup can 422 for a fork head the base repository does
		// not hold, including just after a fork push, and that answer is not
		// stable. Do not record unresolved completion until open requests,
		// fork heads included, have been examined. A failed examination stays
		// missing evidence, so salvage cannot proceed.
		number, absent, examErr := githubproof.ExamineOpenRequests(ctx, repo, e.Head, func(headSHA string) (bool, error) {
			return ancestorWith(ctx, path, e.Head, headSHA, readGit)
		})
		if examErr != nil || (!absent && number == 0) {
			reason := "open pull request evidence unavailable"
			if examErr != nil {
				reason = examErr.Error()
			}
			e.Problem = "prescribed remote pull request evidence unavailable: " + reason
			return
		}
		if number > 0 {
			e.Completion = "open"
			e.CompletionReason = fmt.Sprintf("prescribed remote pull request %s#%d is open at HEAD", repo, number)
			return
		}
		e.CompletionReason = UnknownCommitCompletionReason
		return
	}
	if err != nil {
		e.Problem = "prescribed remote pull request evidence unavailable: " + err.Error()
		return
	}
	// An open exact-head task vetoes completion even if a historical merged
	// pull request happens to share its head.
	for _, p := range proofs {
		if p.State != "open" {
			continue
		}
		matches := p.HeadSHA == e.Head
		if !matches {
			matches, err = ancestorWith(ctx, path, e.Head, p.HeadSHA, readGit)
			if err != nil {
				e.Problem = "open pull request head ancestry unavailable"
				return
			}
		}
		if matches {
			e.Completion = "open"
			e.CompletionReason = fmt.Sprintf("prescribed remote pull request %s#%d is open at HEAD", repo, p.Number)
			return
		}
	}
	for _, p := range proofs {
		if p.State != "closed" || p.MergedAt == "" || !objectID(p.MergeSHA) || p.HeadSHA != e.Head {
			continue
		}
		if _, err := time.Parse(time.RFC3339, p.MergedAt); err != nil {
			continue
		}
		// A squash/rebase merge preserves the change, but not the original commits.
		// Require a head that preserves the candidate to remain advertised separately.
		ref := fmt.Sprintf("refs/pull/%d/head", p.Number)
		advertised, err := readGit(ctx, path, "ls-remote", "--quiet", remote, ref)
		if err != nil {
			e.Problem = "merged pull request head advertisement unavailable"
			return
		}
		fields := strings.Fields(advertised)
		if len(fields) != 2 || fields[0] != p.HeadSHA || fields[1] != ref {
			continue
		}
		e.Completion = "concluded"
		e.CompletionReason = "exact HEAD is permanently preserved by a merged GitHub pull request"
		e.RemoteEvidence = append(e.RemoteEvidence, fmt.Sprintf("%s merged pull request %s#%d exact head %s advertised via %s equals candidate HEAD %s; merged_at %s", remote, repo, p.Number, p.HeadSHA, ref, e.Head, p.MergedAt))
		return
	}
	e.CompletionReason = "no merged pull request with exact recorded and advertised HEAD"
}

// tipTreeEquivalent deliberately requires whole-tree equality rather than
// inferring patch inclusion. Extra tip edits may retain a delivered tree; a
// revert, whitespace difference, or unique merge resolution cannot pass.
func tipTreeEquivalent(ctx context.Context, path, remote, defaultRef, defaultHead, head string, readGit func(context.Context, string, ...string) (string, error)) (bool, string, error) {
	if !objectID(defaultHead) || !objectID(head) {
		return false, "", errors.New("invalid Git object identity")
	}
	local, err := readGit(ctx, path, "rev-parse", "--verify", head+"^{tree}")
	if err != nil {
		return false, "", err
	}
	tip, err := readGit(ctx, path, "rev-parse", "--verify", defaultHead+"^{tree}")
	if err != nil {
		return false, "", err
	}
	if !objectID(local) || !objectID(tip) {
		return false, "", errors.New("invalid Git tree identity")
	}
	if local != tip {
		return false, "", nil
	}
	return true, fmt.Sprintf("%s tip-tree equality: HEAD %s and live %s %s have identical tree %s", remote, head, defaultRef, defaultHead, tip), nil
}

func ancestorWith(ctx context.Context, path, head, tip string, readGit func(context.Context, string, ...string) (string, error)) (bool, error) {
	if !objectID(head) || !objectID(tip) {
		return false, errors.New("invalid Git object identity")
	}
	_, err := readGit(ctx, path, "merge-base", "--is-ancestor", head, tip)
	if err == nil {
		return true, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, nil
	}
	return false, err
}

func objectID(value string) bool {
	if len(value) != 40 && len(value) != 64 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

var remoteName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// Keep the judgment reader's existing interfaces over the shared metadata reader.
type pullRequestProof = githubproof.PullRequest

func githubRepository(remote string) (string, bool) { return githubproof.Repository(remote) }
func githubPullRequests(ctx context.Context, repo, head string) ([]pullRequestProof, error) {
	return githubproof.PullRequests(ctx, repo, head)
}
func githubMetadataReadError(stderr []byte, err error, head string) error {
	return githubproof.MetadataReadError(stderr, err, head)
}
