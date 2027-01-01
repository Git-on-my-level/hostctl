package app

import (
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/maintenance"
	"github.com/Git-on-my-level/hostctl/internal/storage/model"
)

func TestStorageAutoAllSkippedInUseDoesNotTripNoProgress(t *testing.T) {
	f := newApplyFixture(t)
	a := f.mutatingApp()
	a.Storage = &supportedApplyStorage{
		safety: func(path string) model.ApplySafety {
			return model.ApplySafety{Code: "open_handle_present", Detail: "live process holds " + path}
		},
	}
	provisionApplyLock(t)

	for i := 0; i < 4; i++ {
		now := f.now.Add(time.Duration(i) * time.Minute)
		a.Now = func() time.Time { return now }
		env, exit := a.Run(Request{Command: "storage.auto", ConfigPath: f.configDir})
		if exit != contract.ExitOK {
			t.Fatalf("run %d exit=%d errors=%+v", i, exit, env.Errors)
		}
		res := autoResultOf(t, env)
		assertAutoResultMatchesSchema(t, res)
		if res.Summary.SkippedInUse != 4 || res.Summary.Applied != 0 || res.Summary.SkippedGate != 0 || res.Summary.Failed != 0 {
			t.Fatalf("run %d unexpected summary: %+v", i, res.Summary)
		}
		if res.Maintenance == nil {
			t.Fatalf("run %d missing maintenance state", i)
		}
		if res.Maintenance.Last.BacklogRemaining {
			t.Fatalf("run %d positive SkippedInUse should not mark BacklogRemaining: %+v", i, res.Maintenance.Last)
		}
		if res.Maintenance.ConsecutiveNoProgress != 0 {
			t.Fatalf("run %d ConsecutiveNoProgress=%d, want 0", i, res.Maintenance.ConsecutiveNoProgress)
		}
	}

	store, err := maintenance.DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	health := store.Health(f.now.Add(5 * time.Minute))
	if !health.Healthy || health.Status != "healthy" {
		t.Fatalf("expected healthy maintenance after positive live-use skips, got %+v", health)
	}
}
