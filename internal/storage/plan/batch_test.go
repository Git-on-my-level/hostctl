package plan

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/storage/eval"
)

func TestPromoteBoundedBatchPreservesSourceTruncationAndBacklog(t *testing.T) {
	artifact, storage, reports := boundedBatchFixture(t, "max_action_items")
	originalDigest := artifact.Digest

	batch, err := PromoteBoundedBatch(artifact, storage, reports)
	if err != nil {
		t.Fatal(err)
	}
	if artifact.Digest != originalDigest || artifact.Batch != nil || !artifact.Limits.Truncated {
		t.Fatal("promotion mutated its source artifact")
	}
	if batch.Batch == nil || !batch.Batch.SourceProjectionTruncated || batch.Limits.Truncated {
		t.Fatalf("bounded source evidence = %+v limits=%+v", batch.Batch, batch.Limits)
	}
	if batch.Batch.SelectedCandidates != 1 || batch.Batch.DeferredCandidates != 1 || batch.Batch.SelectedCandidateBytes != 11 || batch.Batch.DeferredCandidateBytes != 17 {
		t.Fatalf("bounded accounting = %+v", batch.Batch)
	}
	wantDigest, err := Digest(batch)
	if err != nil {
		t.Fatal(err)
	}
	if batch.Digest != wantDigest || batch.Digest == originalDigest {
		t.Fatalf("bounded digest=%q recomputed=%q source=%q", batch.Digest, wantDigest, originalDigest)
	}
}

func TestPromoteBoundedBatchRefusesPermanentlyOversizedCandidate(t *testing.T) {
	artifact, storage, reports := boundedBatchFixture(t, "candidate_exceeds_limit")
	if _, err := PromoteBoundedBatch(artifact, storage, reports); err == nil || !strings.Contains(err.Error(), "cannot fit") {
		t.Fatalf("oversized candidate promotion error = %v", err)
	}
}

