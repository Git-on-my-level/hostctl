package app

import (
	"fmt"
	"hostctl/internal/contract"
	"hostctl/internal/lock"
	"path/filepath"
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

func TestIncompleteCensusKeepsObservedCounts(t *testing.T) {
	f := newApplyFixture(t)
	missing := filepath.Join(f.root, "missing-census-root")
	writeCommittedStorageConfig(t, f, 500, fmt.Sprintf(`"targets":%s`, classJSON(t, missing, "auto", 4)))
	a := f.mutatingApp()
	env, exit := a.Run(Request{Command: "storage.census", Class: "targets", ConfigPath: f.configDir})
	if exit != contract.ExitPartial || env.OK {
		t.Fatalf("exit=%d ok=%v errors=%+v", exit, env.OK, env.Errors)
	}
	if len(env.Errors) != 1 || env.Errors[0].Code != "storage_census_incomplete" {
		t.Fatalf("errors=%+v", env.Errors)
	}
	if env.Result == nil {
		t.Fatal("incomplete census dropped its result")
	}
	result := env.Result.(map[string]any)
	if result["complete"] != false || result["class"] != "targets" {
		t.Fatalf("%+v", result)
	}
	if result["roots"] == nil {
		t.Fatal("incomplete census omitted per-root counts")
	}
}
