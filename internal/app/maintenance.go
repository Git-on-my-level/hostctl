package app

import (
	"os"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/claims"
	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/maintenance"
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
	addLockStarvation(result, now, scheduled, freshFor)
	if scheduled && !health.Healthy {
		fs := result["findings"].([]finding)
		result["findings"] = append(fs, finding{Code: "storage_maintenance_unhealthy", Severity: "critical", Message: "scheduled maintenance has no fresh successful completion or is not making progress", Evidence: map[string]any{"maintenance": health}})
	}
}

// addLockStarvation reports sustained storage-lock contention from the
// unscoped lock-skip streak. Skips never refresh the execution receipt, so "no
// admitted run within the window" is already the freshness finding; this names
// the cause. It is critical only while unattended auto is prescribed and the
// newest skip is inside the freshness window; otherwise the same evidence is
// reported as information so a leftover streak cannot hold doctor red. A
// present but unreadable streak is a warning, never silence.
func addLockStarvation(result map[string]any, now time.Time, scheduled bool, freshFor time.Duration) {
	store, err := maintenance.DefaultAdmissionStore()
	var streak maintenance.LockSkipStreak
	if err == nil {
		streak, err = store.ReadStreak("")
		if os.IsNotExist(err) {
			return
		}
	}
	fs := result["findings"].([]finding)
	if err != nil {
		result["findings"] = append(fs, finding{Code: "storage_auto_lock_streak_unreadable", Severity: "warning", Message: "the storage-auto lock-skip streak exists but could not be read, so lock starvation was not judged", Evidence: map[string]any{"path": store.StreakPath, "error": err.Error()}})
		return
	}
	if streak.ConsecutiveLockSkips < maintenance.LockStarvedAfter {
		return
	}
	lastSkip, parseErr := time.Parse(time.RFC3339Nano, streak.LastSkipAt)
	current := parseErr == nil && !now.Before(lastSkip) && now.Sub(lastSkip) <= freshFor
	severity, message := "critical", "unscoped storage auto has skipped consecutive runs because the storage lock stayed held past its bounded wait"
	if !scheduled || !current {
		severity, message = "information", "a storage-auto lock-skip streak is recorded, but unattended auto is not prescribed or its newest skip is outside the freshness window"
	}
	result["findings"] = append(fs, finding{Code: "storage_auto_lock_starved", Severity: severity, Message: message, Evidence: map[string]any{
		"consecutive_lock_skips": streak.ConsecutiveLockSkips, "threshold": maintenance.LockStarvedAfter,
		"last_admitted_at": streak.LastAdmittedAt, "last_skip_at": streak.LastSkipAt, "lock_wait": streak.LockWait,
		"scheduled": scheduled, "current": current, "fresh_for_seconds": int64(freshFor / time.Second),
	}})
}
