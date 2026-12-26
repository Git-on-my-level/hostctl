package app

import (
	"fmt"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/maintenance"
	"github.com/Git-on-my-level/hostctl/internal/removalrefusal"
	"github.com/Git-on-my-level/hostctl/internal/storage/apply"
	storageeval "github.com/Git-on-my-level/hostctl/internal/storage/eval"
	storageplan "github.com/Git-on-my-level/hostctl/internal/storage/plan"
	"github.com/Git-on-my-level/hostctl/internal/vcs"
)

func TestFinalInUseRefusalIsNeutralAndNativeFailureIsStillUncertain(t *testing.T) {
	for _, reason := range []string{"open_handle_present: process cwd inside target", "worktree_admin_open_handle_present: fd", "apply_time_active_claim_claimed: owner", "active_claim:claimed: owner"} {
		result := mutatingApplyResult{}
		action := mutatingActionReport{}
		reportRemovalFailure(&result, &action, fmt.Errorf("final gates refused: %w", codedActivityGateError(removalrefusal.GateCode(reason), reason)), "/recovery/bundle")
		addMutatingSummary(&result.Summary, action)
		if action.Result != string(apply.ResultSkippedInUse) || result.Summary.SkippedInUse != 1 || result.Summary.Failed != 0 || result.MutationUncertain || !result.Mutated {
			t.Fatal(reason, result, action)
		}
		env := contract.Envelope{Result: autoResult{Validation: applyValidation{Passed: true}, Summary: result.Summary, Actions: []mutatingActionReport{action}}}
		details := autoOutcomeDetails(env)
		assessment := (maintenance.Run{Outcome: "no_work", Details: details}).Assess()
		if assessment.Execution != "clear" {
			t.Fatal("live claim counted as execution failure", assessment)
		}
	}
	for _, reason := range []string{"open_handle_probe_failed: unavailable", "open_handle_probe_timeout: timeout", "apply_time_active_claim_document_stale: stale", "active_claim:indeterminate: unknown"} {
		result := mutatingApplyResult{}
		action := mutatingActionReport{}
		reportRemovalFailure(&result, &action, codedActivityGateError(removalrefusal.GateCode(reason), reason), "")
		// Unavailable evidence now defers this run without entering the
		// content ledger. It is a gate skip, never positive in-use evidence.
		if action.Result != string(apply.ResultSkippedGate) || action.Decision != string(apply.DecisionSkipGate) || result.Mutated || result.MutationUncertain {
			t.Fatal("unknown evidence was not deferred as a failed gate", reason, action)
		}
	}
	// An ordinary native error mentioning an activity code is never reclassified.
	result := mutatingApplyResult{}
	action := mutatingActionReport{}
	reportRemovalFailure(&result, &action, &vcs.NativeRemovalError{Err: fmt.Errorf("open_handle_present: native error")}, "")
	if action.Result != string(apply.ResultFailed) || !result.MutationUncertain {
		t.Fatal("native uncertainty hidden", result, action)
	}
}

func TestReceiptsCountAllEligibilityBlockersPerClass(t *testing.T) {
	report := storageeval.Report{State: "healthy", MatchedCandidates: 125, EligibleCandidates: 1}
	for n := 0; n < 120; n++ {
		report.Withheld = append(report.Withheld, storageeval.Candidate{Path: fmt.Sprintf("/work/%d", n), Reason: "judgment_state_changed: candidate-specific detail"})
	}
	report.Withheld = append(report.Withheld, storageeval.Candidate{Path: "/pin", Reason: "protect_marker:DISK_SPACE_KEEP"})
	report.Withheld = append(report.Withheld, report.Withheld[0]) // duplicate observation
	counts := eligibilityCounts(map[string]storageeval.Report{"trees": report})
	got := counts["trees"]
	if got.BlockingReasons["judgment_state_changed"] != 120 || got.BlockingReasons["protect_marker"] != 1 || got.BlockingReasons["evaluation_not_completed"] != 3 {
		t.Fatal(counts)
	}
	receipt := storageLoopReceipt(contract.Envelope{Result: autoResult{Eligibility: counts}}, 0, nil, nil, time.Now())
	if receipt.Eligibility["trees"].BlockingReasons["judgment_state_changed"] != 120 {
		t.Fatal(receipt)
	}
}

func TestReceiptSeparatesClaimsFromPlanningBudgets(t *testing.T) {
	reports := map[string]storageeval.Report{"trees": {State: "healthy", MatchedCandidates: 5, EligibleCandidates: 3, Withheld: []storageeval.Candidate{
		{Path: "/busy", Reason: "active_claim:claimed:owner"},
		{Path: "/unknown", Reason: "active_claim:indeterminate:active_claim_document_stale:expired"},
	}}}
	counts := eligibilityCounts(reports)
	addPlanningBlockers(counts, storageplan.Artifact{ClassCounts: map[string]storageplan.ClassCounts{"trees": {DeferredReasons: map[string]int{"max_action_items": 1, "max_action_bytes": 1}}}})
	receipt := storageLoopReceipt(contract.Envelope{Result: autoResult{Eligibility: counts}}, 0, nil, nil, time.Now())
	got := receipt.Eligibility["trees"]
	if got.Eligible != 3 || got.BlockingReasons["active_claim_claimed"] != 1 || got.BlockingReasons["active_claim_document_stale"] != 1 || got.BlockingReasons["max_action_items"] != 1 || got.BlockingReasons["max_action_bytes"] != 1 || len(got.BlockingReasons) != 4 {
		t.Fatal(got)
	}
}

func TestReceiptReasonLimitPreservesCountsAfterPlanning(t *testing.T) {
	report := storageeval.Report{State: "healthy", MatchedCandidates: 121, EligibleCandidates: 100}
	for i := 0; i < 21; i++ {
		report.Withheld = append(report.Withheld, storageeval.Candidate{Path: fmt.Sprintf("/work/%d", i), Reason: fmt.Sprintf("a%02d:detail", i)})
	}
	counts := eligibilityCounts(map[string]storageeval.Report{"trees": report})
	addPlanningBlockers(counts, storageplan.Artifact{ClassCounts: map[string]storageplan.ClassCounts{"trees": {DeferredReasons: map[string]int{"max_action_items": 100}}}})
	total := 0
	for _, count := range counts["trees"].BlockingReasons {
		total += count
	}
	if total != 121 || counts["trees"].BlockingReasons["max_action_items"] != 100 || counts["trees"].BlockingReasons["other"] != 2 {
		t.Fatal(counts)
	}
}
