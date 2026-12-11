package judgment

import (
	"context"
	"errors"
	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func completionFixture(t *testing.T) (string, string, func(string, ...string) string) {
	t.Helper()
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	remote := filepath.Join(root, "remote.git")
	run := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command(gittool.Path, append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run(root, "init", "-q", "-b", "main", repo)
	run(root, "init", "--bare", "-q", "-b", "main", remote)
	if err := os.WriteFile(filepath.Join(repo, "source.py"), []byte("if ready:\n    work()\n"), 0600); err != nil {
		t.Fatal(err)
	}
	run(repo, "add", ".")
	run(repo, "commit", "-qm", "base")
	run(repo, "remote", "add", "origin", remote)
	run(repo, "switch", "-qc", "task")
	return repo, remote, run
}

func TestDeliveryRequiresExactLiveTipTree(t *testing.T) {
	for _, kind := range []string{"landed_squash", "reverted_squash", "reverted_cherry_pick", "partial_cherry_pick", "whitespace_twin", "merge_resolution"} {
		t.Run(kind, func(t *testing.T) {
			repo, _, run := completionFixture(t)
			write := func(name, content string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(repo, name), []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
				run(repo, "add", name)
			}
			content := "if ready:\n    work()\n    unique()\n"
			if kind == "whitespace_twin" {
				content = "if ready:\n  work()\n"
			}
			write("source.py", content)
			run(repo, "commit", "-qm", "unique local change")
			first := run(repo, "rev-parse", "HEAD")
			if kind == "partial_cherry_pick" {
				write("second.py", "unique_second()\n")
				run(repo, "commit", "-qm", "second unique change")
			}
			head := run(repo, "rev-parse", "HEAD")
			run(repo, "switch", "-q", "main")
			switch kind {
			case "whitespace_twin":
				write("source.py", "if ready:\n        work()\n")
				run(repo, "commit", "-qm", "different indentation")
			case "partial_cherry_pick":
				run(repo, "cherry-pick", "-x", first)
			case "reverted_cherry_pick":
				run(repo, "cherry-pick", "-x", first)
				run(repo, "revert", "--no-edit", "HEAD")
			case "merge_resolution":
				// Both parents have historical patch equivalents on main;
				// only the merge's own resolution remains unpublished.
				run(repo, "switch", "-qc", "side", first+"^")
				write("side.txt", "side work\n")
				run(repo, "commit", "-qm", "side original")
				side := run(repo, "rev-parse", "HEAD")
				run(repo, "switch", "-q", "main")
				run(repo, "cherry-pick", "-x", first)
				run(repo, "cherry-pick", "-x", side)
				run(repo, "switch", "-q", "task")
				write("side.txt", "side work\n")
				write("resolution.py", "unique_resolution()\n")
				tree := run(repo, "write-tree")
				head = run(repo, "commit-tree", tree, "-p", first, "-p", side, "-m", "unique merge resolution")
				run(repo, "reset", "--hard", "HEAD")
			default:
				run(repo, "merge", "--squash", "task")
				run(repo, "commit", "-qm", "squashed task")
				if kind == "reverted_squash" {
					run(repo, "revert", "--no-edit", "HEAD")
				}
			}
			run(repo, "switch", "-q", "main")
			run(repo, "push", "-q", "origin", "main")
			if kind == "reverted_squash" || kind == "reverted_cherry_pick" || kind == "whitespace_twin" || kind == "merge_resolution" {
				legacy := run(repo, "cherry", "main", head)
				if !strings.HasPrefix(legacy, "- ") || strings.Contains(legacy, "+ ") {
					t.Fatalf("fixture does not reproduce misleading historical cherry proof: %q", legacy)
				}
			}
			e := Evidence{Head: head}
			collectCompletionOpts(context.Background(), repo, "origin", &e, git, func(context.Context, string, string) ([]pullRequestProof, error) {
				t.Fatal("local remote must not query GitHub")
				return nil, nil
			}, CompletionOptions{PatchEquivalence: true})
			if e.Problem != "" || (e.Completion == "concluded") != (kind == "landed_squash") {
				t.Fatalf("%s: %+v", kind, e)
			}
		})
	}
}

func TestMergedPRDescendantThatRevertsCandidateIsKept(t *testing.T) {
	repo, _, run := completionFixture(t)
	if err := os.WriteFile(filepath.Join(repo, "unique.go"), []byte("unique work\n"), 0600); err != nil {
		t.Fatal(err)
	}
	run(repo, "add", "unique.go")
	run(repo, "commit", "-qm", "A")
	head := run(repo, "rev-parse", "HEAD")
	run(repo, "revert", "--no-edit", "HEAD")
	prhead := run(repo, "rev-parse", "HEAD")
	run(repo, "switch", "-q", "main")
	run(repo, "commit", "--allow-empty", "-qm", "empty squash of A and its revert")
	merge := run(repo, "rev-parse", "HEAD")
	run(repo, "push", "-q", "origin", "main", "task:refs/pull/42/head")
	read := func(ctx context.Context, path string, args ...string) (string, error) {
		if args[0] == "remote" {
			return "git@github.com:owner/repo.git", nil
		}
		return git(ctx, path, args...)
	}
	e := Evidence{Head: head}
	collectCompletionOpts(context.Background(), repo, "origin", &e, read, func(context.Context, string, string) ([]pullRequestProof, error) {
		return []pullRequestProof{{Number: 42, State: "closed", MergedAt: "2026-09-01T00:00:00Z", HeadSHA: prhead, MergeSHA: merge}}, nil
	}, CompletionOptions{GitHubPulls: true})
	if e.Problem != "" || e.Completion == "concluded" {
		t.Fatalf("descendant revert admitted: %+v", e)
	}
}

func TestTipTreeFailureCannotFallThroughToGitHub(t *testing.T) {
	for _, failure := range []error{context.DeadlineExceeded, errors.New("missing object")} {
		repo, _, run := completionFixture(t)
		run(repo, "commit", "--allow-empty", "-qm", "unpublished")
		head := run(repo, "rev-parse", "HEAD")
		run(repo, "switch", "-q", "main")
		run(repo, "push", "-q", "origin", "main")
		read := func(ctx context.Context, path string, args ...string) (string, error) {
			if args[0] == "rev-parse" {
				return "", failure
			}
			return git(ctx, path, args...)
		}
		e := Evidence{Head: head}
		collectCompletionWith(context.Background(), repo, "origin", &e, read, func(context.Context, string, string) ([]pullRequestProof, error) {
			t.Fatal("failed proof fell through to GitHub")
			return nil, nil
		})
		if e.Problem == "" || e.Completion == "concluded" {
			t.Fatalf("failed proof admitted: %+v", e)
		}
	}
}
