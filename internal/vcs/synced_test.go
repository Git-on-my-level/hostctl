package vcs

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// fixtureGit prefers the system git so fixture setup bypasses any wrapper
// earlier in PATH; the code under test still resolves git the way production
// does.
func fixtureGit() string {
	if _, err := os.Stat("/usr/bin/git"); err == nil {
		return "/usr/bin/git"
	}
	return "git"
}

func gitFixture(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command(fixtureGit(), args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=hostctl", "GIT_AUTHOR_EMAIL=hostctl@example.invalid",
		"GIT_COMMITTER_NAME=hostctl", "GIT_COMMITTER_EMAIL=hostctl@example.invalid",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// syncedFixture returns a working clone whose origin is a local bare repo,
// with one pushed commit on main.
func syncedFixture(t *testing.T) (clone, origin string) {
	t.Helper()
	root := t.TempDir()
	origin = filepath.Join(root, "origin.git")
	clone = filepath.Join(root, "clone")
	gitFixture(t, root, "init", "-q", "--bare", "-b", "main", origin)
	gitFixture(t, root, "clone", "-q", origin, clone)
	gitFixture(t, clone, "commit", "--allow-empty", "-qm", "one")
	gitFixture(t, clone, "push", "-q", "origin", "main")
	return clone, origin
}

func TestSyncedPassesWhenHeadIsAdvertised(t *testing.T) {
	clone, _ := syncedFixture(t)
	verdict := Synced(clone, "origin")
	if verdict.Status != SyncPassed {
		t.Fatalf("pushed head did not pass: %+v", verdict)
	}
}

func TestSyncedPassesWhenRemoteIsAheadButContainsHead(t *testing.T) {
	clone, origin := syncedFixture(t)
	root := t.TempDir()
	other := filepath.Join(root, "other")
	gitFixture(t, root, "clone", "-q", origin, other)
	gitFixture(t, other, "commit", "--allow-empty", "-qm", "two")
	gitFixture(t, other, "push", "-q", "origin", "main")
	// The clone's head is an ancestor of the advertised tip, but the tip's
	// object is absent locally, so containment is unanswerable without a
	// fetch the gate must not perform.
	verdict := Synced(clone, "origin")
	if verdict.Status != SyncIndeterminate {
		t.Fatalf("unresolvable advertised tip was not indeterminate: %+v", verdict)
	}
	gitFixture(t, clone, "fetch", "-q", "origin")
	verdict = Synced(clone, "origin")
	if verdict.Status != SyncPassed {
		t.Fatalf("contained head did not pass once the tip resolved: %+v", verdict)
	}
}

func TestSyncedFailsOnLocalOnlyCommit(t *testing.T) {
	clone, _ := syncedFixture(t)
	gitFixture(t, clone, "commit", "--allow-empty", "-qm", "local-only")
	verdict := Synced(clone, "origin")
	if verdict.Status != SyncFailed {
		t.Fatalf("an unpushed commit did not fail the gate: %+v", verdict)
	}
}

func TestSyncedDetachedHeadFollowsAdvertisedContainment(t *testing.T) {
	clone, _ := syncedFixture(t)
	// Detached at the pushed tip: the commit is an advertised remote tip, so
	// removal loses nothing and the gate passes.
	gitFixture(t, clone, "checkout", "-q", "--detach", "HEAD")
	if verdict := Synced(clone, "origin"); verdict.Status != SyncPassed {
		t.Fatalf("a detached head at an advertised tip did not pass: %+v", verdict)
	}
	// Detached at a commit no advertised ref contains: the gate fails.
	gitFixture(t, clone, "checkout", "-q", "--detach", "HEAD")
	gitFixture(t, clone, "commit", "--allow-empty", "-qm", "detached-local-only")
	gitFixture(t, clone, "checkout", "-q", "--detach", "HEAD")
	verdict := Synced(clone, "origin")
	if verdict.Status != SyncFailed {
		t.Fatalf("a detached local-only head did not fail the gate: %+v", verdict)
	}
}

func TestSyncedIsIndeterminateWhenRemoteIsGone(t *testing.T) {
	clone, origin := syncedFixture(t)
	if err := os.RemoveAll(origin); err != nil {
		t.Fatal(err)
	}
	verdict := Synced(clone, "origin")
	if verdict.Status != SyncIndeterminate {
		t.Fatalf("an unreachable remote was not indeterminate: %+v", verdict)
	}
}

func TestSyncedIsIndeterminateWithoutARemoteName(t *testing.T) {
	clone, _ := syncedFixture(t)
	if verdict := Synced(clone, ""); verdict.Status != SyncIndeterminate {
		t.Fatalf("an unnamed remote was not indeterminate: %+v", verdict)
	}
}

func TestInspectReportsUntrackedWithoutDirtying(t *testing.T) {
	clone, _ := syncedFixture(t)
	if err := os.WriteFile(filepath.Join(clone, "scratch.txt"), []byte("private"), 0o600); err != nil {
		t.Fatal(err)
	}
	state := InspectContext(context.Background(), clone)
	if !state.Clean || !state.Untracked {
		t.Fatalf("untracked file should leave the tree clean but be reported: %+v", state)
	}
}

func TestSyncedNeverUsesReplacementOrGraftContainment(t *testing.T) {
	for _, kind := range []string{"replacement", "graft"} {
		t.Run(kind, func(t *testing.T) {
			clone, _ := syncedFixture(t)
			base, err := gitOutContext(context.Background(), clone, "rev-parse", "HEAD")
			if err != nil {
				t.Fatal(err)
			}
			gitFixture(t, clone, "checkout", "-q", "--orphan", "unique")
			gitFixture(t, clone, "commit", "--allow-empty", "-qm", "unpublished orphan")
			head, err := gitOutContext(context.Background(), clone, "rev-parse", "HEAD")
			if err != nil {
				t.Fatal(err)
			}
			gitFixture(t, clone, "checkout", "-q", "--detach", head)
			gitFixture(t, clone, "branch", "-D", "unique")
			if kind == "replacement" {
				gitFixture(t, clone, "replace", "--graft", base, head)
			} else {
				if err := os.WriteFile(filepath.Join(clone, ".git", "info", "grafts"), []byte(base+" "+head+"\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			gitFixture(t, clone, "merge-base", "--is-ancestor", head, base)
			if v := Synced(clone, "origin"); v.Status != SyncFailed {
				t.Fatalf("fabricated containment passed: %+v", v)
			}
		})
	}
}

func TestSymbolicRefFailureIsNotDetached(t *testing.T) {
	clone, _ := syncedFixture(t)
	if err := os.WriteFile(filepath.Join(clone, ".git", "HEAD"), []byte("broken HEAD\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if v := Synced(clone, "origin"); v.Status != SyncIndeterminate {
		t.Fatalf("failed symbolic-ref misclassified: %+v", v)
	}
}

func TestIsHexOIDRejectsNonOIDText(t *testing.T) {
	sha1 := "0123456789abcdef0123456789abcdef01234567"
	sha256 := sha1 + "0123456789abcdef01234567"
	for _, valid := range []string{sha1, sha256} {
		if !isHexOID(valid) {
			t.Fatalf("isHexOID rejected valid OID %q", valid)
		}
	}
	for _, invalid := range []string{"", "Warning:", "012345", sha1[:39] + "g", sha1 + "0"} {
		if isHexOID(invalid) {
			t.Fatalf("isHexOID accepted invalid string %q", invalid)
		}
	}
}

func TestResolvableCommitsEmptyTipsReturnsNilWithoutError(t *testing.T) {
	resolvable, unresolvable, err := resolvableCommitsContext(context.Background(), t.TempDir(), map[string]struct{}{})
	if err != nil || len(resolvable) != 0 || unresolvable != 0 {
		t.Fatalf("resolvableCommitsContext(empty) = (%v, %d, %v), want (nil, 0, nil)", resolvable, unresolvable, err)
	}
}
