package app

import (
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/maintenance"
	"github.com/Git-on-my-level/hostctl/internal/storage/apply"
	"sort"
)

func autoOutcomeDetails(envelope contract.Envelope) *maintenance.OutcomeDetails {
	d := &maintenance.OutcomeDetails{GateReasons: map[string]int{}, ErrorCodes: []string{}}
	if result, ok := envelope.Result.(autoResult); ok {
		d.SummaryKnown = result.Validation.Passed
		d.Failed = result.Summary.Failed
		d.Uncertain = result.Summary.Uncertain
		// Positive live-use skips are neutral; unavailable probes remain in
		// SkippedGate and continue to affect execution health.
		d.Skipped = result.Summary.SkippedGate
		// Planning deferrals never reach apply actions; preserve their blocker
		// counts independently in the durable maintenance receipt.
		for _, counts := range result.Plan.ClassCounts {
			for reason, n := range counts.DeferredReasons {
				d.Skipped += n
				d.GateReasons[reason] += n
			}
		}
		for _, refusal := range result.Validation.Refusals {
			d.ErrorCodes = append(d.ErrorCodes, refusal.Code)
		}
	}
	if result, ok := envelope.Result.(autoResult); ok {
		for _, action := range result.Actions {
			if action.Result == string(apply.ResultSkippedGate) {
				reason, _ := splitActionReason(action.Reason)
				d.GateReasons[reason]++
			}
		}
	}
	for _, e := range envelope.Errors {
		d.ErrorCodes = append(d.ErrorCodes, e.Code)
	}

	counted := 0
	for _, n := range d.GateReasons {
		counted += n
	}
	if counted < d.Skipped {
		d.GateReasons["unclassified"] = d.Skipped - counted
	}
	sort.Strings(d.ErrorCodes)
	return d
}
