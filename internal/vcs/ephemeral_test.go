package vcs

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestEphemeralReclaimArchivesOnlyBoundedLocalWork(t *testing.T) {
	root, repo, git := salvageFixture(t)
	archive := filepath.Join(root, "archive")
	git("-C", repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	clean := filepath.Join(root, "clean")
	git("-C", repo, "worktree", "add", "--detach", clean)
	clear := func(context.Context, string) error { return nil }
	got, err := RemoveEphemeralWorktreeContext(context.Background(), clean, archive, time.Now(), clear)
	if err != nil || !got.Removed || got.Bundle != "" {
		t.Fatalf("clean removal = %+v, %v", got, err)
	}
	if _, err := os.Stat(archive); !os.IsNotExist(err) {
		t.Fatalf("clean removal created a salvage root: %v", err)
	}

	dirty := filepath.Join(root, "dirty")
	git("-C", repo, "worktree", "add", "--detach", dirty)
	git("-C", dirty, "commit", "--allow-empty", "-m", "local")
	head := strings.TrimSpace(git("-C", dirty, "rev-parse", "HEAD"))
	git("-C", dirty, "remote", "add", "origin", "https://example.invalid/source.git")
	write := func(rel, body string) {
		t.Helper()
		path := filepath.Join(dirty, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git("-C", dirty, "update-index", "--assume-unchanged", "tracked.txt")
	write("tracked.txt", "local edit\n")
	write("note.txt", "one small draft")
	write("node_modules/pkg/cache", "generated")
	write("build/stamps", "ignored")
	large, err := os.Create(filepath.Join(dirty, "oversize.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if err := large.Truncate(maxEphemeralUntrackedBytes + 1); err != nil {
		t.Fatal(err)
	}
	if err := large.Close(); err != nil {
		t.Fatal(err)
	}

	busy := errors.New("new handle after archive")
	refused, err := RemoveEphemeralWorktreeContext(context.Background(), dirty, archive, time.Now(), func(_ context.Context, admin string) error {
		if admin == "" {
			t.Fatal("registered worktree administrative path was not passed to handle check")
		}
		return busy
	})
	if !errors.Is(err, busy) || refused.Removed || refused.Bundle == "" {
		t.Fatalf("post-archive handle refusal = %+v, %v", refused, err)
	}
	if flags := git("-C", dirty, "ls-files", "-v", "tracked.txt"); !strings.HasPrefix(flags, "h ") {
		t.Fatalf("archive modified the live index flags: %q", flags)
	}
	got, err = RemoveEphemeralWorktreeContext(context.Background(), dirty, archive, time.Now(), clear)
	if err != nil || !got.Removed || got.Bundle == "" || got.Pin == "" {
		t.Fatalf("dirty removal = %+v, %v", got, err)
	}
	if pinned := strings.TrimSpace(git("-C", repo, "rev-parse", got.Pin)); pinned != head {
		t.Fatalf("HEAD pin = %s, want %s", pinned, head)
	}
	for _, path := range []string{dirty, filepath.Join(got.Bundle, "worktree"), filepath.Join(got.Bundle, "untracked", "oversize.bin"), filepath.Join(got.Bundle, "untracked", "node_modules"), filepath.Join(got.Bundle, "untracked", "build")} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Errorf("unexpected retained path %s: %v", path, err)
		}
	}
	read := func(rel string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(got.Bundle, rel))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	var manifest SalvageManifest
	if err := json.Unmarshal([]byte(read("manifest.json")), &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.Head != head || manifest.HeadPin != got.Pin || manifest.Origin != "https://example.invalid/source.git" || len(manifest.CaptureNotes) == 0 {
		t.Fatalf("manifest = %+v", manifest)
	}
	if patch, draft := read("tracked.patch"), read("untracked/note.txt"); !strings.Contains(patch, "+local edit") || draft != "one small draft" {
		t.Fatalf("patch=%q draft=%q", patch, draft)
	}
}

func TestEphemeralReclaimSalvagesBrokenLeftover(t *testing.T) {
	root, _, _ := salvageFixture(t)
	path := filepath.Join(root, "orphan")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	for rel, body := range map[string]string{".git": "gitdir: ../gone/.git/worktrees/orphan\n", "draft.txt": "local fallback"} {
		if err := os.WriteFile(filepath.Join(path, rel), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	result, err := RemoveEphemeralWorktreeContext(context.Background(), path, filepath.Join(root, "archive"), time.Now(), func(context.Context, string) error { return nil })
	if err != nil || !result.Removed || result.Pin != "" {
		t.Fatalf("orphan removal = %+v, %v", result, err)
	}
	if draft, err := os.ReadFile(filepath.Join(result.Bundle, "untracked", "draft.txt")); err != nil || string(draft) != "local fallback" {
		t.Fatalf("fallback draft = %q, %v", draft, err)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("leftover was retained: %v", err)
	}
}

func TestEphemeralCleanSubmoduleNeedsNoArchive(t *testing.T) {
	root, repo, git := salvageFixture(t)
	submodule := filepath.Join(root, "submodule")
	git("init", "-b", "main", submodule)
	git("-C", submodule, "commit", "--allow-empty", "-m", "submodule base")
	git("-C", repo, "-c", "protocol.file.allow=always", "submodule", "add", submodule, "module")
	git("-C", repo, "commit", "-m", "record submodule")
	git("-C", repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	tree := filepath.Join(root, "linked")
	git("-C", repo, "worktree", "add", "--detach", tree)
	git("-C", tree, "-c", "protocol.file.allow=always", "submodule", "update", "--init")
	if linked, sub, err := WorktreeGitFileContext(context.Background(), filepath.Join(tree, "module")); err != nil || linked || !sub {
		t.Fatalf("initialized linked-worktree submodule classified as linked=%t submodule=%t err=%v", linked, sub, err)
	}
	archive := filepath.Join(root, "archive")
	result, err := RemoveEphemeralWorktreeContext(context.Background(), tree, archive, time.Now(), func(context.Context, string) error { return nil })
	if err != nil || !result.Removed || result.Bundle != "" {
		t.Fatalf("clean submodule removal = %+v, %v", result, err)
	}
	if _, err := os.Lstat(archive); !os.IsNotExist(err) {
		t.Fatalf("clean submodule created a salvage root: %v", err)
	}
}

func TestSubmoduleLinkedWorktreeNotMisclassifiedAsSubmodule(t *testing.T) {
	cases := []struct {
		gitdir string
		want   bool
	}{
		{"/repo/.git/worktrees/wt1", false},
		{"/repo/.git/modules/sub", true},
		{"/repo/.git/modules/worktrees", true},
		{"/repo/.git/modules/sub/modules/inner", true},
		{"/repo/.git/worktrees/wt1/modules/sub", true},
		{"/repo/.git/modules/sub/worktrees/linked", false},
		{"/repo/.git/modules/sub/worktrees/linked/modules/inner", true},
	}
	for _, tc := range cases {
		if got := submoduleGitDir(tc.gitdir); got != tc.want {
			t.Errorf("submoduleGitDir(%q) = %t, want %t", tc.gitdir, got, tc.want)
		}
	}

	root, repo, git := salvageFixture(t)
	submodule := filepath.Join(root, "submodule")
	git("init", "-b", "main", submodule)
	git("-C", submodule, "commit", "--allow-empty", "-m", "submodule base")
	git("-C", repo, "-c", "protocol.file.allow=always", "submodule", "add", submodule, "module")
	git("-C", repo, "commit", "-m", "record submodule")
	subWt := filepath.Join(root, "sub-wt")
	git("-C", filepath.Join(repo, "module"), "worktree", "add", "--detach", subWt)
	if linked, sub, err := WorktreeGitFileContext(context.Background(), subWt); err != nil || !linked || sub {
		t.Fatalf("submodule linked worktree classified as linked=%t submodule=%t err=%v", linked, sub, err)
	}
}

func TestEphemeralReclaimRefusesPostCaptureEdits(t *testing.T) {
	root, repo, git := salvageFixture(t)
	archive := filepath.Join(root, "archive")
	git("-C", repo, "update-ref", "refs/remotes/origin/main", "HEAD")

	// Clean worktree edited after capture before removal must be refused.
	clean := filepath.Join(root, "clean-raced")
	git("-C", repo, "worktree", "add", "--detach", clean)
	got, err := RemoveEphemeralWorktreeContext(context.Background(), clean, archive, time.Now(), func(context.Context, string) error {
		return os.WriteFile(filepath.Join(clean, "tracked.txt"), []byte("late edit\n"), 0o600)
	})
	if err == nil || got.Removed {
		t.Fatalf("clean worktree with post-capture edit was removed: %+v, %v", got, err)
	}
	if _, statErr := os.Stat(clean); statErr != nil {
		t.Fatalf("refused clean worktree missing: %v", statErr)
	}

	// Dirty worktree whose tracked file changes after patch capture must be refused.
	dirty := filepath.Join(root, "dirty-raced")
	git("-C", repo, "worktree", "add", "--detach", dirty)
	if err := os.WriteFile(filepath.Join(dirty, "tracked.txt"), []byte("v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = RemoveEphemeralWorktreeContext(context.Background(), dirty, archive, time.Now(), func(context.Context, string) error {
		return os.WriteFile(filepath.Join(dirty, "tracked.txt"), []byte("v2\n"), 0o600)
	})
	if err == nil || got.Removed {
		t.Fatalf("dirty worktree with post-capture tracked edit was removed: %+v, %v", got, err)
	}

	// Dirty worktree whose archived untracked file changes after capture must be refused.
	untracked := filepath.Join(root, "untracked-raced")
	git("-C", repo, "worktree", "add", "--detach", untracked)
	if err := os.WriteFile(filepath.Join(untracked, "draft.txt"), []byte("v1"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = RemoveEphemeralWorktreeContext(context.Background(), untracked, archive, time.Now(), func(context.Context, string) error {
		return os.WriteFile(filepath.Join(untracked, "draft.txt"), []byte("v2"), 0o600)
	})
	if err == nil || got.Removed {
		t.Fatalf("worktree with post-capture untracked edit was removed: %+v, %v", got, err)
	}
}

func TestEphemeralReclaimFailsClosedOnIndeterminateRegistryProbe(t *testing.T) {
	root, repo, git := salvageFixture(t)
	git("-C", repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	wt := filepath.Join(root, "wt")
	git("-C", repo, "worktree", "add", "--detach", wt)

	// A canceled context makes the registry probe indeterminate. Removal must
	// fail closed rather than falling back to orphan filesystem deletion.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got, err := RemoveEphemeralWorktreeContext(ctx, wt, filepath.Join(root, "archive"), time.Now(), func(context.Context, string) error { return nil })
	if err == nil || got.Removed {
		t.Fatalf("indeterminate registry probe removed worktree: %+v, %v", got, err)
	}
	if _, statErr := os.Stat(wt); statErr != nil {
		t.Fatalf("worktree disappeared after fail-closed refusal: %v", statErr)
	}
}
