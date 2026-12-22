package app

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/boundedfs"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/localstate"
	"github.com/Git-on-my-level/hostctl/internal/maintenance"
	"github.com/Git-on-my-level/hostctl/internal/storage/growth"
	"github.com/Git-on-my-level/hostctl/internal/storage/model"
)

func TestReclaimedBytesPrefersTheRunsOwnRemovals(t *testing.T) {
	for _, tc := range []struct {
		name    string
		summary mutatingApplySummary
		want    int64
	}{
		// A recorded run: 26 removals freed about 1 MiB while other writers
		// took 443 MiB, so the volume-wide change was clamped to zero.
		{"writers masked the reclaim", mutatingApplySummary{Applied: 26, SkippedGate: 2, MeasuredBytes: 1069456, MeasuredPrivateBytes: 1069456}, 1069456},
		// The opposite error: unrelated cleanup credited to three small files.
		{"another process freed space", mutatingApplySummary{Applied: 3, MeasuredBytes: 4096, MeasuredPrivateBytes: 4096, ObservedBytes: 1275043840}, 4096},
		{"nothing applied is never progress", mutatingApplySummary{ObservedBytes: 40960}, 0},
		{"shared clones freed nothing", mutatingApplySummary{Applied: 1, MeasuredBytes: 1 << 30}, 0},
		{"private size unanswered falls back to the volume", mutatingApplySummary{Applied: 1, MeasuredBytes: 1 << 20, PrivateUnmeasured: 1, ObservedBytes: 1 << 19}, 1 << 19},
		{"unanswered and masked stays unproven", mutatingApplySummary{Applied: 1, MeasuredBytes: 1 << 20, PrivateUnmeasured: 1}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.summary.reclaimedBytes(); got != tc.want {
				t.Fatalf("reclaimed=%d want %d", got, tc.want)
			}
		})
	}
}

// Replays the recorded free-space readings of a run whose real removals were
// hidden by concurrent writers and left the no-progress streak climbing.
func TestStorageAutoCountsReclaimMaskedByConcurrentWrites(t *testing.T) {
	const freeBefore, freeAfter = int64(645247967232), int64(644783255552)
	fixture := newApplyFixture(t)
	if _, ok, err := boundedfs.PrivateSize(filepath.Join(fixture.targets, "keep", "leaf")); err != nil || !ok {
		t.Skip("this filesystem does not answer private size")
	}
	app := fixture.mutatingApp()
	provisionApplyLock(t)
	storage := app.Storage.(*supportedApplyStorage)
	free := freeBefore
	storage.freeBytes = &free
	storage.safety = func(path string) model.ApplySafety {
		if name := filepath.Base(path); name == "keep" || name == "blocked" {
			return model.ApplySafety{Code: "git_probe_failed", Detail: "git failed with exit 128"}
		}
		return model.ApplySafety{Safe: true, Code: "apply_safety_complete", Detail: "fixture"}
	}
	app.ApplyRemoveDirectory = func(_ context.Context, path string) error {
		free = freeAfter
		return os.RemoveAll(path)
	}
	store, err := maintenance.DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	stamp := fixture.now.Add(-time.Hour).UTC().Format(time.RFC3339Nano)
	code := contract.ExitOK
	if err := localstate.Write(store.Path, maintenance.State{
		SchemaVersion: maintenance.SchemaVersion, ConsecutiveNoProgress: 4, InterruptedRuns: 16,
		Last: maintenance.Run{ID: "prior", StartedAt: stamp, CompletedAt: stamp, Outcome: "succeeded", ExitCode: &code},
	}); err != nil {
		t.Fatal(err)
	}

	envelope, exit := app.Run(Request{Command: "storage.auto", ConfigPath: fixture.configDir})
	result := autoResultOf(t, envelope)
	assertAutoResultMatchesSchema(t, result)
	if result.Summary.Applied != 2 || result.Summary.ObservedBytes != 0 || result.Effectiveness.FreeBytesAfter != freeAfter {
		t.Fatalf("fixture did not mask the reclaim: exit=%d summary=%+v errors=%+v", exit, result.Summary, envelope.Errors)
	}
	state := result.Maintenance
	if state == nil || state.Last.ObservedBytes <= 0 || state.Last.ObservedBytes != result.Summary.MeasuredPrivateBytes {
		t.Fatalf("masked reclaim recorded as nothing: %+v", state)
	}
	if state.ConsecutiveNoProgress != 0 || state.LastProgressAt == "" || state.Last.Details.GateReasons["git_probe_failed"] != 2 {
		t.Fatalf("real reclaim did not clear the streak: %+v", state)
	}
	// Free space still fell. Accounting must not turn that into a reason to loop.
	if ContinueStorageAuto(envelope, exit) {
		t.Fatal("masked reclaim started another tick")
	}
	receipt := storageLoopReceipt(envelope, exit, &state.Last.ObservedBytes, &free, fixture.now)
	if receipt.BytesReclaimed != state.Last.ObservedBytes || receipt.Outcome != "acted" {
		t.Fatalf("receipt=%+v", receipt)
	}
}

func TestStorageAutoReceiptCarriesRunway(t *testing.T) {
	const gib = int64(1) << 30
	run := func(t *testing.T, history []int64) map[string]float64 {
		t.Helper()
		fixture := newApplyFixture(t)
		app := fixture.mutatingApp()
		provisionApplyLock(t)
		free := 160 * gib
		app.Storage.(*supportedApplyStorage).freeBytes = &free
		observation, err := app.Storage.Observe()
		if err != nil {
			t.Fatal(err)
		}
		path, err := growthHistoryPath()
		if err != nil {
			t.Fatal(err)
		}
		now := growthSample(observation, fixture.now).At
		for i, value := range history {
			sample := growthSample(observation, fixture.now)
			sample.At = now.Add(-time.Duration(len(history)-i) * 12 * time.Hour)
			sample.FreeBytes = value
			if err := growth.Record(path, sample); err != nil {
				t.Fatal(err)
			}
		}
		envelope, _ := app.Run(Request{Command: "storage.auto", ConfigPath: fixture.configDir})
		autoResultOf(t, envelope)
		ledger, err := maintenanceLoopPath("")
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(ledger)
		if err != nil {
			t.Fatal(err)
		}
		var receipt loopReceipt
		if err := json.Unmarshal(data, &receipt); err != nil {
			t.Fatal(err)
		}
		return receipt.Metrics
	}
	// 200 -> 180 -> 160 GiB over a day against the fixture's 150 GiB floor.
	metrics := run(t, []int64{200 * gib, 180 * gib})
	// Each fixture observation is a moment later than the last, hence the slack.
	if math.Abs(metrics["net_burn_bytes_per_day"]/float64(40*gib)-1) > 0.01 || math.Abs(metrics["hours_to_critical"]-6) > 0.1 {
		t.Fatalf("metrics=%+v", metrics)
	}
	metrics = run(t, nil)
	if _, ok := metrics["hours_to_critical"]; ok {
		t.Fatalf("runway claimed without history: %+v", metrics)
	}
	metrics = run(t, []int64{120 * gib, 140 * gib})
	if _, ok := metrics["hours_to_critical"]; ok || metrics["net_burn_bytes_per_day"] >= 0 {
		t.Fatalf("runway claimed while free space rose: %+v", metrics)
	}
}
