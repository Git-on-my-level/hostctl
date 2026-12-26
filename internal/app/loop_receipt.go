package app

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/lock"
	"github.com/Git-on-my-level/hostctl/internal/maintenance"
	"github.com/Git-on-my-level/hostctl/internal/storage/model"
)

type loopEffect struct {
	Ref    string `json:"ref"`
	Before *int64 `json:"metric_before"`
	After  *int64 `json:"metric_after"`
}
type loopReceipt struct {
	TargetFreeBytes *int64 `json:"target_free_bytes"`
	GoalFreeBytes   *int64 `json:"goal_free_bytes"`
	model.IgnoredDiscardCounts
	Eligibility    map[string]classEligibility `json:"eligibility"`
	Reason         string                      `json:"reason,omitempty"`
	Metrics        map[string]float64          `json:"metrics,omitempty"`
	Loop           string                      `json:"loop"`
	Run            string                      `json:"run"`
	Outcome        string                      `json:"outcome"`
	Effects        []loopEffect                `json:"effects"`
	OpenItems      int                         `json:"open_items"`
	OldestOpenDays int                         `json:"oldest_open_days"`
	Preflight      map[string]bool             `json:"preflight"`
	Items          int                         `json:"items"`
	BytesReclaimed int64                       `json:"bytes_reclaimed"`
	NextAction     string                      `json:"next_action"`
	ExitCode       int                         `json:"exit_code"`
}

func storageLoopReceipt(envelope contract.Envelope, exit int, before, after *int64, now time.Time) loopReceipt {
	r := loopReceipt{Loop: "storage-auto", Run: now.UTC().Format(time.RFC3339Nano), Outcome: "infra_error", Effects: []loopEffect{{Ref: "hostctl:storage/free_bytes", Before: before, After: after}}, Preflight: map[string]bool{"hostctl": true}, NextAction: "inspect_failure", ExitCode: exit}
	if result, ok := envelope.Result.(autoResult); ok {
		r.Eligibility = result.Eligibility
		r.TargetFreeBytes, r.GoalFreeBytes = &result.TargetFreeBytes, &result.GoalFreeBytes
		r.Items = result.Summary.Applied
		r.IgnoredDiscardCounts = result.Summary.IgnoredDiscardCounts
		r.BytesReclaimed = result.Summary.ObservedBytes
		r.NextAction = result.NextAction
		r.Metrics = map[string]float64{"storage_slo_met": 0}
		if after != nil {
			r.Metrics["free_gib"] = float64(*after) / (1 << 30)
		}
		if result.Maintenance != nil {
			state := result.Maintenance
			r.Metrics["consecutive_failures"] = float64(state.ConsecutiveFailures)
			success, err := time.Parse(time.RFC3339Nano, state.LastSuccessAt)
			age := now.Sub(success).Seconds()
			if err == nil && age >= 0 {
				r.Metrics["successful_run_age_seconds"] = age
			}
			if result.TargetFreeBytes > 0 && after != nil && *after >= result.TargetFreeBytes && err == nil && age >= 0 && age <= 7200 && state.ConsecutiveFailures <= 2 {
				r.Metrics["storage_slo_met"] = 1
			}
		}
		if result.Plan.Batch != nil {
			r.OpenItems = result.Plan.Batch.DeferredCandidates
		}
	}
	if result, ok := envelope.Result.(map[string]any); ok && result["outcome"] == "skipped" {
		r.Reason = "already running"
		r.NextAction = "wait_for_running_apply"
	}
	if exit == contract.ExitOK {
		r.Outcome = "no_op"
		if before != nil && after != nil {
			r.Outcome = "measured"
		}
	}
	if (exit == contract.ExitOK || exit == contract.ExitPartial) && r.Items > 0 && r.BytesReclaimed > 0 {
		r.Outcome = "acted"
	}
	return r
}

// Admission's independent short lock serializes receipts even for a skipped
// invocation. An append is fsynced before completion; a failure is never green.
func recordStorageLoop(scope string, r loopReceipt) error {
	store, err := maintenanceLoopPath(scope)
	if err != nil {
		return err
	}
	held, err := lock.AcquireAdmission()
	if err != nil {
		return err
	}
	defer held.Close()
	fd, err := syscall.Open(store, syscall.O_WRONLY|syscall.O_APPEND|syscall.O_CREAT|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0600)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), store)
	closed := false
	defer func() {
		if !closed {
			_ = f.Close()
		}
	}()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || int(st.Uid) != os.Geteuid() {
		return fmt.Errorf("insecure loop ledger")
	}
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if _, err = f.Write(append(data, '\n')); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	closed = true
	return f.Close()
}
func maintenanceLoopPath(scope string) (string, error) {
	store, err := maintenance.ScopedStore(scope)
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(store.Path), filepath.Base(store.Path)+".receipts.jsonl"), nil
}
