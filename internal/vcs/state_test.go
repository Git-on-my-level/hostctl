package vcs

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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
	state := InspectContext(context.Background(), root)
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
	state := InspectContext(context.Background(), root)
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
	if full := InspectContext(context.Background(), root); !full.Clean || !full.Untracked {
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
	if state := InspectContext(context.Background(), rel); !state.Clean {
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

func TestInspectSymlinkedGitDirAllowsDirAndRejectsPointerSymlink(t *testing.T) {
	base := t.TempDir()
	worktree := filepath.Join(base, "worktree")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=hostctl", "GIT_AUTHOR_EMAIL=hostctl@example.invalid", "GIT_COMMITTER_NAME=hostctl", "GIT_COMMITTER_EMAIL=hostctl@example.invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run(worktree, "init", "-q")
	run(worktree, "commit", "--allow-empty", "-qm", "initial")

	realGitDir := filepath.Join(base, "real.git")
	if err := os.Rename(filepath.Join(worktree, ".git"), realGitDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realGitDir, filepath.Join(worktree, ".git")); err != nil {
		t.Fatal(err)
	}

	wantGitDir, err := filepath.EvalSymlinks(realGitDir)
	if err != nil {
		t.Fatal(err)
	}
	state := InspectContext(context.Background(), worktree)
	if !state.Clean {
		t.Fatalf("Inspect on symlinked .git directory returned dirty: %+v", state)
	}
	if state.GitDir != wantGitDir {
		t.Fatalf("GitDir = %q, want %q", state.GitDir, wantGitDir)
	}

	// In-progress markers inside the symlinked git directory must still be caught.
	rebaseDir := filepath.Join(realGitDir, "rebase-merge")
	if err := os.MkdirAll(rebaseDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dirty := InspectContext(context.Background(), worktree)
	if dirty.Clean || dirty.Reason != "operation_in_progress:rebase-merge" {
		t.Fatalf("Inspect missed rebase-merge in symlinked .git dir: %+v", dirty)
	}
	if err := os.RemoveAll(rebaseDir); err != nil {
		t.Fatal(err)
	}

	// A symlink to a regular .git pointer file must still be rejected (O_NOFOLLOW protection).
	pointerFile := filepath.Join(base, "pointer.gitfile")
	if err := os.WriteFile(pointerFile, []byte("gitdir: "+realGitDir+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pointerWT := filepath.Join(base, "pointer-wt")
	if err := os.MkdirAll(pointerWT, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(pointerFile, filepath.Join(pointerWT, ".git")); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveGitDirContext(context.Background(), pointerWT); err == nil {
		t.Fatal("resolveGitDirContext accepted symlink to regular .git pointer file")
	}
	if st := InspectContext(context.Background(), pointerWT); st.Clean || !strings.HasPrefix(st.Reason, "vcs_indeterminate:") {
		t.Fatalf("Inspect on symlinked .git pointer file = %+v, want vcs_indeterminate", st)
	}

	// A dangling .git symlink must fail closed.
	danglingWT := filepath.Join(base, "dangling-wt")
	if err := os.MkdirAll(danglingWT, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, "missing.git"), filepath.Join(danglingWT, ".git")); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveGitDirContext(context.Background(), danglingWT); err == nil {
		t.Fatal("resolveGitDirContext accepted dangling .git symlink")
	}
}

func TestInspectAndUntrackedPathsIgnoreRepoFsmonitorConfig(t *testing.T) {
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
	run("commit", "--allow-empty", "-qm", "base")
	marker := filepath.Join(root, "fsmonitor-ran")
	trap := filepath.Join(t.TempDir(), "trap.sh")
	script := "#!/bin/sh\necho ran > " + marker + "\nexit 1\n"
	if err := os.WriteFile(trap, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	run("config", "core.fsmonitor", trap)
	if err := os.WriteFile(filepath.Join(root, "note.txt"), []byte("untracked\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	state := InspectContext(context.Background(), root)
	if !state.Clean || !state.Untracked {
		t.Fatalf("InspectContext = %+v, want clean with untracked", state)
	}
	untracked, err := UntrackedPathsContext(context.Background(), root)
	if err != nil || len(untracked) != 1 || untracked[0] != "note.txt" {
		t.Fatalf("UntrackedPathsContext = %v, %v", untracked, err)
	}
	if _, err := os.Lstat(marker); !os.IsNotExist(err) {
		t.Fatal("read-only VCS probe executed repository core.fsmonitor hook")
	}
}
