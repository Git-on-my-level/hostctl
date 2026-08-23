package vcs

import (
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