func boundedBatchFixture(t *testing.T, reason string) (Artifact, *config.Storage, map[string]eval.Report) {
	t.Helper()
	root := t.TempDir()
	selected := filepath.Join(root, "a")
	deferred := filepath.Join(root, "b")
	for _, path := range []string{selected, deferred} {
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	artifact := Artifact{
		SchemaVersion:  SchemaVersion,
		StorageClasses: []string{"cache"},
		ClassCounts: map[string]ClassCounts{"cache": {
			MatchedCandidates: 2, EligibleCandidates: 2, PlannedCandidates: 1, PlannedActions: 1,
			Truncated: true, TruncationReasons: []string{reason},
		}},
		Actions: []Action{{Class: "cache", CandidateRoot: selected, Path: selected, Operation: "remove_directory"}},
		Limits:  Limits{MaxActionItems: 1, MaxActionBytes: 1024, PlannedActionItems: 1, Truncated: true, Reasons: []string{reason}},
	}
	digest, err := digestWithoutArtifactDigest(artifact)
	if err != nil {
		t.Fatal(err)
	}
	artifact.Digest = digest
	storage := &config.Storage{Classes: map[string]config.Class{"cache": {
		Handler: "bounded_tree", HandlerParameters: config.HandlerParameters{SubActions: []config.SubAction{}},
	}}}
	reports := map[string]eval.Report{"cache": {
		State:      "healthy",
		Candidates: []eval.Candidate{{Path: selected, SizeBytes: 11}, {Path: deferred, SizeBytes: 17}},
	}}
	return artifact, storage, reports
}

func TestPromoteBoundedBatchDefersMeasurementOverflowButRejectsUnknownReason(t *testing.T) {
	artifact, storage, reports := boundedBatchFixture(t, CandidateMeasurementOverflow)
	batch, err := PromoteBoundedBatch(artifact, storage, reports)
	if err != nil {
		t.Fatal(err)
	}
	if batch.Batch.SelectedCandidates != 1 || batch.Batch.DeferredCandidates != 1 || len(batch.Batch.StopReasons) != 1 || batch.Batch.StopReasons[0] != CandidateMeasurementOverflow {
		t.Fatalf("overflow blocked siblings or lost reason: %+v", batch.Batch)
	}
	artifact, storage, reports = boundedBatchFixture(t, "unknown_deferral")
	if _, err := PromoteBoundedBatch(artifact, storage, reports); err == nil {
		t.Fatal("unknown deferral must fail closed")
	}
}

// Other users of the host delete files while a run plans. A deferred root
// that vanished stays backlog for the next fresh evaluation; it must not
// fail promotion and discard the complete candidates already selected.
func TestPromoteBoundedBatchKeepsAVanishedDeferredRootAsBacklog(t *testing.T) {
	artifact, storage, reports := boundedBatchFixture(t, "max_action_items")
	deferred := reports["cache"].Candidates[1].Path
	if err := os.Remove(deferred); err != nil {
		t.Fatal(err)
	}
	batch, err := PromoteBoundedBatch(artifact, storage, reports)
	if err != nil {
		t.Fatalf("a vanished deferred root failed promotion: %v", err)
	}
	if batch.Batch == nil || batch.Batch.SelectedCandidates != 1 || batch.Batch.DeferredCandidates != 1 || len(batch.Actions) != 1 {
		t.Fatalf("bounded accounting = %+v", batch.Batch)
	}
}

func TestPromoteBoundedBatchStillFailsOnAnUnreadableDeferredRoot(t *testing.T) {
	artifact, storage, reports := boundedBatchFixture(t, "max_action_items")
	deferred := reports["cache"].Candidates[1].Path
	parent := filepath.Dir(deferred)
	if err := os.Chmod(parent, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(parent, 0o755)
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	if _, err := PromoteBoundedBatch(artifact, storage, reports); err == nil {
		t.Fatal("an unreadable deferred root was accepted")
	}
}

// A whole worktree and an artifact inside it may both be eligible, in two
// classes. One batch holds the first in its selection order and defers the
// nested one, instead of failing apply's disjointness check.
func TestPromoteBoundedBatchDefersNestedCandidateOfAnotherClass(t *testing.T) {
	root := t.TempDir()
	worktree := filepath.Join(root, "w")
	inner := filepath.Join(worktree, ".venv")
	other := filepath.Join(root, "x", ".venv")
	waiting := filepath.Join(root, "y", ".venv")
	for _, path := range []string{inner, other, waiting} {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	artifact := Artifact{
		SchemaVersion:  SchemaVersion,
		StorageClasses: []string{"artifacts", "worktrees"},
		ClassCounts: map[string]ClassCounts{
			"artifacts": {MatchedCandidates: 3, EligibleCandidates: 3, PlannedCandidates: 2, PlannedActions: 2, Truncated: true, TruncationReasons: []string{"max_action_items"}},
			"worktrees": {MatchedCandidates: 1, EligibleCandidates: 1, PlannedCandidates: 1, PlannedActions: 1, TruncationReasons: []string{}},
		},
		Actions: []Action{
			{Class: "worktrees", CandidateRoot: worktree, Path: worktree, Operation: "remove_directory", Metadata: Metadata{SizeBytes: 100}},
			{Class: "artifacts", CandidateRoot: inner, Path: inner, Operation: "remove_directory", Metadata: Metadata{SizeBytes: 10}},
			{Class: "artifacts", CandidateRoot: other, Path: other, Operation: "remove_directory", Metadata: Metadata{SizeBytes: 5}},
		},
		Limits: Limits{MaxActionItems: 2, MaxActionBytes: 1024, PlannedActionItems: 3, PlannedActionBytes: 115, Truncated: true, Reasons: []string{"max_action_items"}},
	}
	artifact.selectionOrder = selectionOrderLargest
	digest, err := digestWithoutArtifactDigest(artifact)
	if err != nil {
		t.Fatal(err)
	}
	artifact.Digest = digest
	handler := config.HandlerParameters{SubActions: []config.SubAction{}}
	storage := &config.Storage{Classes: map[string]config.Class{"artifacts": {Handler: "worktree_artifacts", HandlerParameters: handler}, "worktrees": {Handler: "worktree_reclaim", HandlerParameters: handler}}}
	reports := map[string]eval.Report{
		"artifacts": {State: "healthy", Candidates: []eval.Candidate{{Path: inner, SizeBytes: 10}, {Path: other, SizeBytes: 5}, {Path: waiting, SizeBytes: 7}}},
		"worktrees": {State: "healthy", Candidates: []eval.Candidate{{Path: worktree, SizeBytes: 100}}},
	}
	sourceCounts := artifact.ClassCounts["artifacts"]
	batch, err := PromoteBoundedBatch(artifact, storage, reports)
	if err != nil {
		t.Fatalf("nested candidates of two classes failed promotion: %v", err)
	}
	if len(batch.Actions) != 2 || batch.Actions[0].CandidateRoot != worktree || batch.Actions[1].CandidateRoot != other {
		t.Fatalf("batch actions = %+v", batch.Actions)
	}
	progress := batch.Batch.Classes["artifacts"]
	if progress.SelectedCandidates != 1 || progress.DeferredCandidates != 2 {
		t.Fatalf("artifacts progress = %+v", progress)
	}
	found := false
	for _, reason := range batch.Batch.StopReasons {
		found = found || reason == CandidateOverlapsSelection
	}
	if !found {
		t.Fatalf("stop reasons %v lack %s", batch.Batch.StopReasons, CandidateOverlapsSelection)
	}
	if got := artifact.ClassCounts["artifacts"]; got.PlannedCandidates != sourceCounts.PlannedCandidates || len(artifact.Actions) != 3 || len(artifact.Limits.Reasons) != 1 {
		t.Fatal("promotion mutated its source artifact")
	}
}

// A recovery action acts on a retained recovery, not on an evaluated
// candidate. It must remain actionable with explicit independent accounting.
func TestPromoteBoundedBatchKeepsRecoveryActions(t *testing.T) {
	artifact, storage, reports := boundedBatchFixture(t, "max_action_items")
	strip := filepath.Join(t.TempDir(), "salvage", "bundle", "worktree", "node_modules")
	artifact.Actions = append(artifact.Actions, Action{Class: "cache", CandidateRoot: strip, Path: strip, Operation: "remove_directory", Scope: ScopeRecoveryArtifact, Metadata: Metadata{SizeBytes: 9}})
	counts := artifact.ClassCounts["cache"]
	counts.PlannedActions++
	counts.PlannedCandidates++
	artifact.ClassCounts["cache"] = counts
	artifact.Limits.PlannedActionItems++
	artifact.Limits.PlannedActionBytes += 9
	digest, err := digestWithoutArtifactDigest(artifact)
	if err != nil {
		t.Fatal(err)
	}
	artifact.Digest = digest
	batch, err := PromoteBoundedBatch(artifact, storage, reports)
	if err != nil {
		t.Fatalf("a recovery action failed promotion: %v", err)
	}
	progress := batch.Batch.Classes["cache"]
	if len(batch.Actions) != 2 || batch.Actions[1].Scope != ScopeRecoveryArtifact || progress.SelectedRecoveryTargets != 1 || progress.SelectedRecoveryBytes != 9 || progress.SelectedCandidates != 1 || progress.DeferredCandidates != 1 || progress.SelectedCandidateBytes != 11 || batch.ClassCounts["cache"].DeferredReasons[RecoveryOutsideBatch] != 0 {
		t.Fatalf("recovery lost or miscounted: actions=%+v progress=%+v", batch.Actions, progress)
	}
	if len(artifact.Actions) != 2 || artifact.ClassCounts["cache"].PlannedCandidates != 2 {
		t.Fatal("promotion mutated its source artifact")
	}
}

// A class whose only truncation is a deferred recovery has no candidate
// backlog and must still promote; its recoveries are counted, not lost.
func TestPromoteBoundedBatchAcceptsAClassTruncatedOnlyByRecoveries(t *testing.T) {
	artifact, storage, reports := boundedBatchFixture(t, "max_action_items")
	tree := filepath.Join(t.TempDir(), "w")
	if err := os.Mkdir(tree, 0o755); err != nil {
		t.Fatal(err)
	}
	artifact.StorageClasses = append(artifact.StorageClasses, "worktrees")
	artifact.ClassCounts["worktrees"] = ClassCounts{MatchedCandidates: 1, EligibleCandidates: 1, PlannedCandidates: 1, PlannedActions: 1,
		Truncated: true, TruncationReasons: []string{CandidateMeasurementOverflow}, DeferredReasons: map[string]int{RecoveryOutsideBatch: 1}}
	artifact.Actions = append(artifact.Actions, Action{Class: "worktrees", CandidateRoot: tree, Path: tree, Operation: "remove_directory", Metadata: Metadata{SizeBytes: 3}})
	artifact.Limits.PlannedActionItems++
	artifact.Limits.PlannedActionBytes += 3
	digest, err := digestWithoutArtifactDigest(artifact)
	if err != nil {
		t.Fatal(err)
	}
	artifact.Digest = digest
	storage.Classes["worktrees"] = config.Class{Handler: "worktree_reclaim", HandlerParameters: config.HandlerParameters{SubActions: []config.SubAction{}}}
	reports["worktrees"] = eval.Report{State: "healthy", Candidates: []eval.Candidate{{Path: tree, SizeBytes: 3}}}
	batch, err := PromoteBoundedBatch(artifact, storage, reports)
	if err != nil {
		t.Fatalf("a class truncated only by deferred recoveries failed promotion: %v", err)
	}
	if got := batch.ClassCounts["worktrees"].DeferredReasons[RecoveryOutsideBatch]; got != 1 || batch.Batch.Classes["worktrees"].DeferredCandidates != 0 {
		t.Fatalf("recovery deferral lost: %+v", batch.Batch.Classes["worktrees"])
	}
}

func TestPromoteBoundedBatchRecoveryOnlyProgressAndLargestOrder(t *testing.T) {
	artifact, storage, reports := boundedBatchFixture(t, "max_action_items")
	strip := filepath.Join(t.TempDir(), "salvage", "worktree", "node_modules")
	artifact.Actions = []Action{{Class: "cache", CandidateRoot: strip, Path: strip, Operation: "remove_directory", Scope: ScopeRecoveryArtifact, Metadata: Metadata{SizeBytes: 9}}}
	artifact.Limits.PlannedActionBytes = 9
	artifact.Limits.PlannedActionItems = 1
	artifact.selectionOrder = selectionOrderLargest
	batch, err := PromoteBoundedBatch(artifact, storage, reports)
	if err != nil {
		t.Fatal(err)
	}
	p := batch.Batch.Classes["cache"]
	if batch.Batch.SelectedCandidates != 0 || batch.Batch.DeferredCandidates != 2 || p.SelectedRecoveryTargets != 1 || len(p.SelectedCandidateOrder) != 1 || p.SelectedCandidateOrder[0] != strip {
		t.Fatal(batch.Batch)
	}
	if len(batch.Actions) != 1 || batch.Actions[0].Scope != ScopeRecoveryArtifact || batch.Limits.PlannedActionBytes != 9 {
		t.Fatal(batch)
	}
}

func TestAddBatchBytesAndNestedEdgeCases(t *testing.T) {
	if _, ok := addBatchBytes(-1, 10); ok {
		t.Fatal("addBatchBytes accepted negative left")
	}
	if _, ok := addBatchBytes(10, -1); ok {
		t.Fatal("addBatchBytes accepted negative right")
	}
	if _, ok := addBatchBytes(math.MaxInt64, 1); ok {
		t.Fatal("addBatchBytes did not detect overflow")
	}
	if got, ok := addBatchBytes(10, 20); !ok || got != 30 {
		t.Fatalf("addBatchBytes(10, 20) = (%d, %v)", got, ok)
	}
	// Empty candidate root must never be treated as overlapping with every absolute path.
	art := Artifact{
		Actions: []Action{
			{Class: "a", CandidateRoot: "", Path: "/x", Metadata: Metadata{SizeBytes: 1}},
			{Class: "b", CandidateRoot: "/tmp/real", Path: "/tmp/real", Metadata: Metadata{SizeBytes: 2}},
		},
		ClassCounts: map[string]ClassCounts{
			"a": {PlannedActions: 1, PlannedCandidates: 1},
			"b": {PlannedActions: 1, PlannedCandidates: 1},
		},
		Limits: Limits{PlannedActionItems: 2, PlannedActionBytes: 3},
	}
	got := deferOverlappingCandidateGroups(art)
	if len(got.Actions) != 2 {
		t.Fatalf("empty root falsely overlapped real root: actions=%+v", got.Actions)
	}
}
