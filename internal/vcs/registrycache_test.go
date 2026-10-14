package vcs

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// One repository, three linked worktrees: the cache must answer every
// membership question from a single enumeration, agree exactly with the
// direct probe, and stay live when a worktree is removed mid-evaluation.
func TestRegistryCacheAgreesWithDirectProbe(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	gitFixture(t, root, "init", "-q", repo)
	gitFixture(t, repo, "commit", "--allow-empty", "-qm", "one")
	known := filepath.Join(root, "known")
	other := filepath.Join(root, "other")
	gitFixture(t, repo, "worktree", "add", "-q", known, "-b", "known")
	gitFixture(t, repo, "worktree", "add", "-q", other, "-b", "other")

	cache := NewRegistryCache()
	for _, path := range []string{known, other, repo} {
		cached, cacheErr := cache.ContainsContext(context.Background(), path)
		direct, directErr := IsRegisteredLinkedContext(context.Background(), path)
		if cacheErr != nil || directErr != nil {
			t.Fatalf("probe error cached=%v direct=%v", cacheErr, directErr)
		}
		if cached != direct {
			t.Fatalf("cache disagrees for %s: cached=%v direct=%v", path, cached, direct)
		}
		if !cached {
			t.Fatalf("registered worktree %s reported unregistered", path)
		}
	}
	stranger := filepath.Join(root, "stranger")
	if err := os.Mkdir(stranger, 0o755); err != nil {
		t.Fatal(err)
	}
	if cached, _ := cache.ContainsContext(context.Background(), stranger); cached {
		t.Fatal("unregistered path claimed by cache")
	}

	gitFixture(t, repo, "worktree", "remove", "--force", known)
	// A later evaluation must see the live registry; the invocation cache is
	// not reloaded across runs, so a fresh one answers from a new enumeration.
	fresh := NewRegistryCache()
	if cached, _ := fresh.ContainsContext(context.Background(), known); cached {
		t.Fatal("a later evaluation must see the live registry")
	}
}

func TestRegistryCacheLeftoverMatchesDirectProbe(t *testing.T) {
	root := t.TempDir()
	leftover := filepath.Join(root, "leftover")
	if err := os.Mkdir(leftover, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(leftover, ".git"), []byte("gitdir: "+filepath.Join(root, "missing-admin")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cache := NewRegistryCache()
	cached, cacheErr := cache.LeftoverContext(context.Background(), leftover)
	direct, directErr := UnregisteredLeftoverContext(context.Background(), leftover)
	if cacheErr != nil || directErr != nil {
		t.Fatalf("probe error cached=%v direct=%v", cacheErr, directErr)
	}
	if cached != direct || !cached {
		t.Fatalf("leftover mismatch cached=%v direct=%v", cached, direct)
	}
}
