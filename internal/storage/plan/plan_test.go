package plan

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hostctl/internal/canonical"
	"hostctl/internal/config"
	"hostctl/internal/contract"
	"hostctl/internal/storage/eval"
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
	if len(artifact.Actions) != 2 || artifact.Actions[0].Path != filepath.Join(target, "leaf") || artifact.Actions[1].Path != target {
		t.Fatalf("actions are not literal post-order: %+v", artifact.Actions)
	}
	if counts := artifact.ClassCounts["cache"]; counts.MatchedCandidates != 1 || counts.EligibleCandidates != 1 || counts.PlannedCandidates != 1 || counts.PlannedActions != 2 {
		t.Fatalf("class candidate/action counts are wrong: %+v", counts)
	} else if counts.PlannedActions <= counts.PlannedCandidates {
		t.Fatalf("recursive candidate did not expand: planned_candidates=%d planned_actions=%d", counts.PlannedCandidates, counts.PlannedActions)
	}
	if artifact.HostID != input.HostID || artifact.Prescription.Digest != sourceDigest || artifact.CapabilityDigest == "" || artifact.Digest == "" {
		t.Fatalf("plan bindings incomplete: %+v", artifact)
	}
	again, err := Build(input)
	if err != nil || again.Digest != artifact.Digest {
		t.Fatalf("digest not deterministic: %v %s != %s", err, again.Digest, artifact.Digest)
	}
	storage.Automatic.MaxItems = 1
	truncated, err := Build(input)
	if err != nil {
		t.Fatal(err)
	}
	if !truncated.Limits.Truncated || len(truncated.Limits.Reasons) != 1 || truncated.Limits.Reasons[0] != "max_action_items" || len(truncated.Actions) != 1 {
		t.Fatalf("max_action_items truncation was silent: %+v", truncated.Limits)
	}
	if counts := truncated.ClassCounts["cache"]; counts.PlannedActions != truncated.Limits.PlannedActionItems {
		t.Fatalf("class planned_actions=%d artifact planned_action_items=%d", counts.PlannedActions, truncated.Limits.PlannedActionItems)
	}
	storage.Automatic.MaxItems = 100
	storage.Automatic.MaxBytesGiB = 1 / float64(uint64(1)<<30)
	byteLimited, err := Build(input)
	if err != nil {
		t.Fatal(err)
	}
	if !byteLimited.Limits.Truncated || len(byteLimited.Limits.Reasons) != 1 || byteLimited.Limits.Reasons[0] != "max_action_bytes" {
		t.Fatalf("max_action_bytes truncation was silent: %+v", byteLimited.Limits)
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
