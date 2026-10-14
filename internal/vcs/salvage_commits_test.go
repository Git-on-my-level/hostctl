package vcs

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func salvageRemoteFixture(t *testing.T) (root, origin, main string, run func(dir string, args ...string)) {
	t.Helper()
	root = t.TempDir()
	origin = filepath.Join(root, "origin.git")
	main = filepath.Join(root, "main")
	run = func(dir string, args ...string) {
		t.Helper()
		gitFixture(t, dir, args...)
	}
	run(root, "init", "-q", "--bare", "-b", "main", origin)
	run(root, "clone", "-q", origin, main)
	run(main, "commit", "--allow-empty", "-qm", "one")
	run(main, "push", "-q", "origin", "main")
	return root, origin, main, run
}

// A clean detached tree whose commits no advertised ref contains must be
// bundled (commits.patch + manifest) before removal, never silently dropped.
func TestSalvageBundlesUniqueCommitsBeforeRemoval(t *testing.T) {
	root, _, main, run := salvageRemoteFixture(t)
	detached := filepath.Join(root, "detached")
	run(main, "worktree", "add", "-q", "--detach", detached, "main")
	if err := os.WriteFile(filepath.Join(detached, "wip.txt"), []byte("unique committed work"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(detached, "add", "wip.txt")
	run(detached, "commit", "-qm", "unique committed work")
	salvageRoot := filepath.Join(root, "salvage")
	result, err := RemoveLinkedJudgedSalvagingContext(t.Context(), detached, salvageRoot, time.Now(), SalvageOptions{Remote: "origin"})
	if err != nil {
		t.Fatalf("salvaging removal failed: %v", err)
	}
	if result.Bundle == "" {
		t.Fatal("clean tree with unique commits must produce a bundle, not the fast path")
	}
	raw, err := os.ReadFile(filepath.Join(result.Bundle, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest SalvageManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	if len(manifest.UniqueCommits) != 1 || manifest.Remote != "origin" || manifest.CommitsBase == "" || manifest.CommitsPatchSize == 0 || manifest.CommitsPatchSHA256 == "" {
		t.Fatalf("manifest does not describe the unique commits: %+v", manifest)
	}
	patch, err := os.ReadFile(filepath.Join(result.Bundle, "commits.patch"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(patch), "unique committed work") {
		t.Fatalf("commits.patch does not carry the unique change: %q", patch)
	}
	if _, err := os.Stat(detached); !os.IsNotExist(err) {
		t.Fatal("worktree still exists after verified salvage")
	}
}

// Even a published clean tree retains a registered recovery: later writers
// do not honor hostctl locks. It needs no committed patch.
func TestPublishedTreeRetainsRecoveryWithoutUniqueCommitPatch(t *testing.T) {
	root, _, main, run := salvageRemoteFixture(t)
	published := filepath.Join(root, "published")
	run(main, "worktree", "add", "-q", "-b", "wt-published", published)
	run(published, "push", "-q", "-u", "origin", "wt-published")
	salvageRoot := filepath.Join(root, "salvage")
	result, err := RemoveLinkedJudgedSalvagingContext(t.Context(), published, salvageRoot, time.Now(), SalvageOptions{Remote: "origin"})
	if err != nil {
		t.Fatalf("published clean tree removal failed: %v", err)
	}
	if result.Bundle == "" {
		t.Fatal("published tree has no retained recovery")
	}
	if _, err := os.Stat(filepath.Join(result.Bundle, "commits.patch")); !os.IsNotExist(err) {
		t.Fatal("published tree has a unique commit patch")
	}
	if _, err := os.Stat(published); !os.IsNotExist(err) {
		t.Fatal("worktree still exists after removal")
	}
}

// A remote that cannot be asked which commits are unique fails the removal
// closed: the tree stays, exactly as it would for any other salvage failure.
func TestSalvageCommitCaptureFailsClosedWithoutRemote(t *testing.T) {
	root, origin, main, run := salvageRemoteFixture(t)
	detached := filepath.Join(root, "detached")
	run(main, "worktree", "add", "-q", "--detach", detached, "main")
	run(detached, "commit", "--allow-empty", "-qm", "unique committed work")
	if err := os.RemoveAll(origin); err != nil {
		t.Fatal(err)
	}
	salvageRoot := filepath.Join(root, "salvage")
	if _, err := RemoveLinkedJudgedSalvagingContext(t.Context(), detached, salvageRoot, time.Now(), SalvageOptions{Remote: "origin"}); err == nil {
		t.Fatal("removal succeeded without proving which commits are unique")
	}
	if _, err := os.Stat(filepath.Join(detached, ".git")); err != nil {
		t.Fatalf("fail-closed removal destroyed the worktree: %v", err)
	}
}

// Without a remote, no committed patch is inferred; full registration and
// content are still retained.
func TestSalvageWithoutRemoteStillRetainsCompleteTree(t *testing.T) {
	root, _, main, run := salvageRemoteFixture(t)
	clean := filepath.Join(root, "clean")
	run(main, "worktree", "add", "-q", "-b", "wt-clean", clean)
	run(clean, "commit", "--allow-empty", "-qm", "local-only commit")
	salvageRoot := filepath.Join(root, "salvage")
	result, err := RemoveLinkedJudgedSalvagingContext(t.Context(), clean, salvageRoot, time.Now(), SalvageOptions{})
	if err != nil {
		t.Fatalf("legacy removal failed: %v", err)
	}
	if result.Bundle == "" {
		t.Fatal("clean tree has no retained recovery")
	}
	if _, err := os.Stat(filepath.Join(result.Bundle, "commits.patch")); !os.IsNotExist(err) {
		t.Fatal("unprescribed commit patch")
	}
}
