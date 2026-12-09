package judgment

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hostctl/internal/vcs/githubproof"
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

// fakeGH installs a gh that answers the commits lookup with stderr and, when
// that lookup is the unknown-commit 422, answers the open-request reads from
// the supplied bodies. openFail makes the open-request list a failed read.
func fakeGH(t *testing.T, stderr, openBody, commitsBody string, openFail bool) (calls func() int) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	stderrPath := filepath.Join(dir, "stderr.txt")
	openPath := filepath.Join(dir, "open.json")
	commitsPath := filepath.Join(dir, "commits.json")
	counter := filepath.Join(dir, "calls")
	if openBody == "" {
		openBody = "[]"
	}
	if commitsBody == "" {
		commitsBody = "[]"
	}
	if err := os.WriteFile(stderrPath, []byte(stderr), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(openPath, []byte(openBody), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(commitsPath, []byte(commitsBody), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GH_STDERR_FIXTURE", stderrPath)
	t.Setenv("GH_OPEN_FIXTURE", openPath)
	t.Setenv("GH_COMMITS_FIXTURE", commitsPath)
	if openFail {
		t.Setenv("GH_OPEN_FAIL", "1")
	} else {
		t.Setenv("GH_OPEN_FAIL", "0")
	}
	t.Setenv("GH_CALLS", counter)
	script := `#!/bin/sh
/bin/echo x >> "$GH_CALLS"
endpoint=
for arg in "$@"; do
  case "$arg" in
    repos/*) endpoint="$arg" ;;
  esac
done
# Shell-builtin matching: the fixture PATH holds only gh, and grep's
# location differs between hosts.
match() { case "$endpoint" in $1) return 0 ;; esac; return 1; }
if match '*/pulls/*/commits*'; then
  /bin/cat "$GH_COMMITS_FIXTURE"
  exit 0
fi
if match '*/commits/*'; then
  /bin/cat "$GH_STDERR_FIXTURE" >&2
  exit 1
fi
if match '*state=open*'; then
  if [ "$GH_OPEN_FAIL" = 1 ]; then
    /bin/echo 'gh: unavailable (HTTP 503)' >&2
    exit 1
  fi
  /bin/cat "$GH_OPEN_FIXTURE"
  exit 0
fi
/bin/cat "$GH_STDERR_FIXTURE" >&2
exit 1
`
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return func() int {
		data, _ := os.ReadFile(counter)
		return strings.Count(string(data), "x")
	}
}

// A repository's "no such commit" answer resolves completion to unresolved only
// after open requests, including fork heads, have been examined and none
// equals or contains HEAD. That is what lets the salvage-age rule apply. An
// open fork head, or any failed open-request read, keeps the tree out of
// salvage. Every other failed read stays uncertain. Nothing here may become
// concluded.
func TestUnknownCommitResolvesUnresolvedWhileFailedReadsStayUncertain(t *testing.T) {
	head := strings.Repeat("a", 40)
	forkHead := strings.Repeat("f", 40)
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	salvage := HostPolicy{SalvageUniqueAfter: 14 * 24 * time.Hour, SalvageConfigured: true, Now: now}
	old := now.Add(-30 * 24 * time.Hour).Format(time.RFC3339Nano)
	young := now.Add(-2 * 24 * time.Hour).Format(time.RFC3339Nano)
	unknown := "gh: No commit found for SHA: " + head + " (HTTP 422)\n"
	openAtHead := `[{"number":7,"state":"open","head_sha":"` + head + `"}]`
	openFork := `[{"number":9,"state":"open","head_sha":"` + forkHead + `"}]`
	for _, tc := range []struct {
		name      string
		stderr    string
		open      string
		commits   string
		openFail  bool
		ancestry  string
		mtime     string
		decision  string
		unknown   bool
		openHead  bool
		wantCalls int
	}{
		{name: "unknown commit past salvage age is salvaged", stderr: unknown, mtime: old, decision: "reclaim", unknown: true, wantCalls: 2},
		{name: "unknown commit before salvage age is retained", stderr: unknown, mtime: young, decision: "retain", unknown: true, wantCalls: 2},
		{name: "open fork head vetoes salvage", stderr: unknown, open: openAtHead, mtime: old, decision: "retain", openHead: true, wantCalls: 2},
		{name: "fork head that contains HEAD vetoes salvage", stderr: unknown, open: openFork, commits: `["` + head + `"]`, ancestry: "error", mtime: old, decision: "retain", openHead: true, wantCalls: 3},
		{name: "unrelated fork head does not veto", stderr: unknown, open: openFork, ancestry: "error", mtime: old, decision: "reclaim", unknown: true, wantCalls: 3},
		{name: "failed open-request read stays uncertain", stderr: unknown, openFail: true, mtime: old, decision: "uncertain", wantCalls: 2},
		{name: "other 422 stays uncertain", stderr: "gh: Validation Failed (HTTP 422)\n", mtime: old, decision: "uncertain", wantCalls: 1},
		{name: "no commit for another sha stays uncertain", stderr: "gh: No commit found for SHA: " + strings.Repeat("e", 40) + " (HTTP 422)\n", mtime: old, decision: "uncertain", wantCalls: 1},
		{name: "404 stays uncertain", stderr: "gh: Not Found (HTTP 404)\n", mtime: old, decision: "uncertain", wantCalls: 1},
		{name: "403 rate limit stays uncertain", stderr: "gh: API rate limit exceeded (HTTP 403)\n", mtime: old, decision: "uncertain", wantCalls: 1},
		{name: "429 stays uncertain", stderr: "gh: secondary rate limit (HTTP 429)\n", mtime: old, decision: "uncertain", wantCalls: 1},
		{name: "401 stays uncertain", stderr: "gh: Bad credentials (HTTP 401)\n", mtime: old, decision: "uncertain", wantCalls: 1},
		{name: "503 stays uncertain", stderr: "gh: unavailable (HTTP 503)\n", mtime: old, decision: "uncertain", wantCalls: 1},
		{name: "transport failure stays uncertain", stderr: "error connecting to api.github.com\n", mtime: old, decision: "uncertain", wantCalls: 1},
		{name: "empty stderr stays uncertain", stderr: "", mtime: old, decision: "uncertain", wantCalls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := fakeGH(t, tc.stderr, tc.open, tc.commits, tc.openFail)
			collector := NewCollector()
			ctx := githubproof.WithRequestCache(context.Background(), collector.requests)
			read := unknownCommitGit(t, head)
			if tc.ancestry == "error" {
				base := read
				read = func(ctx context.Context, path string, args ...string) (string, error) {
					if args[0] == "merge-base" && args[len(args)-1] == forkHead {
						return "", errors.New("object missing")
					}
					return base(ctx, path, args...)
				}
			}
			// Two candidates share one HEAD: the second answer comes from the
			// run's pull cache and must carry the same classification.
			for i := 0; i < 2; i++ {
				e := Evidence{Head: head, Path: "/tree", StateDigest: strings.Repeat("0", 64), Status: "## HEAD (no branch)", DirectoryMtime: tc.mtime, RemoteEvidence: []string{}}
				collectCompletionWith(ctx, "/tree", "origin", &e, read, collector.pullReader)
				if e.Completion == "concluded" || len(e.RemoteEvidence) != 0 {
					t.Fatalf("pull request read made undelivered HEAD look preserved: %+v", e)
				}
				switch {
				case tc.unknown:
					if e.Problem != "" || e.Completion != "unresolved" || e.CompletionReason != UnknownCommitCompletionReason {
						t.Fatalf("negative proof not recorded as unresolved completion: %+v", e)
					}
				case tc.openHead:
					if e.Problem != "" || e.Completion != "open" || !strings.Contains(e.CompletionReason, "is open at HEAD") {
						t.Fatalf("open fork head did not veto completion: %+v", e)
					}
				default:
					if !strings.HasPrefix(e.Problem, "prescribed remote pull request evidence unavailable: GitHub metadata read failed") || strings.Contains(e.Problem, "unknown") {
						t.Fatalf("failed read did not stay missing evidence: %+v", e)
					}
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
				if tc.openHead && TransientVerdict(v) {
					t.Fatalf("open fork head became a retried failure: %+v", v)
				}
			}
			if n := calls(); n != tc.wantCalls {
				t.Fatalf("gh read %d times, want %d; the second candidate must reuse the run's cached answer", n, tc.wantCalls)
			}
		})
	}
}

// Without the salvage rule the negative proof keeps the tree as retained
// unresolved work; it never reaches a concluded reclaim.
func TestUnknownCommitWithoutSalvageIsRetained(t *testing.T) {
	head := strings.Repeat("a", 40)
	fakeGH(t, "gh: No commit found for SHA: "+head+" (HTTP 422)\n", "[]", "[]", false)
	e := Evidence{Head: head, Path: "/tree", StateDigest: strings.Repeat("0", 64), Status: "## HEAD (no branch)", RemoteEvidence: []string{}}
	ctx := githubproof.WithRequestCache(context.Background(), githubproof.NewRequestCache())
	collectCompletionWith(ctx, "/tree", "origin", &e, unknownCommitGit(t, head), NewCollector().pullReader)
	v, ok := HostVerdict(e)
	if !ok || v.Decision != "retain" || !strings.Contains(v.Reason, UnknownCommitCompletionReason) {
		t.Fatalf("verdict ok=%v decision=%s reason=%s", ok, v.Decision, v.Reason)
	}
}
