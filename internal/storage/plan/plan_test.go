package plan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/boundedfs"
	"github.com/Git-on-my-level/hostctl/internal/canonical"
	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/storage/eval"
	"github.com/Git-on-my-level/hostctl/internal/storage/review"
)

// TestPlanCanonicalizationIsTheSharedRule proves this package's digest is the
// shared internal/canonical rule and not a second implementation that could
// drift from the one apply re-derives with. The RFC 8785 unit tests themselves
// live in internal/canonical; this pins only the wiring.
func TestPlanCanonicalizationIsTheSharedRule(t *testing.T) {
	var out bytes.Buffer
	value := map[string]any{"\ue000": json.Number("1"), "😀": json.Number("2")}
	if err := writeCanonical(&out, value); err != nil {
		t.Fatal(err)
	}
	shared, err := canonical.Bytes(map[string]any{"\ue000": 1, "😀": 2})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := out.String(), string(shared); got != want {
		t.Fatalf("plan canonicalization diverged from internal/canonical: %q vs %q", got, want)
	}
	if got, want := out.String(), `{"😀":2,"":1}`; got != want {
		t.Fatalf("canonical JSON=%q want=%q", got, want)
	}
}

func TestBuildFreezesPostOrderBindsInputsAndReportsLimits(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "candidate")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "leaf"), []byte("payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	class := config.Class{Eligibility: "auto", Handler: "bounded_tree", HandlerParameters: config.HandlerParameters{Discovery: config.Discovery{Mode: "bounded"}, SubActions: []config.SubAction{}}, Roots: []config.Root{{Path: root, MaxDepth: 1, AllChildren: true}}, NameGlobs: []string{}, ProtectMarkers: []string{}, DisposableMarkers: []string{}, Sentinels: map[string]config.Sentinel{}, RequireSentinels: []string{}, Age: config.AgePolicy{Source: "self", MinAgeHours: 0, ExcludeGlobs: []string{}}, ExactPins: []string{}, Coverage: config.Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1}}
	report := eval.Evaluate("cache", class, time.Now().Add(time.Second))
	storage := &config.Storage{Classes: map[string]config.Class{"cache": class}}
	storage.Plans.MaxAgeMinutes = 30
	storage.Automatic.MaxItems = 100
	storage.Automatic.MaxBytesGiB = 1
	sourcePath, sourceDigest := "/config", "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	input := BuildInput{HostID: "darwin:LIVE", AdapterID: "storage/darwin-apfs", AdapterVersion: "2.1.0", HostctlVersion: "0.2.0-m1", Now: time.Date(2026, 8, 19, 12, 0, 0, 0, time.UTC), Source: contract.Config{Source: &sourcePath, Digest: &sourceDigest}, Storage: storage, Capabilities: contract.CapabilitySet{}, Reports: map[string]eval.Report{"cache": report}}
	artifact, err := Build(input)
	if err != nil {
		t.Fatal(err)
	}
	if len(artifact.Actions) != 1 {
		t.Fatalf("bounded_tree directory candidate must be one directory unit, got %+v", artifact.Actions)
	}
	if action := artifact.Actions[0]; action.Operation != "remove_directory" || action.Path != target || action.CandidateRoot != target {
		t.Fatalf("directory unit does not name the candidate root: %+v", action)
	}
	if action := artifact.Actions[0]; action.Metadata.SizeBytes != int64(len("payload")) {
		t.Fatalf("directory unit size is not the tree's regular-file bytes: %+v", action.Metadata)
	}
	if counts := artifact.ClassCounts["cache"]; counts.MatchedCandidates != 1 || counts.EligibleCandidates != 1 || counts.PlannedCandidates != 1 || counts.PlannedActions != 1 {
		t.Fatalf("class candidate/action counts are wrong: %+v", counts)
	}
	if artifact.HostID != input.HostID || artifact.Prescription.Digest != sourceDigest || artifact.CapabilityDigest == "" || artifact.Digest == "" {
		t.Fatalf("plan bindings incomplete: %+v", artifact)
	}
	again, err := Build(input)
	if err != nil || again.Digest != artifact.Digest {
		t.Fatalf("digest not deterministic: %v %s != %s", err, again.Digest, artifact.Digest)
	}
	storage.Automatic.MaxItems = 1
	stillUnit, err := Build(input)
	if err != nil {
		t.Fatal(err)
	}
	if stillUnit.Limits.Truncated || len(stillUnit.Actions) != 1 {
		t.Fatalf("a one-item budget must still admit the directory unit: %+v", stillUnit.Limits)
	}
	if action := stillUnit.Actions[0]; action.Operation != "remove_directory" || action.Path != target || action.CandidateRoot != target {
		t.Fatalf("directory unit does not name the candidate root: %+v", action)
	}
	storage.Automatic.MaxItems = 100
	storage.Automatic.MaxBytesGiB = 1 / float64(uint64(1)<<30)
	byteLimited, err := Build(input)
	if err != nil {
		t.Fatal(err)
	}
	if !byteLimited.Limits.Truncated || len(byteLimited.Limits.Reasons) != 1 || byteLimited.Limits.Reasons[0] != "candidate_exceeds_limit" || len(byteLimited.Actions) != 0 {
		t.Fatalf("max_action_bytes truncation was silent: %+v", byteLimited.Limits)
	}
}

func TestCriticalLargestSelectionPrefersLargestCandidate(t *testing.T) {
	root := t.TempDir()
	for _, candidate := range []struct {
		name string
		size int
	}{
		{name: "a-small", size: 1},
		{name: "b-large", size: 64},
	} {
		path := filepath.Join(root, candidate.name)
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, "payload"), bytes.Repeat([]byte{'x'}, candidate.size), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	class := config.Class{Eligibility: "auto", Handler: "bounded_tree", HandlerParameters: config.HandlerParameters{Discovery: config.Discovery{Mode: "bounded"}, SubActions: []config.SubAction{}}, Roots: []config.Root{{Path: root, MaxDepth: 1, AllChildren: true}}, NameGlobs: []string{}, ProtectMarkers: []string{}, DisposableMarkers: []string{}, Sentinels: map[string]config.Sentinel{}, RequireSentinels: []string{}, Age: config.AgePolicy{Source: "self", MinAgeHours: 0, ExcludeGlobs: []string{}}, ExactPins: []string{}, Coverage: config.Coverage{MinDiscoveredItems: 2, MinMatchedItems: 2}}
	report := eval.Evaluate("cache", class, time.Now().Add(time.Second))
	storage := &config.Storage{Classes: map[string]config.Class{"cache": class}}
	storage.Plans.MaxAgeMinutes = 30
	storage.Automatic.MaxItems = 1
	storage.Automatic.MaxBytesGiB = 1
	storage.Automatic.SelectionOrder = "largest_candidate_bytes"
	sourcePath, sourceDigest := "/config", "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	artifact, err := Build(BuildInput{HostID: "darwin:LIVE", AdapterID: "storage/darwin-apfs", AdapterVersion: "2.1.0", HostctlVersion: "0.5.0", Now: time.Date(2026, 9, 8, 12, 0, 0, 0, time.UTC), Source: contract.Config{Source: &sourcePath, Digest: &sourceDigest}, Storage: storage, Capabilities: contract.CapabilitySet{}, Pressure: &eval.PressureEvidence{Tier: eval.PressureTierCritical}, Reports: map[string]eval.Report{"cache": report}})
	if err != nil {
		t.Fatal(err)
	}
	if len(artifact.Actions) != 1 || artifact.Actions[0].Path != filepath.Join(root, "b-large") {
		t.Fatalf("critical largest selection did not choose the largest directory unit first: %+v", artifact.Actions)
	}
	if !artifact.Limits.Truncated || len(artifact.Limits.Reasons) != 1 || artifact.Limits.Reasons[0] != "max_action_items" {
		t.Fatalf("expected bounded prefix after largest candidate: %+v", artifact.Limits)
	}
	batch, err := PromoteBoundedBatch(artifact, storage, map[string]eval.Report{"cache": report})
	if err != nil {
		t.Fatal(err)
	}
	if batch.Batch == nil || batch.Batch.SelectionOrder != BoundedBatchSelectionOrderGlobalLargest {
		t.Fatalf("bounded batch did not record largest selection order: %+v", batch.Batch)
	}
}

