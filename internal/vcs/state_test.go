package vcs

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestInspectTreatsMidRebaseEmptyStatusAsDirty(t *testing.T) {
	root := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=hostctl", "GIT_AUTHOR_EMAIL=hostctl@example.invalid", "GIT_COMMITTER_NAME=hostctl", "GIT_COMMITTER_EMAIL=hostctl@example.invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q")
	run("commit", "--allow-empty", "-qm", "one")
	run("commit", "--allow-empty", "-qm", "two")
	if err := os.MkdirAll(filepath.Join(root, ".git", "rebase-merge"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".git", "rebase-merge", "head-name"), []byte("refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	status, err := exec.Command("git", "-C", root, "status", "--porcelain").CombinedOutput()
	if err != nil {
		t.Fatal(err)
	}
	if string(status) != "" {
		t.Fatalf("wanted empty status, got %q", status)
	}
	state := Inspect(root)
	if state.Clean || state.Reason != "operation_in_progress:rebase-merge" {
		t.Fatalf("mid-rebase empty status treated as clean: %+v", state)
	}
}

func TestInspectCleanWorktreeIsClean(t *testing.T) {
	root := t.TempDir()
	cmd := exec.Command("git", "init", "-q")
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatal(string(out), err)
	}
	cmd = exec.Command("git", "commit", "--allow-empty", "-qm", "one")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=hostctl", "GIT_AUTHOR_EMAIL=hostctl@example.invalid", "GIT_COMMITTER_NAME=hostctl", "GIT_COMMITTER_EMAIL=hostctl@example.invalid")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatal(string(out), err)
	}
	state := Inspect(root)
	if !state.Clean {
		t.Fatalf("clean repo dirty: %+v", state)
	}
}

func TestTrackedInspectionRetainsSafetyWithoutClaimingUntrackedAbsence(t *testing.T) {
	root := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git: %s %v", out, err)
		}
	}
	run("init", "-q")
	if err := os.WriteFile(filepath.Join(root, "tracked"), []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	run("add", "tracked")
	run("-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "fixture")
	if err := os.WriteFile(filepath.Join(root, "untracked"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if full := Inspect(root); !full.Clean || !full.Untracked {
		t.Fatalf("full inspection lost untracked: %+v", full)
	}
	if tracked := InspectTrackedContext(context.Background(), root); !tracked.Clean {
		t.Fatalf("tracked inspection: %+v", tracked)
	}
	if err := os.WriteFile(filepath.Join(root, "tracked"), []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if tracked := InspectTrackedContext(context.Background(), root); tracked.Clean || tracked.Reason != "tracked_modifications" {
		t.Fatalf("tracked change lost: %+v", tracked)
	}
	run("checkout", "--", "tracked")
	if err := os.Mkdir(filepath.Join(root, ".git", "rebase-merge"), 0700); err != nil {
		t.Fatal(err)
	}
	if tracked := InspectTrackedContext(context.Background(), root); tracked.Clean || tracked.Reason != "operation_in_progress:rebase-merge" {
		t.Fatalf("paused operation lost: %+v", tracked)
	}
}

func TestInspectWorksOnRelativePathAndFailsClosedOnUnreadableGitEntry(t *testing.T) {
	root := t.TempDir()
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=hostctl", "GIT_AUTHOR_EMAIL=hostctl@example.invalid", "GIT_COMMITTER_NAME=hostctl", "GIT_COMMITTER_EMAIL=hostctl@example.invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run(root, "init", "-q")
	run(root, "commit", "--allow-empty", "-qm", "initial")
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(wd, root)
	if err != nil {
		t.Fatal(err)
	}
	if state := Inspect(rel); !state.Clean {
		t.Fatalf("Inspect on relative path %q returned dirty: %+v", rel, state)
	}

	if os.Geteuid() != 0 {
		// Unreadable child directory inside an outer repo must fail closed,
		// not walk up to the outer repo's .git.
		locked := filepath.Join(root, "locked")
		if err := os.Mkdir(locked, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(locked, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
		if _, err := resolveGitDirContext(context.Background(), locked); err == nil {
			t.Fatal("resolveGitDirContext walked past EACCES to outer repo")
		}
	}
}
