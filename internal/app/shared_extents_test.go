package app

import (
	"testing"

	"github.com/Git-on-my-level/hostctl/internal/storage/apply"
)

func privateBytes(v int64) *int64 { return &v }

func TestSharedExtentClassesNamesOnlyKnownMostlySharedClasses(t *testing.T) {
	const gib = int64(1) << 30
	applied := string(apply.ResultApplied)
	actions := []mutatingActionReport{
		// Clone-backed dependencies: 2 GiB measured, 100 MiB private.
		{class: "deps", Result: applied, MeasuredBytes: gib, MeasuredPrivateBytes: privateBytes(50 << 20)},
		{class: "deps", Result: applied, MeasuredBytes: gib, MeasuredPrivateBytes: privateBytes(50 << 20)},
		// Wholly private cache.
		{class: "cache", Result: applied, MeasuredBytes: 2 * gib, MeasuredPrivateBytes: privateBytes(2 * gib)},
		// Mostly shared but one action unanswered: unknown is not evidence.
		{class: "mixed", Result: applied, MeasuredBytes: 2 * gib, MeasuredPrivateBytes: privateBytes(0)},
		{class: "mixed", Result: applied, MeasuredBytes: 1},
		// Below the size floor.
		{class: "small", Result: applied, MeasuredBytes: gib / 2, MeasuredPrivateBytes: privateBytes(0)},
		// Skipped actions do not count.
		{class: "skipped", Result: string(apply.ResultSkippedGate), MeasuredBytes: 4 * gib, MeasuredPrivateBytes: privateBytes(0)},
	}
	shared := sharedExtentClasses(actions)
	if len(shared) != 1 || shared[0]["class"] != "deps" {
		t.Fatalf("shared = %v, want only deps", shared)
	}
	if shared[0]["measured_reclaimed_bytes"] != 2*gib || shared[0]["measured_private_bytes"] != int64(100<<20) {
		t.Fatalf("deps tally = %v", shared[0])
	}
}

func TestAddMutatingSummaryCountsUnmeasuredPrivateActions(t *testing.T) {
	var summary mutatingApplySummary
	applied := string(apply.ResultApplied)
	addMutatingSummary(&summary, mutatingActionReport{Result: applied, MeasuredBytes: 10, MeasuredPrivateBytes: privateBytes(4)})
	addMutatingSummary(&summary, mutatingActionReport{Result: applied, MeasuredBytes: 7})
	if summary.MeasuredBytes != 17 || summary.MeasuredPrivateBytes != 4 || summary.PrivateUnmeasured != 1 {
		t.Fatalf("summary = %+v", summary)
	}
}
