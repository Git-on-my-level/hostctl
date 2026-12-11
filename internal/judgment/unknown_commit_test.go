package judgment

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/vcs/githubproof"
)

// unknownCommitGit is a prescribed GitHub remote whose live default tip does
// not contain HEAD, whose trees differ, and which advertises no exact branch:
// only the pull-request reader can still decide completion.
func unknownCommitGit(t *testing.T, head string) func(context.Context, string, ...string) (string, error) {
	tip := strings.Repeat("b", 40)
	return func(_ context.Context, _ string, args ...string) (string, error) {
		switch args[0] {
		case "ls-remote":
			return "ref: refs/heads/main\tHEAD\n" + tip + "\tHEAD\n" + tip + "\trefs/heads/main", nil
		case "merge-base":
			return "", negativeAncestry(t)
		case "rev-parse":
			if strings.HasPrefix(args[2], head) {
				return strings.Repeat("c", 40), nil
			}
			return strings.Repeat("d", 40), nil
		case "remote":
			return "git@github.com:owner/repo.git", nil
		default:
			return "", errors.New("unexpected " + args[0])
		}
	}
}

// fakeGH installs a gh that fails with the given stderr, so the whole chain
// from gh's output through the classifier, the shared reader and the run's
// pull cache is exercised, not a hand-built sentinel.
func fakeGH(t *testing.T, stderr string) (calls func() int) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	fixture := filepath.Join(dir, "stderr.txt")
	counter := filepath.Join(dir, "calls")
	if err := os.WriteFile(fixture, []byte(stderr), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GH_STDERR_FIXTURE", fixture)
	t.Setenv("GH_CALLS", counter)
	script := "#!/bin/sh\n/bin/echo x >> \"$GH_CALLS\"\n/bin/cat \"$GH_STDERR_FIXTURE\" >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return func() int {
		data, _ := os.ReadFile(counter)
		return strings.Count(string(data), "x")
	}
}

// A repository's definitive "no such commit" answer resolves completion to
// unresolved, so the salvage-age rule can apply; every failed read keeps the
// verdict uncertain. Neither shape may ever become concluded.
func TestUnknownCommitResolvesUnresolvedWhileFailedReadsStayUncertain(t *testing.T) {
	head := strings.Repeat("a", 40)
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	salvage := HostPolicy{SalvageUniqueAfter: 14 * 24 * time.Hour, SalvageConfigured: true, Now: now}
	old := now.Add(-30 * 24 * time.Hour).Format(time.RFC3339Nano)
	young := now.Add(-2 * 24 * time.Hour).Format(time.RFC3339Nano)
	for _, tc := range []struct {
		name     string
		stderr   string
		mtime    string
		decision string
		unknown  bool
	}{
		{name: "unknown commit past salvage age is salvaged", stderr: "gh: No commit found for SHA: " + head + " (HTTP 422)\n", mtime: old, decision: "reclaim", unknown: true},
		{name: "unknown commit before salvage age is retained", stderr: "gh: No commit found for SHA: " + head + " (HTTP 422)\n", mtime: young, decision: "retain", unknown: true},
		{name: "other 422 stays uncertain", stderr: "gh: Validation Failed (HTTP 422)\n", mtime: old, decision: "uncertain"},
		{name: "no commit for another sha stays uncertain", stderr: "gh: No commit found for SHA: " + strings.Repeat("e", 40) + " (HTTP 422)\n", mtime: old, decision: "uncertain"},
		{name: "404 stays uncertain", stderr: "gh: Not Found (HTTP 404)\n", mtime: old, decision: "uncertain"},
		{name: "403 rate limit stays uncertain", stderr: "gh: API rate limit exceeded (HTTP 403)\n", mtime: old, decision: "uncertain"},
		{name: "429 stays uncertain", stderr: "gh: secondary rate limit (HTTP 429)\n", mtime: old, decision: "uncertain"},
		{name: "401 stays uncertain", stderr: "gh: Bad credentials (HTTP 401)\n", mtime: old, decision: "uncertain"},
		{name: "503 stays uncertain", stderr: "gh: unavailable (HTTP 503)\n", mtime: old, decision: "uncertain"},
		{name: "transport failure stays uncertain", stderr: "error connecting to api.github.com\n", mtime: old, decision: "uncertain"},
		{name: "empty stderr stays uncertain", stderr: "", mtime: old, decision: "uncertain"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := fakeGH(t, tc.stderr)
			collector := NewCollector()
			read := unknownCommitGit(t, head)
			// Two candidates share one HEAD: the second answer comes from the
			// run's pull cache and must carry the same classification.
			for i := 0; i < 2; i++ {
				e := Evidence{Head: head, Path: "/tree", StateDigest: strings.Repeat("0", 64), Status: "## HEAD (no branch)", DirectoryMtime: tc.mtime, RemoteEvidence: []string{}}
				collectCompletionWith(context.Background(), "/tree", "origin", &e, read, collector.pullReader)
				if e.Completion == "concluded" || len(e.RemoteEvidence) != 0 {
					t.Fatalf("pull request read made undelivered HEAD look preserved: %+v", e)
				}
				if tc.unknown {
					if e.Problem != "" || e.Completion != "unresolved" || e.CompletionReason != UnknownCommitCompletionReason {
						t.Fatalf("negative proof not recorded as unresolved completion: %+v", e)
					}
				} else if !strings.HasPrefix(e.Problem, "prescribed remote pull request evidence unavailable: GitHub metadata read failed") || strings.Contains(e.Problem, "unknown") {
					t.Fatalf("failed read did not stay missing evidence: %+v", e)
				}
				v, ok := HostVerdictForPolicy(e, salvage)
				if !ok || v.Decision != tc.decision {
					t.Fatalf("verdict ok=%v decision=%s reason=%s", ok, v.Decision, v.Reason)
				}
				if tc.unknown && !strings.Contains(v.Reason, "unknown commit") {
					t.Fatalf("verdict does not record the repository's negative answer: %s", v.Reason)
				}
				if tc.decision == "uncertain" && !TransientVerdict(v) {
					t.Fatalf("failed read must remain a retried transient: %+v", v)
				}
			}
			if n := calls(); n != 1 {
				t.Fatalf("gh read %d times; the second candidate must reuse the run's cached answer", n)
			}
		})
	}
}

// Without the salvage rule the negative proof keeps the tree as retained
// unresolved work; it never reaches a concluded reclaim.
func TestUnknownCommitWithoutSalvageIsRetained(t *testing.T) {
	head := strings.Repeat("a", 40)
	e := Evidence{Head: head, Path: "/tree", StateDigest: strings.Repeat("0", 64), Status: "## HEAD (no branch)", RemoteEvidence: []string{}}
	collectCompletionOpts(context.Background(), "/tree", "origin", &e, unknownCommitGit(t, head), func(context.Context, string, string) ([]pullRequestProof, error) {
		return nil, githubproof.ErrUnknownCommit
	}, CompletionOptions{GitHubPulls: true})
	v, ok := HostVerdict(e)
	if !ok || v.Decision != "retain" || !strings.Contains(v.Reason, UnknownCommitCompletionReason) {
		t.Fatalf("verdict ok=%v decision=%s reason=%s", ok, v.Decision, v.Reason)
	}
}
