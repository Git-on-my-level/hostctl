package eval

import (
	"context"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/storage/model"
)

func TestSelectPressureUsesCriticalThresholdInclusively(t *testing.T) {
	storage := &config.Storage{}
	storage.Headroom.CriticalFreeGiB = 10
	threshold := int64(10 * float64(uint64(1)<<30))
	observation := model.Observation{
		ObservedAt:        "2026-09-05T12:00:00Z",
		CapacityKind:      "filesystem",
		CapacityReference: "fixture",
	}

	tests := []struct {
		name string
		free int64
		want string
	}{
		{name: "above", free: threshold + 1, want: PressureTierNormal},
		{name: "exactly threshold", free: threshold, want: PressureTierCritical},
		{name: "below", free: threshold - 1, want: PressureTierCritical},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			observation.FreeBytes = test.free
			got := SelectPressure(observation, storage)
			if got.Tier != test.want {
				t.Fatalf("tier=%q want=%q evidence=%+v", got.Tier, test.want, got)
			}
			if got.FreeBytes != test.free || got.CriticalFreeBytes != threshold {
				t.Fatalf("evidence=%+v", got)
			}
		})
	}
}

func TestSelectAgeCriticalPressureOnlyChangesOptedInAutomaticClasses(t *testing.T) {
	critical := &PressureEvidence{Tier: PressureTierCritical}
	normal := &PressureEvidence{Tier: PressureTierNormal}

	optedIn := config.Class{Eligibility: "auto", Age: config.AgePolicy{MinAgeHours: 48, CriticalMinAgeHours: float64Pointer(1)}}
	for _, test := range []struct {
		name     string
		class    config.Class
		pressure *PressureEvidence
		want     AgeSelection
	}{
		{name: "above critical uses idle", class: optedIn, pressure: normal, want: AgeSelection{IdleMinAgeHours: 48, CriticalMinAgeHours: optedIn.Age.CriticalMinAgeHours, SelectedMinAgeHours: 48, Source: AgeSelectionSourceIdle}},
		{name: "critical opted in uses override", class: optedIn, pressure: critical, want: AgeSelection{IdleMinAgeHours: 48, CriticalMinAgeHours: optedIn.Age.CriticalMinAgeHours, SelectedMinAgeHours: 1, Source: AgeSelectionSourceCriticalPressure}},
		{name: "critical not opted in uses idle", class: config.Class{Eligibility: "auto", Age: config.AgePolicy{MinAgeHours: 48}}, pressure: critical, want: AgeSelection{IdleMinAgeHours: 48, SelectedMinAgeHours: 48, Source: AgeSelectionSourceIdle}},
		{name: "review uses idle", class: config.Class{Eligibility: "review", Age: config.AgePolicy{MinAgeHours: 48, CriticalMinAgeHours: float64Pointer(1)}}, pressure: critical, want: AgeSelection{IdleMinAgeHours: 48, CriticalMinAgeHours: float64Pointer(1), SelectedMinAgeHours: 48, Source: AgeSelectionSourceIdle}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := SelectAge(test.class, test.pressure); got.SelectedMinAgeHours != test.want.SelectedMinAgeHours || got.Source != test.want.Source || got.IdleMinAgeHours != test.want.IdleMinAgeHours {
				t.Fatalf("selection=%+v want=%+v", got, test.want)
			}
		})
	}
}

func TestSelectedPressureAgeFloorDeterminesBoundaryEligibility(t *testing.T) {
	class := config.Class{Eligibility: "auto", Age: config.AgePolicy{MinAgeHours: 48, CriticalMinAgeHours: float64Pointer(1)}}
	now := time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)
	candidateAge := now.Add(-2 * time.Hour)

	if oldEnough(candidateAge, now, SelectAge(class, &PressureEvidence{Tier: PressureTierNormal}).SelectedMinAgeHours) {
		t.Fatal("candidate below idle floor became eligible above critical pressure")
	}
	if !oldEnough(candidateAge, now, SelectAge(class, &PressureEvidence{Tier: PressureTierCritical}).SelectedMinAgeHours) {
		t.Fatal("candidate above critical floor stayed ineligible at critical pressure")
	}
}

func TestEvaluateWithPressureBindsEvidenceToReport(t *testing.T) {
	class := basicClass(t.TempDir())
	class.Age = config.AgePolicy{Source: "self", MinAgeHours: 48, CriticalMinAgeHours: float64Pointer(1), ExcludeGlobs: []string{}}
	class.Coverage = config.Coverage{MinDiscoveredItems: 0, AllowNoMatches: &config.NoMatchesException{Reason: "empty evidence fixture", ExpiresAt: "2027-01-01T00:00:00Z"}}
	pressure := PressureEvidence{
		Tier:              PressureTierCritical,
		ObservedAt:        "2026-09-05T12:00:00Z",
		CapacityKind:      "filesystem",
		CapacityReference: "fixture",
		FreeBytes:         1,
		CriticalFreeGiB:   10,
		CriticalFreeBytes: 10 * (1 << 30),
	}
	report := EvaluateContext(context.Background(), "fixture", class, time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC), &pressure)
	if report.Pressure == nil || report.Pressure.Tier != PressureTierCritical {
		t.Fatalf("report pressure=%+v", report.Pressure)
	}
	if report.AgeSelection == nil || report.AgeSelection.Source != AgeSelectionSourceCriticalPressure || report.AgeSelection.SelectedMinAgeHours != 1 {
		t.Fatalf("report age selection=%+v", report.AgeSelection)
	}
}

func float64Pointer(value float64) *float64 {
	return &value
}
