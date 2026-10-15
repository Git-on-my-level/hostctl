package plan

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hostctl/internal/config"
	"hostctl/internal/storage/eval"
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
