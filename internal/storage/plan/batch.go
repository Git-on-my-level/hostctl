package plan

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sort"

	"hostctl/internal/config"
	"hostctl/internal/storage/eval"
)

const (
	BoundedBatchMode = "bounded_progress_v1"
	// BoundedBatchSelectionOrder is the historical default and remains the
	// compatibility value used by plans without an explicit pressure policy.
	BoundedBatchSelectionOrder        = "class_name_then_candidate_path_lexicographic_v1"
	BoundedBatchSelectionOrderLargest = "class_name_then_candidate_bytes_desc_path_lexicographic_v1"
	// Global largest-first uses frozen expansion byte charges across classes.
	BoundedBatchSelectionOrderGlobalLargest = "candidate_planned_bytes_desc_class_path_lexicographic_v1"
	BoundedBatchBytesBasis                  = "evaluation_apparent_candidate_bytes"
	BoundedBatchNextRun                     = "recompute_from_live_state_without_cursor"
)

func ValidBoundedBatchSelectionOrder(order string) bool {
	return order == BoundedBatchSelectionOrder || order == BoundedBatchSelectionOrderLargest || order == BoundedBatchSelectionOrderGlobalLargest
}

// PromoteBoundedBatch turns the whole-candidate prefix of a truncated auto
// projection into an independently digested operational batch. It is strict on
// purpose: an ordinary attended plan never calls this, and a class with
// retained-candidate sub-actions stays review-only until batching can account
// for those extra target roots explicitly.
func PromoteBoundedBatch(artifact Artifact, storage *config.Storage, reports map[string]eval.Report) (Artifact, error) {
	if !artifact.Limits.Truncated {
		return artifact, nil
	}
	if artifact.Batch != nil {
		return Artifact{}, fmt.Errorf("plan already carries bounded batch metadata")
	}
	if storage == nil {
		return Artifact{}, fmt.Errorf("storage prescription is absent")
	}

	selectedRoots := make(map[string]map[string]struct{}, len(artifact.StorageClasses))
	for _, action := range artifact.Actions {
		if selectedRoots[action.Class] == nil {
			selectedRoots[action.Class] = map[string]struct{}{}
		}
		selectedRoots[action.Class][action.CandidateRoot] = struct{}{}
	}

	selectionOrder := BoundedBatchSelectionOrder
	if artifact.selectionOrder == selectionOrderLargest {
		selectionOrder = BoundedBatchSelectionOrderGlobalLargest
	}
	batch := &BoundedBatch{
		Mode: BoundedBatchMode, SelectionOrder: selectionOrder,
		SourceProjectionTruncated:  true,
		CandidateBytesBasis:        BoundedBatchBytesBasis,
		SelectedCandidatesComplete: true, EligibleSetComplete: true,
		StopReasons: []string{}, NextRun: BoundedBatchNextRun,
		Classes: map[string]BoundedBatchClass{},
	}
	stopSet := map[string]struct{}{}
	for _, className := range artifact.StorageClasses {
		class, ok := storage.Classes[className]
		if !ok {
			return Artifact{}, fmt.Errorf("storage class %q is absent from the prescription", className)
		}
		counts, ok := artifact.ClassCounts[className]
		if !ok {
			return Artifact{}, fmt.Errorf("storage class %q has no class counts", className)
		}
		report, ok := reports[className]
		if !ok || report.State != "healthy" {
			return Artifact{}, fmt.Errorf("storage class %q has no complete healthy evaluation", className)
		}
		if counts.Truncated && len(class.HandlerParameters.SubActions) != 0 {
			return Artifact{}, fmt.Errorf("storage class %q has retained-candidate sub-actions whose deferred targets are not batch-accountable", className)
		}

		eligible := make(map[string]eval.Candidate, len(report.Candidates))
		for _, candidate := range report.Candidates {
			eligible[candidate.Path] = candidate
		}
		for root := range selectedRoots[className] {
			if _, ok := eligible[root]; !ok {
				return Artifact{}, fmt.Errorf("storage class %q selected non-candidate root %q", className, root)
			}
		}
		if len(selectedRoots[className]) != counts.PlannedCandidates {
			return Artifact{}, fmt.Errorf("storage class %q selected %d candidate roots but declares %d", className, len(selectedRoots[className]), counts.PlannedCandidates)
		}

		progress := BoundedBatchClass{
			EligibleCandidates: counts.EligibleCandidates,
			SelectedCandidates: counts.PlannedCandidates,
			StopReasons:        append([]string(nil), counts.TruncationReasons...),
		}
		if selectionOrder == BoundedBatchSelectionOrderGlobalLargest {
			seenOrder := map[string]struct{}{}
			for _, action := range artifact.Actions {
				if action.Class != className {
					continue
				}
				if _, selected := selectedRoots[className][action.CandidateRoot]; !selected {
					continue
				}
				if _, seen := seenOrder[action.CandidateRoot]; seen {
					continue
				}
				seenOrder[action.CandidateRoot] = struct{}{}
				progress.SelectedCandidateOrder = append(progress.SelectedCandidateOrder, action.CandidateRoot)
			}
			if len(progress.SelectedCandidateOrder) != progress.SelectedCandidates {
				return Artifact{}, fmt.Errorf("storage class %q selected candidate order has %d roots, expected %d", className, len(progress.SelectedCandidateOrder), progress.SelectedCandidates)
			}
		}
		for _, reason := range progress.StopReasons {
			switch reason {
			case "max_action_items", "max_action_bytes", CandidateMeasurementOverflow:
				// Complete siblings can make progress while these candidates
				// wait for a fresh, independently bounded run.
			case "candidate_exceeds_limit":
				return Artifact{}, fmt.Errorf("storage class %q contains a candidate that cannot fit in any configured batch", className)
			default:
				return Artifact{}, fmt.Errorf("storage class %q has unknown batch deferral %q", className, reason)
			}
		}
		for path, candidate := range eligible {
			if candidate.SizeBytes < 0 {
				return Artifact{}, fmt.Errorf("storage class %q candidate %q has negative size", className, path)
			}
			if _, selected := selectedRoots[className][path]; selected {
				if next, ok := addBatchBytes(progress.SelectedCandidateBytes, candidate.SizeBytes); ok {
					progress.SelectedCandidateBytes = next
				} else {
					return Artifact{}, fmt.Errorf("storage class %q selected candidate bytes overflow", className)
				}
				continue
			}
			// Candidate roots are the accounting unit. A deferred root that has
			// since vanished stays in this run's backlog: nothing here acts on
			// it, and the next run's fresh evaluation, not this count, decides
			// what remains. Failing instead discarded every complete candidate
			// on a host whose other users delete files while a run plans. Any
			// other error still fails closed.
			if _, err := os.Lstat(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return Artifact{}, fmt.Errorf("storage class %q recheck deferred candidate %q: %w", className, path, err)
			}
			progress.DeferredCandidates++
			if next, ok := addBatchBytes(progress.DeferredCandidateBytes, candidate.SizeBytes); ok {
				progress.DeferredCandidateBytes = next
			} else {
				return Artifact{}, fmt.Errorf("storage class %q deferred candidate bytes overflow", className)
			}
		}
		if progress.DeferredCandidates != counts.EligibleCandidates-counts.PlannedCandidates {
			return Artifact{}, fmt.Errorf("storage class %q deferred candidates are %d, expected %d", className, progress.DeferredCandidates, counts.EligibleCandidates-counts.PlannedCandidates)
		}
		if counts.Truncated && progress.DeferredCandidates == 0 {
			return Artifact{}, fmt.Errorf("storage class %q is truncated but has no deferred candidates", className)
		}
		for _, reason := range progress.StopReasons {
			stopSet[reason] = struct{}{}
		}
		batch.SelectedCandidates += progress.SelectedCandidates
		batch.DeferredCandidates += progress.DeferredCandidates
		var bytesOK bool
		batch.SelectedCandidateBytes, bytesOK = addBatchBytes(batch.SelectedCandidateBytes, progress.SelectedCandidateBytes)
		if !bytesOK {
			return Artifact{}, fmt.Errorf("selected candidate bytes overflow")
		}
		batch.DeferredCandidateBytes, bytesOK = addBatchBytes(batch.DeferredCandidateBytes, progress.DeferredCandidateBytes)
		if !bytesOK {
			return Artifact{}, fmt.Errorf("deferred candidate bytes overflow")
		}
		batch.Classes[className] = progress
	}
	if batch.DeferredCandidates == 0 {
		return Artifact{}, fmt.Errorf("truncated plan has no deferred candidate backlog")
	}
	if batch.SelectedCandidates == 0 || len(artifact.Actions) == 0 {
		return Artifact{}, fmt.Errorf("truncated plan contains no actionable complete candidate")
	}
	batch.BacklogRemaining = true
	for reason := range stopSet {
		batch.StopReasons = append(batch.StopReasons, reason)
	}
	sort.Strings(batch.StopReasons)
	if len(batch.StopReasons) == 0 {
		return Artifact{}, fmt.Errorf("bounded batch has no stop reason")
	}

	artifact.Batch = batch
	artifact.Limits.Truncated = false
	artifact.Limits.Reasons = []string{}
	for name, counts := range artifact.ClassCounts {
		counts.Truncated = false
		counts.TruncationReasons = []string{}
		artifact.ClassCounts[name] = counts
	}
	artifact.Digest = ""
	digest, err := digestWithoutArtifactDigest(artifact)
	if err != nil {
		return Artifact{}, fmt.Errorf("canonicalize bounded batch: %w", err)
	}
	artifact.Digest = digest
	return artifact, nil
}

func addBatchBytes(left, right int64) (int64, bool) {
	if right < 0 || left > int64(^uint64(0)>>1)-right {
		return left, false
	}
	return left + right, true
}
