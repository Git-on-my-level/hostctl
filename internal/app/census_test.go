package app

import (
	"hostctl/internal/lock"
	"testing"
)

func TestExplicitCensusRunsWithoutStorageLockOrAdapter(t *testing.T) {
	f, _ := newMixedEligibilityFixture(t)
	a := f.mutatingApp()
	provisionApplyLock(t)
	held, err := lock.AcquireExclusive("storage")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	a.Storage = nil
	env, exit := a.Run(Request{Command: "storage.census", Class: "targets", ConfigPath: f.configDir})
	if exit != 0 || env.Result.(map[string]any)["complete"] != true {
		t.Fatalf("%d %+v", exit, env)
	}
	if err := held.Verify(); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Parse([]string{"storage", "census"}); err == nil {
		t.Fatal("classless census accepted")
	}
}
