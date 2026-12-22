// Package growth stores bounded storage observations and derives advisory trends.
package growth

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/localstate"
)

const (
	day       = 24 * time.Hour
	recent    = 2 * day
	retention = 120 * day
	gib       = 1 << 30
)

type ClassSize struct {
	Bytes    int64  `json:"bytes"`
	Complete bool   `json:"complete"`
	Selector string `json:"selector"`
}

type Sample struct {
	At         time.Time            `json:"at"`
	Volume     string               `json:"volume"`
	FreeBytes  int64                `json:"free_bytes"`
	TotalBytes int64                `json:"total_bytes"`
	Classes    map[string]ClassSize `json:"classes,omitempty"`
}

func Read(path string) ([]Sample, error) {
	var samples []Sample
	err := localstate.Read(path, &samples)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	for _, sample := range samples {
		if !valid(sample) {
			return nil, errors.New("growth history contains an invalid sample")
		}
	}
	return samples, nil
}

// Record must be called under the exclusive storage lock.
func Record(path string, sample Sample) error {
	if !valid(sample) {
		return errors.New("invalid growth observation")
	}
	samples, err := Read(path)
	if err != nil {
		return err
	}
	// Compaction drops future-dated samples after a clock correction.
	return localstate.Write(path, compact(append([]Sample{sample}, samples...), sample.At))
}

func richness(s Sample) int {
	score := len(s.Classes)
	for _, size := range s.Classes {
		if size.Complete {
			score++
		}
	}
	return score
}

func valid(s Sample) bool {
	if s.At.IsZero() || s.Volume == "" || s.TotalBytes <= 0 || s.FreeBytes < 0 || s.FreeBytes > s.TotalBytes {
		return false
	}
	for name, size := range s.Classes {
		if name == "" || size.Bytes < 0 || size.Selector == "" {
			return false
		}
	}
	return true
}

// Bucket boundaries are UTC. Prefer broader class coverage within a bucket so
// an apply or a scoped auto run cannot erase a broader observation of that hour.
func compact(samples []Sample, now time.Time) []Sample {
	slices.SortStableFunc(samples, func(a, b Sample) int { return b.At.Compare(a.At) })
	out := make([]Sample, 0, 170)
	hours, days := map[time.Time]int{}, map[time.Time]int{}
	for _, sample := range samples {
		age := now.Sub(sample.At)
		if age < 0 || age > retention {
			continue
		}
		buckets, width := hours, time.Hour
		if age > recent {
			buckets, width = days, day
		}
		bucket := sample.At.UTC().Truncate(width)
		if index, seen := buckets[bucket]; seen {
			if richness(sample) > richness(out[index]) {
				out[index] = sample
			}
			continue
		}
		buckets[bucket] = len(out)
		out = append(out, sample)
	}
	slices.SortStableFunc(out, func(a, b Sample) int { return a.At.Compare(b.At) })
	return out
}

type ClassTrend struct {
	Name          string    `json:"class"`
	ObservedAt    time.Time `json:"observed_at"`
	ObservedBytes int64     `json:"observed_bytes"`
	Complete      bool      `json:"complete"`
	BytesPerDay   *float64  `json:"bytes_per_day,omitempty"`
	WindowHours   *float64  `json:"window_hours,omitempty"`
}

type Anomaly struct {
	Kind        string  `json:"kind"`
	Class       string  `json:"class,omitempty"`
	BytesPerDay float64 `json:"bytes_per_day"`
	WindowHours float64 `json:"window_hours"`
}

type Report struct {
	Status     string       `json:"status"`
	Summary    string       `json:"summary"`
	LatestAt   *time.Time   `json:"latest_at,omitempty"`
	Classes    []ClassTrend `json:"classes"`
	Anomalies  []Anomaly    `json:"anomalies"`
	BurnPerDay *float64     `json:"net_burn_bytes_per_day,omitempty"`
	TimeToFull *float64     `json:"estimated_hours_to_full,omitempty"`
	// TimeToCritical is absent until ForecastCritical supplies the floor.
	TimeToCritical *float64 `json:"estimated_hours_to_critical,omitempty"`
}

