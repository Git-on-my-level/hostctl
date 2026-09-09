package app

import (
	"time"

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
	if scheduled && !health.Healthy {
		fs := result["findings"].([]finding)
		result["findings"] = append(fs, finding{Code: "storage_maintenance_unhealthy", Severity: "critical", Message: "scheduled maintenance has no fresh successful completion or is not making progress", Evidence: map[string]any{"maintenance": health}})
	}
}
