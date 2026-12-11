package configsource

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/contract"
)

func TestPrivateReviewedRefSurvivesSharedWidePruneFetch(t *testing.T) {
	remote := newRemote(t, "linux:ONE")
	old := refValue(t, remote, "HEAD")
	git(t, remote, "commit", "--allow-empty", "-m", "reviewed advance")
	git(t, remote, "branch", "hostctl-reviewed", old)
	paths := testPaths(filepath.Join(t.TempDir(), "managed"))
	initial, err := Init(paths, remote, "main", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	reviewed := *initial.AppliedCommit
	// Simulate the retained marker from an already-migrated installation.
	git(t, paths.Checkout, "update-ref", legacyReviewedRef, reviewed)
	linked := filepath.Join(t.TempDir(), "linked\nworktree fake")
	git(t, paths.Checkout, "worktree", "add", "--detach", linked, "HEAD")
	git(t, linked, "fetch", "--prune", "origin", "+refs/heads/*:refs/remotes/origin/*")
	if got := refValue(t, paths.Checkout, legacyReviewedRef); got != old {
		t.Fatalf("incident not reproduced: legacy=%s want=%s", got, old)
	}
	assertReadyReviewed(t, paths, reviewed)
	status := Inspect(paths, nil)
	assertWarning(t, status.Warnings, "config_source_reserved_ref_collision", true)
	assertWarning(t, status.Warnings, "config_source_linked_worktrees", true)
	for _, warning := range status.Warnings {
		if warning.Code == "config_source_linked_worktrees" && warning.Details["worktree_count"] != 2 {
			t.Fatalf("newline in path fabricated worktrees: %+v", warning)
		}
	}

	// A normal update still works with hazards reported, and its fetch does not
	// opportunistically update origin/main through remote.origin.fetch.
	git(t, remote, "commit", "--allow-empty", "-m", "next reviewed advance")
	next := refValue(t, remote, "HEAD")
	updated, err := Update(paths, time.Now())
	if err != nil || !updated.InSync {
		t.Fatalf("update after collision: %+v %v", updated, err)
	}
	assertReadyReviewed(t, paths, next)
	if got := refValue(t, paths.Checkout, "refs/remotes/origin/main"); got != reviewed {
		t.Fatalf("hostctl fetch updated remote-tracking ref: %s want %s", got, reviewed)
	}

	git(t, remote, "branch", "-D", "hostctl-reviewed")
	git(t, linked, "fetch", "--prune", "origin", "+refs/heads/*:refs/remotes/origin/*")
	if _, exists, err := readRefCommit(context.Background(), paths.Checkout, legacyReviewedRef); err != nil || exists {
		t.Fatalf("legacy ref was not pruned: exists=%v err=%v", exists, err)
	}
	assertReadyReviewed(t, paths, next)
	assertWarning(t, Inspect(paths, nil).Warnings, "config_source_reserved_ref_collision", false)
}

func TestLegacyReviewedMigrationRequiresAppliedCommit(t *testing.T) {
	for _, scenario := range []string{"matching", "clobbered_old", "clobbered_new", "missing"} {
		t.Run(scenario, func(t *testing.T) {
			remote := newRemote(t, "linux:ONE")
			old := refValue(t, remote, "HEAD")
			git(t, remote, "commit", "--allow-empty", "-m", "applied")
			paths := testPaths(filepath.Join(t.TempDir(), "managed"))
			initial, err := Init(paths, remote, "main", time.Now())
			if err != nil {
				t.Fatal(err)
			}
			applied := *initial.AppliedCommit
			legacy := applied
			switch scenario {
			case "clobbered_old":
				legacy = old
			case "clobbered_new":
				git(t, remote, "commit", "--allow-empty", "-m", "unapplied remote advance")
				git(t, paths.Checkout, "fetch", "origin", "main")
				legacy = refValue(t, remote, "HEAD")
			}
			if scenario != "missing" {
				git(t, paths.Checkout, "update-ref", legacyReviewedRef, legacy)
			}
			git(t, paths.Checkout, "update-ref", "-d", reviewedRef)
			beforeState, err := os.ReadFile(paths.State)
			if err != nil {
				t.Fatal(err)
			}
			original := gitExec
			t.Cleanup(func() { gitExec = original })
			var calls [][]string
			gitExec = func(ctx context.Context, dir string, args ...string) (string, error) {
				calls = append(calls, append([]string{}, args...))
				return original(ctx, dir, args...)
			}
			status := Inspect(paths, nil)
			for _, call := range calls {
				switch call[0] {
				case "fetch", "update-ref", "checkout":
					t.Fatalf("read-only inspection mutated: %v", call)
				}
			}
			if _, exists, err := readRefCommit(context.Background(), paths.Checkout, reviewedRef); err != nil || exists {
				t.Fatalf("inspection persisted migration: exists=%v err=%v", exists, err)
			}
			calls = nil
			_, err = Update(paths, time.Now())
			if scenario == "matching" {
				if status.State != "ready" || !status.InSync || err != nil {
					t.Fatalf("matching migration: status=%+v err=%v", status, err)
				}
				assertReadyReviewed(t, paths, applied)
				if got := refValue(t, paths.Checkout, legacyReviewedRef); got != applied {
					t.Fatalf("migration changed legacy ref: %s", got)
				}
				return
			}
			var sourceErr *Error
			if !errors.As(err, &sourceErr) || sourceErr.Code != "config_source_checkout_untrusted" || !sourceErr.Refusal || status.InSync {
				t.Fatalf("unsafe migration: status=%+v err=%v", status, err)
			}
			wantRelation := map[string]string{"clobbered_old": "ahead_of_reviewed_ref", "clobbered_new": "behind_reviewed_ref", "missing": "unknown"}[scenario]
			if status.CheckoutRefRelation != wantRelation {
				t.Fatalf("relation=%s want %s", status.CheckoutRefRelation, wantRelation)
			}
			for _, call := range calls {
				if call[0] == "fetch" || call[0] == "update-ref" || call[0] == "checkout" {
					t.Fatalf("unsafe migration mutated Git: %v", call)
				}
			}
			afterState, err := os.ReadFile(paths.State)
			if err != nil || !reflect.DeepEqual(beforeState, afterState) {
				t.Fatalf("refusal changed state: %v", err)
			}
		})
	}
}

func TestPrivateReviewedRefFailureNeverFallsBackToLegacy(t *testing.T) {
	paths := testPaths(filepath.Join(t.TempDir(), "managed"))
	initial, err := Init(paths, newRemote(t, "linux:ONE"), "main", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	git(t, paths.Checkout, "update-ref", legacyReviewedRef, *initial.AppliedCommit)
	original := gitExec
	t.Cleanup(func() { gitExec = original })
	gitExec = func(ctx context.Context, dir string, args ...string) (string, error) {
		if args[0] == "show-ref" && args[len(args)-1] == reviewedRef {
			return "", errors.New("private ref observation denied")
		}
		return original(ctx, dir, args...)
	}
	status := Inspect(paths, nil)
	if status.State != "unavailable" || status.InSync {
		t.Fatalf("failed private probe trusted legacy: %+v", status)
	}
}

func TestSharedRefHazardInspectionFailuresAreUnavailable(t *testing.T) {
	paths := testPaths(filepath.Join(t.TempDir(), "managed"))
	if _, err := Init(paths, newRemote(t, "linux:ONE"), "main", time.Now()); err != nil {
		t.Fatal(err)
	}
	original := gitExec
	t.Cleanup(func() { gitExec = original })
	for _, probe := range []string{"worktree list", "show-ref --verify --quiet " + legacyReviewedRef} {
		t.Run(probe, func(t *testing.T) {
			gitExec = func(ctx context.Context, dir string, args ...string) (string, error) {
				if strings.HasPrefix(strings.Join(args, " "), probe) {
					return "", errors.New("hazard probe denied")
				}
				return original(ctx, dir, args...)
			}
			status := Inspect(paths, nil)
			if status.State != "unavailable" || status.InSync {
				t.Fatalf("failed hazard probe reported %+v", status)
			}
		})
	}
}

func assertReadyReviewed(t *testing.T, paths Paths, commit string) {
	t.Helper()
	status := Inspect(paths, nil)
	if got := refValue(t, paths.Checkout, reviewedRef); got != commit || status.State != "ready" || !status.InSync || status.CheckoutRefRelation != "equal" || status.CheckoutCommit == nil || *status.CheckoutCommit != commit || status.AppliedCommit == nil || *status.AppliedCommit != commit {
		t.Fatalf("private marker=%s want=%s status=%+v", got, commit, status)
	}
}

func refValue(t *testing.T, checkout, ref string) string {
	t.Helper()
	value, err := gitOutput(context.Background(), checkout, "rev-parse", "--verify", ref)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func assertWarning(t *testing.T, warnings []contract.Message, code string, want bool) {
	t.Helper()
	for _, warning := range warnings {
		if warning.Code == code {
			if !want {
				t.Fatalf("unexpected warning %s: %+v", code, warnings)
			}
			return
		}
	}
	if want {
		t.Fatalf("missing warning %s: %+v", code, warnings)
	}
}

func TestLegacyMigrationDoesNotClobberConcurrentPrivateRef(t *testing.T) {
	remote := newRemote(t, "linux:ONE")
	old := refValue(t, remote, "HEAD")
	git(t, remote, "commit", "--allow-empty", "-m", "applied advance")
	paths := testPaths(filepath.Join(t.TempDir(), "managed"))
	initial, err := Init(paths, remote, "main", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	git(t, paths.Checkout, "update-ref", legacyReviewedRef, *initial.AppliedCommit)
	git(t, paths.Checkout, "update-ref", "-d", reviewedRef)
	original := gitExec
	t.Cleanup(func() { gitExec = original })
	injected := false
	gitExec = func(ctx context.Context, dir string, args ...string) (string, error) {
		if args[0] == "fetch" {
			t.Fatal("migration race reached fetch")
		}
		if args[0] == "update-ref" && args[1] == reviewedRef {
			injected = true
			if _, err := original(ctx, dir, "update-ref", reviewedRef, old); err != nil {
				t.Fatal(err)
			}
		}
		return original(ctx, dir, args...)
	}
	if _, err := Update(paths, time.Now()); err == nil || !injected {
		t.Fatalf("concurrent private ref was not refused: injected=%v err=%v", injected, err)
	}
	if got := refValue(t, paths.Checkout, reviewedRef); got != old {
		t.Fatalf("concurrent private ref overwritten: %s want %s", got, old)
	}
}

func TestReviewedAnnotatedTagStoresCommitAndFetchesOnlySelectedRef(t *testing.T) {
	remote := newRemote(t, "linux:ONE")
	commit := refValue(t, remote, "HEAD")
	git(t, remote, "tag", "-a", "reviewed", "-m", "reviewed commit")
	git(t, remote, "branch", "unreviewed")
	paths := testPaths(filepath.Join(t.TempDir(), "managed"))
	if _, err := Init(paths, remote, "refs/tags/reviewed", time.Now()); err != nil {
		t.Fatal(err)
	}
	assertReadyReviewed(t, paths, commit)
	refs, err := gitOutput(context.Background(), paths.Checkout, "for-each-ref", "--format=%(refname)")
	if err != nil || refs != reviewedRef {
		t.Fatalf("init fetched refs beyond private reviewed marker: refs=%q err=%v", refs, err)
	}
}

// A host whose git config prunes on fetch (fetch.prune or remote.<name>.prune)
// must not lose the private marker: with an explicit refspec and an empty
// refmap, a pruning fetch deletes its own destination ref.
func TestReviewedRefSurvivesPruneOnFetchConfig(t *testing.T) {
	for _, key := range []string{"fetch.prune", "remote.origin.prune"} {
		t.Run(key, func(t *testing.T) {
			remote := newRemote(t, "linux:ONE")
			paths := testPaths(filepath.Join(t.TempDir(), "managed"))
			if _, err := Init(paths, remote, "main", time.Now()); err != nil {
				t.Fatal(err)
			}
			git(t, paths.Checkout, "config", key, "true")
			git(t, remote, "commit", "--allow-empty", "-m", "reviewed advance")
			next := refValue(t, remote, "HEAD")
			updated, err := Update(paths, time.Now())
			if err != nil || !updated.InSync {
				t.Fatalf("update with %s=true: %+v %v", key, updated, err)
			}
			assertReadyReviewed(t, paths, next)
		})
	}
}
