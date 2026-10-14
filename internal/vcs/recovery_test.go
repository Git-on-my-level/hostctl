package vcs

import (
	"context"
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
