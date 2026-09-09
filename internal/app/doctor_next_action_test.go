package app

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hostctl/internal/contract"
	"hostctl/internal/schema"
)

// SPEC §7 requires every doctor envelope to carry at least one next_actions
// entry, on the refusal path as much as the success path. Before this test,
// `services doctor` refused on a live host with next_actions:[], and
// `managed-files doctor` reported a missing class prescription the same way:
// the rule shipped with only storage doctor and the top-level fan-out honouring
// it.
func TestEveryDeclaredDoctorCommandDeclaresAFallbackNextAction(t *testing.T) {
	declared := declaredDoctorCommands(t)
	if len(declared) == 0 {
		t.Fatal("the command contract declares no doctor commands; the table this rule covers cannot be empty")
	}
	for _, command := range declared {
		envelope := contract.Envelope{}
		ensureDoctorNextAction(&envelope, command)
		if len(envelope.NextActions) != 1 {
			t.Errorf("doctor command %q has no fallback next action: a doctor that refuses before naming one would emit next_actions:[]", command)
			continue
		}
		argv, ok := envelope.NextActions[0].Details["argv"].([]string)
		if !ok || len(argv) == 0 || argv[0] != "hostctl" {
			t.Errorf("%s: fallback next action names no runnable argv: %+v", command, envelope.NextActions[0].Details)
		}
	}
}

// declaredDoctorCommands reads the contract table rather than a hand-kept list,
// so a doctor added later is covered without anyone remembering this test.
func declaredDoctorCommands(t *testing.T) []string {
	t.Helper()
	raw, err := schema.Read("command-contract.json")
	if err != nil {
		t.Fatalf("command contract is not readable: %v", err)
	}
	var document map[string]any
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatalf("command contract is not valid JSON: %v", err)
	}
	names := []string{}
	var walk func(any)
	walk = func(node any) {
		switch typed := node.(type) {
		case map[string]any:
			for key, value := range typed {
				if child, ok := value.(map[string]any); ok {
					if _, has := child["side_effect_class"]; has {
						if key == "doctor" || strings.HasSuffix(key, ".doctor") {
							names = append(names, key)
						}
					}
				}
				walk(value)
			}
		case []any:
			for _, value := range typed {
				walk(value)
			}
		}
	}
	walk(document)
	return names
}

func TestEnsureDoctorNextActionFillsAnEmptyDoctorEnvelope(t *testing.T) {
	for command, expected := range map[string]string{
		"doctor":               "next_context",
		"storage.doctor":       "next_storage_status",
		"services.doctor":      "next_services_status",
		"packages.doctor":      "next_packages_status",
		"managed-files.doctor": "next_managed_files_status",
		"secrets.doctor":       "next_secrets_status",
	} {
		envelope := contract.Envelope{}
		ensureDoctorNextAction(&envelope, command)
		if len(envelope.NextActions) != 1 {
			t.Fatalf("%s: want exactly one fallback next action, got %d", command, len(envelope.NextActions))
		}
		if envelope.NextActions[0].Code != expected {
			t.Errorf("%s: want next action %q, got %q", command, expected, envelope.NextActions[0].Code)
		}
	}
}

// A doctor that already named its own next action keeps it: the fallback is a
// floor, not a replacement. storage doctor's own next_storage_plan is the
// action codes.json prescribes for its findings, and it must survive.
func TestEnsureDoctorNextActionLeavesAnExistingActionAlone(t *testing.T) {
	envelope := contract.Envelope{NextActions: []contract.Message{{Code: "next_storage_plan"}}}
	ensureDoctorNextAction(&envelope, "storage.doctor")
	if len(envelope.NextActions) != 1 || envelope.NextActions[0].Code != "next_storage_plan" {
		t.Fatalf("an existing next action was replaced or duplicated: %+v", envelope.NextActions)
	}
}

func TestEnsureDoctorNextActionIgnoresNonDoctorCommands(t *testing.T) {
	envelope := contract.Envelope{}
	ensureDoctorNextAction(&envelope, "storage.status")
	if len(envelope.NextActions) != 0 {
		t.Fatalf("a non-doctor command was given a doctor fallback: %+v", envelope.NextActions)
	}
}

// The live defect: on a host whose ready config source carries no managed-files
// prescription, `managed-files doctor` exits 4 with an error and, before this
// change, named no way forward.
func TestManagedFilesDoctorWithoutPrescriptionStillNamesANextAction(t *testing.T) {
	now := time.Date(2026, 9, 9, 18, 0, 0, 0, time.UTC)
	a := doctorTestApp(t, now, "darwin:fixture")
	envelope, exit := a.Run(Request{Command: "managed-files.doctor"})
	if exit == contract.ExitOK {
		t.Fatalf("fixture host unexpectedly has a managed-files prescription; exit %d", exit)
	}
	if len(envelope.NextActions) == 0 {
		t.Fatal("managed-files doctor refused and named no next action, which SPEC §7 forbids")
	}
}

// The same rule on the refusing subsystem that exposed it.
func TestServicesDoctorRefusalNamesANextAction(t *testing.T) {
	now := time.Date(2026, 9, 9, 18, 0, 0, 0, time.UTC)
	a := doctorTestApp(t, now, "darwin:fixture")
	envelope, exit := a.Run(Request{Command: "services.doctor"})
	if exit == contract.ExitOK {
		t.Fatalf("fixture host unexpectedly satisfies a services prescription; exit %d", exit)
	}
	if len(envelope.NextActions) == 0 {
		t.Fatal("services doctor refused and named no next action, which SPEC §7 forbids")
	}
}

// A storage-only host's fan-out is healthy with verdict_covers:[storage].
// Relaying each not_configured class's status fallback would name commands
// that refuse with the same *_config_missing error the fan-out already
// classified — a named action that is not a way forward.
func TestDoctorFanOutDoesNotRelayUnconfiguredStatusFallbacks(t *testing.T) {
	now := fixtureNow()
	hostID := "darwin:LIVE"
	configRoot := t.TempDir()
	appWriteConfig(t, configRoot, appConfig(hostID, now.Add(-time.Hour), now.Add(time.Hour), ""))
	appInitGit(t, configRoot)

	a := doctorTestApp(t, now, hostID)
	envelope, exit := a.Run(Request{Command: "doctor", ConfigPath: configRoot})
	if exit != contract.ExitOK || !envelope.OK {
		t.Fatalf("doctor exit=%d ok=%v errors=%+v", exit, envelope.OK, envelope.Errors)
	}
	if len(envelope.NextActions) == 0 {
		t.Fatal("healthy fan-out named no next action, which SPEC §7 forbids")
	}
	for _, action := range envelope.NextActions {
		switch action.Code {
		case "next_services_status", "next_packages_status", "next_managed_files_status":
			t.Errorf("fan-out relayed unconfigured status fallback %q: %+v", action.Code, action)
		}
	}
}
