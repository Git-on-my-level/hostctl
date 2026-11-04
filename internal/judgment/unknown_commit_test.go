package judgment

import (
	"context"
	"errors"
	"strings"
	"testing"

	"hostctl/internal/vcs/githubproof"
)

func TestUnknownCommitResolvesInsteadOfFreezing(t *testing.T) {
	head := strings.Repeat("a", 40)
	tip := strings.Repeat("b", 40)
	read := func(_ context.Context, _ string, args ...string) (string, error) {
		switch args[0] {
		case "ls-remote":
			return "ref: refs/heads/main\tHEAD\n" + tip + "\tHEAD", nil
		case "merge-base":
			return "", negativeAncestry(t)
		case "remote":
			return "git@github.com:owner/repo.git", nil
		default:
			return "", errors.New("unexpected " + args[0])
		}
	}
	e := Evidence{Head: head, Path: "/tree", StateDigest: strings.Repeat("0", 64), Status: "## HEAD (no branch)"}
	collectCompletionOpts(context.Background(), "/tree", "origin", &e, read, func(context.Context, string, string) ([]pullRequestProof, error) {
		return nil, githubproof.ErrUnknownCommit
	}, CompletionOptions{GitHubPulls: true})
	if e.Problem != "" {
		t.Fatalf("unknown commit froze evidence: %s", e.Problem)
	}
	if e.Completion == "concluded" {
		t.Fatal("unpublished commit was treated as delivered")
	}
	v, ok := HostVerdict(e)
	if !ok || v.Decision == "uncertain" {
		t.Fatalf("verdict ok=%v decision=%s reason=%s", ok, v.Decision, v.Reason)
	}
	if !strings.Contains(v.Reason, "unknown to the prescribed repository") && !strings.Contains(e.CompletionReason, "unknown to the prescribed repository") {
		t.Fatalf("reason did not record the negative proof: %+v", e)
	}
}
