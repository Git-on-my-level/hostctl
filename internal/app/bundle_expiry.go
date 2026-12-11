package app

import (
	"path/filepath"

	"github.com/Git-on-my-level/hostctl/internal/config"
	storageplan "github.com/Git-on-my-level/hostctl/internal/storage/plan"
)

// bundleExpiryAction reports an action that may remove one whole salvage patch
// bundle: a bounded_tree class acting on exactly its candidate, a direct child
// of one of its own roots, behind a positive age floor in every age policy it
// declares. Every other class, scope, depth or age floor keeps the bundle
// protection; the filesystem check still refuses a retained recovery.
func bundleExpiryAction(class config.Class, action storageplan.Action) bool {
	if class.Handler != "bounded_tree" || action.Scope != "" || action.Path == "" || action.Path != action.CandidateRoot {
		return false
	}
	if class.Age.MinAgeHours <= 0 || (class.Age.CriticalMinAgeHours != nil && *class.Age.CriticalMinAgeHours <= 0) {
		return false
	}
	if class.Retention != nil && class.Retention.BelowFloorMinAgeHours <= 0 {
		return false
	}
	parent := filepath.Dir(filepath.Clean(action.Path))
	for _, root := range class.Roots {
		if filepath.Clean(root.Path) == parent {
			return true
		}
	}
	return false
}
