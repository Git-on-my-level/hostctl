package plan

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/storage/eval"
)

// One tree too slow to measure is deferred under its own budget; it never
// turns into a whole-plan failure that leaves every sibling unreclaimed.
func TestSlowCandidateMeasurementDefersOnlyThatCandidate(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"fast-a", "slow", "fast-b"} {
		if err := os.MkdirAll(filepath.Join(root, name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name, "payload"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	class := config.Class{Eligibility: "auto", Handler: "bounded_tree", HandlerParameters: config.HandlerParameters{Discovery: config.Discovery{Mode: "bounded"}, SubActions: []config.SubAction{}}, Roots: []config.Root{{Path: root, MaxDepth: 1, AllChildren: true}}, NameGlobs: []string{}, ProtectMarkers: []string{}, DisposableMarkers: []string{}, Sentinels: map[string]config.Sentinel{}, RequireSentinels: []string{}, Age: config.AgePolicy{Source: "self", ExcludeGlobs: []string{}}, ExactPins: []string{}, Coverage: config.Coverage{MinDiscoveredItems: 3, MinMatchedItems: 3}}
	report := eval.Evaluate("cache", class, time.Now().Add(time.Second))
	storage := &config.Storage{Classes: map[string]config.Class{"cache": class}}
	storage.Plans.MaxAgeMinutes = 30
	storage.Automatic.MaxItems = 10
	storage.Automatic.MaxBytesGiB = 1
	planning := 2
	storage.Automatic.PlanningTimeoutSeconds = &planning
	slow := filepath.Join(root, "slow")
	measure := func(ctx context.Context, path string) (int64, error) {
		if path == slow {
			<-ctx.Done()
			return 0, ctx.Err()
		}
		return 1, nil
	}
	sourcePath, sourceDigest := "/config", "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	started := time.Now()
	artifact, err := Build(BuildInput{MeasureDirectory: measure, HostID: "darwin:LIVE", AdapterID: "storage/darwin-apfs", AdapterVersion: "2.1.0", HostctlVersion: "0.5.0", Now: time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC), Source: contract.Config{Source: &sourcePath, Digest: &sourceDigest}, Storage: storage, Capabilities: contract.CapabilitySet{}, Pressure: &eval.PressureEvidence{Tier: eval.PressureTierNormal}, Reports: map[string]eval.Report{"cache": report}})
	if err != nil {
		t.Fatalf("one slow candidate failed the plan: %v", err)
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("plan spent %s, beyond its deadline", elapsed)
	}
	planned := map[string]bool{}
	for _, action := range artifact.Actions {
		planned[action.CandidateRoot] = true
	}
	if !planned[filepath.Join(root, "fast-a")] || !planned[filepath.Join(root, "fast-b")] || planned[slow] {
		t.Fatalf("planned = %v", planned)
	}
	counts := artifact.ClassCounts["cache"]
	if !counts.Truncated || counts.DeferredReasons[CandidateMeasurementOverflow] != 1 {
		t.Fatalf("slow candidate deferral not reported: %+v", counts)
	}
}

func TestSelectionRankingFallsBackToLowerBoundWhenTooSlow(t *testing.T) {
	class := config.Class{Eligibility: "auto", Handler: "worktree_reclaim", Destroy: &config.Destroy{Scope: "worktree"}, Age: config.AgePolicy{Source: "self"}}
	candidates := []eval.Candidate{{Path: "/w/slow", SizeBytes: 7}, {Path: "/w/fast", SizeBytes: 1}}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	sizes, err := selectionSizesUsing(ctx, candidates, class, "auto", selectionOrderLargest, func(ctx context.Context, path string) (int64, error) {
		if path == "/w/slow" {
			<-ctx.Done()
			return 0, ctx.Err()
		}
		return 99, nil
	})
	if err != nil {
		t.Fatalf("ranking failed: %v", err)
	}
	if sizes["/w/slow"] != 7 {
		t.Fatalf("slow candidate rank = %d, want its evaluation lower bound 7", sizes["/w/slow"])
	}
	if ctx.Err() != nil {
		t.Fatal("ranking consumed the whole planning deadline")
	}
}

// A tree that outlasts the whole planning deadline defers itself and every
// candidate after it; what was already planned survives. This is the live
// failure where each run died at the same tree and reclaimed nothing.
func TestPlanningDeadlineDefersRemainingCandidatesAndKeepsPlannedOnes(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"a-fast", "b-slow", "c-fast"} {
		if err := os.MkdirAll(filepath.Join(root, name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name, "payload"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	class := config.Class{Eligibility: "auto", Handler: "bounded_tree", HandlerParameters: config.HandlerParameters{Discovery: config.Discovery{Mode: "bounded"}, SubActions: []config.SubAction{}}, Roots: []config.Root{{Path: root, MaxDepth: 1, AllChildren: true}}, NameGlobs: []string{}, ProtectMarkers: []string{}, DisposableMarkers: []string{}, Sentinels: map[string]config.Sentinel{}, RequireSentinels: []string{}, Age: config.AgePolicy{Source: "self", ExcludeGlobs: []string{}}, ExactPins: []string{}, Coverage: config.Coverage{MinDiscoveredItems: 3, MinMatchedItems: 3}}
	report := eval.Evaluate("cache", class, time.Now().Add(time.Second))
	storage := &config.Storage{Classes: map[string]config.Class{"cache": class}}
	storage.Plans.MaxAgeMinutes = 30
	storage.Automatic.MaxItems = 10
	storage.Automatic.MaxBytesGiB = 1
	planning := 1
	storage.Automatic.PlanningTimeoutSeconds = &planning
	slow := filepath.Join(root, "b-slow")
	measure := func(ctx context.Context, path string) (int64, error) {
		if path == slow {
			// Ignore the unit budget, as a walk stuck in one huge directory
			// read does, until the build's own deadline has passed.
			time.Sleep(1200 * time.Millisecond)
			return 0, context.DeadlineExceeded
		}
		return 1, nil
	}
	sourcePath, sourceDigest := "/config", "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	artifact, err := Build(BuildInput{MeasureDirectory: measure, HostID: "darwin:LIVE", AdapterID: "storage/darwin-apfs", AdapterVersion: "2.1.0", HostctlVersion: "0.5.0", Now: time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC), Source: contract.Config{Source: &sourcePath, Digest: &sourceDigest}, Storage: storage, Capabilities: contract.CapabilitySet{}, Pressure: &eval.PressureEvidence{Tier: eval.PressureTierNormal}, Reports: map[string]eval.Report{"cache": report}})
	if err != nil {
		t.Fatalf("the planning deadline failed the whole plan: %v", err)
	}
	planned := map[string]bool{}
	for _, action := range artifact.Actions {
		planned[action.CandidateRoot] = true
	}
	if !planned[filepath.Join(root, "a-fast")] || planned[slow] || planned[filepath.Join(root, "c-fast")] {
		t.Fatalf("planned = %v", planned)
	}
	counts := artifact.ClassCounts["cache"]
	if !counts.Truncated || counts.DeferredReasons[CandidateMeasurementOverflow] != 2 {
		t.Fatalf("deadline deferrals not reported: %+v", counts)
	}
}

// A cancelled caller is not a planning budget: the build still fails.
func TestCallerCancellationStillFailsThePlan(t *testing.T) {
	if measurementDeferrable(canceledContext(), context.DeadlineExceeded) {
		t.Fatal("a cancelled caller made a deadline deferrable")
	}
	if !measurementDeferrable(context.Background(), context.DeadlineExceeded) {
		t.Fatal("a build deadline under a live caller must defer")
	}
}

func canceledContext() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}
