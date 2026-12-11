package app

import (
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"testing"
)

func TestAutoOutcomeCountsOnlySkippedGates(t *testing.T) {
	env := contract.Envelope{Result: autoResult{
		Validation: applyValidation{Passed: true},
		Summary:    mutatingApplySummary{Failed: 1, Uncertain: 1, SkippedGate: 2},
		Actions: []mutatingActionReport{
			{Result: "skipped_gate", Reason: "open_handle_present: busy"},
			{Result: "skipped_gate", Reason: "open_handle_present: busy"},
			{Result: "failed", Reason: "failure"},
			{Result: "uncertain", Reason: "uncertain"},
		},
	}}
	got := autoOutcomeDetails(env)
	if !got.SummaryKnown || got.Failed != 1 || got.Uncertain != 1 || got.Skipped != 2 || len(got.GateReasons) != 1 || got.GateReasons["open_handle_present"] != 2 {
		t.Fatalf("%+v", got)
	}
}
