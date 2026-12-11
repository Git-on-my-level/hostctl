package vcs

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
)

func TestDeliveredNonForceRemovalAndRaces(t *testing.T) {
	for _, scenario := range []string{"ignored-build-output", "untracked-arrival", "detached-commit-arrival", "commit-after-pin", "artifact-only", "artifact-arrival", "artifact-replaced", "artifact-late-descriptor-write"} {
		t.Run(scenario, func(t *testing.T) {
			root, _, main, run := salvageRemoteFixture(t)
			tree := filepath.Join(root, "review")
			run(main, "worktree", "add", "-q", "--detach", tree, "main")
			ignore := filepath.Join(main, ".git", "info", "exclude")
			if err := os.WriteFile(ignore, []byte("node_modules/\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(tree, "node_modules"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(tree, "node_modules", "large-cache"), make([]byte, 128*1024), 0600); err != nil {
				t.Fatal(err)
			}
			head, err := HeadCommitContext(t.Context(), tree)
			if err != nil {
				t.Fatal(err)
			}
			finalGatePassed := false
			var writer *os.File
			opts := SalvageOptions{Remote: "origin", AllowDeliveredRemoval: true, IgnorableUntracked: []string{"agent-brief.md"}, BeforeRemove: func(context.Context, string) error {
				finalGatePassed = true
				return nil
			}}

			switch scenario {
			case "untracked-arrival":
				opts.beforeRemove = func(path string) error {
					if !finalGatePassed {
						t.Fatal("writer did not arrive after the final host gate")
					}
					return os.WriteFile(filepath.Join(path, "new-source.go"), []byte("unique source"), 0600)
				}
			case "detached-commit-arrival":
				opts.beforeRemove = func(path string) error {
					if !finalGatePassed {
						t.Fatal("writer did not arrive after the final host gate")
					}
					if err := os.WriteFile(filepath.Join(path, "new-source.go"), []byte("unique committed source"), 0600); err != nil {
						return err
					}
					run(path, "add", "new-source.go")
					run(path, "commit", "-qm", "raced detached commit")
					head, err = HeadCommitContext(t.Context(), path)
					return err
				}
			case "commit-after-pin":
				opts.afterPin = func(path string) error {
					cmd := exec.Command(gittool.Path, "-C", path, "-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-qm", "too late")
					out, err := cmd.CombinedOutput()
					if err == nil || !strings.Contains(string(out), "HEAD.lock") {
						t.Fatalf("detached commit bypassed native HEAD lock: %v %s", err, out)
					}
					return nil
				}
			case "artifact-arrival":
				opts.afterPin = func(path string) error {
					return os.WriteFile(filepath.Join(path, "new-source.go"), []byte("unique source"), 0600)
				}
			case "artifact-late-descriptor-write":
				opts.afterPin = func(path string) error {
					writer, err = os.OpenFile(filepath.Join(path, "agent-brief.md"), os.O_WRONLY|os.O_APPEND, 0)
					if err == nil {
						t.Cleanup(func() { writer.Close() })
					}
					return err
				}
			case "artifact-replaced":
				opts.afterPin = func(path string) error {
					if err := os.Remove(filepath.Join(path, "agent-brief.md")); err != nil {
						return err
					}
					return os.WriteFile(filepath.Join(path, "agent-brief.md"), []byte("new unsaved work"), 0600)
				}
			}
			artifacts := strings.HasPrefix(scenario, "artifact")
			if artifacts {
				if err := os.WriteFile(filepath.Join(tree, "agent-brief.md"), []byte("agent artifact"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			var result SalvageResult
			if artifacts {
				result, err = RemoveLinkedJudgedSalvagingContext(t.Context(), tree, filepath.Join(root, "salvage"), time.Now(), opts)
			} else {
				result, err = RemoveLinkedDeliveredContext(t.Context(), tree, opts)
			}
			kept := scenario == "untracked-arrival" || scenario == "artifact-arrival" || scenario == "artifact-replaced"
			if kept {
				if err == nil || result.Removed {
					t.Fatalf("race was deleted: %+v %v", result, err)
				}
				if _, err := os.Stat(tree); err != nil {
					t.Fatal(err)
				}
				file, want := "new-source.go", "unique source"
				if scenario == "artifact-replaced" {
					file, want = "agent-brief.md", "new unsaved work"
				}
				data, err := os.ReadFile(filepath.Join(tree, file))
				if err != nil || string(data) != want {
					t.Fatalf("racing content lost: %q %v", data, err)
				}
			} else {
				if err != nil || !result.Removed || result.Pin == "" {
					t.Fatalf("delivered removal failed: %+v %v", result, err)
				}
				if _, err := os.Stat(tree); !os.IsNotExist(err) {
					t.Fatalf("tree and ignored cache remain: %v", err)
				}
			}
			if artifacts && scenario != "artifact-replaced" {
				for _, dir := range []string{"untracked", "removed-artifacts"} {
					data, err := os.ReadFile(filepath.Join(result.Bundle, dir, "agent-brief.md"))
					if err != nil || string(data) != "agent artifact" {
						t.Fatalf("artifact not preserved in %s: %q %v", dir, data, err)
					}
				}
			}
			if writer != nil {
				if _, err := writer.WriteString("; late unsaved bytes"); err != nil {
					t.Fatal(err)
				}
				data, err := os.ReadFile(filepath.Join(result.Bundle, "removed-artifacts", "agent-brief.md"))
				if err != nil || string(data) != "agent artifact; late unsaved bytes" {
					t.Fatalf("late descriptor write did not survive deletion: %q %v", data, err)
				}
			}
			if result.Pin != "" {
				run(main, "gc", "--prune=now")
				cmd := exec.Command(gittool.Path, "-C", main, "rev-parse", "--verify", result.Pin)
				out, err := cmd.Output()
				if err != nil || strings.TrimSpace(string(out)) != head {
					t.Fatalf("pin did not preserve current detached HEAD: %s want %s %v", out, head, err)
				}
			}
		})
	}
}

func TestExactLivePushedBranchAllowsDetachedRemoval(t *testing.T) {
	root, _, main, run := salvageRemoteFixture(t)
	tree := filepath.Join(root, "detached")
	run(main, "worktree", "add", "-q", "--detach", tree, "main")
	run(tree, "commit", "--allow-empty", "-qm", "not on default")
	run(tree, "push", "-q", "origin", "HEAD:refs/heads/preserved-review")
	result, err := RemoveLinkedDeliveredContext(t.Context(), tree, SalvageOptions{Remote: "origin"})
	if err != nil || !result.Removed {
		t.Fatalf("exact live branch did not preserve detached commit: %+v %v", result, err)
	}
}
