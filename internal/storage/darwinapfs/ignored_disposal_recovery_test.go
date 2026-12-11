package darwinapfs

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/storage/model"
	"github.com/Git-on-my-level/hostctl/internal/vcs"
)

// Unique work that needs whole-tree recovery is no longer kept in place under
// ignored disposal: disposable leaves are discarded first, then the tree moves
// into salvage without them. Anything the policy refuses still refuses before
// a single leaf is unlinked.
func TestIgnoredDisposalDiscardsBeforeRecoveryTransfer(t *testing.T) {
	requireDarwinProbeTools(t)
	for _, tc := range []struct {
		name    string
		blocked bool
	}{
		{"nonignored", false},
		{"dirty", false},
		{"unique-commit", false},
		{"fifo", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			primary, tree := ignoredCopiesFixture(t)
			// Unique-commit capture needs the remote's default branch; do not
			// inherit it from the caller's init.defaultBranch.
			gitRun(t, filepath.Join(filepath.Dir(primary), "remote.git"), "symbolic-ref", "HEAD", "refs/heads/main")
			writeFixtureFile(t, filepath.Join(primary, ".git", "info", "exclude"), ".local/\napp/\nnode_modules/\n")
			credentials := []string{"app/.dev.env", "app/android/google-services.json", ".local/audit.key", "app/.env/nested"}
			for _, rel := range credentials {
				if err := os.MkdirAll(filepath.Dir(filepath.Join(tree, rel)), 0700); err != nil {
					t.Fatal(err)
				}
				writeFixtureFile(t, filepath.Join(tree, rel), "private disposable fixture")
			}
			outside := filepath.Join(filepath.Dir(tree), "external")
			writeFixtureFile(t, outside, "external target must survive")
			if err := os.Symlink(outside, filepath.Join(tree, "app", "link")); err != nil {
				t.Fatal(err)
			}
			writeFixtureFile(t, filepath.Join(tree, "app", "draft.txt"), "recoverable draft")
			switch tc.name {
			case "nonignored":
				writeFixtureFile(t, filepath.Join(tree, "unique.txt"), "nonignored draft")
			case "dirty":
				writeFixtureFile(t, filepath.Join(tree, "tracked.txt"), "dirty tracked work")
			case "unique-commit":
				writeFixtureFile(t, filepath.Join(tree, "tracked.txt"), "unique committed work")
				gitRun(t, tree, "add", "tracked.txt")
				gitRun(t, tree, "commit", "-qm", "unique")
			case "fifo":
				writeFixtureFile(t, filepath.Join(tree, "unique.txt"), "nonignored draft")
				if err := syscall.Mkfifo(filepath.Join(tree, ".local", "pipe"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			ctx := model.WithIgnoredSalvage(context.Background(), model.IgnoredSalvagePolicy{Enabled: true, DiscardDisposable: true})
			root := filepath.Join(filepath.Dir(tree), "disposal-salvage")
			opts := vcs.SalvageOptions{Remote: "origin", AllowDeliveredRemoval: true,
				CaptureIgnored: func(ctx context.Context, path string) (map[string][]byte, error) {
					return CaptureNativeIgnoredSalvage(ctx, path, false)
				},
				DiscardIgnored: func(ctx context.Context, path string) (model.IgnoredDiscardCounts, error) {
					return DiscardNativeIgnoredDisposable(ctx, path, false)
				},
			}
			result, err := vcs.RemoveLinkedJudgedSalvagingContext(ctx, tree, root, time.Now(), opts)
			if data, readErr := os.ReadFile(outside); readErr != nil || string(data) != "external target must survive" {
				t.Fatal("symlink target changed", readErr)
			}
			if tc.blocked {
				if err == nil || result.Removed {
					t.Fatalf("refused content transferred: %+v %v", result, err)
				}
				for _, rel := range append(credentials, "app/link") {
					if _, err := os.Lstat(filepath.Join(tree, rel)); err != nil {
						t.Fatalf("a refused discard unlinked %s: %v", rel, err)
					}
				}
				return
			}
			if err != nil || result.Removed || result.Bundle == "" {
				t.Fatalf("unique work was not moved into recovery: %+v %v", result, err)
			}
			if result.Discarded.Credentials != len(credentials) || result.Discarded.Symlinks != 1 {
				t.Fatalf("discarded counts = %+v", result.Discarded)
			}
			if _, err := os.Lstat(tree); !os.IsNotExist(err) {
				t.Fatal("tree remains at its original path", err)
			}
			recovered := filepath.Join(result.Bundle, "worktree")
			if data, err := os.ReadFile(filepath.Join(recovered, "app", "draft.txt")); err != nil || string(data) != "recoverable draft" {
				t.Fatal("ignored draft not preserved in recovery", err)
			}
			for _, rel := range append(credentials, "app/link") {
				if _, err := os.Lstat(filepath.Join(recovered, rel)); !os.IsNotExist(err) {
					t.Fatalf("disposable %s entered salvage: %v", rel, err)
				}
				if _, err := os.Lstat(filepath.Join(result.Bundle, "ignored", rel)); !os.IsNotExist(err) {
					t.Fatalf("disposable %s entered the ignored archive: %v", rel, err)
				}
			}
		})
	}
}

// Without a discarder the recovery transfer is still refused in place.
func TestIgnoredDisposalWithoutDiscarderKeepsUniqueWorkInPlace(t *testing.T) {
	requireDarwinProbeTools(t)
	_, tree := ignoredCopiesFixture(t)
	writeFixtureFile(t, filepath.Join(tree, "unique.txt"), "nonignored draft")
	ctx := model.WithIgnoredSalvage(context.Background(), model.IgnoredSalvagePolicy{DiscardDisposable: true})
	root := filepath.Join(filepath.Dir(tree), "disposal-salvage")
	_, err := vcs.RemoveLinkedJudgedSalvagingContext(ctx, tree, root, time.Now(), vcs.SalvageOptions{Remote: "origin", AllowDeliveredRemoval: true})
	if err == nil {
		t.Fatal("transfer admitted without a discarder")
	}
	if _, err := os.Stat(filepath.Join(tree, "unique.txt")); err != nil {
		t.Fatal("unique work not kept in place", err)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatal("salvage written", err)
	}
}
