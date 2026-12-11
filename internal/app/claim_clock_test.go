package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/claims"
	"github.com/Git-on-my-level/hostctl/internal/config"
	storageeval "github.com/Git-on-my-level/hostctl/internal/storage/eval"
)

func TestQueuedClassReadsClaimsAtObservationTime(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"busy", "quiet"} {
		if err := os.Mkdir(filepath.Join(root, name), 0700); err != nil {
			t.Fatal(err)
		}

	}
	started := time.Now().Add(24 * time.Hour)
	observed := started.Add(10 * time.Minute)
	document := filepath.Join(t.TempDir(), "claims.json")
	publish := func(generated time.Time) {
		body, err := json.Marshal(claims.Document{Protocol: claims.Protocol, AuthorityID: "fixture", GeneratedAt: generated.UTC().Format(time.RFC3339), TTLSeconds: 60, CoverageRoots: []string{root}, Claims: []claims.Claim{{Path: filepath.Join(root, "busy"), Holder: "worker", State: "running"}}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(document, body, 0600); err != nil {
			t.Fatal(err)
		}
	}
	publish(observed)
	// This is the exact failure produced by a publication refreshed after the
	// run's frozen timestamp while earlier classes/discovery use the window.
	if probe := claims.Ask(document, "fixture", started); probe.Code != claims.CodeStale {
		t.Fatal(probe)
	}
	class := config.Class{Eligibility: "auto", Handler: "bounded_tree", Roots: []config.Root{{Path: root, AllChildren: true, MaxDepth: 1}}, Age: config.AgePolicy{Source: "self"}, ActiveClaim: &config.ActiveClaim{AuthorityID: "fixture", Document: document}}
	ctx := storageeval.WithObservationClock(context.Background(), func() time.Time { return observed })
	unscoped := evaluateClassesContext(ctx, &config.Storage{Classes: map[string]config.Class{"cache": {Eligibility: "auto", Handler: "bounded_tree"}, "worktrees": class}}, started, nil)["worktrees"]
	scoped := evaluateClassesContext(ctx, &config.Storage{Classes: map[string]config.Class{"worktrees": class}}, started, nil)["worktrees"]
	for _, report := range []storageeval.Report{unscoped, scoped} {
		if report.ActiveClaim.Outcomes["passed"] != 1 || report.ActiveClaim.Outcomes["claimed"] != 1 || report.EligibleCandidates != 1 {
			t.Fatalf("fresh claims differ by scope: %+v", report)
		}
		got := eligibilityCounts(map[string]storageeval.Report{"worktrees": report})["worktrees"]
		if got.BlockingReasons["active_claim_claimed"] != 1 || len(got.BlockingReasons) != 1 {
			t.Fatal(got)
		}
	}
	// Advancing observation time must also reject evidence that expired during
	// the run, even though it would pass against the frozen start time.
	publish(started)
	stale := evaluateClassesContext(ctx, &config.Storage{Classes: map[string]config.Class{"worktrees": class}}, started, nil)["worktrees"]
	got := eligibilityCounts(map[string]storageeval.Report{"worktrees": stale})["worktrees"]
	if stale.EligibleCandidates != 0 || got.BlockingReasons[claims.CodeStale] != 2 {
		t.Fatal(stale, got)
	}
}
