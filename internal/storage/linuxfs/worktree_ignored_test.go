package linuxfs

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"hostctl/internal/storage/model"
	"hostctl/internal/vcs/gittool"
)

func TestPortableIgnoredAdmissionUsesNativeGitAndPrimaryCopies(t *testing.T) {
	root := t.TempDir()
	primary := filepath.Join(root, "primary")
	candidate := filepath.Join(root, "candidate")
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command(gittool.Path, append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	run(root, "init", "-q", primary)
	run(primary, "commit", "--allow-empty", "-qm", "base")
	run(primary, "worktree", "add", "-qb", "candidate", candidate)
	write := func(path string, data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(primary, ".git", "info", "exclude"), "private.local\n.env\n")
	// An empty Linux adapter deliberately has no platform runner/constructor:
	// only the shared native Git and filesystem policy may execute here.
	a := &Adapter{}
	if v := a.ProbeWorktreeIgnoredContent(context.Background(), candidate, false); !v.Safe {
		t.Fatalf("clean native worktree not read: %+v", v)
	}
	private := filepath.Join(candidate, "private.local")
	write(private, "unique source\n")
	if v := a.ProbeWorktreeIgnoredContent(context.Background(), candidate, false); v.Safe || v.Code != "ignored_content_not_allowlisted" {
		t.Fatalf("unique ignored bytes admitted: %+v", v)
	}
	write(filepath.Join(primary, "private.local"), "unique source\n")
	if v := a.ProbeWorktreeIgnoredContent(context.Background(), candidate, true); !v.Safe {
		t.Fatalf("native exact primary proof refused: %+v", v)
	}
	write(filepath.Join(primary, "private.local"), "different source\n")
	if v := a.ProbeWorktreeIgnoredContent(context.Background(), candidate, true); v.Safe {
		t.Fatalf("stale primary proof reused: %+v", v)
	}
	if err := os.Remove(private); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(candidate, ".env"), "fixture credential marker\n")
	if v := a.ProbeWorktreeIgnoredContent(context.Background(), candidate, false); v.Safe || v.Code != "ignored_credential_marker" {
		t.Fatalf("credential veto lost: %+v", v)
	}
	var counts model.IgnoredDiscardCounts
	disposable := model.WithIgnoredSalvage(context.Background(), model.IgnoredSalvagePolicy{DiscardDisposable: true, Discarded: &counts})
	if err := os.Symlink(filepath.Join(root, "missing-external"), filepath.Join(candidate, "private.local")); err != nil {
		t.Fatal(err)
	}
	if v := a.ProbeWorktreeIgnoredContent(disposable, candidate, false); !v.Safe {
		t.Fatalf("ephemeral disposal reader refused: %+v", v)
	}
	if counts.Credentials != 1 || counts.Symlinks != 1 {
		t.Fatalf("disposal counts %+v", counts)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if v := a.ProbeWorktreeIgnoredContent(ctx, candidate, true); v.Safe || v.Code != "worktree_probe_timeout" {
		t.Fatalf("cancellation admitted unknown read: %+v", v)
	}
	if v := a.ProbeWorktreeIgnoredContent(context.Background(), filepath.Join(root, "absent"), false); v.Safe || v.Code != "worktree_registration_indeterminate" {
		t.Fatalf("missing native authority admitted: %+v", v)
	}
	// Read support cannot silently promote Linux's unsupported mutation.
	cap := a.Capabilities(nil, nil, time.Now())["worktree_reclaim"]
	if cap.Executable || cap.Status != "unavailable" || cap.Constraints["ignored_content_admission"].Basis != "implementation" {
		t.Fatalf("reader promoted unsupported Linux mutation or hid assurance: %+v", cap)
	}
}
