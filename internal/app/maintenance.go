package app

import (
	"os"
	"time"

	"hostctl/internal/claims"
	"hostctl/internal/config"
	"hostctl/internal/maintenance"
)

func maintenanceFreshness(spec *config.Supervisor) time.Duration {
	if spec != nil && spec.Freshness != nil && spec.Freshness.MaxAgeSeconds > 0 {
		return time.Duration(spec.Freshness.MaxAgeSeconds) * time.Second
	}
	return maintenance.FreshFor
}

// addMaintenanceHealth appends the maintenance section and, when a scheduled
// unit is prescribed and its last run is not healthy, the critical finding that
// says so. It reports no verdict of its own: doctorVerdict derives the verdict
// from the complete finding list once every contributor has appended.
func addMaintenanceHealth(result map[string]any, now time.Time, scheduled bool, freshFor time.Duration) {
	store, err := maintenance.DefaultStore()
	health := maintenance.Health{Status: "indeterminate", Reason: "maintenance state path cannot be resolved"}
	if err == nil {
		health = store.HealthAt(now, freshFor)
	}
	result["maintenance"] = health
	streak := map[string]any{"status": "unavailable", "consecutive": nil, "reason": health.Reason}
	if health.State != nil {
		streak = map[string]any{"status": "available", "consecutive": health.State.ConsecutiveNoProgress, "reason": "persistent known-backlog, zero-observed-progress streak from unscoped storage auto"}
	}
	result["doctor_state"] = map[string]any{"ineffective_reclaim_streak": streak}
	// A claims authority that is still stale after apply's bounded wait is
	// refusing candidates on its own schedule, not the tree's. Say so, so the
	// cause is not mistaken for tree state.
	if health.State != nil && health.State.Last.Details != nil {
		if n := health.State.Last.Details.GateReasons["apply_time_"+claims.CodeStale]; n > 0 {
			fs := result["findings"].([]finding)
			result["findings"] = append(fs, finding{Code: "claims_authority_lagging", Severity: "warning", Message: "the last maintenance run refused candidates because the active-claim document stayed stale past apply's bounded wait", Evidence: map[string]any{"refused_candidates": n, "run": health.State.Last.ID}})
		}
	}
	// Contention skips live only in the admission receipt; they never refresh
	// the execution receipt above, so a fresh execution receipt cannot prove
	// the lock is free. No receipt at all is a zero streak. A store that
	// cannot be resolved, a scope mismatch, or any other unreadable receipt
	// is not a zero streak: doctor must not report that unknown evidence as
	// "not starved".
	var admission maintenance.Admission
	var admissionReadErr error
	if admissionStore, storeErr := maintenance.DefaultAdmissionStore(); storeErr != nil {
		admissionReadErr = storeErr
	} else if observed, readErr := admissionStore.ReadForScope(""); readErr != nil {
		if !os.IsNotExist(readErr) {
			admissionReadErr = readErr
		}
	} else {
		admission = observed
	}
	if admissionReadErr != nil {
		fs := result["findings"].([]finding)
		result["findings"] = append(fs, finding{Code: "storage_auto_admission_unreadable", Severity: "critical", Message: "unscoped storage auto admission receipt could not be read, so sustained lock contention cannot be ruled out", Evidence: map[string]any{"error": admissionReadErr.Error()}})
	} else if admission.ConsecutiveLockSkips >= maintenance.LockStarvedAfter {
		fs := result["findings"].([]finding)
		result["findings"] = append(fs, finding{Code: "storage_auto_lock_starved", Severity: "critical", Message: "unscoped storage auto has skipped consecutive runs because the storage lock stayed held past its bounded wait", Evidence: map[string]any{
			"consecutive_lock_skips": admission.ConsecutiveLockSkips, "threshold": maintenance.LockStarvedAfter,
			"last_admitted_at": admission.LastAdmittedAt, "last_attempt": admission.ID, "last_outcome": admission.Outcome, "lock_wait": admission.LockWait,
		}})
	}
	if scheduled && !health.Healthy {
		fs := result["findings"].([]finding)
		result["findings"] = append(fs, finding{Code: "storage_maintenance_unhealthy", Severity: "critical", Message: "scheduled maintenance has no fresh successful completion or is not making progress", Evidence: map[string]any{"maintenance": health}})
	}
}
