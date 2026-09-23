package darwinapfs

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hostctl/internal/storage/model"
)

// ignoredCopiesFixture is a linked worktree with a committed ignore rule for
// app/.env and app/.dev.env, plus the primary checkout it belongs to.
func ignoredCopiesFixture(t *testing.T) (primary, worktree string) {
	t.Helper()
	worktree = newLinkedWorktreeProbeFixture(t)
	primary = filepath.Join(filepath.Dir(worktree), "main")
	writeFixtureFile(t, filepath.Join(primary, ".gitignore"), "app/.env\napp/.dev.env\n")
	if err := os.MkdirAll(filepath.Join(primary, "app"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFixtureFile(t, filepath.Join(primary, "app", "main.txt"), "source\n")
	gitRun(t, primary, "add", ".gitignore", "app/main.txt")
	gitRun(t, primary, "commit", "-qm", "ignore env")
	gitRun(t, primary, "push", "-q", "origin", "HEAD:refs/heads/main")
	gitRun(t, worktree, "merge", "-q", "--ff-only", "main")
	gitRun(t, worktree, "push", "-q", "origin", "HEAD:refs/heads/topic")
	return primary, worktree
}

func writeFixtureFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func probeWithCopies(worktree string, judged bool) model.ApplySafety {
	return New().ProbeWorktreeApplySafetyOptions(context.Background(), worktree, model.WorktreeSafetyOptions{Remote: "origin", Judged: judged, IgnoredCopiesOfPrimary: true})
}

func TestIgnoredCredentialIdenticalToPrimaryDoesNotKeepWorktree(t *testing.T) {
	requireDarwinProbeTools(t)
	primary, worktree := ignoredCopiesFixture(t)
	writeFixtureFile(t, filepath.Join(primary, "app", ".env"), "TOKEN=shared\n")
	writeFixtureFile(t, filepath.Join(worktree, "app", ".env"), "TOKEN=shared\n")

	if verdict := New().ProbeWorktreeApplySafety(worktree, "origin"); verdict.Safe || verdict.Code != "ignored_credential_marker" {
		t.Fatalf("without the opt-in the credential must still refuse: %+v", verdict)
	}
	for _, judged := range []bool{false, true} {
		if verdict := probeWithCopies(worktree, judged); !verdict.Safe {
			t.Fatalf("judged=%v: identical copy of primary refused: %+v", judged, verdict)
		}
	}
}

func TestIgnoredCredentialThatDiffersFromPrimaryStillKeepsWorktree(t *testing.T) {
	requireDarwinProbeTools(t)
	primary, worktree := ignoredCopiesFixture(t)
	writeFixtureFile(t, filepath.Join(primary, "app", ".env"), "TOKEN=primary\n")
	writeFixtureFile(t, filepath.Join(worktree, "app", ".env"), "TOKEN=unique\n")
	if verdict := probeWithCopies(worktree, true); verdict.Safe || verdict.Code != "ignored_credential_marker" {
		t.Fatalf("a credential unique to the worktree was waived: %+v", verdict)
	}
}

func TestIgnoredCredentialAbsentFromPrimaryStillKeepsWorktree(t *testing.T) {
	requireDarwinProbeTools(t)
	_, worktree := ignoredCopiesFixture(t)
	writeFixtureFile(t, filepath.Join(worktree, "app", ".env"), "TOKEN=only-here\n")
	if verdict := probeWithCopies(worktree, true); verdict.Safe || verdict.Code != "ignored_credential_marker" {
		t.Fatalf("a credential with no primary counterpart was waived: %+v", verdict)
	}
}

func TestIgnoredCopyOfPrimaryRefusesPrimarySymlinkToCandidate(t *testing.T) {
	root := t.TempDir()
	candidate := filepath.Join(root, "worktree")
	primary := filepath.Join(root, "main")
	if err := os.MkdirAll(filepath.Join(candidate, "app"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(primary, "app"), 0o755); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(candidate, "app", ".env")
	writeFixtureFile(t, secret, "TOKEN=only-copy\n")
	if err := os.Symlink(secret, filepath.Join(primary, "app", ".env")); err != nil {
		t.Fatal(err)
	}
	if ignoredCopyOfPrimary(context.Background(), candidate, primary, "app/.env") {
		t.Fatal("a primary symlink onto the candidate must not waive the credential")
	}
}

func TestIgnoredCredentialSymlinkOutsideTreeHoldsNothingUnique(t *testing.T) {
	requireDarwinProbeTools(t)
	primary, worktree := ignoredCopiesFixture(t)
	writeFixtureFile(t, filepath.Join(primary, "app", ".env"), "TOKEN=primary\n")
	if err := os.Symlink(filepath.Join(primary, "app", ".env"), filepath.Join(worktree, "app", ".env")); err != nil {
		t.Fatal(err)
	}
	if verdict := New().ProbeJudgedWorktreeApplySafety(worktree); verdict.Safe {
		t.Fatalf("without the opt-in a credential-named symlink must still refuse: %+v", verdict)
	}
	if verdict := probeWithCopies(worktree, true); !verdict.Safe {
		t.Fatalf("symlink to a credential outside the tree refused: %+v", verdict)
	}
}

func TestDotProfileEnvIsACredentialMarker(t *testing.T) {
	requireDarwinProbeTools(t)
	primary, worktree := ignoredCopiesFixture(t)
	writeFixtureFile(t, filepath.Join(worktree, "app", ".dev.env"), "API_KEY=only-here\n")
	// A judged reclaim waives unknown ignored content, so a profile env file
	// must be recognised as a credential or it would be deleted silently.
	if verdict := New().ProbeJudgedWorktreeApplySafety(worktree); verdict.Safe || verdict.Code != "ignored_credential_marker" || !strings.Contains(verdict.Detail, ".dev.env") {
		t.Fatalf("judged probe did not protect app/.dev.env: %+v", verdict)
	}
	writeFixtureFile(t, filepath.Join(primary, "app", ".dev.env"), "API_KEY=only-here\n")
	if verdict := probeWithCopies(worktree, true); !verdict.Safe {
		t.Fatalf("identical app/.dev.env refused: %+v", verdict)
	}
}

func TestIgnoredCopiesWithoutAPrimaryCheckoutWaivesNothing(t *testing.T) {
	requireDarwinProbeTools(t)
	root := t.TempDir()
	bare := filepath.Join(root, "repo.git")
	seed := filepath.Join(root, "seed")
	worktree := filepath.Join(root, "worktree")
	gitRun(t, root, "init", "--bare", "-q", "-b", "main", bare)
	gitRun(t, root, "init", "-q", "-b", "main", seed)
	gitRun(t, seed, "config", "user.name", "hostctl-test")
	gitRun(t, seed, "config", "user.email", "hostctl@example.invalid")
	writeFixtureFile(t, filepath.Join(seed, "tracked.txt"), "tracked\n")
	gitRun(t, seed, "add", "tracked.txt")
	gitRun(t, seed, "commit", "-qm", "seed")
	gitRun(t, seed, "push", "-q", bare, "HEAD:refs/heads/main")
	gitRun(t, bare, "worktree", "add", "-q", "-b", "topic", worktree)
	gitRun(t, worktree, "push", "-q", bare, "HEAD:refs/heads/topic")
	// Opting in must not refuse a tree that holds nothing needing a waiver.
	if verdict := probeWithCopies(worktree, true); !verdict.Safe {
		t.Fatalf("opting in refused a bare-backed tree with no ignored content: %+v", verdict)
	}
	writeFixtureFile(t, filepath.Join(worktree, ".env"), "TOKEN=x\n")
	exclude := filepath.Join(bare, "info", "exclude")
	if err := os.MkdirAll(filepath.Dir(exclude), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFixtureFile(t, exclude, ".env\n")
	if verdict := probeWithCopies(worktree, true); verdict.Safe || verdict.Code != "ignored_credential_marker" {
		t.Fatalf("with no confirmable primary the credential must keep its veto: %+v", verdict)
	}
}

// Some hosts mark the primary checkout core.bare=true so it acts as a hub for
// linked worktrees. Its files are still durable and outside the candidate.
func TestIgnoredCopiesAcceptPrimaryMarkedBare(t *testing.T) {
	requireDarwinProbeTools(t)
	primary, worktree := ignoredCopiesFixture(t)
	writeFixtureFile(t, filepath.Join(primary, "app", ".dev.env"), "API_KEY=shared\n")
	writeFixtureFile(t, filepath.Join(worktree, "app", ".dev.env"), "API_KEY=shared\n")
	gitRun(t, primary, "config", "core.bare", "true")
	if verdict := probeWithCopies(worktree, true); !verdict.Safe {
		t.Fatalf("a core.bare primary was not accepted as the reference: %+v", verdict)
	}
}
