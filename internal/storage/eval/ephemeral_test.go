package eval

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
)

func TestMissingStorageRoot(t *testing.T) {
	root := t.TempDir()
	invalid := filepath.Join(root, "file")
	writeEphemeralFixture(t, invalid, "ordinary file")
	unreadable := filepath.Join(root, "unreadable")
	if err := os.Mkdir(unreadable, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(unreadable, 0o700) })
	now := time.Now()
	for _, tc := range []struct {
		name, path, status string
		optional, allow    bool
	}{
		{"required", filepath.Join(root, "missing"), "missing", false, false},
		{"optional", filepath.Join(root, "missing"), "absent_allowed", true, false},
		{"allow no matches", filepath.Join(root, "missing"), "absent_allowed", false, true},
		{"not a directory", invalid, "invalid", false, true},
		{"invalid ancestor", filepath.Join(invalid, "child"), "indeterminate", false, true},
		{"permission denied", filepath.Join(unreadable, "child"), "indeterminate", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "permission denied" && os.Geteuid() == 0 {
				t.Skip("root bypasses search permissions")
			}
			class := basicClass(root)
			// Keep an ordinary candidate under the first root to satisfy the
			// coverage floor independently of the second root's disposition.
			present := filepath.Join(root, "present")
			if err := os.MkdirAll(filepath.Join(present, "item"), 0o700); err != nil {
				t.Fatal(err)
			}
			class.Roots = []config.Root{{Path: present, MaxDepth: 1, AllChildren: true}, {Path: tc.path, Optional: tc.optional}}
			class.Coverage.MinMatchedItems = 1
			if tc.allow {
				class.Coverage = config.Coverage{AllowNoMatches: &config.NoMatchesException{Reason: "fixture", ExpiresAt: now.Add(time.Hour).UTC().Format(time.RFC3339)}}
			}
			report := Evaluate("cache", class, now)
			if report.Roots[1].Status != tc.status || (report.State == "healthy") != (tc.status == "absent_allowed") {
				t.Fatalf("root=%+v state=%s", report.Roots[1], report.State)
			}
		})
	}
}

func TestWorktreeDiscoverySkipsSubmodulesInEveryWalker(t *testing.T) {
	root := t.TempDir()
	tree := filepath.Join(root, "tree")
	artifact := filepath.Join(tree, "node_modules")
	for _, path := range []string{artifact, filepath.Join(tree, "nested", "module", "node_modules"), filepath.Join(root, "direct-module", "nested")} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeEphemeralFixture(t, filepath.Join(tree, ".git"), "gitdir: ../missing/.git/worktrees/tree\n")
	writeEphemeralFixture(t, filepath.Join(tree, "nested", "module", ".git"), "gitdir: ../../../missing/.git/worktrees/tree/modules/module\n")
	writeEphemeralFixture(t, filepath.Join(root, "direct-module", ".git"), "gitdir: ../.git/modules/standalone\n")
	writeEphemeralFixture(t, filepath.Join(root, "direct-module", "nested", ".git"), "gitdir: ../../missing/.git/worktrees/nested\n")
	class := basicClass(root)
	class.Age.MinAgeHours = 0
	class.Destroy = &config.Destroy{Scope: "worktree", EphemeralTTLReclaim: true}
	class.Handler = "worktree_reclaim"
	class.HandlerParameters.Discovery = config.Discovery{Mode: "linked_worktrees", WorktreeMaxDepth: 4}
	for _, ctx := range []context.Context{context.Background(), WithSchedule(context.Background(), &Schedule{})} {
		report := EvaluateContext(ctx, "trees", class, time.Now().Add(time.Second))
		if len(report.Candidates) != 1 || report.Candidates[0].Path != tree || report.DiscoveredCandidates != 1 {
			t.Fatalf("linked report admitted a submodule or its descendants: %+v", report)
		}
	}
	class.Destroy = nil
	class.Handler = "worktree_artifacts"
	class.HandlerParameters.Discovery = config.Discovery{Mode: "staged_worktrees", WorktreeMarker: ".git", WorktreeMaxDepth: 4, ArtifactMaxDepth: 4, ArtifactNames: []string{"node_modules"}}
	for _, ctx := range []context.Context{context.Background(), WithSchedule(context.Background(), &Schedule{})} {
		report := EvaluateContext(ctx, "staged", class, time.Now().Add(time.Second))
		if len(report.MatchedPaths) != 1 || report.MatchedPaths[0] != artifact || report.DiscoveredCandidates != 1 {
			t.Fatalf("staged report found submodule artifacts: %+v", report)
		}
	}
	ctx := WithSchedule(context.Background(), &Schedule{})
	PrepareSharedDiscovery(ctx, map[string]config.Class{"first": class, "second": class})
	for _, name := range []string{"first", "second"} {
		report := EvaluateContext(ctx, name, class, time.Now().Add(time.Second))
		if len(report.MatchedPaths) != 1 || report.MatchedPaths[0] != artifact || report.DiscoveredCandidates != 1 {
			t.Fatalf("shared staged report found submodule artifacts: %+v", report)
		}
	}
}

func TestEphemeralReclaimRechecksClaimsAndAncestorKeep(t *testing.T) {
	path, class, now := judgmentFixture(t)
	class.Destroy.EphemeralTTLReclaim = true
	class.Judgment.Document = filepath.Join(t.TempDir(), "absent")
	if gate := RecheckCandidate(path, class, now); !gate.Passed {
		t.Fatalf("ephemeral candidate required completion evidence: %+v", gate)
	}
	outside := class
	outside.Roots = []config.Root{{Path: t.TempDir()}}
	if gate := RecheckCandidate(path, outside, now); gate.Passed || !strings.HasPrefix(gate.Reason, "worktree_outside_scope:") {
		t.Fatalf("out-of-scope worktree admitted: %+v", gate)
	}
	class.Age.MinAgeHours = 72
	criticalHours := 24.0
	class.Age.CriticalMinAgeHours = &criticalHours
	if gate := RecheckCandidate(path, class, now); gate.Passed || gate.Reason != "age_below_minimum" {
		t.Fatalf("normal age floor not enforced: %+v", gate)
	}
	pressure := &PressureEvidence{Tier: PressureTierCritical}
	if gate := RecheckCandidateWithPressure(path, class, now, pressure); !gate.Passed {
		t.Fatalf("critical age floor not selected: %+v", gate)
	}
	writeJudgmentClaims(t, class.ActiveClaim.Document, filepath.Dir(path), now, path)
	if gate := RecheckCandidate(path, class, now); gate.Passed || !strings.Contains(gate.Reason, "active_claim:") {
		t.Fatalf("claimed worktree admitted: %+v", gate)
	}
	marker := filepath.Join(filepath.Dir(path), "DISK_SPACE_KEEP")
	writeEphemeralFixture(t, marker, "")
	if gate := RecheckCandidate(path, class, now); gate.Passed || gate.Reason != "protect_marker:DISK_SPACE_KEEP" {
		t.Fatalf("ancestor keep marker did not win: %+v", gate)
	}
}

func writeEphemeralFixture(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}
