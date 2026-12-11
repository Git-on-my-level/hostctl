package app

import (
	"os"
	"sort"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/maintenance"
)

const activityClassLimit = 128

type activityRow struct {
	Scope             string                 `json:"scope"`
	ReceiptVerified   bool                   `json:"receipt_verified"`
	ReceiptPath       string                 `json:"receipt_path"`
	Health            maintenance.Health     `json:"health"`
	PrescriptionMatch string                 `json:"prescription_match"`
	AdmissionPath     string                 `json:"admission_path"`
	Admission         *maintenance.Admission `json:"admission"`
	AdmissionVerified bool                   `json:"admission_verified"`
	AdmissionError    string                 `json:"admission_error,omitempty"`
}

// Reads atomically published receipts, never storage inventory or the class lock.
// The writer alone owns progress. An unfinished receipt is not proof of liveness.
func (a *App) runStorageActivity(request Request, source config.Source, envelope contract.Envelope) (contract.Envelope, int) {
	if request.Class != "" && (source.Storage == nil || source.Storage.Classes[request.Class].Eligibility == "") {
		return envelope, envelope.Fail(contract.ExitConfig, "storage_class_unknown", "class is not in the selected prescription", map[string]any{"class": request.Class})
	}
	names := []string{}
	if source.Storage != nil {
		for name, cl := range source.Storage.Classes {
			if cl.Eligibility == "auto" {
				names = append(names, name)
			}
		}
	}
	sort.Strings(names)
	if request.Class != "" {
		names = []string{request.Class}
	}
	total := len(names)
	if total > activityClassLimit {
		names = names[:activityClassLimit]
		reason := "activity class limit reached; select --class to inspect an omitted class"
		envelope.Limits = contract.Limits{Limited: true, Reason: &reason}
	}
	scopes := append([]string{""}, names...)
	rows := []activityRow{}
	for _, scope := range scopes {
		store, err := maintenance.ScopedStore(scope)
		h := maintenance.Health{Status: "indeterminate", Reason: "receipt path unavailable", FreshForSeconds: int64(maintenance.FreshFor.Seconds())}
		if err == nil {
			freshFor := maintenance.FreshFor
			if scope == "" && source.Storage != nil {
				freshFor = maintenanceFreshness(source.Storage.Supervisor)
			}
			h = store.HealthAt(a.Now(), freshFor)
			if h.State != nil && h.State.Last.Scope != scope {
				h = maintenance.Health{Status: "indeterminate", Reason: "receipt scope does not match selected class", FreshForSeconds: int64(freshFor.Seconds())}
			}
		}
		admissionPath := ""
		var admission *maintenance.Admission
		admissionVerified := false
		admissionError := ""
		admissionStore, admissionStoreErr := maintenance.ScopedAdmissionStore(scope)
		if admissionStoreErr == nil {
			admissionPath = admissionStore.Path
			observed, readErr := admissionStore.ReadForScope(scope)
			switch {
			case readErr == nil:
				// The streak lives beside the receipt; overlay it so one row
				// carries both. An absent streak is a zero count; an unreadable
				// one is reported, never shown as zero.
				streak, streakErr := admissionStore.ReadStreak(scope)
				switch {
				case streakErr == nil:
					observed = observed.WithStreak(streak)
					admissionVerified = true
				case os.IsNotExist(streakErr):
					observed = observed.WithStreak(maintenance.LockSkipStreak{})
					admissionVerified = true
				default:
					admissionError = "lock-skip streak: " + streakErr.Error()
				}
				admission = &observed
			case !os.IsNotExist(readErr):
				admissionError = readErr.Error()
			}
		} else {
			admissionError = admissionStoreErr.Error()
		}
		match := "unknown"
		if h.State != nil && source.Identity.State == "ready" && source.Identity.Digest != nil {
			match = "different"
			if h.State.Last.ConfigDigest == *source.Identity.Digest {
				match = "same"
			}
		}
		rows = append(rows, activityRow{Scope: scope, ReceiptVerified: h.State != nil, ReceiptPath: store.Path, Health: h, PrescriptionMatch: match, AdmissionPath: admissionPath, Admission: admission, AdmissionVerified: admissionVerified, AdmissionError: admissionError})
	}
	coverage := "not_configured"
	if source.Identity.State == "ready" && source.Storage != nil {
		coverage = "prescribed_auto_classes"
	}
	envelope.Result = map[string]any{"observation": "durable_receipts_only", "coverage": coverage, "admission_coverage": "eligible_auto_attempts_after_ready_and_claim_gates", "class_count": total, "rows": rows, "liveness": "not_verified", "snapshot": "independent_atomic_receipts"}
	return envelope, contract.ExitOK
}
