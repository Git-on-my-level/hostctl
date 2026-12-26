package vcs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/removalrefusal"
)

func TestFinalGateRefusalCodeSurvivesSalvageAndDeliveredPaths(t *testing.T) {
	for _, patch := range []bool{false, true} {
		t.Run(map[bool]string{false: "delivered", true: "patch-salvage"}[patch], func(t *testing.T) {
			root, _, main, run := salvageRemoteFixture(t)
			tree := filepath.Join(root, "timeout open file measurement")
			run(main, "worktree", "add", "-q", "--detach", tree, "main")
			if patch {
				if err := os.WriteFile(filepath.Join(tree, "tracked.txt"), []byte("local edits\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			gate := removalrefusal.New("ignored_credential_marker", "ignored path .env matches credential marker .env")
			opts := SalvageOptions{Remote: "origin", BeforeRemove: func(context.Context, string) error { return gate }}
			var err error
			if patch {
				_, err = RemoveLinkedJudgedSalvagingContext(t.Context(), tree, filepath.Join(root, "salvage"), time.Now(), opts)
			} else {
				_, err = RemoveLinkedDeliveredContext(t.Context(), tree, opts)
			}
			if !errors.Is(err, gate) || removalrefusal.Code(err) != "ignored_credential_marker" || removalrefusal.Transient(removalrefusal.Code(err)) {
				t.Fatalf("lost final credential code: %v (%s)", err, removalrefusal.Code(err))
			}
			if registered, e := IsRegisteredLinkedContext(context.Background(), tree); e != nil || !registered {
				t.Fatalf("refusal damaged registration: %v %v", registered, e)
			}
		})
	}
}

func TestNativeGitDirtyRefusalHasCodeIndependentOfPath(t *testing.T) {
	root, _, main, run := salvageRemoteFixture(t)
	tree := filepath.Join(root, strings.Repeat("nested/", 80), "timeout open file measurement unavailable")
	if err := os.MkdirAll(filepath.Dir(tree), 0700); err != nil {
		t.Fatal(err)
	}
	if len(tree) <= 512 {
		t.Fatalf("test path too short: %d", len(tree))
	}
	run(main, "worktree", "add", "-q", "--detach", tree, "main")
	opts := SalvageOptions{Remote: "origin", FinalContentActivity: func(context.Context, string) error {
		return os.WriteFile(filepath.Join(tree, "late-untracked"), []byte("unique"), 0600)
	}}
	_, err := RemoveLinkedDeliveredContext(t.Context(), tree, opts)
	var native *NativeRemovalError
	if !errors.As(err, &native) || removalrefusal.Code(err) != "git_worktree_remove_refused" || removalrefusal.Transient(removalrefusal.Code(err)) {
		t.Fatalf("dirty native refusal lost code: %v (%s)", err, removalrefusal.Code(err))
	}
}

func TestPatchKeepersHaveSourceCodes(t *testing.T) {
	for _, tc := range []struct{ scenario, code string }{
		{"index", "salvage_index_flags"}, {"staged", "salvage_staged_unstaged"}, {"filter", "salvage_content_filter"},
	} {
		t.Run(tc.scenario, func(t *testing.T) {
			_, repo, run := salvageFixture(t)
			switch tc.scenario {
			case "index":
				run("-C", repo, "update-index", "--assume-unchanged", "tracked.txt")
			case "staged":
				if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("staged\n"), 0600); err != nil {
					t.Fatal(err)
				}
				run("-C", repo, "add", "tracked.txt")
				if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("unstaged\n"), 0600); err != nil {
					t.Fatal(err)
				}
			case "filter":
				if err := os.WriteFile(filepath.Join(repo, ".gitattributes"), []byte("tracked.txt filter=custom\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			err := CheckPatchPreservabilityContext(t.Context(), repo)
			if removalrefusal.Code(err) != tc.code || removalrefusal.Transient(removalrefusal.Code(err)) {
				t.Fatalf("keeper lost source code: %s %v", removalrefusal.Code(err), err)
			}
		})
	}
	for _, err := range []error{errSalvageByteLimit, errSalvageEntryType} {
		if removalrefusal.Code(err) == removalrefusal.Unknown || removalrefusal.Transient(removalrefusal.Code(err)) {
			t.Fatalf("salvage bound lost code: %v", err)
		}
	}
}
