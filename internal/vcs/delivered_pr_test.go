package vcs

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Git-on-my-level/hostctl/internal/vcs/githubproof"
)

func TestExactMergedPRRemovalAndRefusal(t *testing.T) {
	for _, kind := range []string{"merged", "reverted-main", "head-mismatch", "closed-unmerged", "gh-failure", "missing-pull-ref"} {
		t.Run(kind, func(t *testing.T) {
			root, _, main, run := salvageRemoteFixture(t)
			tree := filepath.Join(root, "review")
			run(main, "worktree", "add", "-q", "--detach", tree, "main")
			if err := os.WriteFile(filepath.Join(tree, "unique.go"), []byte("unique committed work"), 0600); err != nil {
				t.Fatal(err)
			}
			run(tree, "add", "unique.go")
			run(tree, "commit", "-qm", "PR head")
			head, err := HeadCommitContext(t.Context(), tree)
			if err != nil {
				t.Fatal(err)
			}
			if kind != "missing-pull-ref" {
				run(tree, "push", "-q", "origin", "HEAD:refs/pull/42/head")
			}
			if kind == "reverted-main" {
				run(main, "merge", "--squash", head)
				run(main, "commit", "-qm", "squash")
				run(main, "revert", "--no-edit", "HEAD")
				run(main, "push", "-q", "origin", "main")
			}
			if verdict := deliveredGitContext(t.Context(), tree, "origin"); verdict.Status != SyncFailed {
				t.Fatalf("fixture unexpectedly has older delivery proof: %+v", verdict)
			}
			pr := githubproof.PullRequest{Number: 42, State: "closed", HeadSHA: head, MergeSHA: strings.Repeat("b", 40), MergedAt: "2026-09-01T00:00:00Z"}
			if kind == "head-mismatch" {
				pr.HeadSHA = strings.Repeat("a", 40)
			}
			if kind == "closed-unmerged" {
				pr.MergedAt = ""
			}
			metadata, err := json.Marshal([]githubproof.PullRequest{pr})
			if err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(root, "metadata.json")
			if err := os.WriteFile(file, metadata, 0600); err != nil {
				t.Fatal(err)
			}
			bin := filepath.Join(root, "bin")
			if err := os.Mkdir(bin, 0700); err != nil {
				t.Fatal(err)
			}
			script := "#!/bin/sh\n/bin/cat \"$GH_FIXTURE_OUTPUT\"\n"
			if kind == "gh-failure" {
				script = "#!/bin/sh\nexit 1\n"
			}
			if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin)
			t.Setenv("GH_FIXTURE_OUTPUT", file)
			read := func(ctx context.Context, path string, args ...string) (string, error) {
				if args[0] == "remote" {
					return "git@github.com:owner/repo.git", nil
				}
				return gitOutContext(ctx, path, args...)
			}
			// Only remote identity is substituted; graph, PR-ref advertisement, status,
			// pin publication and native removal all use real Git against the fixture.
			result, err := removeLinkedDeliveredWithProof(t.Context(), tree, SalvageOptions{Remote: "origin"}, func(ctx context.Context, path, remote string) deliveryEvidence {
				return deliveryContextWith(ctx, path, remote, read)
			})
			want := kind == "merged" || kind == "reverted-main"
			if want {
				if err != nil || !result.Removed {
					t.Fatalf("exact merged head not removed: %+v %v", result, err)
				}
				if _, err := os.Stat(tree); !os.IsNotExist(err) {
					t.Fatal("delivered tree remains")
				}
				run(main, "gc", "--prune=now")
				log, err := gitOutContext(t.Context(), main, "reflog", "show", "--format=%gs", result.Pin)
				if err != nil || !strings.Contains(log, "owner/repo#42") || !strings.Contains(log, head) {
					t.Fatalf("pin lacks recovery PR metadata: %s %v", log, err)
				}
				got, err := gitOutContext(t.Context(), main, "rev-parse", "--verify", result.Pin)
				if err != nil || got != head {
					t.Fatal("pin did not preserve HEAD")
				}
			} else {
				if err == nil || result.Removed {
					t.Fatalf("%s admitted: %+v %v", kind, result, err)
				}
				data, err := os.ReadFile(filepath.Join(tree, "unique.go"))
				if err != nil || string(data) != "unique committed work" {
					t.Fatalf("refusal lost source: %q %v", data, err)
				}
			}
		})
	}
}