func TestIdleLargestSelectionPrefersLargestCandidate(t *testing.T) {
	root := t.TempDir()
	for _, candidate := range []struct {
		name string
		size int
	}{
		{name: "a-small", size: 1},
		{name: "b-large", size: 64},
	} {
		path := filepath.Join(root, candidate.name)
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, "payload"), bytes.Repeat([]byte{'x'}, candidate.size), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	class := config.Class{Eligibility: "auto", Handler: "bounded_tree", HandlerParameters: config.HandlerParameters{Discovery: config.Discovery{Mode: "bounded"}, SubActions: []config.SubAction{}}, Roots: []config.Root{{Path: root, MaxDepth: 1, AllChildren: true}}, NameGlobs: []string{}, ProtectMarkers: []string{}, DisposableMarkers: []string{}, Sentinels: map[string]config.Sentinel{}, RequireSentinels: []string{}, Age: config.AgePolicy{Source: "self", MinAgeHours: 0, ExcludeGlobs: []string{}}, ExactPins: []string{}, Coverage: config.Coverage{MinDiscoveredItems: 2, MinMatchedItems: 2}}
	report := eval.Evaluate("cache", class, time.Now().Add(time.Second))
	storage := &config.Storage{Classes: map[string]config.Class{"cache": class}}
	storage.Plans.MaxAgeMinutes = 30
	storage.Automatic.MaxItems = 1
	storage.Automatic.MaxBytesGiB = 1
	sourcePath, sourceDigest := "/config", "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	artifact, err := Build(BuildInput{HostID: "darwin:LIVE", AdapterID: "storage/darwin-apfs", AdapterVersion: "2.1.0", HostctlVersion: "0.5.0", Now: time.Date(2026, 9, 8, 12, 0, 0, 0, time.UTC), Source: contract.Config{Source: &sourcePath, Digest: &sourceDigest}, Storage: storage, Capabilities: contract.CapabilitySet{}, Pressure: &eval.PressureEvidence{Tier: eval.PressureTierNormal}, Reports: map[string]eval.Report{"cache": report}})
	if err != nil {
		t.Fatal(err)
	}
	if len(artifact.Actions) != 1 || artifact.Actions[0].Path != filepath.Join(root, "b-large") {
		t.Fatalf("idle auto largest selection did not choose the largest directory unit first: %+v", artifact.Actions)
	}
}

func TestLexicographicSelectionRemainsAvailable(t *testing.T) {
	root := t.TempDir()
	for _, candidate := range []struct {
		name string
		size int
	}{
		{name: "a-small", size: 1},
		{name: "b-large", size: 64},
	} {
		path := filepath.Join(root, candidate.name)
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, "payload"), bytes.Repeat([]byte{'x'}, candidate.size), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	class := config.Class{Eligibility: "auto", Handler: "bounded_tree", HandlerParameters: config.HandlerParameters{Discovery: config.Discovery{Mode: "bounded"}, SubActions: []config.SubAction{}}, Roots: []config.Root{{Path: root, MaxDepth: 1, AllChildren: true}}, NameGlobs: []string{}, ProtectMarkers: []string{}, DisposableMarkers: []string{}, Sentinels: map[string]config.Sentinel{}, RequireSentinels: []string{}, Age: config.AgePolicy{Source: "self", MinAgeHours: 0, ExcludeGlobs: []string{}}, ExactPins: []string{}, Coverage: config.Coverage{MinDiscoveredItems: 2, MinMatchedItems: 2}}
	report := eval.Evaluate("cache", class, time.Now().Add(time.Second))
	storage := &config.Storage{Classes: map[string]config.Class{"cache": class}}
	storage.Plans.MaxAgeMinutes = 30
	storage.Automatic.MaxItems = 1
	storage.Automatic.MaxBytesGiB = 1
	storage.Automatic.SelectionOrder = "candidate_path_lexicographic"
	sourcePath, sourceDigest := "/config", "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	artifact, err := Build(BuildInput{HostID: "darwin:LIVE", AdapterID: "storage/darwin-apfs", AdapterVersion: "2.1.0", HostctlVersion: "0.5.0", Now: time.Date(2026, 9, 8, 12, 0, 0, 0, time.UTC), Source: contract.Config{Source: &sourcePath, Digest: &sourceDigest}, Storage: storage, Capabilities: contract.CapabilitySet{}, Pressure: &eval.PressureEvidence{Tier: eval.PressureTierCritical}, Reports: map[string]eval.Report{"cache": report}})
	if err != nil {
		t.Fatal(err)
	}
	if len(artifact.Actions) != 1 || artifact.Actions[0].Path != filepath.Join(root, "a-small") {
		t.Fatalf("explicit lexicographic order must still win: %+v", artifact.Actions)
	}
}

