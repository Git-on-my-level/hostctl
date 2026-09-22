package app

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"hostctl/internal/contract"
	"hostctl/internal/lock"
	"hostctl/internal/maintenance"
	"hostctl/internal/schema"
)

func TestStorageAutoRecordsLockRefusalWithoutCreatingExecutionReceipt(t *testing.T) {
	fixture, _ := newMixedEligibilityFixture(t)
	app := fixture.mutatingApp()
	storageLockPath := provisionApplyLock(t)
	held, err := lock.AcquireExclusive("storage")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()

	envelope, exit := app.Run(Request{Command: "storage.auto", ConfigPath: fixture.configDir, Class: "targets"})
	if exit != contract.ExitRefusal || envelope.OK || len(envelope.Errors) != 1 || envelope.Errors[0].Code != "apply_lock_unavailable" {
		t.Fatalf("exit=%d envelope=%+v", exit, envelope)
	}
	store, err := maintenance.ScopedAdmissionStore("targets")
	if err != nil {
		t.Fatal(err)
	}
	attempt, err := store.Read()
	if err != nil || attempt.Outcome != "refused" || attempt.Code != "apply_lock_unavailable" || attempt.ExitCode == nil || *attempt.ExitCode != contract.ExitRefusal {
		t.Fatalf("admission=%+v err=%v", attempt, err)
	}
	execution, err := maintenance.ScopedStore("targets")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := execution.Read(); !os.IsNotExist(err) {
		t.Fatalf("lock refusal created execution receipt: %v", err)
	}
	if info, err := os.Stat(storageLockPath); err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("storage lock changed: info=%v err=%v", info, err)
	}
}

func TestStorageActivityReadsAdmissionWithoutMutation(t *testing.T) {
	fixture, _ := newMixedEligibilityFixture(t)
	app := fixture.mutatingApp()
	provisionApplyLock(t)
	if envelope, exit := app.Run(Request{Command: "storage.auto", ConfigPath: fixture.configDir, Class: "targets"}); exit != contract.ExitOK {
		t.Fatalf("auto exit=%d envelope=%+v", exit, envelope)
	}
	store, err := maintenance.ScopedAdmissionStore("targets")
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(store.Path)
	if err != nil {
		t.Fatal(err)
	}
	app.Storage = nil
	envelope, exit := app.Run(Request{Command: "storage.activity", ConfigPath: fixture.configDir})
	if exit != contract.ExitOK {
		t.Fatal(exit, envelope.Errors)
	}
	result := envelope.Result.(map[string]any)
	rows := result["rows"].([]activityRow)
	if len(rows) != 2 || !rows[1].AdmissionVerified || rows[1].Admission == nil || rows[1].Admission.Outcome != "admitted" {
		t.Fatalf("rows=%+v", rows)
	}
	validator, err := schema.NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if findings := validator.ValidateJSON("hostctl/storage-activity/1.0", data); len(findings) != 0 {
		t.Fatalf("activity result violates schema: %s\n%s", strings.Join(findings, "\n"), data)
	}
	after, err := os.ReadFile(store.Path)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("activity changed admission receipt")
	}
	probe, err := lock.AcquireExclusive("storage")
	if err != nil {
		t.Fatalf("activity left storage lock unusable: %v", err)
	}
	if err := probe.Close(); err != nil {
		t.Fatal(err)
	}
}
