package app

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"encoding/json"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/lock"
	"github.com/Git-on-my-level/hostctl/internal/maintenance"
)

func TestPressureCadenceRequiresVerifiedProgress(t *testing.T) {
	r := autoResult{NextAction: "continue", Summary: mutatingApplySummary{Applied: 2}, Effectiveness: applyEffectiveness{FreeBytesBefore: 100, FreeBytesAfter: 200}}
	for _, exit := range []int{contract.ExitOK, contract.ExitPartial} {
		if !ContinueStorageAuto(contract.Envelope{Result: r}, exit) {
			t.Fatal(exit)
		}
	}
	for _, change := range []func(*autoResult){func(r *autoResult) { r.NextAction = "hourly" }, func(r *autoResult) { r.MutationUncertain = true }, func(r *autoResult) { r.Effectiveness.FreeBytesAfter = 99 }, func(r *autoResult) { r.Summary.Applied = 0 }} {
		bad := r
		change(&bad)
		if ContinueStorageAuto(contract.Envelope{Result: bad}, 0) {
			t.Fatal(bad)
		}
	}
	if ContinueStorageAuto(contract.Envelope{Result: r}, contract.ExitRefusal) {
		t.Fatal("refusal continued")
	}
	r.Validation.Refusals = []applyRefusal{{Code: "plan_expired"}}
	if !RetryExpiredStorageAuto(contract.Envelope{Result: r}, contract.ExitRefusal) {
		t.Fatal("expiry did not request fresh plan")
	}
	r.Validation.Refusals = append(r.Validation.Refusals, applyRefusal{Code: "plan_digest_mismatch"})
	if RetryExpiredStorageAuto(contract.Envelope{Result: r}, contract.ExitRefusal) {
		t.Fatal("non-expiry refusal retried")
	}
}
func TestLoopReceiptPersistsMeasuredEffectsAndFailures(t *testing.T) {
	f, _ := newMixedEligibilityFixture(t)
	a := f.mutatingApp()
	provisionApplyLock(t)
	env, exit := a.Run(Request{Command: "storage.auto", ConfigPath: f.configDir, Class: "targets"})
	if exit != 0 {
		t.Fatal(exit, env.Errors)
	}
	path, err := maintenanceLoopPath("targets")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"loop":"storage-auto"`) || !strings.Contains(string(data), `"metric_before":`) {
		t.Fatal(string(data))
	}
	unknown := storageLoopReceipt(contract.Envelope{}, contract.ExitRefusal, nil, nil, time.Now())
	if unknown.Outcome != "infra_error" || unknown.Effects[0].Before != nil || unknown.NextAction != "inspect_failure" {
		t.Fatal(unknown)
	}
}

func TestEvaluationCursorPersistsAndInvalidatesWithConfig(t *testing.T) {
	testHome := t.TempDir()
	t.Setenv("HOME", testHome)
	t.Setenv("XDG_STATE_HOME", filepath.Join(testHome, "state"))
	provisionApplyLock(t)
	held, err := lock.AcquireExclusive("storage")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	s, save, err := evaluationSchedule(held, "auto:trees", "one")
	if err != nil {
		t.Fatal(err)
	}
	s.LastClass = "trees"
	s.Select("trees", []string{"/a", "/b"})
	s.Started("trees", "/a")
	if err := save(); err != nil {
		t.Fatal(err)
	}
	next, _, err := evaluationSchedule(held, "auto:trees", "one")
	if err != nil || next.Last["trees"] != "/a" || next.LastClass != "trees" {
		t.Fatal(next, err)
	}
	changed, _, err := evaluationSchedule(held, "auto:trees", "two")
	if err != nil || len(changed.Last) != 0 || changed.LastClass != "" {
		t.Fatal(changed, err)
	}
}
func TestStorageLoopHealthMetricUsesAllSLOs(t *testing.T) {
	now := time.Now()
	free := int64(500 * (1 << 30))
	result := autoResult{TargetFreeBytes: free, Maintenance: &maintenance.State{LastSuccessAt: now.Add(-time.Hour).Format(time.RFC3339Nano), ConsecutiveFailures: 2}}
	receipt := func(r autoResult) loopReceipt {
		return storageLoopReceipt(contract.Envelope{Result: r}, 0, &free, &free, now)
	}
	if receipt(result).Metrics["storage_slo_met"] != 1 {
		t.Fatal(receipt(result))
	}
	result.Maintenance.ConsecutiveFailures = 3
	if receipt(result).Metrics["storage_slo_met"] != 0 {
		t.Fatal("failed streak accepted")
	}
	result.Maintenance.ConsecutiveFailures = 0
	result.Maintenance.LastSuccessAt = now.Add(-3 * time.Hour).Format(time.RFC3339Nano)
	if receipt(result).Metrics["storage_slo_met"] != 0 {
		t.Fatal("stale success accepted")
	}
	result.Maintenance.LastSuccessAt = now.Format(time.RFC3339Nano)
	free--
	if receipt(result).Metrics["storage_slo_met"] != 0 {
		t.Fatal("below-target sample accepted")
	}
}

func TestLoopReceiptRejectsFIFOWithoutHanging(t *testing.T) {
	testHome := t.TempDir()
	t.Setenv("HOME", testHome)
	t.Setenv("XDG_STATE_HOME", filepath.Join(testHome, "state"))
	provisionApplyLock(t)
	path, err := maintenanceLoopPath("")
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- recordStorageLoop("", loopReceipt{}) }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("FIFO accepted as durable ledger")
		}
	case <-time.After(time.Second):
		t.Fatal("FIFO ledger blocked the loop instead of failing closed")
	}
}

func TestPressureCadenceStopsAfterDurabilityOrActionFailures(t *testing.T) {
	result := autoResult{NextAction: "continue", Summary: mutatingApplySummary{Applied: 3}, Effectiveness: applyEffectiveness{FreeBytesBefore: 100, FreeBytesAfter: 200}}
	for _, code := range []string{"apply_journal_failed", "maintenance_state_unavailable", "apply_lock_unavailable", "apply_operation_timeout", "unknown_failure"} {
		env := contract.Envelope{Result: result, Errors: []contract.Message{{Code: code}}}
		if ContinueStorageAuto(env, contract.ExitPartial) {
			t.Fatalf("cadence ignored %s", code)
		}
	}
	result.Summary.Failed = 1
	if ContinueStorageAuto(contract.Envelope{Result: result}, contract.ExitPartial) {
		t.Fatal("failed action continued")
	}
	result.Summary.Failed = 0
	result.Summary.Uncertain = 1
	if ContinueStorageAuto(contract.Envelope{Result: result}, contract.ExitPartial) {
		t.Fatal("uncertain action continued")
	}
	result.Summary.Uncertain = 0
	if !ContinueStorageAuto(contract.Envelope{Result: result, Errors: []contract.Message{{Code: "apply_budget_limited"}}}, contract.ExitPartial) {
		t.Fatal("safe budget-limited progress stopped")
	}
}

func TestConfigRefusedAutoStillRecordsLoopReceipt(t *testing.T) {
	testHome := t.TempDir()
	t.Setenv("HOME", testHome)
	t.Setenv("XDG_STATE_HOME", filepath.Join(testHome, "state"))
	a := New()
	a.Storage = nil // A not-ready source must never reach storage probes.
	env, exit := a.Run(Request{Command: "storage.auto", ConfigPath: filepath.Join(testHome, "absent")})
	if exit != contract.ExitConfig || env.OK {
		t.Fatal(exit, env.Errors)
	}
	path, err := maintenanceLoopPath("")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var rawReceipt map[string]json.RawMessage
	if err := json.Unmarshal(data, &rawReceipt); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"target_free_bytes", "goal_free_bytes"} {
		value, exists := rawReceipt[key]
		if !exists || string(value) != "null" {
			t.Fatalf("unknown %s must be explicit null: %s", key, data)
		}
	}
	var receipt loopReceipt
	if err := json.Unmarshal(data, &receipt); err != nil {
		t.Fatal(err)
	}
	if receipt.Outcome != "infra_error" || receipt.Effects[0].Before != nil || receipt.NextAction != "inspect_failure" {
		t.Fatal(receipt)
	}
	store, err := maintenance.DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Read(); !os.IsNotExist(err) {
		t.Fatal("configuration refusal created execution freshness", err)
	}
}

func TestLoopReceiptFailureAfterMutationIsPartialAndStopsCadence(t *testing.T) {
	f, _ := newMixedEligibilityFixture(t)
	a := f.mutatingApp()
	provisionApplyLock(t)
	path, err := maintenanceLoopPath("targets")
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	env, exit := a.Run(Request{Command: "storage.auto", ConfigPath: f.configDir, Class: "targets"})
	result, ok := env.Result.(autoResult)
	if exit != contract.ExitPartial || env.OK || !ok || !result.Mutated || result.Summary.Applied == 0 {
		t.Fatal(exit, env)
	}
	if ContinueStorageAuto(env, exit) || result.NextAction != "inspect_no_progress" {
		t.Fatal("receipt failure advertised or continued cleanup", result.NextAction)
	}
}
func TestExpiredPlanDoesNotRetryAfterReceiptFailure(t *testing.T) {
	result := autoResult{Validation: applyValidation{Refusals: []applyRefusal{{Code: "plan_expired"}}}}
	env := contract.Envelope{Result: result, Errors: []contract.Message{{Code: "apply_refused"}, {Code: "maintenance_state_unavailable"}}}
	if RetryExpiredStorageAuto(env, contract.ExitRefusal) {
		t.Fatal("expiry retry ignored receipt failure")
	}
}