func TestRetryPreservesPriorPinAndRecordsMergedPRIdentity(t *testing.T) {
	root, _, main, run := salvageRemoteFixture(t)
	tree := filepath.Join(root, "review")
	run(main, "worktree", "add", "-q", "--detach", tree, "main")
	head, err := HeadCommitContext(t.Context(), tree)
	if err != nil {
		t.Fatal(err)
	}
	first, err := removeDelivered(t.Context(), tree, SalvageOptions{pinMessage: "prior delivered attempt", FinalContentActivity: func(context.Context, string) error { return errors.New("late activity: keep") }}, nil, "")
	if err == nil || first == "" {
		t.Fatal("fixture needs an existing verified pin and a retained tree")
	}
	result, err := removeLinkedDeliveredWithProof(t.Context(), tree, SalvageOptions{Remote: "origin"}, func(context.Context, string, string) deliveryEvidence {
		return deliveryEvidence{SyncVerdict: SyncVerdict{SyncPassed, "exact merged PR"}, repo: "owner/repo", number: 42, head: head}
	})
	if err != nil || !result.Removed || result.Pin == first {
		t.Fatalf("retry failed to publish separate verified PR recovery metadata: %+v %v", result, err)
	}
	prior, err := gitOutContext(t.Context(), main, "rev-parse", "--verify", first)
	if err != nil || prior != head {
		t.Fatal("retry overwrote or discarded its earlier recovery pin")
	}
	log, err := gitOutContext(t.Context(), main, "reflog", "show", "-1", "--format=%gs", result.Pin)
	if err != nil || !strings.Contains(log, "owner/repo#42") || !strings.Contains(log, head) {
		t.Fatalf("retry pin has stale recovery metadata: %s %v", log, err)
	}
}

// The apply-time delivery gate reads the same pull-request metadata. The
// repository's "no such commit" answer must resolve to not delivered, so the
// judged salvage path can run, and must never admit delivered removal. Every
// other failed read stays indeterminate.
func TestUnknownCommitIsNotDeliveredAndFailedReadsStayIndeterminate(t *testing.T) {
	for _, tc := range []struct {
		name   string
		stderr func(head string) string
		want   SyncStatus
	}{
		{"unknown commit", func(head string) string { return "gh: No commit found for SHA: " + head + " (HTTP 422)\n" }, SyncFailed},
		{"other 422", func(string) string { return "gh: Validation Failed (HTTP 422)\n" }, SyncIndeterminate},
		{"rate limit", func(string) string { return "gh: API rate limit exceeded (HTTP 403)\n" }, SyncIndeterminate},
		{"server error", func(string) string { return "gh: server error (HTTP 500)\n" }, SyncIndeterminate},
		{"transport", func(string) string { return "error connecting to api.github.com\n" }, SyncIndeterminate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, _, main, run := salvageRemoteFixture(t)
			tree := filepath.Join(root, "review")
			run(main, "worktree", "add", "-q", "--detach", tree, "main")
			if err := os.WriteFile(filepath.Join(tree, "unique.go"), []byte("unpushed work"), 0600); err != nil {
				t.Fatal(err)
			}
			run(tree, "add", "unique.go")
			run(tree, "commit", "-qm", "never pushed")
			head, err := HeadCommitContext(t.Context(), tree)
			if err != nil {
				t.Fatal(err)
			}
			bin := filepath.Join(root, "bin")
			if err := os.Mkdir(bin, 0700); err != nil {
				t.Fatal(err)
			}
			stderr := filepath.Join(root, "stderr.txt")
			if err := os.WriteFile(stderr, []byte(tc.stderr(head)), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\n/bin/cat \"$GH_STDERR_FIXTURE\" >&2\nexit 1\n"), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin)
			t.Setenv("GH_STDERR_FIXTURE", stderr)
			read := func(ctx context.Context, path string, args ...string) (string, error) {
				if args[0] == "remote" {
					return "git@github.com:owner/repo.git", nil
				}
				return gitOutContext(ctx, path, args...)
			}
			proof := func(ctx context.Context, path, remote string) deliveryEvidence {
				return deliveryContextWith(ctx, path, remote, read)
			}
			if got := proof(t.Context(), tree, "origin"); got.Status != tc.want || got.number != 0 {
				t.Fatalf("delivery = %+v, want %s", got, tc.want)
			}
			result, err := removeLinkedDeliveredWithProof(t.Context(), tree, SalvageOptions{Remote: "origin"}, proof)
			if err == nil || result.Removed {
				t.Fatalf("undelivered tree admitted to delivered removal: %+v %v", result, err)
			}
			if data, err := os.ReadFile(filepath.Join(tree, "unique.go")); err != nil || string(data) != "unpushed work" {
				t.Fatalf("refusal lost source: %q %v", data, err)
			}
		})
	}
}
