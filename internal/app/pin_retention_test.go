package app

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
)

func TestPrunePrescribedPinsWarnsPerRepositoryAndSkipsUnprescribed(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent.git")
	storage := &config.Storage{Classes: map[string]config.Class{
		"plain": {Handler: "worktree_reclaim", Destroy: &config.Destroy{Scope: "worktree"}},
		"trees": {Handler: "worktree_reclaim", Destroy: &config.Destroy{Scope: "worktree", PinRetention: &config.PinRetention{Repositories: []string{missing}}}},
	}}
	results, warnings := prunePrescribedPins(storage, time.Now())
	if len(results) != 1 || results[0].Class != "trees" || results[0].Repository != missing || results[0].Error == "" {
		t.Fatalf("results = %+v", results)
	}
	if len(warnings) != 1 || warnings[0].Code != "pin_retention_incomplete" {
		t.Fatalf("warnings = %+v", warnings)
	}
	if results, warnings := prunePrescribedPins(nil, time.Now()); results != nil || warnings != nil {
		t.Fatalf("nil storage = %+v %+v", results, warnings)
	}
}
