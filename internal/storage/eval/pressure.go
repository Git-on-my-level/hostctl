package eval

import (
	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/storage/model"
)

const (
	PressureTierNormal   = "normal"
	PressureTierCritical = "critical"

	AgeSelectionSourceIdle             = "idle"
	AgeSelectionSourceCriticalPressure = "critical_pressure"
)

// PressureEvidence is the one capacity observation used to choose the age
// tier for a planning or automatic run. It is carried with the plan so apply
// cannot silently choose a different tier after the plan was frozen.
type PressureEvidence struct {
	Tier              string  `json:"tier"`
	ObservedAt        string  `json:"observed_at"`
	CapacityKind      string  `json:"capacity_kind"`
	CapacityReference string  `json:"capacity_reference"`
	FreeBytes         int64   `json:"free_bytes"`
	CriticalFreeGiB   float64 `json:"critical_free_gib"`
	CriticalFreeBytes int64   `json:"critical_free_bytes"`
}

// AgeSelection records the effective age floor for one class. The critical
// override is deliberately restricted to eligibility:auto classes by this
// function; review classes and ordinary idle evaluation always use idle.
type AgeSelection struct {
	IdleMinAgeHours     float64  `json:"idle_min_age_hours"`
	CriticalMinAgeHours *float64 `json:"critical_min_age_hours,omitempty"`
	SelectedMinAgeHours float64  `json:"selected_min_age_hours"`
	Source              string   `json:"source"`
}

func SelectPressure(observation model.Observation, storage *config.Storage) PressureEvidence {
	criticalFreeGiB := float64(0)
	if storage != nil {
		criticalFreeGiB = storage.Headroom.CriticalFreeGiB
	}
	criticalFreeBytes := int64(criticalFreeGiB * float64(uint64(1)<<30))
	tier := PressureTierNormal
	if observation.FreeBytes <= criticalFreeBytes {
		tier = PressureTierCritical
	}
	return PressureEvidence{
		Tier:              tier,
		ObservedAt:        observation.ObservedAt,
		CapacityKind:      observation.CapacityKind,
		CapacityReference: observation.CapacityReference,
		FreeBytes:         observation.FreeBytes,
		CriticalFreeGiB:   criticalFreeGiB,
		CriticalFreeBytes: criticalFreeBytes,
	}
}

func SelectAge(class config.Class, pressure *PressureEvidence) AgeSelection {
	selection := AgeSelection{
		IdleMinAgeHours:     class.Age.MinAgeHours,
		CriticalMinAgeHours: class.Age.CriticalMinAgeHours,
		SelectedMinAgeHours: class.Age.MinAgeHours,
		Source:              AgeSelectionSourceIdle,
	}
	if class.Eligibility == "auto" && pressure != nil && pressure.Tier == PressureTierCritical && class.Age.CriticalMinAgeHours != nil {
		selection.SelectedMinAgeHours = *class.Age.CriticalMinAgeHours
		selection.Source = AgeSelectionSourceCriticalPressure
	}
	return selection
}
