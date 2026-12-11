package app

import (
	"encoding/json"
	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/lock"
	"github.com/Git-on-my-level/hostctl/internal/schema"
	storageeval "github.com/Git-on-my-level/hostctl/internal/storage/eval"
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

func TestIncompleteCensusRetainsRootEvidenceAndValidSchema(t *testing.T) {
	f, _ := newMixedEligibilityFixture(t)
	a := f.mutatingApp()
	source, _ := a.resolveConfig(f.configDir, a.Host().ID, f.now, requestConfigClass(Request{Command: "storage.census"}))
	// Add a missing diagnostic root after the existing observed fixture root.
	class := source.Storage.Classes["targets"]
	class.Roots = append(class.Roots, config.Root{Path: filepath.Join(t.TempDir(), "missing"), MaxDepth: 1})
	source.Storage.Classes["targets"] = class
	envelope := contract.NewEnvelope("storage.census", f.now, a.Host(), source.Identity)
	env, exit := a.runStorageCensus(Request{Command: "storage.census", Class: "targets"}, source, envelope)
	if exit != 3 || env.OK || env.Result == nil || len(env.Errors) != 1 {
		t.Fatalf("%d %+v", exit, env)
	}
	result := env.Result.(map[string]any)
	roots := result["roots"].([]storageeval.CensusRoot)
	if result["complete"] != false || len(roots) != 2 || !roots[0].Complete || roots[0].VisitedEntries == 0 || roots[1].Complete || roots[1].Error == "" {
		t.Fatalf("%+v", result)
	}
	validator, err := schema.NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if problems := validator.ValidateJSON("hostctl/storage-census/1.0", data); len(problems) > 0 {
		t.Fatal(problems)
	}
}
