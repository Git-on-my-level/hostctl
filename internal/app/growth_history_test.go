package app

import (
	"bytes"
	"os"
	"testing"

	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/storage/growth"
)

func TestStorageHistoryRecordedOnlyByMutatingCommands(t *testing.T) {
	f := newApplyFixture(t)
	a := f.mutatingApp()
	provisionApplyLock(t)
	path, err := growthHistoryPath()
	if err != nil {
		t.Fatal(err)
	}
	frozen := writePlanFile(t, f.planWithApp(t, a))
	env, exit := a.Run(Request{Command: "storage.apply", ConfigPath: f.configDir, PlanPath: frozen})
	if exit != contract.ExitOK {
		t.Fatalf("apply exit=%d errors=%v", exit, env.Errors)
	}
	samples, err := growth.Read(path)
	if err != nil || len(samples) != 1 || len(samples[0].Classes) != 0 {
		t.Fatalf("apply history=%+v err=%v", samples, err)
	}
	recorded, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"storage.status", "storage.doctor", "storage.plan", "storage.preview", "storage.apply"} {
		envelope, _ := a.Run(Request{Command: command, ConfigPath: f.configDir, PlanPath: frozen, DryRun: command == "storage.apply"})
		if command == "storage.status" {
			result, ok := envelope.Result.(map[string]any)
			history, hasHistory := result["growth_history"].(growth.Report)
			if !ok || !hasHistory || history.Summary == "" {
				t.Fatalf("status omitted historical growth: %+v", envelope)
			}
		}
		after, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(after, recorded) {
			t.Fatalf("%s changed history: err=%v", command, err)
		}
	}
}

func TestStorageAutoRecordsEvaluatedClassBytes(t *testing.T) {
	f := newApplyFixture(t)
	a := f.mutatingApp()
	provisionApplyLock(t)
	envelope, exit := a.Run(Request{Command: "storage.auto", ConfigPath: f.configDir})
	if exit != contract.ExitOK {
		t.Fatalf("auto exit=%d errors=%v", exit, envelope.Errors)
	}
	path, err := growthHistoryPath()
	if err != nil {
		t.Fatal(err)
	}
	samples, err := growth.Read(path)
	if err != nil || len(samples) != 1 {
		t.Fatalf("auto history=%+v err=%v", samples, err)
	}
	class, ok := samples[0].Classes["targets"]
	if !ok || !class.Complete || class.Bytes <= 0 || samples[0].At.IsZero() {
		t.Fatalf("class growth observation=%+v at=%v", class, samples[0].At)
	}
}
