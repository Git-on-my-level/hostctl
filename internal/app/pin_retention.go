package app

import (
	"context"
	"sort"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/recovery"
)

// prunePrescribedPins runs each class's destroy.pin_retention after apply,
// under the same storage lock. It deletes only refs under recovery.PinPrefixes
// and only redundant or expired ones; a failure in one repository is a
// warning and never affects the apply outcome or another repository.
func prunePrescribedPins(storage *config.Storage, now time.Time) ([]recovery.PinPrune, []contract.Message) {
	if storage == nil {
		return nil, nil
	}
	names := make([]string, 0, len(storage.Classes))
	for name, class := range storage.Classes {
		if class.Destroy != nil && class.Destroy.PinRetention != nil {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	var results []recovery.PinPrune
	var warnings []contract.Message
	for _, name := range names {
		retention := *storage.Classes[name].Destroy.PinRetention
		maxAge := time.Duration(retention.MaxAgeHours) * time.Hour
		for _, repo := range retention.Repositories {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			result, err := recovery.PrunePins(ctx, repo, retention.EffectiveRemote(), maxAge, now, false)
			cancel()
			result.Class = name
			if err != nil {
				result.Error = err.Error()
				warnings = append(warnings, contract.Warn("pin_retention_incomplete", "recovery pins could not be fully pruned; pins not yet deleted were kept", map[string]any{"class": name, "repository": repo, "error": err.Error()}))
			}
			results = append(results, result)
		}
	}
	return results, warnings
}
