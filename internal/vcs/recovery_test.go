package vcs

import (
	"context"
	"errors"
	"github.com/Git-on-my-level/hostctl/internal/boundedfs"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRetainedRecoveryCannotBeDeletedByAnotherClass(t *testing.T) {
	root := t.TempDir()
	bundle := filepath.Join(root, "bundle")
	tree := filepath.Join(bundle, "worktree")
	if err := os.MkdirAll(tree, 0700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(bundle, RetainedRecoveryMarker)
	if err := os.WriteFile(marker, []byte("hostctl-retained-worktree/1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(tree, "unique.txt")
	if err := os.WriteFile(file, []byte("unique"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{root, bundle, tree, file, marker} {
		if err := CheckRetainedRecoveryContext(context.Background(), path); err == nil {
			t.Fatalf("retained recovery deletion permitted: %s", path)
		}
	}
	safe := t.TempDir()
	if err := CheckRetainedRecoveryContext(context.Background(), safe); err != nil {
		t.Fatal(err)
	}
}

func TestRecoverySafetyBudgetNeverAdmitsPartialTree(t *testing.T) {
	previous := recoveryEntryLimit
	recoveryEntryLimit = 1
	t.Cleanup(func() { recoveryEntryLimit = previous })
	root := t.TempDir()
	for _, name := range []string{"one", "two"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("unique"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := CheckRetainedRecoveryContext(context.Background(), root); !boundedfs.EntryLimit(err) {
		t.Fatalf("partial recovery probe admitted: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := CheckRetainedRecoveryContext(ctx, root); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled probe admitted: %v", err)
	}
	for _, name := range []string{"one", "two"} {
		if b, err := os.ReadFile(filepath.Join(root, name)); err != nil || string(b) != "unique" {
			t.Fatalf("refused tree changed: %q %v", b, err)
		}
	}
}

func writePatchBundle(t *testing.T, root, name string) string {
	t.Helper()
	bundle := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Join(bundle, "untracked"), 0700); err != nil {
		t.Fatal(err)
	}
	for rel, body := range map[string]string{
		RetainedRecoveryMarker: "hostctl-retained-worktree/1\n",
		"tracked.patch":        "diff --git a/x b/x\n",
		"manifest.json":        "{}\n",
		"untracked/notes.txt":  "unique",
	} {
		if err := os.WriteFile(filepath.Join(bundle, rel), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return bundle
}

func TestPatchBundleIsProtectedFromEveryNonExpiryRemoval(t *testing.T) {
	root := t.TempDir()
	bundle := writePatchBundle(t, root, "bundle")
	patch := filepath.Join(bundle, "tracked.patch")
	for _, path := range []string{root, bundle, patch, filepath.Join(bundle, "untracked"), filepath.Join(bundle, RetainedRecoveryMarker)} {
		if err := CheckRetainedRecoveryContext(context.Background(), path); err == nil {
			t.Fatalf("patch bundle deletion permitted without expiry: %s", path)
		}
	}
	// Expiry admits the whole bundle only: never a parent containing bundles,
	// and never a patch or marker inside one.
	expire := RecoveryCheck{ExpireBundle: true}
	for _, path := range []string{root, patch, filepath.Join(bundle, "untracked"), filepath.Join(bundle, RetainedRecoveryMarker)} {
		if err := CheckRetainedRecoveryWithContext(context.Background(), path, expire); err == nil {
			t.Fatalf("bundle expiry admitted a partial or containing target: %s", path)
		}
	}
	if err := CheckRetainedRecoveryWithContext(context.Background(), bundle, expire); err != nil {
		t.Fatalf("bundle expiry refused a whole patch bundle: %v", err)
	}
}

func TestBundleExpiryNeverAdmitsARecoveryOrUnknownBundle(t *testing.T) {
	expire := RecoveryCheck{ExpireBundle: true}
	cases := map[string]func(t *testing.T, bundle string){
		"retained worktree": func(t *testing.T, bundle string) {
			if err := os.MkdirAll(filepath.Join(bundle, "worktree"), 0700); err != nil {
				t.Fatal(err)
			}
		},
		"worktree is a file": func(t *testing.T, bundle string) {
			if err := os.WriteFile(filepath.Join(bundle, "worktree"), []byte("x"), 0600); err != nil {
				t.Fatal(err)
			}
		},
		"worktree is a symlink": func(t *testing.T, bundle string) {
			if err := os.Symlink(t.TempDir(), filepath.Join(bundle, "worktree")); err != nil {
				t.Fatal(err)
			}
		},
		"dangling worktree symlink": func(t *testing.T, bundle string) {
			if err := os.Symlink(filepath.Join(bundle, "missing"), filepath.Join(bundle, "worktree")); err != nil {
				t.Fatal(err)
			}
		},
		"marker content differs": func(t *testing.T, bundle string) {
			if err := os.WriteFile(filepath.Join(bundle, RetainedRecoveryMarker), []byte("hostctl-retained-worktree/2\n"), 0600); err != nil {
				t.Fatal(err)
			}
		},
		"marker is a directory": func(t *testing.T, bundle string) {
			marker := filepath.Join(bundle, RetainedRecoveryMarker)
			if err := os.Remove(marker); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(marker, 0700); err != nil {
				t.Fatal(err)
			}
		},
		"marker is a symlink": func(t *testing.T, bundle string) {
			marker := filepath.Join(bundle, RetainedRecoveryMarker)
			real := filepath.Join(t.TempDir(), "marker")
			if err := os.WriteFile(real, []byte("hostctl-retained-worktree/1\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(marker); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(real, marker); err != nil {
				t.Fatal(err)
			}
		},
		"nested bundle below": func(t *testing.T, bundle string) {
			writePatchBundle(t, filepath.Join(bundle, "untracked"), "inner")
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			bundle := writePatchBundle(t, t.TempDir(), "bundle")
			mutate(t, bundle)
			if err := CheckRetainedRecoveryWithContext(context.Background(), bundle, expire); err == nil {
				t.Fatal("bundle expiry admitted a bundle that is not a plain patch bundle")
			}
		})
	}
}

func TestBundleExpiryFailsClosedOnUnreadableBundle(t *testing.T) {
	expire := RecoveryCheck{ExpireBundle: true}
	needsPermissions := func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root bypasses file permissions")
		}
	}
	t.Run("unsearchable bundle", func(t *testing.T) {
		needsPermissions(t)
		bundle := writePatchBundle(t, t.TempDir(), "bundle")
		if err := os.Chmod(bundle, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(bundle, 0700) })
		if err := CheckRetainedRecoveryWithContext(context.Background(), bundle, expire); err == nil {
			t.Fatal("unsearchable bundle admitted")
		}
	})
	t.Run("unreadable marker", func(t *testing.T) {
		needsPermissions(t)
		bundle := writePatchBundle(t, t.TempDir(), "bundle")
		if err := os.Chmod(filepath.Join(bundle, RetainedRecoveryMarker), 0); err != nil {
			t.Fatal(err)
		}
		if err := CheckRetainedRecoveryWithContext(context.Background(), bundle, expire); err == nil {
			t.Fatal("unreadable marker admitted")
		}
	})
	t.Run("unreadable subdirectory", func(t *testing.T) {
		needsPermissions(t)
		bundle := writePatchBundle(t, t.TempDir(), "bundle")
		sub := filepath.Join(bundle, "untracked")
		if err := os.Chmod(sub, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(sub, 0700) })
		if err := CheckRetainedRecoveryWithContext(context.Background(), bundle, expire); err == nil {
			t.Fatal("bundle with an unreadable subdirectory admitted")
		}
	})
	t.Run("entry budget", func(t *testing.T) {
		previous := recoveryEntryLimit
		recoveryEntryLimit = 1
		t.Cleanup(func() { recoveryEntryLimit = previous })
		bundle := writePatchBundle(t, t.TempDir(), "bundle")
		if err := CheckRetainedRecoveryWithContext(context.Background(), bundle, expire); !boundedfs.EntryLimit(err) {
			t.Fatalf("partial bundle walk admitted: %v", err)
		}
	})
}

// A bundle exactly as salvage publishes it is a patch bundle until a recovery
// moves into its worktree/ child; only then does expiry refuse it.
func TestPublishedSalvageBundleExpiresOnlyWithoutARecovery(t *testing.T) {
	root, repo, run := salvageFixture(t)
	dirty := filepath.Join(root, "dirty")
	run("-C", repo, "worktree", "add", "-q", dirty, "-b", "dirty")
	if err := os.WriteFile(filepath.Join(dirty, "tracked.txt"), []byte("local edit\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bundle, _, err := salvageWithSync(context.Background(), dirty, filepath.Join(root, "salvage"), time.Now(), (*os.File).Sync, SalvageOptions{})
	if err != nil {
		t.Fatal(err)
	}
	expire := RecoveryCheck{ExpireBundle: true}
	if err := CheckRetainedRecoveryContext(context.Background(), bundle); err == nil {
		t.Fatal("published patch bundle is unprotected")
	}
	if err := CheckRetainedRecoveryWithContext(context.Background(), filepath.Join(bundle, "tracked.patch"), expire); err == nil {
		t.Fatal("expiry admitted a patch inside a bundle")
	}
	if err := CheckRetainedRecoveryWithContext(context.Background(), filepath.Dir(bundle), expire); err == nil {
		t.Fatal("expiry admitted the salvage root containing a bundle")
	}
	if err := CheckRetainedRecoveryWithContext(context.Background(), bundle, expire); err != nil {
		t.Fatalf("published patch bundle cannot expire: %v", err)
	}
	run("-C", repo, "worktree", "move", dirty, filepath.Join(bundle, "worktree"))
	if err := CheckRetainedRecoveryWithContext(context.Background(), bundle, expire); err == nil {
		t.Fatal("expiry admitted a bundle holding a retained recovery")
	}
}
