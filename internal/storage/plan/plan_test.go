package plan

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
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
	// The candidate expands to two actions, so a one-item budget cannot hold the
	// expansion whole. Slicing is still forbidden; instead the whole directory
	// collapses to a single directory-unit removal, the representation apply
	// already executes candidate-atomically for worktree artifacts. The plan is
	// not truncated: the candidate is admitted whole, as one action.
	storage.Automatic.MaxItems = 1
	collapsed, err := Build(input)
	if err != nil {
		t.Fatal(err)
	}
	if collapsed.Limits.Truncated || len(collapsed.Actions) != 1 {
		t.Fatalf("an item-overflow directory was not collapsed to a directory unit: %+v", collapsed.Limits)
	}
	if action := collapsed.Actions[0]; action.Operation != "remove_directory" || action.Path != target || action.CandidateRoot != target {
		t.Fatalf("directory unit does not name the candidate root: %+v", action)
	}
	if counts := collapsed.ClassCounts["cache"]; counts.PlannedCandidates != 1 || counts.PlannedActions != 1 {
		t.Fatalf("collapsed candidate counts are wrong: %+v", counts)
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

// TestBudgetExhaustionNeverSlicesATargetExpansion is the regression for a plan
// this repository actually produced: on m4-air the scratch-tmp budget ran out
// part-way through a candidate holding several hundred descendants, so the plan
// carried that candidate's deep file removals, omitted the removal of the
// candidate directory itself, and still counted it in planned_candidates. Apply
// refuses every truncated plan, so nothing was at risk of being half-removed —
// but the plan is also the artifact a human reviews, and it described emptying a
// tree while keeping it. Whole targets or none, whatever the budget.
func TestBudgetExhaustionNeverSlicesATargetExpansion(t *testing.T) {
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
	if !artifact.Limits.Truncated || len(artifact.Limits.Reasons) != 1 || artifact.Limits.Reasons[0] != "max_action_items" {
		t.Fatalf("budget exhaustion was not reported as such: %+v", artifact.Limits)
	}
	if len(artifact.Actions) != 4 {
		t.Fatalf("expected one whole candidate expansion, got %d actions", len(artifact.Actions))
	}
	if counts := artifact.ClassCounts["cache"]; counts.PlannedCandidates != 1 || counts.PlannedActions != 4 {
		t.Fatalf("counts do not describe one whole candidate: %+v", counts)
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
