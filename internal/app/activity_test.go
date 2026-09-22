package app

import (
	"hostctl/internal/contract"
	"hostctl/internal/lock"
	"hostctl/internal/maintenance"
	"os"
	"strings"
	"testing"
)

func TestActivityReadsDuringCleanupWithoutObservingStorage(t *testing.T) {
	f, _ := newMixedEligibilityFixture(t)
	a := f.mutatingApp()
	provisionApplyLock(t)
	held, err := lock.AcquireExclusive("storage")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	store, err := maintenance.ScopedStore("targets")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Begin(held, "running", "historical", f.now); err != nil {
		t.Fatal(err)
	}
	if err := store.Phase(held, "running", "targets", "apply", f.now); err != nil {
		t.Fatal(err)
	}
	// A nil adapter panics on Observe/Capabilities: this read must not use either.
	a.Storage = nil
	env, exit := a.Run(Request{Command: "storage.activity", ConfigPath: f.configDir})
	if exit != contract.ExitOK {
		t.Fatal(exit, env.Errors)
	}
	r := env.Result.(map[string]any)
	rows := r["rows"].([]activityRow)
	if len(rows) != 2 || rows[1].Scope != "targets" || rows[1].Health.Status != "unfinished" || rows[1].Health.Healthy || rows[1].Health.State.Last.Phase != "apply" {
		t.Fatalf("rows=%+v", rows)
	}
	if rows[1].PrescriptionMatch != "different" {
		t.Fatal(rows[1])
	}
	// Prove reading did not release or replace the writer's inode.
	if err := held.Verify(); err != nil {
		t.Fatal(err)
	}
	if next, err := lock.AcquireExclusive("storage"); err == nil {
		next.Close()
		t.Fatal("read unlocked writer")
	}
	if err := os.WriteFile(store.Path, []byte(`{broken`), 0600); err != nil {
		t.Fatal(err)
	}
	env, exit = a.Run(Request{Command: "storage.activity", ConfigPath: f.configDir})
	if exit != 0 || env.Result.(map[string]any)["rows"].([]activityRow)[1].Health.Status != "indeterminate" {
		t.Fatal(env)
	}
}

func TestActivityKeepsUnscopedAtStartScopedReceipt(t *testing.T) {
	f, _ := newMixedEligibilityFixture(t)
	a := f.mutatingApp()
	provisionApplyLock(t)
	held, err := lock.AcquireExclusive("storage")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	store, err := maintenance.ScopedStore("targets")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Begin(held, "running", "historical", f.now); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(store.Path)
	if err != nil || !strings.Contains(string(raw), `"scope": "targets"`) {
		t.Fatal(err, string(raw))
	}
	if err := os.WriteFile(store.Path, []byte(strings.Replace(string(raw), "\n    \"scope\": \"targets\",", "", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	a.Storage = nil
	env, exit := a.Run(Request{Command: "storage.activity", ConfigPath: f.configDir})
	if exit != contract.ExitOK {
		t.Fatal(exit, env.Errors)
	}
	rows := env.Result.(map[string]any)["rows"].([]activityRow)
	if len(rows) != 2 || rows[0].Health.Reason != "no completed unscoped storage auto run has been recorded" {
		t.Fatalf("rows=%+v", rows)
	}
	if !rows[1].ReceiptVerified || rows[1].Health.Status != "unfinished" || rows[1].Health.State == nil || rows[1].Health.State.Last.Outcome != "running" || rows[1].Health.State.Last.Scope != "" {
		t.Fatalf("scoped begin was dropped: %+v", rows[1])
	}
	if _, err := store.Finish(held, "running", maintenance.Completion{ExitCode: contract.ExitOperational}, f.now); err != nil {
		t.Fatal(err)
	}
	env, exit = a.Run(Request{Command: "storage.activity", ConfigPath: f.configDir})
	if exit != contract.ExitOK {
		t.Fatal(exit, env.Errors)
	}
	rows = env.Result.(map[string]any)["rows"].([]activityRow)
	if !rows[1].ReceiptVerified || rows[1].Health.Status != "failed" || rows[1].Health.State == nil || rows[1].Health.State.Last.Outcome != "failed" {
		t.Fatalf("scoped fail-closed begin was dropped: %+v", rows[1])
	}
}

func TestScopedAutoPublishesOnlyItsOwnReceipt(t *testing.T) {
	f, _ := newMixedEligibilityFixture(t)
	a := f.mutatingApp()
	provisionApplyLock(t)
	env, exit := a.Run(Request{Command: "storage.auto", ConfigPath: f.configDir, Class: "targets"})
	if exit != 0 {
		t.Fatal(env.Errors)
	}
	store, _ := maintenance.ScopedStore("targets")
	s, err := store.Read()
	if err != nil || s.Last.Scope != "targets" || s.Last.Phase != "completed" || s.Last.Outcome != "succeeded" {
		t.Fatal(s, err)
	}
	whole, _ := maintenance.DefaultStore()
	if _, err := whole.Read(); !os.IsNotExist(err) {
		t.Fatal("scoped completion changed whole-host freshness", err)
	}
	env, exit = a.Run(Request{Command: "storage.activity", ConfigPath: f.configDir})
	if exit != 0 {
		t.Fatal(env.Errors)
	}
	rows := env.Result.(map[string]any)["rows"].([]activityRow)
	if len(rows) != 2 || rows[0].Health.Reason != "no completed unscoped storage auto run has been recorded" {
		t.Fatalf("rows=%+v", rows)
	}
	if !rows[1].Health.Healthy || rows[1].Health.Reason != "the last invocation for the selected class completed within the freshness window" {
		t.Fatal(rows[1].Health)
	}
}
