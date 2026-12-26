package darwinapfs

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/boundedfs"
	"github.com/Git-on-my-level/hostctl/internal/storage/model"
	"github.com/Git-on-my-level/hostctl/internal/vcs"
)

func TestIgnoredDisposal(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		enabled, salvage, blocked bool
	}{
		{"default-credentials", false, true, true},
		{"opt-in", true, true, false},
		{"without-salvage", true, false, false},
		{"fifo", true, true, true},
		{"credential-directory-fifo", true, true, true},
		{"nonignored", true, true, true},
		{"dirty", true, true, true},
		{"unique-commit", true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			primary, tree := ignoredCopiesFixture(t)
			writeFixtureFile(t, filepath.Join(primary, ".git", "info", "exclude"), ".local/\napp/\nnode_modules/\n")
			credentials := []string{"app/.dev.env", "app/android/google-services.json", "app/ios/GoogleService-Info.plist", ".local/audit.key", "app/.env/nested"}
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
			if err := os.Symlink("missing-target", filepath.Join(tree, "app", "dangling.key")); err != nil {
				t.Fatal(err)
			}
			// A non-disposable regular draft must still be archived (or refused).
			if tc.salvage {
				writeFixtureFile(t, filepath.Join(tree, "app", "draft.txt"), "recoverable draft")
			}
			if tc.name == "fifo" || tc.name == "credential-directory-fifo" {
				rel := ".local/pipe"
				if tc.name == "credential-directory-fifo" {
					rel = "app/.env/pipe"
				}
				if err := syscall.Mkfifo(filepath.Join(tree, rel), 0600); err != nil {
					t.Fatal(err)
				}
			}
			var counts model.IgnoredDiscardCounts
			ctx := model.WithIgnoredSalvage(context.Background(), model.IgnoredSalvagePolicy{Enabled: tc.salvage, DiscardDisposable: tc.enabled, Discarded: &counts})
			for i := 0; i < 2; i++ {
				files, err := CaptureNativeIgnoredSalvage(ctx, tree, false)
				if tc.name == "default-credentials" || tc.name == "fifo" || tc.name == "credential-directory-fifo" {
					if err == nil {
						t.Fatal("unsafe ignored content admitted")
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if counts.Credentials != len(credentials) || counts.Symlinks != 2 {
					t.Fatalf("counts after probe %d: %+v", i, counts)
				}
				if tc.salvage && (len(files) != 1 || string(files["app/draft.txt"]) != "recoverable draft") {
					t.Fatalf("unexpected archive paths: %v", sortedKeys(files))
				}
				if !tc.salvage && len(files) != 0 {
					t.Fatal("disposable payload was captured")
				}
			}
			switch tc.name {
			case "nonignored":
				writeFixtureFile(t, filepath.Join(tree, "unique.txt"), "nonignored draft")
			case "dirty":
				writeFixtureFile(t, filepath.Join(tree, "tracked.txt"), "dirty tracked work")
			case "unique-commit":
				writeFixtureFile(t, filepath.Join(tree, "tracked.txt"), "unique committed work")
				gitRun(t, tree, "add", "tracked.txt")
				gitRun(t, tree, "commit", "-qm", "unique")
			}
			root := filepath.Join(filepath.Dir(tree), "disposal-salvage")
			opts := vcs.SalvageOptions{Remote: "origin", AllowDeliveredRemoval: true}
			if tc.salvage {
				opts.CaptureIgnored = func(ctx context.Context, path string) (map[string][]byte, error) {
					return CaptureNativeIgnoredSalvage(ctx, path, false)
				}
			}
			result, err := vcs.RemoveLinkedJudgedSalvagingContext(ctx, tree, root, time.Now(), opts)
			if tc.blocked {
				if err == nil || result.Removed {
					t.Fatalf("unique work removed: %+v %v", result, err)
				}
				if _, err := os.Stat(tree); err != nil {
					t.Fatal("unique work not retained in place", err)
				}
				if _, err := os.Stat(root); !os.IsNotExist(err) {
					t.Fatal("unique work or credentials entered salvage", err)
				}
			} else {
				if err != nil || !result.Removed {
					t.Fatalf("disposable tree retained: %+v %v", result, err)
				}
				if _, err := os.Lstat(tree); !os.IsNotExist(err) {
					t.Fatal("tree remains", err)
				}
				if tc.salvage {
					payload, err := os.ReadFile(filepath.Join(result.Bundle, "ignored", "app", "draft.txt"))
					if err != nil || string(payload) != "recoverable draft" {
						t.Fatal("draft not preserved", err)
					}
					for _, rel := range credentials {
						if _, err := os.Lstat(filepath.Join(result.Bundle, "ignored", rel)); !os.IsNotExist(err) {
							t.Fatal("credential entered salvage", rel, err)
						}
					}
				}
			}
			if data, err := os.ReadFile(outside); err != nil || string(data) != "external target must survive" {
				t.Fatal("symlink target changed", err)
			}
		})
	}
}