func Analyze(samples []Sample, current Sample) Report {
	report := Report{Status: "insufficient_history", Classes: []ClassTrend{}, Anomalies: []Anomaly{}}
	samples = compact(slices.Clone(samples), current.At)
	var volume []Sample
	latestClasses := make(map[string]Sample)
	for _, sample := range samples {
		if sample.Volume != current.Volume || sample.TotalBytes != current.TotalBytes {
			continue
		}
		volume = append(volume, sample)
		if current.At.Sub(sample.At) <= recent {
			for name := range sample.Classes {
				latestClasses[name] = sample
			}
		}
	}
	for name, latest := range latestClasses {
		size := latest.Classes[name]
		trend := ClassTrend{Name: name, ObservedAt: latest.At, ObservedBytes: size.Bytes, Complete: size.Complete}
		if baseline, ok := dailyBaseline(volume, latest.At, func(sample Sample) bool {
			old, found := sample.Classes[name]
			return size.Complete && found && old.Complete && old.Selector == size.Selector
		}); ok {
			old := baseline.Classes[name].Bytes
			hours := latest.At.Sub(baseline.At).Hours()
			rate := float64(size.Bytes-old) * 24 / hours
			trend.BytesPerDay, trend.WindowHours = &rate, &hours
			if rate >= 5*gib || (rate >= 2*gib && old > 0 && size.Bytes-old >= old) {
				report.Anomalies = append(report.Anomalies, Anomaly{"class_growth", name, rate, hours})
			}
		}
		report.Classes = append(report.Classes, trend)
	}
	slices.SortFunc(report.Classes, func(a, b ClassTrend) int { return strings.Compare(a.Name, b.Name) })
	slices.SortFunc(report.Anomalies, func(a, b Anomaly) int { return strings.Compare(a.Class, b.Class) })
	if len(volume) == 0 {
		return report
	}
	latest := volume[len(volume)-1]
	report.LatestAt = &latest.At
	if current.At.Sub(latest.At) > recent {
		return report
	}
	baseline, ok := dailyBaseline(volume, latest.At, func(Sample) bool { return true })
	if !ok {
		return report
	}
	report.Status = "available"
	hours := latest.At.Sub(baseline.At).Hours()
	burn := float64(baseline.FreeBytes-latest.FreeBytes) * 24 / hours
	report.BurnPerDay = &burn
	if burn >= 20*gib {
		report.Anomalies = append(report.Anomalies, Anomaly{"free_space_drop", "", burn, hours})
	}
	// Require a full day and two distinct falling intervals of at least six hours.
	if burn > 0 && hours >= 24 {
		for _, middle := range volume {
			if middle.At.Sub(baseline.At) >= 6*time.Hour && latest.At.Sub(middle.At) >= 6*time.Hour &&
				baseline.FreeBytes > middle.FreeBytes && middle.FreeBytes > latest.FreeBytes {
				hoursToFull := float64(current.FreeBytes) * 24 / burn
				report.TimeToFull = &hoursToFull
				break
			}
		}
	}
	return report
}

// ForecastCritical derives the time until free space reaches floor. It holds
// itself to TimeToFull's evidence, so the two estimates appear together.
func (r *Report) ForecastCritical(freeBytes, floor int64) {
	if r.TimeToFull == nil || r.BurnPerDay == nil {
		return
	}
	hours := float64(max(0, freeBytes-floor)) * 24 / *r.BurnPerDay
	r.TimeToCritical = &hours
}

func dailyBaseline(samples []Sample, end time.Time, usable func(Sample) bool) (baseline Sample, found bool) {
	var bestDistance time.Duration
	for _, sample := range samples {
		age := end.Sub(sample.At)
		distance := (age - day).Abs()
		if age >= day/2 && age <= recent && (!found || distance < bestDistance) && usable(sample) {
			baseline, found, bestDistance = sample, true, distance
		}
	}
	return baseline, found
}

func (r Report) Text() string {
	parts := []string{"Storage growth " + strings.ReplaceAll(r.Status, "_", " ")}
	if r.BurnPerDay != nil {
		parts = append(parts, fmt.Sprintf("volume burn %+.1f GiB/day", *r.BurnPerDay/gib))
	}
	if r.TimeToFull != nil {
		parts = append(parts, fmt.Sprintf("estimated full in %.1f hours", *r.TimeToFull))
	}
	if r.TimeToCritical != nil {
		parts = append(parts, fmt.Sprintf("estimated critical in %.1f hours", *r.TimeToCritical))
	}
	for _, class := range r.Classes {
		if class.BytesPerDay != nil {
			parts = append(parts, fmt.Sprintf("%s %+.1f GiB/day", class.Name, *class.BytesPerDay/gib))
		}
	}
	return strings.Join(parts, ", ")
}
