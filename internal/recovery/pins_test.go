package recovery

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
)

func gitAt(t *testing.T, dir, date string, args ...string) string {
	t.Helper()
	cmd := exec.Command(gittool.Path, append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid", "GIT_COMMITTER_DATE="+date)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestPrunePinsDeletesOnlyMergedOrExpiredPins(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	origin := filepath.Join(base, "origin.git")
	repo := filepath.Join(base, "repo")
	git(t, base, "init", "-q", "--bare", "-b", "main", origin)
	git(t, base, "clone", "-q", origin, repo)
	git(t, repo, "commit", "-q", "--allow-empty", "-m", "base")
	git(t, repo, "push", "-q", "origin", "main")
	git(t, repo, "remote", "set-head", "origin", "main")
	merged := git(t, repo, "rev-parse", "HEAD")
	git(t, repo, "checkout", "-q", "-b", "lane")
	git(t, repo, "commit", "-q", "--allow-empty", "-m", "unmerged")
	unmerged := git(t, repo, "rev-parse", "HEAD")
	old, recent := "2026-01-01T00:00:00Z", "2026-11-14T00:00:00Z"
	gitAt(t, repo, recent, "update-ref", "--create-reflog", "refs/hostctl/reclaimed/merged", merged)
	gitAt(t, repo, old, "update-ref", "--create-reflog", "refs/hostctl/reclaimed/old", unmerged)
	gitAt(t, repo, recent, "update-ref", "--create-reflog", "refs/hostctl/recovered/recent", unmerged)
	git(t, repo, "update-ref", "refs/hostctl/reclaimed/undated", unmerged)
	gitAt(t, repo, old, "update-ref", "--create-reflog", "refs/hostctl/reviewed", merged)
	gitAt(t, repo, old, "update-ref", "--create-reflog", "refs/heads/old-branch", unmerged)
	gitDir := filepath.Join(repo, ".git")
	now := time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)

	dry, err := PrunePins(context.Background(), gitDir, "origin", 2160*time.Hour, now, true)
	if err != nil {
		t.Fatal(err)
	}
	if dry.Pins != 4 || dry.Merged != 1 || dry.Expired != 1 || dry.Undated != 1 || dry.Pruned != 0 || dry.Default != "refs/heads/main" || dry.DefaultCommit != merged {
		t.Fatalf("dry run = %+v", dry)
	}
	if git(t, repo, "for-each-ref", "--count=9", "--format=%(refname)", "refs/hostctl/reclaimed/merged") == "" {
		t.Fatal("dry run deleted a pin")
	}
	got, err := PrunePins(context.Background(), gitDir, "origin", 2160*time.Hour, now, false)
	if err != nil {
		t.Fatal(err)
	}
	if got.Pruned != 2 {
		t.Fatalf("pruned %d, want 2: %+v", got.Pruned, got)
	}
	left := git(t, repo, "for-each-ref", "--format=%(refname)", "refs/hostctl", "refs/heads/old-branch")
	want := "refs/heads/old-branch\nrefs/hostctl/reclaimed/undated\nrefs/hostctl/recovered/recent\nrefs/hostctl/reviewed"
	if left != want {
		t.Fatalf("refs left:\n%s\nwant:\n%s", left, want)
	}

	// Without an age, only merged pins go; without a default branch, none.
	git(t, repo, "update-ref", "refs/hostctl/reclaimed/merged2", merged)
	noAge, err := PrunePins(context.Background(), gitDir, "origin", 0, now, false)
	if err != nil || noAge.Pruned != 1 || noAge.Expired != 0 {
		t.Fatalf("no-age pass = %+v %v", noAge, err)
	}
	git(t, repo, "update-ref", "refs/hostctl/reclaimed/merged3", merged)
	noRemote, err := PrunePins(context.Background(), gitDir, "upstream", 0, now, false)
	if err != nil || noRemote.Pruned != 0 || noRemote.Default != "" {
		t.Fatalf("missing remote pass = %+v %v", noRemote, err)
	}
}

// A stale remote-tracking ref is not evidence: after the remote's default
// branch is force-pushed away from a commit, a pin on it is kept even though
// the local refs/remotes/origin/main still contains it.
func TestPrunePinsUsesLiveRemoteNotStaleTrackingRef(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	origin := filepath.Join(base, "origin.git")
	repo := filepath.Join(base, "repo")
	git(t, base, "init", "-q", "--bare", "-b", "main", origin)
	git(t, base, "clone", "-q", origin, repo)
	git(t, repo, "commit", "-q", "--allow-empty", "-m", "base")
	first := git(t, repo, "rev-parse", "HEAD")
	git(t, repo, "commit", "-q", "--allow-empty", "-m", "later dropped")
	dropped := git(t, repo, "rev-parse", "HEAD")
	git(t, repo, "push", "-q", "origin", "main")
	git(t, repo, "remote", "set-head", "origin", "main")
	git(t, repo, "update-ref", "refs/hostctl/reclaimed/dropped", dropped)
	// Rewrite the remote without updating the local tracking ref.
	git(t, origin, "update-ref", "refs/heads/main", first)
	if got := git(t, repo, "rev-parse", "refs/remotes/origin/main"); got != dropped {
		t.Fatalf("tracking ref unexpectedly refreshed: %s", got)
	}
	got, err := PrunePins(context.Background(), filepath.Join(repo, ".git"), "origin", 0, time.Now(), false)
	if err != nil || got.Merged != 0 || got.Pruned != 0 || got.DefaultCommit != first {
		t.Fatalf("stale tracking ref pruned a pin: %+v %v", got, err)
	}
}

func TestPinCreatedRejectsSymlinkReflogAndValidatesHexOID(t *testing.T) {
	dir := t.TempDir()
	realLog := filepath.Join(dir, "real.log")
	line := strings.Repeat("0", 40) + " " + strings.Repeat("a", 40) + " t <t@example.invalid> 1700000000 +0000\tpin\n"
	if err := os.WriteFile(realLog, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	linkLog := filepath.Join(dir, "link.log")
	if err := os.Symlink(realLog, linkLog); err != nil {
		t.Fatal(err)
	}
	if _, _, err := pinCreated(linkLog); err == nil {
		t.Fatal("pinCreated followed symlinked reflog")
	}
	if isHexOID(strings.Repeat("z", 40)) || isHexOID("short") || !isHexOID(strings.Repeat("a", 40)) || !isHexOID(strings.Repeat("b", 64)) {
		t.Fatal("isHexOID misclassified test OIDs")
	}
}