func TestIgnoredDisposalMetadataNeverOpensPayloadAndDetectsReplacement(t *testing.T) {
	root := t.TempDir()
	name := filepath.Join(root, ".env")
	writeFixtureFile(t, name, "credential fixture")
	handle, ok := openIgnoredDisposalMetadata(context.Background(), root, ".env")
	if !ok {
		t.Fatal("metadata handle unavailable")
	}
	defer handle.close()
	if handle.file != nil {
		t.Fatal("disposal opened credential payload")
	}
	if !handle.stable() {
		t.Fatal("initial metadata unstable")
	}
	if err := os.Rename(name, filepath.Join(root, "old")); err != nil {
		t.Fatal(err)
	}
	writeFixtureFile(t, name, "replacement fixture")
	if handle.stable() {
		t.Fatal("replacement credential accepted against old identity")
	}
	if err := os.Symlink(root, filepath.Join(root, "parent-link")); err != nil {
		t.Fatal(err)
	}
	if handle, ok := openIgnoredDisposalMetadata(context.Background(), root, "parent-link/.env"); ok {
		handle.close()
		t.Fatal("followed symlink parent")
	}
}

func TestIgnoredDisposalCredentialDirectoryRetainsHardDepthLimit(t *testing.T) {
	primary, tree := ignoredCopiesFixture(t)
	writeFixtureFile(t, filepath.Join(primary, ".git", "info", "exclude"), "node_modules/\n")
	deep := filepath.Join(tree, "node_modules", ".env")
	for i := 0; i < boundedfs.MaxDepth+1; i++ {
		deep = filepath.Join(deep, "d")
	}
	if err := os.MkdirAll(deep, 0700); err != nil {
		t.Fatal(err)
	}
	writeFixtureFile(t, filepath.Join(deep, "file"), "disposable fixture")
	ctx := model.WithIgnoredSalvage(context.Background(), model.IgnoredSalvagePolicy{Enabled: true, DiscardDisposable: true})
	if _, err := CaptureNativeIgnoredSalvage(ctx, tree, false); err == nil {
		t.Fatal("nested credential directories reset the hard traversal limit")
	}
}

func TestIgnoredDisposalDoesNotWaiveVirtualenvGeneratedContentProof(t *testing.T) {
	for _, tc := range []struct {
		rel, content string
		safe         bool
	}{
		{"notes.txt", "unique draft", false},
		{"bin/notes.txt", "private key fixture", false},
		{"bin/generated", "ordinary generated fixture", true},
	} {
		t.Run(tc.rel, func(t *testing.T) {
			root := t.TempDir()
			venv := filepath.Join(root, "venv-3.11")
			if err := os.MkdirAll(filepath.Join(venv, "bin"), 0700); err != nil {
				t.Fatal(err)
			}
			writeFixtureFile(t, filepath.Join(venv, "pyvenv.cfg"), "home = /usr/bin\n")
			writeFixtureFile(t, filepath.Join(venv, tc.rel), tc.content)
			ctx := model.WithIgnoredSalvage(context.Background(), model.IgnoredSalvagePolicy{DiscardDisposable: true})
			calls := 0
			allow := func(string) bool { calls++; return true }
			verdict := admitVersionedVirtualenv(ctx, root, venv, allow)
			if verdict.Safe != tc.safe || calls != 0 {
				t.Fatalf("ordinary virtualenv content proof changed: %+v calls=%d", verdict, calls)
			}
		})
	}
}
