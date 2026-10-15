package vcs

import (
	"context"
	"errors"
	"hostctl/internal/boundedfs"
	"os"
	"path/filepath"
	"testing"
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
