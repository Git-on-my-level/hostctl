package vcs

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
)

func TestWorktreeRegistrationAndRemovalUsePinnedGit(t *testing.T) {
	if _, err := os.Stat(gittool.Path); err != nil {
		t.Skipf("pinned Git is unavailable: %v", err)
	}
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	linked := filepath.Join(root, "linked")
	if err := os.Mkdir(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command(gittool.Path, args...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=hostctl", "GIT_AUTHOR_EMAIL=hostctl@example.invalid", "GIT_COMMITTER_NAME=hostctl", "GIT_COMMITTER_EMAIL=hostctl@example.invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	run("-C", repo, "init", "-q", "-b", "main")
	run("-C", repo, "commit", "--allow-empty", "-qm", "initial")
	run("-C", repo, "worktree", "add", "-q", linked, "-b", "topic")

	// A caller-controlled PATH contains no Git. Both the exact registry check
	// and the destructive removal must therefore use the same pinned executable
	// that the capability probe inspected, or this test fails before mutation.
	t.Setenv("PATH", t.TempDir())
	registered, err := IsRegisteredLinked(linked)
	if err != nil || !registered {
		t.Fatalf("pinned registration check = %v, %v", registered, err)
	}
	if err := RemoveLinked(linked); err == nil {
		t.Fatal("unretained tree was deleted")
	}
	if _, err := RemoveLinkedJudgedSalvagingContext(context.Background(), linked, filepath.Join(root, "salvage"), time.Now(), SalvageOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(linked); !os.IsNotExist(err) {
		t.Fatalf("linked worktree still exists after removal: %v", err)
	}
}

func TestRemoveLinkedJudgedNeverForcesWithoutRecovery(t *testing.T) {
	if _, err := os.Stat(gittool.Path); err != nil {
		t.Skipf("pinned Git is unavailable: %v", err)
	}
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	clean := filepath.Join(root, "clean")
	untracked := filepath.Join(root, "untracked")
	dirty := filepath.Join(root, "dirty")
	if err := os.Mkdir(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command(gittool.Path, args...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=hostctl", "GIT_AUTHOR_EMAIL=hostctl@example.invalid", "GIT_COMMITTER_NAME=hostctl", "GIT_COMMITTER_EMAIL=hostctl@example.invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	run("-C", repo, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("-C", repo, "add", "tracked.txt")
	run("-C", repo, "commit", "-qm", "initial")
	run("-C", repo, "worktree", "add", "-q", clean, "-b", "clean")
	run("-C", repo, "worktree", "add", "-q", untracked, "-b", "untracked")
	run("-C", repo, "worktree", "add", "-q", dirty, "-b", "dirty")
	if err := os.WriteFile(filepath.Join(untracked, "scratch.txt"), []byte("agent leftover"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirty, "tracked.txt"), []byte("local\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RemoveLinked(untracked); err == nil {
		t.Fatal("no-force remove deleted an untracked leftover")
	}
	if err := RemoveLinkedJudgedContext(context.Background(), untracked); err == nil {
		t.Fatal("untracked content removed without recovery")
	}
	if _, err := os.Stat(filepath.Join(untracked, "scratch.txt")); err != nil {
		t.Fatal(err)
	}
	if err := RemoveLinkedJudgedContext(context.Background(), dirty); err == nil {
		t.Fatal("judged remove forced a tracked dirty tree")
	}
	if _, err := os.Stat(filepath.Join(dirty, "tracked.txt")); err != nil {
		t.Fatal("tracked dirty content lost")
	}
	if err := RemoveLinkedJudgedContext(context.Background(), clean); err == nil {
		t.Fatal("clean tree removed without recovery destination")
	}
}

func TestRegisteredLinkedContextHonorsCallerDeadline(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := IsRegisteredLinkedContext(ctx, t.TempDir()); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled registry probe error=%v", err)
	}
	if _, err := IsLinkedWorktreeContext(ctx, t.TempDir()); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled marker probe error=%v", err)
	}
}

func TestUnregisteredLeftoverIsGitdirFileNotNestedClone(t *testing.T) {
	root := t.TempDir()
	leftover := filepath.Join(root, "leftover")
	if err := os.Mkdir(leftover, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(leftover, ".git"), []byte("gitdir: "+filepath.Join(root, "missing-admin")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ok, err := UnregisteredLeftover(leftover)
	if err != nil || !ok {
		t.Fatalf("gitdir leftover ok=%v err=%v", ok, err)
	}
	clone := filepath.Join(root, "clone")
	if err := os.MkdirAll(filepath.Join(clone, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	ok, err = UnregisteredLeftover(clone)
	if err != nil || ok {
		t.Fatalf("nested clone must not be leftover ok=%v err=%v", ok, err)
	}
}

func TestWorktreeListHandlesSpacesAndNewlineInPath(t *testing.T) {
	if _, err := os.Stat(gittool.Path); err != nil {
		t.Skipf("pinned Git is unavailable: %v", err)
	}
	root := t.TempDir()
	repo := filepath.Join(root, "repo with space ")
	linked := filepath.Join(root, "wt with space\nand line")
	if err := os.Mkdir(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command(gittool.Path, args...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=hostctl", "GIT_AUTHOR_EMAIL=hostctl@example.invalid", "GIT_COMMITTER_NAME=hostctl", "GIT_COMMITTER_EMAIL=hostctl@example.invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	run("-C", repo, "init", "-q", "-b", "main")
	run("-C", repo, "commit", "--allow-empty", "-qm", "initial")
	run("-C", repo, "worktree", "add", "-q", linked, "-b", "topic")

	registered, err := IsRegisteredLinked(linked)
	if err != nil || !registered {
		t.Fatalf("newline/space worktree registration = %v, %v", registered, err)
	}
	paths, err := ListRegisteredContext(context.Background(), filepath.Join(repo, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	want, err := filepath.EvalSymlinks(linked)
	if err != nil {
		want = filepath.Clean(linked)
	}
	found := false
	for _, p := range paths {
		if p == linked || p == want {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("ListRegisteredContext did not preserve newline/space path: got=%q want=%q", paths, linked)
	}
}
