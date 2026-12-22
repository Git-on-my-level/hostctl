package growth

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func growthSample(at time.Time, free, bytes int64) Sample {
	return Sample{At: at, Volume: "test-volume", FreeBytes: free, TotalBytes: 500 * gib,
		Classes: map[string]ClassSize{"cache": {Bytes: bytes, Complete: true, Selector: "cache-v1"}}}
}

func TestCompactionAndRetention(t *testing.T) {
	now := time.Date(2026, 4, 1, 10, 50, 0, 0, time.UTC)
	var samples []Sample
	for i := range 121 * 24 * 4 {
		at := now.Add(-time.Duration(i) * 15 * time.Minute)
		samples = append(samples, growthSample(at, 100*gib, gib))
	}
	volumeOnly := growthSample(now.Add(time.Minute), 100*gib, 0)
	volumeOnly.Classes = nil
	samples = append(samples, volumeOnly)
	kept := compact(samples, now.Add(time.Minute))
	hours, days := map[time.Time]bool{}, map[time.Time]bool{}
	for _, sample := range kept {
		age := now.Add(time.Minute).Sub(sample.At)
		if age > retention {
			t.Fatalf("expired sample retained: %s", sample.At)
		}
		bucket, seen := sample.At.Truncate(time.Hour), hours
		if age > recent {
			bucket, seen = sample.At.Truncate(day), days
		}
		if seen[bucket] {
			t.Fatalf("duplicate bucket: %s", bucket)
		}
		seen[bucket] = true
	}
	if len(hours) != 48 || len(days) != 119 || !kept[len(kept)-1].At.Equal(now) {
		t.Fatalf("unexpected compaction: hours=%d days=%d latest=%+v", len(hours), len(days), kept[len(kept)-1])
	}
}

func TestAnomaliesAndTimeToFull(t *testing.T) {
	at := time.Date(2026, 4, 1, 10, 0, 0, 0, time.UTC)
	initial := growthSample(at.Add(-day), 50*gib, 2*gib)
	initial.Classes["large"] = ClassSize{10 * gib, true, "large-v1"}
	middle := growthSample(at.Add(-12*time.Hour), 37*gib, 3*gib)
	latest := growthSample(at, 25*gib, 4*gib)
	latest.Classes["large"] = ClassSize{15 * gib, true, "large-v1"}
	current := growthSample(at.Add(time.Hour), 20*gib, 0)
	report := Analyze([]Sample{initial, middle, latest}, current)
	if len(report.Anomalies) != 3 || report.Anomalies[0].Class != "cache" || report.Anomalies[1].Class != "large" || report.Anomalies[2].Kind != "free_space_drop" {
		t.Fatalf("anomalies=%+v", report.Anomalies)
	}
	if report.BurnPerDay == nil || *report.BurnPerDay != 25*gib || report.TimeToFull == nil || *report.TimeToFull != 19.2 {
		t.Fatalf("forecast=%+v", report)
	}
	if !strings.Contains(report.Text(), "estimated full in 19.2 hours") || report.Classes[0].BytesPerDay == nil || *report.Classes[0].BytesPerDay != 2*gib {
		t.Fatalf("class growth=%+v, text=%q", report.Classes, report.Text())
	}
	if onlyTwo := Analyze([]Sample{initial, latest}, current); onlyTwo.TimeToFull != nil {
		t.Fatalf("two endpoints do not establish sustained burn: %+v", onlyTwo)
	}
	middle.FreeBytes = 60 * gib
	if risingMiddle := Analyze([]Sample{initial, middle, latest}, current); risingMiddle.TimeToFull != nil {
		t.Fatalf("one declining interval is not sustained burn: %+v", risingMiddle)
	}
	latest.Classes["cache"] = ClassSize{9 * gib, false, "cache-v1"}
	latest.Classes["large"] = ClassSize{30 * gib, true, "changed-selector"}
	partial := Analyze([]Sample{initial, latest}, current)
	if len(partial.Anomalies) != 1 || partial.Anomalies[0].Kind != "free_space_drop" || partial.Classes[0].BytesPerDay != nil {
		t.Fatalf("incomparable class observations produced an anomaly: %+v", partial)
	}
	current.Volume = "different-volume"
	if changed := Analyze([]Sample{initial, middle, latest}, current); changed.Status != "insufficient_history" || changed.LatestAt != nil {
		t.Fatalf("another volume contributed history: %+v", changed)
	}
}

func TestForecastCriticalNeedsSustainedBurn(t *testing.T) {
	at := time.Date(2026, 4, 1, 10, 0, 0, 0, time.UTC)
	// About 31.5 GiB/day with 70 GiB free above a 30 GiB floor: 1.3 days.
	samples := []Sample{
		growthSample(at.Add(-day), 101*gib+gib/2, 0), growthSample(at.Add(-12*time.Hour), 85*gib, 0), growthSample(at, 70*gib, 0),
	}
	current := growthSample(at, 70*gib, 0)
	report := Analyze(samples, current)
	report.ForecastCritical(current.FreeBytes, 30*gib)
	if report.TimeToCritical == nil || *report.TimeToCritical < 30.4 || *report.TimeToCritical > 30.5 || !strings.Contains(report.Text(), "estimated critical in 30.5 hours") {
		t.Fatalf("report=%+v text=%q", report, report.Text())
	}
	report.ForecastCritical(20*gib, 30*gib)
	if *report.TimeToCritical != 0 {
		t.Fatalf("below the floor: %v", *report.TimeToCritical)
	}
	unproven := Analyze([]Sample{samples[0], samples[2]}, current)
	unproven.ForecastCritical(current.FreeBytes, 30*gib)
	if unproven.TimeToCritical != nil {
		t.Fatalf("two endpoints produced a runway: %v", *unproven.TimeToCritical)
	}
}

func TestRecordAndReadHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runtime", "storage-growth-history.json")
	if got, err := Read(path); got != nil || err != nil {
		t.Fatalf("missing history=%v err=%v", got, err)
	}
	at := time.Date(2026, 4, 1, 10, 0, 0, 0, time.UTC)
	sample := growthSample(at, 100*gib, gib)
	if err := Record(path, sample); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0600 {
		t.Fatalf("history stat=%v err=%v", st, err)
	}
	got, err := Read(path)
	if err != nil || len(got) != 1 || !got[0].At.Equal(at) || got[0].Classes["cache"] != sample.Classes["cache"] {
		t.Fatalf("history=%v err=%v", got, err)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil || !slices.EqualFunc(entries, []string{filepath.Base(path)}, func(entry os.DirEntry, name string) bool {
		return entry.Name() == name
	}) {
		t.Fatalf("unexpected history directory=%v err=%v", entries, err)
	}
}

func TestRecordRecoversFromBackwardClockCorrection(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runtime", "storage-growth-history.json")
	now := time.Date(2026, 4, 1, 10, 0, 0, 0, time.UTC)
	for _, at := range []time.Time{now.Add(-time.Hour), now.Add(7 * day), now} {
		if err := Record(path, growthSample(at, 100*gib, gib)); err != nil {
			t.Fatal(err)
		}
	}
	samples, err := Read(path)
	if err != nil || len(samples) != 2 || !samples[1].At.Equal(now) {
		t.Fatalf("history after clock correction=%+v err=%v", samples, err)
	}
}
