package app

import (
	"fmt"
	"path/filepath"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/lock"
	storageeval "github.com/Git-on-my-level/hostctl/internal/storage/eval"
	"github.com/Git-on-my-level/hostctl/internal/storage/growth"
	"github.com/Git-on-my-level/hostctl/internal/storage/model"
)

func growthHistoryPath() (string, error) {
	dir, err := lock.RuntimeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "storage-growth-history.json"), nil
}

func growthSample(o model.Observation, now time.Time) growth.Sample {
	volume := o.CapacityReference
	if o.CapacityUUID != nil && *o.CapacityUUID != "" {
		volume = *o.CapacityUUID
	}
	at, err := time.Parse(time.RFC3339Nano, o.ObservedAt)
	if err != nil {
		at = now
	}
	return growth.Sample{At: at.UTC(), Volume: o.AdapterID + "/" + o.CapacityKind + "/" + volume, FreeBytes: o.FreeBytes, TotalBytes: o.TotalBytes}
}

func recordGrowthHistory(envelope *contract.Envelope, observation model.Observation, now time.Time, reports map[string]storageeval.Report) {
	sample := growthSample(observation, now)
	for name, report := range reports {
		if report.SelectorDigest == "" || (report.ObservedCandidates == 0 && !(report.ObservedSizeComplete && report.State == "healthy")) {
			continue
		}
		if sample.Classes == nil {
			sample.Classes = make(map[string]growth.ClassSize)
		}
		sample.Classes[name] = growth.ClassSize{Bytes: report.ObservedBytes, Complete: report.ObservedSizeComplete && report.State == "healthy", Selector: report.SelectorDigest}
	}
	path, err := growthHistoryPath()
	if err == nil {
		err = growth.Record(path, sample)
	}
	if err != nil {
		envelope.Warnings = append(envelope.Warnings, contract.Warn("storage_growth_history_unavailable", "growth observation could not be recorded", map[string]any{"error": err.Error()}))
	}
}

// growthHistoryResult reads the history without updating it. A nil storage means
// no ready prescription, so there is no critical floor to forecast against.
func growthHistoryResult(observation model.Observation, now time.Time, storage *config.Storage) (growth.Report, []finding) {
	path, err := growthHistoryPath()
	var samples []growth.Sample
	if err == nil {
		samples, err = growth.Read(path)
	}
	report := growth.Analyze(samples, growthSample(observation, now))
	if storage != nil {
		report.ForecastCritical(observation.FreeBytes, gibBytes(storage.Headroom.CriticalFreeGiB))
	}
	if err != nil {
		report.Status = "unavailable"
		report.Summary = report.Text()
		return report, []finding{{"storage_growth_history_unavailable", "warning", "growth history could not be read", map[string]any{"error": err.Error()}}}
	}
	findings := make([]finding, 0, len(report.Anomalies))
	for _, anomaly := range report.Anomalies {
		evidence := map[string]any{"bytes_per_day": anomaly.BytesPerDay, "window_hours": anomaly.WindowHours}
		if anomaly.Class != "" {
			evidence["class"] = anomaly.Class
			findings = append(findings, finding{"storage_class_growth_anomaly", "warning", fmt.Sprintf("class %s grew %.1f GiB/day", anomaly.Class, anomaly.BytesPerDay/(1<<30)), evidence})
		} else {
			if report.TimeToCritical != nil {
				evidence["estimated_hours_to_critical"] = *report.TimeToCritical
			}
			findings = append(findings, finding{"storage_free_space_drop_anomaly", "warning", fmt.Sprintf("volume free space fell %.1f GiB/day", anomaly.BytesPerDay/(1<<30)), evidence})
		}
	}
	report.Summary = report.Text()
	return report, findings
}
