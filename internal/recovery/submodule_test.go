package recovery

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hostctl/internal/vcs"
)

// newSubmoduleRecovery builds a retained recovery whose submodule was
// populated after the move (Git refuses to move a populated one).
func newSubmoduleRecovery(t *testing.T) fixture {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fileProtocol := []string{"-c", "protocol.file.allow=always"}
	subOrigin := filepath.Join(base, "lib.git")
	git(t, base, "init", "-q", "--bare", "-b", "main", subOrigin)
	seed := filepath.Join(base, "lib-seed")
	git(t, base, "clone", "-q", subOrigin, seed)
	if err := os.WriteFile(filepath.Join(seed, "file.txt"), []byte("lib\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, seed, "add", "file.txt")
	git(t, seed, "commit", "-qm", "lib")
	git(t, seed, "push", "-q", "origin", "main")
	repo := filepath.Join(base, "repo")
	git(t, base, "init", "-q", "-b", "main", repo)
	git(t, repo, "commit", "--allow-empty", "-qm", "base")
	git(t, repo, append(fileProtocol, "submodule", "add", "-q", subOrigin, "sub")...)
	git(t, repo, "commit", "-qm", "add sub")
	lane := filepath.Join(base, "lane")
	git(t, repo, "worktree", "add", "-q", "-b", "lane/work", lane)
	head := git(t, lane, "rev-parse", "HEAD")
	bundle := filepath.Join(base, "salvage", "lane-"+head[:12])
	if err := os.MkdirAll(bundle, 0o700); err != nil {
		t.Fatal(err)
	}
	manifest := vcs.SalvageManifest{Schema: vcs.SalvageSchema, Worktree: lane, Branch: "lane/work", Head: head, CreatedAt: "2026-10-15T00:00:00Z", PatchSHA256: sum(nil)}
	data, _ := json.Marshal(manifest)
	if err := os.WriteFile(filepath.Join(bundle, "manifest.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundle, vcs.RetainedRecoveryMarker), markerContent, 0o600); err != nil {
		t.Fatal(err)
	}
	recovery := filepath.Join(bundle, "worktree")
	git(t, repo, "worktree", "move", lane, recovery)
	git(t, recovery, append(fileProtocol, "submodule", "update", "-q", "--init")...)
	return fixture{repo: repo, bundle: bundle, recovery: recovery, branch: "lane/work"}
}

func TestRemoveReleasesRegenerableSubmodules(t *testing.T) {
	fx := newSubmoduleRecovery(t)
	if err := Remove(context.Background(), fx.recovery); err != nil {
		t.Fatalf("regenerable submodule kept the recovery: %v", err)
	}
	if _, err := os.Lstat(fx.recovery); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("recovery still present: %v", err)
	}
	if strings.Contains(git(t, fx.repo, "worktree", "list"), fx.recovery) {
		t.Fatal("worktree still registered")
	}
	git(t, fx.repo, "rev-parse", "--verify", "refs/heads/"+fx.branch)
}

func TestRemoveKeepsRecoveryWithUniqueSubmoduleWork(t *testing.T) {
	fx := newSubmoduleRecovery(t)
	sub := filepath.Join(fx.recovery, "sub")
	if err := os.WriteFile(filepath.Join(sub, "file.txt"), []byte("unpushed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, sub, "commit", "-qam", "unpushed")
	git(t, fx.recovery, "add", "sub")
	git(t, fx.recovery, "commit", "-qm", "record unpushed")
	admin := git(t, fx.recovery, "rev-parse", "--absolute-git-dir")
	err := Remove(context.Background(), fx.recovery)
	if err == nil || !strings.Contains(err.Error(), "submodule release withheld, nothing changed") {
		t.Fatalf("unique submodule commit did not keep the recovery: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(sub, ".git")); err != nil {
		t.Fatalf("submodule link removed: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(admin, "modules", "sub")); err != nil {
		t.Fatalf("module repository removed: %v", err)
	}
}
