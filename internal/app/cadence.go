package app

import "github.com/Git-on-my-level/hostctl/internal/contract"

// ContinueStorageAuto is deliberately limited to verified reclaim progress.
// The next invocation reacquires the same lock and recomputes every gate.
// A refused, uncertain, skipped, or ineffective tick cannot spin under pressure.
func ContinueStorageAuto(envelope contract.Envelope, exit int) bool {
	if exit != contract.ExitOK && exit != contract.ExitPartial {
		return false
	}
	r, ok := envelope.Result.(autoResult)
	if !ok || r.Summary.Failed > 0 || r.Summary.Uncertain > 0 {
		return false
	}
	goal := r.GoalFreeBytes
	if goal == 0 {
		// Legacy results use the target as their cleanup goal.
		goal = r.TargetFreeBytes
	}
	if goal > 0 && r.Effectiveness.FreeBytesAfter >= goal {
		return false
	}
	for _, message := range envelope.Errors {
		switch message.Code {
		case "apply_budget_limited", "storage_class_not_plannable":
		case "apply_partial":
			if r.Summary.SkippedGate == 0 {
				return false
			}
		default:
			return false // journal, receipt, lock, probe, and unknown failures stop cadence
		}
	}
	return ok && r.NextAction == "continue" && r.Summary.Applied > 0 && !r.MutationUncertain && r.Effectiveness.FreeBytesAfter > r.Effectiveness.FreeBytesBefore
}

// RetryExpiredStorageAuto permits one caller-bounded fresh attempt after an
// automatic plan expires. It never renews a plan or skips a validation gate.
func RetryExpiredStorageAuto(envelope contract.Envelope, exit int) bool {
	if exit != contract.ExitRefusal {
		return false
	}
	r, ok := envelope.Result.(autoResult)
	if !ok || r.Mutated || r.MutationUncertain || len(r.Validation.Refusals) == 0 {
		return false
	}
	for _, message := range envelope.Errors {
		if message.Code != "apply_refused" {
			return false
		}
	}
	for _, reason := range r.Validation.Refusals {
		if reason.Code != "plan_expired" {
			return false
		}
	}
	return true
}