func TestWorktreeSelfAgeLargestSelectionUsesTreeBytes(t *testing.T) {
	root := t.TempDir()
	wide := filepath.Join(root, "a-wide")
	large := filepath.Join(root, "b-large")
	for _, path := range []string{wide, large} {
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, ".git"), []byte("gitdir: "+filepath.Join(t.TempDir(), "missing")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(wide, "payload"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(large, "payload"), bytes.Repeat([]byte{'x'}, 64), 0o600); err != nil {
		t.Fatal(err)
	}
	class := config.Class{Eligibility: "auto", Handler: "worktree_reclaim", Destroy: &config.Destroy{Scope: "worktree"}, VcsSynced: &config.VcsSynced{Remote: "origin"}, HandlerParameters: config.HandlerParameters{Discovery: config.Discovery{Mode: "linked_worktrees", WorktreeMaxDepth: 1}, SubActions: []config.SubAction{}}, Roots: []config.Root{{Path: root, MaxDepth: 1, AllChildren: true}}, NameGlobs: []string{}, ProtectMarkers: []string{}, DisposableMarkers: []string{}, Sentinels: map[string]config.Sentinel{}, RequireSentinels: []string{}, Age: config.AgePolicy{Source: "self", MinAgeHours: 0, ExcludeGlobs: []string{}}, ExactPins: []string{}, Coverage: config.Coverage{MinDiscoveredItems: 2, MinMatchedItems: 2}}
	report := eval.Report{Name: "trees", State: "healthy", MatchedCandidates: 2, EligibleCandidates: 2, Candidates: []eval.Candidate{
		{Path: wide, SizeBytes: 4096},
		{Path: large, SizeBytes: 4096},
	}}
	storage := &config.Storage{Classes: map[string]config.Class{"trees": class}}
	storage.Plans.MaxAgeMinutes = 30
	storage.Automatic.MaxItems = 1
	storage.Automatic.MaxBytesGiB = 1
	storage.Automatic.SelectionOrder = "largest_candidate_bytes"
	sourcePath, sourceDigest := "/config", "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	artifact, err := Build(BuildInput{HostID: "linux:LIVE", AdapterID: "storage/linux-fs", AdapterVersion: "2.1.0", HostctlVersion: "0.5.0", Now: time.Date(2026, 9, 8, 12, 0, 0, 0, time.UTC), Source: contract.Config{Source: &sourcePath, Digest: &sourceDigest}, Storage: storage, Capabilities: contract.CapabilitySet{}, Reports: map[string]eval.Report{"trees": report}})
	if err != nil {
		t.Fatal(err)
	}
	if len(artifact.Actions) != 1 || artifact.Actions[0].Path != large {
		t.Fatalf("worktree self-age auto order ranked inode size instead of tree bytes: %+v", artifact.Actions)
	}
}

func TestDirectoryUnitIncompleteMeasurementCannotUnderchargeBudget(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "fat")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a", "b", "c"} {
		if err := os.WriteFile(filepath.Join(target, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	previous := directoryUnitMeasureLimit
	directoryUnitMeasureLimit = 1
	t.Cleanup(func() { directoryUnitMeasureLimit = previous })
	class := config.Class{Eligibility: "auto", Handler: "bounded_tree", HandlerParameters: config.HandlerParameters{Discovery: config.Discovery{Mode: "bounded"}, SubActions: []config.SubAction{}}, Roots: []config.Root{{Path: root, MaxDepth: 1, AllChildren: true}}, NameGlobs: []string{}, ProtectMarkers: []string{}, DisposableMarkers: []string{}, Sentinels: map[string]config.Sentinel{}, RequireSentinels: []string{}, Age: config.AgePolicy{Source: "self", MinAgeHours: 0, ExcludeGlobs: []string{}}, ExactPins: []string{}, Coverage: config.Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1}}
	report := eval.Evaluate("cache", class, time.Now().Add(time.Second))
	storage := &config.Storage{Classes: map[string]config.Class{"cache": class}}
	storage.Plans.MaxAgeMinutes = 30
	storage.Automatic.MaxItems = 10
	storage.Automatic.MaxBytesGiB = 1
	sourcePath, sourceDigest := "/config", "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	artifact, err := Build(BuildInput{HostID: "darwin:LIVE", AdapterID: "storage/darwin-apfs", AdapterVersion: "2.1.0", HostctlVersion: "0.5.0", Now: time.Date(2026, 9, 8, 12, 0, 0, 0, time.UTC), Source: contract.Config{Source: &sourcePath, Digest: &sourceDigest}, Storage: storage, Capabilities: contract.CapabilitySet{}, Reports: map[string]eval.Report{"cache": report}})
	if err != nil {
		t.Fatal(err)
	}
	if len(artifact.Actions) != 0 || !artifact.Limits.Truncated || artifact.Limits.Reasons[0] != CandidateMeasurementOverflow {
		t.Fatalf("unknown total must defer the whole directory rather than undercharge its budget: %+v", artifact)
	}
}

func TestMeasurementOverflowCountsOnlyEligibleCandidateRoots(t *testing.T) {
	previous := directoryUnitMeasureLimit
	directoryUnitMeasureLimit = 1
	t.Cleanup(func() { directoryUnitMeasureLimit = previous })
	for _, eligible := range []bool{false, true} {
		name := "retained_sub_action"
		if eligible {
			name = "eligible_candidate"
		}
		t.Run(name, func(t *testing.T) {
			retained := t.TempDir()
			target := filepath.Join(retained, "build")
			if err := os.Mkdir(target, 0700); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"a", "b", "c"} {
				if err := os.WriteFile(filepath.Join(target, name), []byte("x"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			class := config.Class{Eligibility: "auto", Handler: "bounded_tree", HandlerParameters: config.HandlerParameters{SubActions: []config.SubAction{{Type: "prune_matching_descendants", RelativeGlobs: []string{"build"}}}}}
			report := eval.Report{Name: "cache", State: "healthy", MatchedCandidates: 1}
			wantDeferred := 0
			if eligible {
				report.EligibleCandidates = 1
				report.Candidates = []eval.Candidate{{Path: target}}
				wantDeferred = 1
			} else {
				report.Retained = []eval.Candidate{{Path: retained, Reason: "active_claim:claimed:owner"}}
			}
			storage := &config.Storage{Classes: map[string]config.Class{"cache": class}}
			storage.Plans.MaxAgeMinutes = 30
			storage.Automatic.MaxItems, storage.Automatic.MaxBytesGiB = 10, 1
			artifact, err := Build(BuildInput{HostID: "fixture", Now: time.Now(), Source: testPlanSource(), Storage: storage, Reports: map[string]eval.Report{"cache": report}})
			if err != nil {
				t.Fatal(err)
			}
			// Both unknown-size targets stay deferred and visibly truncate the plan.
			// Only the eligible root may contribute to candidate eligibility metrics.
			if len(artifact.Actions) != 0 || !artifact.Limits.Truncated || !reflect.DeepEqual(artifact.Limits.Reasons, []string{CandidateMeasurementOverflow}) {
				t.Fatalf("incomplete measurement must still withhold the target: %+v", artifact)
			}
			counts := artifact.ClassCounts["cache"]
			if counts.DeferredReasons[CandidateMeasurementOverflow] != wantDeferred || counts.EligibleCandidates != wantDeferred || counts.PlannedCandidates != 0 {
				t.Fatalf("sub-action counted as an eligible-candidate deferral: %+v", counts)
			}
		})
	}
}

// TestRemainingBudgetNeverSlicesATargetExpansion is the regression for a plan
// this repository actually produced: on m4-air the scratch-tmp budget ran out
// part-way through a candidate holding several hundred descendants, so the plan
// carried that candidate's deep file removals, omitted the removal of the
// candidate directory itself, and still counted it in planned_candidates. Apply
// refuses every truncated plan, so nothing was at risk of being half-removed —
// but the plan is also the artifact a human reviews, and it described emptying a
// tree while keeping it. Whole targets or none, whatever the budget.
func TestRemainingBudgetNeverSlicesATargetExpansion(t *testing.T) {
	root := t.TempDir()
	// Two sibling candidates, each a directory holding three files: four actions
	// per candidate, deepest-first, the directory itself last.
	for _, name := range []string{"first", "second"} {
		target := filepath.Join(root, name)
		if err := os.Mkdir(target, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, leaf := range []string{"a", "b", "c"} {
			if err := os.WriteFile(filepath.Join(target, leaf), []byte("payload"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	class := config.Class{Eligibility: "auto", Handler: "bounded_tree", HandlerParameters: config.HandlerParameters{Discovery: config.Discovery{Mode: "bounded"}, SubActions: []config.SubAction{}}, Roots: []config.Root{{Path: root, MaxDepth: 1, AllChildren: true}}, NameGlobs: []string{}, ProtectMarkers: []string{}, DisposableMarkers: []string{}, Sentinels: map[string]config.Sentinel{}, RequireSentinels: []string{}, Age: config.AgePolicy{Source: "self", MinAgeHours: 0, ExcludeGlobs: []string{}}, ExactPins: []string{}, Coverage: config.Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1}}
	report := eval.Evaluate("cache", class, time.Now().Add(time.Second))
	storage := &config.Storage{Classes: map[string]config.Class{"cache": class}}
	storage.Plans.MaxAgeMinutes = 30
	storage.Automatic.MaxBytesGiB = 1
	// Six items: enough for the first candidate whole, not enough for the second.
	storage.Automatic.MaxItems = 6
	sourcePath, sourceDigest := "/config", "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	artifact, err := Build(BuildInput{HostID: "darwin:LIVE", AdapterID: "storage/darwin-apfs", AdapterVersion: "2.1.0", HostctlVersion: "0.2.0-m1", Now: time.Date(2026, 8, 19, 12, 0, 0, 0, time.UTC), Source: contract.Config{Source: &sourcePath, Digest: &sourceDigest}, Storage: storage, Capabilities: contract.CapabilitySet{}, Reports: map[string]eval.Report{"cache": report}})
	if err != nil {
		t.Fatal(err)
	}
	if artifact.Limits.Truncated {
		t.Fatalf("directory units should both fit: %+v", artifact.Limits)
	}
	if len(artifact.Actions) != 2 {
		t.Fatalf("expected one directory unit per candidate, got %d actions", len(artifact.Actions))
	}
	if counts := artifact.ClassCounts["cache"]; counts.PlannedCandidates != 2 || counts.PlannedActions != 2 {
		t.Fatalf("counts do not describe both whole candidates: %+v", counts)
	}
	// The invariant itself: every path named in the plan has each of its planned
	// ancestors, up to and including the candidate root, named too.
	planned := make(map[string]bool, len(artifact.Actions))
	for _, action := range artifact.Actions {
		planned[action.Path] = true
	}
	for _, action := range artifact.Actions {
		for dir := filepath.Dir(action.Path); strings.HasPrefix(dir, root+string(filepath.Separator)); dir = filepath.Dir(dir) {
			if !planned[dir] {
				t.Fatalf("plan removes %s but never removes its parent %s: the tree would be emptied and kept", action.Path, dir)
			}
		}
	}
}

func TestRemainingItemCollapseDoesNotRelaxByteBudget(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"first", "second"} {
		target := filepath.Join(root, name)
		if err := os.Mkdir(target, 0o755); err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(target, "large")
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(file, 600<<20); err != nil {
			t.Fatal(err)
		}
	}
	class := config.Class{Eligibility: "auto", Handler: "bounded_tree", HandlerParameters: config.HandlerParameters{Discovery: config.Discovery{Mode: "bounded"}, SubActions: []config.SubAction{}}, Roots: []config.Root{{Path: root, MaxDepth: 1, AllChildren: true}}, NameGlobs: []string{}, ProtectMarkers: []string{}, DisposableMarkers: []string{}, Sentinels: map[string]config.Sentinel{}, RequireSentinels: []string{}, Age: config.AgePolicy{Source: "self", MinAgeHours: 0, ExcludeGlobs: []string{}}, ExactPins: []string{}, Coverage: config.Coverage{MinDiscoveredItems: 2, MinMatchedItems: 2}}
	report := eval.Evaluate("cache", class, time.Now().Add(time.Second))
	storage := &config.Storage{Classes: map[string]config.Class{"cache": class}}
	storage.Plans.MaxAgeMinutes = 30
	storage.Automatic.MaxItems = 3
	storage.Automatic.MaxBytesGiB = 1
	sourcePath, sourceDigest := "/config", "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	artifact, err := Build(BuildInput{HostID: "darwin:LIVE", AdapterID: "storage/darwin-apfs", AdapterVersion: "2.1.0", HostctlVersion: "0.4.0", Now: time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC), Source: contract.Config{Source: &sourcePath, Digest: &sourceDigest}, Storage: storage, Capabilities: contract.CapabilitySet{}, Reports: map[string]eval.Report{"cache": report}})
	if err != nil {
		t.Fatal(err)
	}
	if !artifact.Limits.Truncated || !reflect.DeepEqual(artifact.Limits.Reasons, []string{"max_action_bytes"}) {
		t.Fatalf("byte pressure was relaxed by item compaction: %+v", artifact.Limits)
	}
	if counts := artifact.ClassCounts["cache"]; counts.PlannedCandidates != 1 || counts.PlannedActions != 1 {
		t.Fatalf("counts=%+v actions=%d", counts, len(artifact.Actions))
	}
}

func TestApparentTreeBytesFailsOnIncompleteTraversal(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	if _, err := apparentTreeBytesContext(context.Background(), missing); err == nil {
		t.Fatal("an incomplete directory-unit measurement must fail closed")
	}
}

func TestPlanTraversalCancellationAndLimitFailClosed(t *testing.T) {
	root := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := expandContext(ctx, "cache", root, &eval.Report{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled expansion error=%v", err)
	}

	current := root
	for i := 0; i <= boundedfs.MaxDepth; i++ {
		current = filepath.Join(current, "x")
		if err := os.Mkdir(current, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := apparentTreeBytesContext(context.Background(), root); !errors.Is(err, boundedfs.ErrLimit) {
		t.Fatalf("deep expansion error=%v", err)
	}
}

func TestExpandDropsVanishedCandidatesWithoutFailingClosedOnENOENT(t *testing.T) {
	root := t.TempDir()
	keep := filepath.Join(root, "keep")
	gone := filepath.Join(root, "gone")
	for _, path := range []string{keep, gone} {
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, "leaf"), []byte("payload"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	class := config.Class{Eligibility: "auto", Handler: "bounded_tree", HandlerParameters: config.HandlerParameters{Discovery: config.Discovery{Mode: "bounded"}, SubActions: []config.SubAction{}}, Roots: []config.Root{{Path: root, MaxDepth: 1, AllChildren: true}}, NameGlobs: []string{}, ProtectMarkers: []string{}, DisposableMarkers: []string{}, Sentinels: map[string]config.Sentinel{}, RequireSentinels: []string{}, Age: config.AgePolicy{Source: "self", MinAgeHours: 0, ExcludeGlobs: []string{}}, ExactPins: []string{}, Coverage: config.Coverage{MinDiscoveredItems: 2, MinMatchedItems: 2}}
	report := eval.Evaluate("cache", class, time.Now().Add(time.Second))
	if report.EligibleCandidates != 2 {
		t.Fatalf("eligible=%d want 2", report.EligibleCandidates)
	}
	if err := os.RemoveAll(gone); err != nil {
		t.Fatal(err)
	}
	storage := &config.Storage{Classes: map[string]config.Class{"cache": class}}
	storage.Plans.MaxAgeMinutes = 30
	storage.Automatic.MaxItems = 100
	storage.Automatic.MaxBytesGiB = 1
	sourcePath, sourceDigest := "/config", "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	artifact, err := Build(BuildInput{HostID: "darwin:LIVE", AdapterID: "storage/darwin-apfs", AdapterVersion: "2.1.0", HostctlVersion: "0.2.0-m1", Now: time.Date(2026, 8, 19, 12, 0, 0, 0, time.UTC), Source: contract.Config{Source: &sourcePath, Digest: &sourceDigest}, Storage: storage, Capabilities: contract.CapabilitySet{}, Reports: map[string]eval.Report{"cache": report}})
	if err != nil {
		t.Fatalf("ENOENT during expand failed the plan: %v", err)
	}
	if artifact.ClassCounts["cache"].VanishedCandidates < 1 {
		t.Fatalf("vanished was not recorded: %+v", artifact.ClassCounts)
	}
	if artifact.ClassCounts["cache"].PlannedCandidates != 1 {
		t.Fatalf("vanished candidate was not dropped: %+v", artifact.ClassCounts)
	}
	for _, action := range artifact.Actions {
		if action.Path == gone || strings.HasPrefix(action.Path, gone+string(os.PathSeparator)) {
			t.Fatalf("plan still contains vanished path %s", action.Path)
		}
	}
}

func TestReviewClassContributesNoPlanActions(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "retired-one")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	class := config.Class{Eligibility: "review", Handler: "bounded_tree", HandlerParameters: config.HandlerParameters{Discovery: config.Discovery{Mode: "bounded"}, SubActions: []config.SubAction{{Type: "prune_matching_descendants", RelativeGlobs: []string{"*"}}}}, Roots: []config.Root{{Path: root, MaxDepth: 1, AllChildren: true}}, NameGlobs: []string{}, ProtectMarkers: []string{}, DisposableMarkers: []string{}, Sentinels: map[string]config.Sentinel{}, RequireSentinels: []string{}, Age: config.AgePolicy{Source: "self", MinAgeHours: 0, ExcludeGlobs: []string{}}, ExactPins: []string{}, Coverage: config.Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1}}
	report := eval.Evaluate("review", class, time.Now().Add(time.Second))
	if report.EligibleCandidates != 0 || report.MatchedCandidates != 1 {
		t.Fatalf("review eval matched=%d eligible=%d", report.MatchedCandidates, report.EligibleCandidates)
	}
	storage := &config.Storage{Classes: map[string]config.Class{"review": class}}
	storage.Plans.MaxAgeMinutes = 30
	storage.Automatic.MaxItems = 100
	storage.Automatic.MaxBytesGiB = 1
	sourcePath, sourceDigest := "/config", "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	artifact, err := Build(BuildInput{HostID: "darwin:LIVE", AdapterID: "storage/darwin-apfs", AdapterVersion: "2.1.0", HostctlVersion: "0.2.0-m1", Now: time.Date(2026, 8, 19, 12, 0, 0, 0, time.UTC), Source: contract.Config{Source: &sourcePath, Digest: &sourceDigest}, Storage: storage, Capabilities: contract.CapabilitySet{}, Reports: map[string]eval.Report{"review": report}})
	if err != nil {
		t.Fatal(err)
	}
	if len(artifact.Actions) != 0 || artifact.ClassCounts["review"].PlannedActions != 0 {
		t.Fatalf("review class leaked automatic actions: %+v", artifact)
	}
}

func TestWorktreeReclaimPlanEndsWithAdminDir(t *testing.T) {
	root := t.TempDir()
	main := filepath.Join(root, "main")
	linked := filepath.Join(root, "linked")
	run := func(dir string, args ...string) {
		t.Helper()
		gitBinary := "git"
		if _, err := os.Stat("/usr/bin/git"); err == nil {
			gitBinary = "/usr/bin/git"
		}
		cmd := exec.Command(gitBinary, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=hostctl", "GIT_AUTHOR_EMAIL=hostctl@example.invalid", "GIT_COMMITTER_NAME=hostctl", "GIT_COMMITTER_EMAIL=hostctl@example.invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if err := os.Mkdir(main, 0o755); err != nil {
		t.Fatal(err)
	}
	origin := filepath.Join(root, "origin.git")
	run(root, "init", "-q", "--bare", "-b", "main", origin)
	run(main, "init", "-q", "-b", "main")
	run(main, "commit", "--allow-empty", "-qm", "one")
	run(main, "remote", "add", "origin", origin)
	run(main, "push", "-q", "origin", "main")
	run(main, "worktree", "add", "-q", linked)
	admin, err := os.ReadFile(filepath.Join(linked, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	adminDir := strings.TrimSpace(strings.TrimPrefix(string(admin), "gitdir: "))
	class := config.Class{Eligibility: "auto", Handler: "worktree_reclaim", Destroy: &config.Destroy{Scope: "worktree"}, VcsSynced: &config.VcsSynced{Remote: "origin"}, HandlerParameters: config.HandlerParameters{Discovery: config.Discovery{Mode: "linked_worktrees", WorktreeMaxDepth: 1}, SubActions: []config.SubAction{}}, Roots: []config.Root{{Path: root, MaxDepth: 1, AllChildren: true}}, NameGlobs: []string{}, ProtectMarkers: []string{}, DisposableMarkers: []string{}, Sentinels: map[string]config.Sentinel{}, RequireSentinels: []string{}, Age: config.AgePolicy{Source: "self", MinAgeHours: 0, ExcludeGlobs: []string{}}, ExactPins: []string{}, Coverage: config.Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1}}
	report := eval.Evaluate("trees", class, time.Now().Add(time.Second))
	if report.EligibleCandidates != 1 {
		t.Fatalf("eligible=%d retained=%+v evidence=%+v", report.EligibleCandidates, report.Retained, report.EvidenceSample)
	}
	storage := &config.Storage{Classes: map[string]config.Class{"trees": class}}
	storage.Plans.MaxAgeMinutes = 30
	storage.Automatic.MaxItems = 10000
	storage.Automatic.MaxBytesGiB = 1
	sourcePath, sourceDigest := "/config", "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	artifact, err := Build(BuildInput{HostID: "linux:LIVE", AdapterID: "storage/linux-fs", AdapterVersion: "2.1.0", HostctlVersion: "0.3.0", Now: time.Date(2026, 8, 22, 12, 0, 0, 0, time.UTC), Source: contract.Config{Source: &sourcePath, Digest: &sourceDigest}, Storage: storage, Capabilities: contract.CapabilitySet{}, Reports: map[string]eval.Report{"trees": report}})
	if err != nil {
		t.Fatal(err)
	}
	if len(artifact.Actions) < 3 {
		t.Fatalf("expected worktree + admin expansion, got %d: %+v", len(artifact.Actions), artifact.Actions)
	}
	last := artifact.Actions[len(artifact.Actions)-1].Path
	if last != adminDir {
		t.Fatalf("last action %s want admin %s", last, adminDir)
	}
	sawWorktree := -1
	for i, action := range artifact.Actions {
		if action.Path == linked {
			sawWorktree = i
		}
		if action.Operation == "git_worktree_remove" {
			t.Fatalf("plan used VCS remove primitive: %+v", action)
		}
	}
	if sawWorktree < 0 || sawWorktree >= len(artifact.Actions)-1 {
		t.Fatalf("worktree dir missing or after admin: last=%s actions=%+v", last, artifact.Actions)
	}
}

// Eligible siblings must still become actions when a peer candidate's gate is
// indeterminate. Planning the class is refused only when the class itself
// could not be evaluated (unreadable root), not because one nested path failed
// a sentinel probe.
func TestBuildPlansEligibleSiblingsWhenAPeerGateIsIndeterminate(t *testing.T) {
	root := t.TempDir()
	good := filepath.Join(root, "good")
	if err := os.MkdirAll(filepath.Join(good, "build"), 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		if _, err := os.Stat("/usr/bin/git"); err == nil {
			cmd = exec.Command("/usr/bin/git", args...)
		}
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=hostctl", "GIT_AUTHOR_EMAIL=hostctl@example.invalid", "GIT_COMMITTER_NAME=hostctl", "GIT_COMMITTER_EMAIL=hostctl@example.invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run(good, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(good, ".gitignore"), []byte("build\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "bad", "build"), 0o755); err != nil {
		t.Fatal(err)
	}
	class := config.Class{Eligibility: "auto", Handler: "bounded_tree", HandlerParameters: config.HandlerParameters{Discovery: config.Discovery{Mode: "bounded"}, SubActions: []config.SubAction{}}, Roots: []config.Root{{Path: root, MaxDepth: 2, ExcludeNames: []string{".git"}}}, NameGlobs: []string{"build"}, ProtectMarkers: []string{}, DisposableMarkers: []string{}, Sentinels: map[string]config.Sentinel{"ignored": {Type: "git_ignored"}}, RequireSentinels: []string{"ignored"}, Age: config.AgePolicy{Source: "self", MinAgeHours: 0, ExcludeGlobs: []string{}}, ExactPins: []string{}, Coverage: config.Coverage{MinDiscoveredItems: 1, MinMatchedItems: 2}}
	report := eval.Evaluate("artifacts", class, time.Now().Add(time.Second))
	if report.State != "healthy" || report.EligibleCandidates != 1 {
		t.Fatalf("fixture did not produce one eligible sibling: state=%s eligible=%d evidence=%+v", report.State, report.EligibleCandidates, report.EvidenceSample)
	}
	storage := &config.Storage{Classes: map[string]config.Class{"artifacts": class}}
	storage.Plans.MaxAgeMinutes = 30
	storage.Automatic.MaxItems = 100
	storage.Automatic.MaxBytesGiB = 1
	sourcePath, sourceDigest := "/config", "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	artifact, err := Build(BuildInput{HostID: "darwin:LIVE", AdapterID: "storage/darwin-apfs", AdapterVersion: "2.1.0", HostctlVersion: "0.5.2", Now: time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC), Source: contract.Config{Source: &sourcePath, Digest: &sourceDigest}, Storage: storage, Capabilities: contract.CapabilitySet{}, Reports: map[string]eval.Report{"artifacts": report}})
	if err != nil {
		t.Fatalf("eligible siblings were refused because a peer was indeterminate: %v", err)
	}
	if artifact.ClassCounts["artifacts"].PlannedCandidates != 1 {
		t.Fatalf("planned_candidates=%d want 1: %+v", artifact.ClassCounts["artifacts"].PlannedCandidates, artifact.ClassCounts)
	}
	for _, action := range artifact.Actions {
		if strings.Contains(action.Path, string(filepath.Separator)+"bad"+string(filepath.Separator)) || strings.HasSuffix(action.Path, string(filepath.Separator)+"bad") {
			t.Fatalf("ineligible peer was planned: %+v", action)
		}
	}
}

func TestBuildRefusesAClassWhoseRootCouldNotBeEvaluated(t *testing.T) {
	file := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(file, []byte("payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	unreadable := filepath.Join(file, "child")
	class := config.Class{Eligibility: "auto", Handler: "bounded_tree", HandlerParameters: config.HandlerParameters{Discovery: config.Discovery{Mode: "bounded"}, SubActions: []config.SubAction{}}, Roots: []config.Root{{Path: unreadable, MaxDepth: 1, AllChildren: true}}, NameGlobs: []string{}, ProtectMarkers: []string{}, DisposableMarkers: []string{}, Sentinels: map[string]config.Sentinel{}, RequireSentinels: []string{}, Age: config.AgePolicy{Source: "self", MinAgeHours: 0, ExcludeGlobs: []string{}}, ExactPins: []string{}, Coverage: config.Coverage{MinDiscoveredItems: 0, MinMatchedItems: 0}}
	report := eval.Evaluate("broken", class, time.Now().Add(time.Second))
	if report.State != "indeterminate" {
		t.Fatalf("ENOTDIR root state=%s want indeterminate", report.State)
	}
	storage := &config.Storage{Classes: map[string]config.Class{"broken": class}}
	storage.Plans.MaxAgeMinutes = 30
	storage.Automatic.MaxItems = 100
	storage.Automatic.MaxBytesGiB = 1
	sourcePath, sourceDigest := "/config", "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	_, err := Build(BuildInput{HostID: "darwin:LIVE", AdapterID: "storage/darwin-apfs", AdapterVersion: "2.1.0", HostctlVersion: "0.5.2", Now: time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC), Source: contract.Config{Source: &sourcePath, Digest: &sourceDigest}, Storage: storage, Capabilities: contract.CapabilitySet{}, Reports: map[string]eval.Report{"broken": report}})
	if err == nil {
		t.Fatal("an unevaluable class was planned")
	}
}

func TestWorktreeArtifactsPlanOneActionForAFatTree(t *testing.T) {
	root := t.TempDir()
	venv := filepath.Join(root, ".venv")
	if err := os.Mkdir(venv, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		if err := os.WriteFile(filepath.Join(venv, fmt.Sprintf("f%02d", i)), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	class := config.Class{
		Eligibility: "auto", Handler: "worktree_artifacts",
		HandlerParameters: config.HandlerParameters{Discovery: config.Discovery{Mode: "staged_worktrees"}, SubActions: []config.SubAction{}},
	}
	storage := &config.Storage{Classes: map[string]config.Class{"worktree-artifacts": class}}
	storage.Plans.MaxAgeMinutes = 30
	storage.Automatic.MaxItems = 10
	storage.Automatic.MaxBytesGiB = 1
	sourcePath, sourceDigest := "/config", "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	report := eval.Report{
		State: "healthy", EligibleCandidates: 1, MatchedCandidates: 1,
		Candidates: []eval.Candidate{{Path: venv}},
	}
	input := BuildInput{
		HostID: "darwin:LIVE", AdapterID: "storage/darwin-apfs", AdapterVersion: "0.1.0",
		HostctlVersion: "0.3.0-dev", Now: time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC),
		Source:  contract.Config{Source: &sourcePath, Digest: &sourceDigest},
		Storage: storage, Capabilities: contract.CapabilitySet{},
		Reports: map[string]eval.Report{"worktree-artifacts": report},
	}
	artifact, err := Build(input)
	if err != nil {
		t.Fatal(err)
	}
	if len(artifact.Actions) != 1 || artifact.Actions[0].Path != venv || artifact.Actions[0].Operation != "remove_directory" {
		t.Fatalf("fat tree must plan one remove_directory, got %+v", artifact.Actions)
	}
	if artifact.Limits.Truncated {
		t.Fatalf("fat tree was truncated: %+v", artifact.Limits)
	}
	if artifact.Actions[0].Metadata.SizeBytes < 20 {
		t.Fatalf("directory-unit plan must journal file bytes, got %d", artifact.Actions[0].Metadata.SizeBytes)
	}
}

func TestWorktreeArtifactsInnerCompilerOutputKeepsExactDirectoryUnit(t *testing.T) {
	root := t.TempDir()
	debug := filepath.Join(root, ".build", "debug")
	if err := os.MkdirAll(filepath.Join(debug, "objects"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(debug, "a.o"), []byte("o"), 0o600); err != nil {
		t.Fatal(err)
	}
	class := config.Class{
		Eligibility: "auto", Handler: "worktree_artifacts",
		HandlerParameters: config.HandlerParameters{Discovery: config.Discovery{Mode: "staged_worktrees"}, SubActions: []config.SubAction{}},
	}
	storage := &config.Storage{Classes: map[string]config.Class{"compiler-output": class}}
	storage.Plans.MaxAgeMinutes = 30
	storage.Automatic.MaxItems = 10
	storage.Automatic.MaxBytesGiB = 1
	sourcePath, sourceDigest := "/config", "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	report := eval.Report{
		State: "healthy", EligibleCandidates: 1, MatchedCandidates: 1,
		Candidates: []eval.Candidate{{Path: debug}},
	}
	input := BuildInput{
		HostID: "darwin:LIVE", AdapterID: "storage/darwin-apfs", AdapterVersion: "0.1.0",
		HostctlVersion: "0.3.0-dev", Now: time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC),
		Source:  contract.Config{Source: &sourcePath, Digest: &sourceDigest},
		Storage: storage, Capabilities: contract.CapabilitySet{},
		Reports: map[string]eval.Report{"compiler-output": report},
	}
	artifact, err := Build(input)
	if err != nil {
		t.Fatal(err)
	}
	if len(artifact.Actions) != 1 {
		t.Fatalf("inner compiler output must plan one directory unit, got %+v", artifact.Actions)
	}
	action := artifact.Actions[0]
	if action.Path != debug || action.CandidateRoot != debug || action.Operation != "remove_directory" {
		t.Fatalf("deletion target must be the inspected inner directory: %+v", action)
	}
	if strings.Contains(action.Path, "checkouts") || filepath.Base(action.Path) == ".build" {
		t.Fatalf("plan selected a store or container: %+v", action)
	}
}

// A review class is the prescription saying "safe by every rule I can state,
// and a person still decides". These are the two halves of that sentence.
func TestReviewClassPlansOnlyWhatAPersonApproved(t *testing.T) {
	root := t.TempDir()
	names := []string{"approved", "declined"}
	for _, name := range names {
		target := filepath.Join(root, name)
		if err := os.Mkdir(target, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(target, "leaf"), []byte("payload"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	approved := filepath.Join(root, "approved")

	class := config.Class{Eligibility: "review", Handler: "bounded_tree", HandlerParameters: config.HandlerParameters{Discovery: config.Discovery{Mode: "bounded"}, SubActions: []config.SubAction{}}, Roots: []config.Root{{Path: root, MaxDepth: 1, AllChildren: true}}, NameGlobs: []string{}, ProtectMarkers: []string{}, DisposableMarkers: []string{}, Sentinels: map[string]config.Sentinel{}, RequireSentinels: []string{}, Age: config.AgePolicy{Source: "self", MinAgeHours: 0, ExcludeGlobs: []string{}}, ExactPins: []string{}, Coverage: config.Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1}}
	now := time.Date(2026, 8, 26, 12, 0, 0, 0, time.UTC)
	report := eval.Evaluate("worktrees", class, time.Now().Add(time.Second))
	if report.EligibleCandidates != 0 || len(report.Retained) != 2 {
		t.Fatalf("fixture is not a review class holding two candidates: %+v", report)
	}
	for _, retained := range report.Retained {
		if retained.Reason != "eligibility_review" {
			t.Fatalf("fixture candidate %s was held by %s, not by the review rule", retained.Path, retained.Reason)
		}
	}
	storage := &config.Storage{Classes: map[string]config.Class{"worktrees": class}}
	storage.Plans.MaxAgeMinutes = 30
	storage.Automatic.MaxItems = 100
	storage.Automatic.MaxBytesGiB = 1
	sourcePath, sourceDigest := "/config", "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	input := func() BuildInput {
		return BuildInput{HostID: "darwin:LIVE", AdapterID: "storage/darwin-apfs", AdapterVersion: "2.1.0", HostctlVersion: "0.3.0", Now: now, Source: contract.Config{Source: &sourcePath, Digest: &sourceDigest}, Storage: storage, Capabilities: contract.CapabilitySet{}, Reports: map[string]eval.Report{"worktrees": report}}
	}

	// Without an acknowledgement the class contributes nothing, and the plan
	// digests exactly as it did before the mechanism existed: the new member
	// is omitted rather than emitted empty.
	unacknowledged, err := Build(input())
	if err != nil {
		t.Fatal(err)
	}
	if len(unacknowledged.Actions) != 0 || unacknowledged.ReviewAcknowledgements != nil {
		t.Fatalf("a review class acted without a person: %d actions, acks %+v", len(unacknowledged.Actions), unacknowledged.ReviewAcknowledgements)
	}
	encoded, err := json.Marshal(unacknowledged)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "review_acknowledgements") {
		t.Fatalf("an unacknowledged plan carries the member and so cannot digest identically to an older one: %s", encoded)
	}

	// With one, exactly the approved candidate is planned, and the plan says
	// who approved it.
	identity, identityErr := review.IdentityOf(approved)
	if identityErr != nil {
		t.Fatal(identityErr)
	}
	withAck := input()
	withAck.Acknowledgements = map[string]review.Binding{"worktrees": {
		Class: "worktrees", AcknowledgedBy: "david", IssuedAt: "2026-08-26T11:00:00Z",
		DocumentDigest: "sha256:bb00000000000000000000000000000000000000000000000000000000000000",
		Approved:       map[string]review.Identity{approved: identity},
	}}
	artifact, err := Build(withAck)
	if err != nil {
		t.Fatal(err)
	}
	if len(artifact.Actions) == 0 {
		t.Fatal("an acknowledged review candidate planned nothing")
	}
	for _, action := range artifact.Actions {
		if !strings.HasPrefix(action.Path, approved) {
			t.Fatalf("the plan touched %s, which nobody approved", action.Path)
		}
	}
	if counts := artifact.ClassCounts["worktrees"]; counts.PlannedCandidates != 1 || counts.EligibleCandidates != 1 {
		t.Fatalf("class counts do not describe one acknowledged candidate: %+v", counts)
	}
	if len(artifact.ReviewAcknowledgements) != 1 {
		t.Fatalf("the plan did not record the approval: %+v", artifact.ReviewAcknowledgements)
	}
	recorded := artifact.ReviewAcknowledgements[0]
	if recorded.AcknowledgedBy != "david" || recorded.DocumentDigest == "" || len(recorded.Candidates) != 1 || recorded.Candidates[0] != approved {
		t.Fatalf("the recorded approval is not the one that was given: %+v", recorded)
	}
	// The plan carries the identity that was approved, and its action on the
	// candidate root targets that identity.
	if len(recorded.Identities) != 1 || recorded.Identities[0] != (AcknowledgedIdentity{Path: approved, Device: identity.Device, Inode: identity.Inode}) {
		t.Fatalf("the plan does not record the approved identity: %+v", recorded.Identities)
	}
	if fault := AcknowledgedIdentityFault(artifact, recorded, approved); fault != "" {
		t.Fatalf("the approval does not bind the planned action: %s", fault)
	}

	// The sheet's identity check runs before a candidate is expanded. A
	// directory swapped at the same path in between reaches Build as an
	// approval for one identity and a path that now names another. No plan.
	swapped := input()
	swapped.Acknowledgements = map[string]review.Binding{"worktrees": {
		Class: "worktrees", AcknowledgedBy: "david", IssuedAt: "2026-08-26T11:00:00Z",
		DocumentDigest: "sha256:bb00000000000000000000000000000000000000000000000000000000000000",
		Approved:       map[string]review.Identity{approved: {Device: identity.Device, Inode: identity.Inode + "0"}},
	}}
	if _, err := Build(swapped); err == nil || !strings.Contains(err.Error(), "named a different directory") {
		t.Fatalf("a candidate replaced after it was approved was planned: %v", err)
	}

	// The approval is inside the digest: it cannot be attached to a plan
	// afterwards, and cannot be stripped from one without invalidating it.
	stripped := artifact
	stripped.ReviewAcknowledgements = nil
	strippedDigest, err := Digest(stripped)
	if err != nil {
		t.Fatal(err)
	}
	if strippedDigest == artifact.Digest {
		t.Fatal("removing the recorded approval left the plan digest unchanged")
	}
}

// A worktree with more entries than max_items must not be permanently
// unplannable. It collapses to a directory unit exactly as an overflowing
// bounded-tree candidate does, and the deregistration half stays fully expanded
// after it, in the order SPEC §11.1 makes normative.
//
// This is the same defect d924138 fixed for bounded trees, reappearing in the
// worktree scope because a worktree's expansion does not end at the candidate
// root. On m4-air it made 7 of 8 gate-passing worktrees unplannable.
func TestFatWorktreeCollapsesToADirectoryUnitAndStillDeregisters(t *testing.T) {
	root := t.TempDir()
	main := filepath.Join(root, "main")
	linked := filepath.Join(root, "linked")
	run := func(dir string, args ...string) {
		t.Helper()
		gitBinary := "git"
		if _, err := os.Stat("/usr/bin/git"); err == nil {
			gitBinary = "/usr/bin/git"
		}
		cmd := exec.Command(gitBinary, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=hostctl", "GIT_AUTHOR_EMAIL=hostctl@example.invalid", "GIT_COMMITTER_NAME=hostctl", "GIT_COMMITTER_EMAIL=hostctl@example.invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if err := os.Mkdir(main, 0o755); err != nil {
		t.Fatal(err)
	}
	origin := filepath.Join(root, "origin.git")
	run(root, "init", "-q", "--bare", "-b", "main", origin)
	run(main, "init", "-q", "-b", "main")
	run(main, "commit", "--allow-empty", "-qm", "one")
	run(main, "remote", "add", "origin", origin)
	run(main, "push", "-q", "origin", "main")
	run(main, "worktree", "add", "-q", linked)
	admin, err := os.ReadFile(filepath.Join(linked, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	adminDir := strings.TrimSpace(strings.TrimPrefix(string(admin), "gitdir: "))
	// Untracked files would block destroy scope, so the fat tree is ignored
	// build output, which is what actually makes real worktrees fat.
	if err := os.WriteFile(filepath.Join(linked, ".gitignore"), []byte("node_modules/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run(linked, "add", ".gitignore")
	run(linked, "commit", "-qm", "ignore")
	run(linked, "push", "-q", "origin", "HEAD:refs/heads/fat")
	fat := filepath.Join(linked, "node_modules")
	if err := os.Mkdir(fat, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 40; i++ {
		if err := os.WriteFile(filepath.Join(fat, fmt.Sprintf("dep-%02d", i)), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	class := config.Class{Eligibility: "auto", Handler: "worktree_reclaim", Destroy: &config.Destroy{Scope: "worktree"}, VcsSynced: &config.VcsSynced{Remote: "origin"}, HandlerParameters: config.HandlerParameters{Discovery: config.Discovery{Mode: "linked_worktrees", WorktreeMaxDepth: 1}, SubActions: []config.SubAction{}}, Roots: []config.Root{{Path: root, MaxDepth: 1, AllChildren: true}}, NameGlobs: []string{}, ProtectMarkers: []string{}, DisposableMarkers: []string{}, Sentinels: map[string]config.Sentinel{}, RequireSentinels: []string{}, Age: config.AgePolicy{Source: "self", MinAgeHours: 0, ExcludeGlobs: []string{}}, ExactPins: []string{}, Coverage: config.Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1}}
	report := eval.Evaluate("trees", class, time.Now().Add(time.Second))
	if report.EligibleCandidates != 1 {
		t.Fatalf("eligible=%d retained=%+v evidence=%+v", report.EligibleCandidates, report.Retained, report.EvidenceSample)
	}
	storage := &config.Storage{Classes: map[string]config.Class{"trees": class}}
	storage.Plans.MaxAgeMinutes = 30
	// Below the worktree's per-entry expansion, above the collapsed form.
	storage.Automatic.MaxItems = 30
	storage.Automatic.MaxBytesGiB = 1
	sourcePath, sourceDigest := "/config", "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	artifact, err := Build(BuildInput{HostID: "linux:LIVE", AdapterID: "storage/linux-fs", AdapterVersion: "2.1.0", HostctlVersion: "0.3.0", Now: time.Date(2026, 8, 22, 12, 0, 0, 0, time.UTC), Source: contract.Config{Source: &sourcePath, Digest: &sourceDigest}, Storage: storage, Capabilities: contract.CapabilitySet{}, Reports: map[string]eval.Report{"trees": report}})
	if err != nil {
		t.Fatal(err)
	}
	if artifact.Limits.Truncated {
		t.Fatalf("a fat worktree was skipped rather than collapsed: %+v", artifact.Limits)
	}
	if counts := artifact.ClassCounts["trees"]; counts.PlannedCandidates != 1 {
		t.Fatalf("planned_candidates=%d: %+v", counts.PlannedCandidates, counts)
	}
	// The tree is one action; nothing else inside it is planned separately,
	// because apply executes a directory unit recursively and a per-entry
	// sibling would race it.
	treeActions := 0
	for _, action := range artifact.Actions {
		if action.Scope != "" {
			continue
		}
		treeActions++
		if action.Path != linked {
			t.Fatalf("a collapsed worktree still planned %s separately", action.Path)
		}
		if action.Operation != "remove_directory" {
			t.Fatalf("the directory unit is a %s", action.Operation)
		}
		if action.Metadata.SizeBytes == 0 {
			t.Fatal("the directory unit recorded the inode size, not the tree's bytes")
		}
	}
	if treeActions != 1 {
		t.Fatalf("collapsed tree produced %d actions, want 1", treeActions)
	}
	// Deregistration is still fully expanded, still last, and still marked so
	// that apply can tell it from a containment violation.
	administrative := 0
	for _, action := range artifact.Actions {
		if action.Scope == ScopeAdministrative {
			administrative++
			if action.CandidateRoot != linked {
				t.Fatalf("administrative action %s is attributed to %s", action.Path, action.CandidateRoot)
			}
			if !strings.HasPrefix(action.Path, adminDir) {
				t.Fatalf("administrative action %s is outside the admin dir %s", action.Path, adminDir)
			}
		}
	}
	if administrative == 0 {
		t.Fatal("the collapsed worktree was never deregistered")
	}
	if last := artifact.Actions[len(artifact.Actions)-1]; last.Path != adminDir || last.Scope != ScopeAdministrative {
		t.Fatalf("last action %+v is not the administrative directory", last)
	}
	if first := artifact.Actions[0]; first.Path != linked {
		t.Fatalf("deregistration preceded the tree: first action %+v", first)
	}
}

func TestPlanningTimeoutPreservesDefaultAndParentCancellation(t *testing.T) {
	if planningTimeout(nil) != 2*time.Minute {
		t.Fatal("default changed")
	}
	storage := &config.Storage{}
	seconds := 600
	storage.Automatic.PlanningTimeoutSeconds = &seconds
	if planningTimeout(storage) != 10*time.Minute {
		t.Fatal("configured bound ignored")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	root := t.TempDir()
	target := filepath.Join(root, "candidate")
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	class := config.Class{Eligibility: "auto", Handler: "bounded_tree", HandlerParameters: config.HandlerParameters{Discovery: config.Discovery{Mode: "bounded"}}, Roots: []config.Root{{Path: root, MaxDepth: 1, AllChildren: true}}, Age: config.AgePolicy{Source: "self"}, Coverage: config.Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1}}
	storage.Classes = map[string]config.Class{"cache": class}
	storage.Plans.MaxAgeMinutes = 30
	storage.Automatic.MaxItems = 100
	storage.Automatic.MaxBytesGiB = 1
	report := eval.Evaluate("cache", class, time.Now().Add(time.Second))
	source, digest := "/config", "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	input := BuildInput{HostID: "darwin:LIVE", Storage: storage, Source: contract.Config{Source: &source, Digest: &digest}, Reports: map[string]eval.Report{"cache": report}, Now: time.Now()}
	if artifact, err := BuildContext(ctx, input); !errors.Is(err, context.Canceled) || len(artifact.Actions) != 0 {
		t.Fatalf("parent cancellation lost or partial artifact escaped: %+v %v", artifact, err)
	}
}

func TestStickyOwnershipConflict(t *testing.T) {
	for _, tc := range []struct {
		name            string
		uid, dir, entry uint32
		want            bool
	}{
		{"root", 0, 10, 20, false},
		{"directory owner", 10, 10, 20, false},
		{"entry owner", 20, 10, 20, false},
		{"foreign entry", 30, 10, 20, true},
		{"directory and entry both root owned", 30, 0, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := stickyOwnershipConflict(tc.uid, tc.dir, tc.entry); got != tc.want {
				t.Fatalf("conflict=%v want %v", got, tc.want)
			}
		})
	}
}

func TestStickyTargetsExcludedBeforeBatchLimit(t *testing.T) {
	root := t.TempDir()
	uid := os.Geteuid() + 1
	var candidates []eval.Candidate
	for _, name := range []string{"a", "b", "c"} {
		dir := filepath.Join(root, name)
		if err := os.Mkdir(dir, 0755); err != nil {
			t.Fatal(err)
		}
		mode := os.FileMode(0777)
		if name == "c" {
			mode |= os.ModeSticky
		}
		if err := os.Chmod(dir, mode); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "file")
		if err := os.WriteFile(path, []byte("data"), 0600); err != nil {
			t.Fatal(err)
		}
		candidates = append(candidates, eval.Candidate{Path: path, SizeBytes: 4})
	}
	storage := &config.Storage{Classes: map[string]config.Class{"files": {Eligibility: "auto", Handler: "bounded_tree"}}}
	storage.Automatic.MaxItems = 1
	storage.Automatic.MaxBytesGiB = 1
	storage.Plans.MaxAgeMinutes = 30
	source, digest := "/config", "sha256:"+strings.Repeat("a", 64)
	reports := map[string]eval.Report{"files": {State: "healthy", Candidates: candidates, EligibleCandidates: 3, MatchedCandidates: 3}}
	artifact, err := Build(BuildInput{EffectiveUID: func() int { return uid }, HostID: "linux:test", Now: time.Now(), Source: contract.Config{Source: &source, Digest: &digest}, Storage: storage, Reports: reports})
	if err != nil {
		t.Fatal(err)
	}
	batch, err := PromoteBoundedBatch(artifact, storage, reports)
	if err != nil {
		t.Fatal(err)
	}
	if batch.Batch == nil || batch.Batch.Classes["files"].DeferredCandidates != 1 || batch.ClassCounts["files"].AdmissionRejections["sticky_directory_ownership"] != 1 || len(batch.Actions) != 1 || batch.Actions[0].Path != candidates[0].Path {
		t.Fatalf("batch=%+v counts=%+v actions=%+v", batch.Batch, batch.ClassCounts, batch.Actions)
	}
}
