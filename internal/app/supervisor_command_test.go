package app

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/supervisor"
)

type commandSupervisor struct{ applied []string }

// This fixture models the user-domain adapter for the explicit plan/apply contract.
func (f *commandSupervisor) ID() string { return "supervisor/launchd-user" }
func (f *commandSupervisor) Derive(_ config.Supervisor, p supervisor.Paths) ([]supervisor.Artifact, error) {
	return []supervisor.Artifact{{Name: "hostctl.test", Path: filepath.Join(p.Home, "unit"), Content: "hostctl-derived-v1\n"}}, nil
}
func (f *commandSupervisor) Observe(_ config.Supervisor, _ supervisor.Paths, a []supervisor.Artifact) supervisor.State {
	return supervisor.State{Available: true, Writable: true, Adapter: f.ID(), Evidence: "fixture", Drift: []supervisor.Drift{{Artifact: a[0].Name, Property: "exists", Expected: "true", Actual: "false"}}}
}
func (f *commandSupervisor) Apply(op string, _ config.Supervisor, _ supervisor.Paths, _ []supervisor.Artifact) error {
	f.applied = append(f.applied, op)
	return nil
}

func TestSupervisorPlanApplyRoundTripIsExplicit(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	configRoot := t.TempDir()
	data, err := os.ReadFile(filepath.Join("testdata", "storage-m5-v2.json"))
	if err != nil {
		t.Fatal(err)
	}
	contents := strings.ReplaceAll(string(data), "__ROOT__", t.TempDir())
	contents = strings.Replace(contents, `"classes": {`, `"supervisor":{"schedule":{"hour":4,"minute":15},"previous_authority":{"unit":"previous.test","path":"/previous.test"}},"classes": {`, 1)
	appWriteConfig(t, configRoot, contents)
	appInitGit(t, configRoot)
	home := t.TempDir()
	// Keep ambient cleanup locks and maintenance receipts out of this fixture.
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	fake := &commandSupervisor{}
	hostID := "darwin:LIVE"
	a := &App{Now: func() time.Time { return now }, Sleep: func(time.Duration) {}, Storage: &fakeStorage{}, Supervisor: fake, Host: func() contract.Host { return contract.Host{ID: &hostID, Basis: "fixture"} }, SupervisorPaths: func(config.Source) (supervisor.Paths, error) {
		return supervisor.Paths{Home: home, Binary: "/bin/hostctl", Config: configRoot}, nil
	}}
	before := appSnapshot(t, home)
	doctor, doctorExit := a.Run(Request{Command: "storage.doctor", ConfigPath: configRoot})
	if doctorExit != contract.ExitRefusal {
		t.Fatalf("doctor exit=%d envelope=%+v", doctorExit, doctor)
	}
	if _, ok := doctor.Result.(map[string]any)["supervisor"]; !ok {
		t.Fatal("doctor omitted supervisor drift projection")
	}
	if got := appSnapshot(t, home); got != before || len(fake.applied) != 0 {
		t.Fatalf("doctor mutated supervisor domain or applied: before=%s after=%s calls=%v", before, got, fake.applied)
	}
	planned, exit := a.Run(Request{Command: "supervisor.plan", ConfigPath: configRoot, Operation: "install"})
	if exit != 0 || !planned.OK {
		t.Fatalf("plan exit=%d envelope=%+v", exit, planned)
	}
	if got := appSnapshot(t, home); got != before {
		t.Fatalf("plan mutated home\nbefore=%s\nafter=%s", before, got)
	}
	planData, err := json.Marshal(planned.Result)
	if err != nil {
		t.Fatal(err)
	}
	planPath := filepath.Join(t.TempDir(), "plan.json")
	if err := os.WriteFile(planPath, planData, 0600); err != nil {
		t.Fatal(err)
	}
	applied, exit := a.Run(Request{Command: "supervisor.apply", ConfigPath: configRoot, PlanPath: planPath})
	if exit != 0 || !applied.OK || len(fake.applied) != 1 || fake.applied[0] != "install" {
		t.Fatalf("apply exit=%d envelope=%+v calls=%v", exit, applied, fake.applied)
	}
}

func TestSupervisorCapabilitiesHealthyReceiptUnloadedIsDegraded(t *testing.T) {
	now := time.Date(2026, 9, 8, 12, 0, 0, 0, time.UTC)
	set := supervisorCapabilities(supervisor.State{
		Available: true,
		Adapter:   "supervisor/launchd-user",
		Evidence:  "gui/501 user domain; GUI LaunchAgents require login and do not establish boot-time unattended scheduling",
		Installed: true,
		Run: supervisor.RunState{
			Status:    "healthy",
			Inspected: true,
			Command:   "storage auto",
			Freshness: supervisor.FreshnessState{Expected: true, Status: "fresh", MaxAgeSeconds: 93600},
			Evidence:  []string{"receipt contains a successful complete unscoped run"},
		},
	}, now)
	if err := contract.ValidateCapabilities(set, contract.SupervisorBaselines, now); err != nil {
		t.Fatal(err)
	}
	capability := set["supervisor_state"]
	if capability.Status != "degraded" || capability.ProbeState != "partial" {
		t.Fatalf("capability=%+v", capability)
	}
}

func TestSupervisorCapabilitiesLoadedHealthyIsSupported(t *testing.T) {
	now := time.Date(2026, 9, 8, 12, 0, 0, 0, time.UTC)
	set := supervisorCapabilities(supervisor.State{
		Available: true,
		Loaded:    true,
		Adapter:   "supervisor/launchd-user",
		Evidence:  "gui/501 user domain; GUI LaunchAgents require login and do not establish boot-time unattended scheduling",
		Installed: true,
		Run: supervisor.RunState{
			Status:    "healthy",
			Inspected: true,
			Command:   "storage auto",
			Freshness: supervisor.FreshnessState{Expected: true, Status: "fresh", MaxAgeSeconds: 93600},
			Evidence:  []string{"receipt contains a successful complete unscoped run"},
		},
	}, now)
	if err := contract.ValidateCapabilities(set, contract.SupervisorBaselines, now); err != nil {
		t.Fatal(err)
	}
	capability := set["supervisor_state"]
	if capability.Status != "supported" || capability.ProbeState != "complete" {
		t.Fatalf("capability=%+v", capability)
	}
	native, ok := capability.Constraints["native_state"].Value.(map[string]any)
	if !ok || native["loaded"] != true || native["will_survive_reboot"] != false {
		t.Fatalf("native_state=%v", capability.Constraints["native_state"].Value)
	}
}

func TestSupervisorCapabilitiesNoProgressIsDegradedNotSupported(t *testing.T) {
	now := time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)
	set := supervisorCapabilities(supervisor.State{
		Available: true,
		Adapter:   "supervisor/launchd-user",
		Evidence:  "launchctl user domain",
		Run: supervisor.RunState{
			Status:    "no_progress",
			Inspected: true,
			Command:   "storage auto",
			Outcome:   "succeeded",
			Freshness: supervisor.FreshnessState{Expected: true, Status: "fresh", MaxAgeSeconds: 93600},
			Evidence:  []string{"receipt shows known backlog persisted across at least three runs without observed reclaim progress"},
		},
	}, now)
	if err := contract.ValidateCapabilities(set, contract.SupervisorBaselines, now); err != nil {
		t.Fatal(err)
	}
	capability := set["supervisor_state"]
	if capability.Status != "degraded" || capability.ProbeState != "partial" {
		t.Fatalf("capability=%+v", capability)
	}
	receipt, ok := capability.Constraints["execution_receipt"].Value.(map[string]any)
	if !ok || receipt["status"] != "no_progress" || receipt["outcome"] != "succeeded" {
		t.Fatalf("execution_receipt=%v", capability.Constraints["execution_receipt"].Value)
	}
}

func TestSupervisorUnavailableEvidenceDoesNotAssertNativeObservation(t *testing.T) {
	now := time.Date(2026, 9, 8, 12, 0, 0, 0, time.UTC)
	set := supervisorCapabilities(supervisor.State{Adapter: "unavailable", Evidence: "host paths could not be resolved"}, now)
	native := set["supervisor_state"].Constraints["native_state"]
	if native.Basis != "unknown" || native.Value != nil {
		t.Fatalf("failure explanation must not become direct native evidence: %+v", native)
	}
}

func TestSupervisorLoadedHealthyReceiptCannotHideArtifactDrift(t *testing.T) {
	now := time.Date(2026, 9, 8, 12, 0, 0, 0, time.UTC)
	set := supervisorCapabilities(supervisor.State{Available: true, Loaded: true, Installed: false, Adapter: "supervisor/launchd-system", Evidence: "derived unit differs", Run: supervisor.RunState{Status: "healthy"}}, now)
	if set["supervisor_state"].Status != "degraded" {
		t.Fatal("historical receipt hid drift in the scheduled artifact")
	}
}

func TestSupervisorNativeFailureCannotUseHistoricalHealthyReceipt(t *testing.T) {
	now := time.Date(2026, 9, 8, 12, 0, 0, 0, time.UTC)
	set := supervisorCapabilities(supervisor.State{Available: true, Loaded: true, Installed: true, Adapter: "supervisor/launchd-system", Drift: []supervisor.Drift{{Artifact: "job", Property: "last_exit_code", Expected: "0", Actual: "78"}}, Run: supervisor.RunState{Status: "healthy"}}, now)
	if set["supervisor_state"].Status != "degraded" {
		t.Fatal("native failure hidden by historical receipt")
	}
}

// reportingSupervisor reports per-unit enable outcomes like the native adapters.
type reportingSupervisor struct {
	commandSupervisor
	outcomes []supervisor.UnitOutcome
	err      error
}

func (f *reportingSupervisor) ApplyReport(op string, _ config.Supervisor, _ supervisor.Paths, _ []supervisor.Artifact) ([]supervisor.UnitOutcome, error) {
	f.applied = append(f.applied, op)
	return f.outcomes, f.err
}

func TestSupervisorApplyReportsPerUnitEnableOutcomes(t *testing.T) {
	now := time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)
	configRoot := t.TempDir()
	data, err := os.ReadFile(filepath.Join("testdata", "storage-m5-v2.json"))
	if err != nil {
		t.Fatal(err)
	}
	contents := strings.ReplaceAll(string(data), "__ROOT__", t.TempDir())
	contents = strings.Replace(contents, `"classes": {`, `"supervisor":{"schedule":{"hour":4,"minute":15},"previous_authority":{"unit":"previous.test","path":"/previous.test"}},"classes": {`, 1)
	appWriteConfig(t, configRoot, contents)
	appInitGit(t, configRoot)
	home := t.TempDir()
	hostID := "darwin:LIVE"
	cases := []struct {
		name     string
		outcomes []supervisor.UnitOutcome
		err      error
		exit     int
		mutated  bool
	}{
		{"one loaded one missing", []supervisor.UnitOutcome{{Unit: "a", Outcome: supervisor.UnitAlreadyEnabled}, {Unit: "b", Outcome: supervisor.UnitBootstrapped}}, nil, contract.ExitOK, true},
		{"all loaded", []supervisor.UnitOutcome{{Unit: "a", Outcome: supervisor.UnitAlreadyEnabled}, {Unit: "b", Outcome: supervisor.UnitAlreadyEnabled}}, nil, contract.ExitOK, false},
		{"later unit refused", []supervisor.UnitOutcome{{Unit: "a", Outcome: supervisor.UnitBootstrapped}}, errors.New("native state of b could not be verified"), contract.ExitRefusal, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := &reportingSupervisor{outcomes: tc.outcomes, err: tc.err}
			a := &App{Now: func() time.Time { return now }, Sleep: func(time.Duration) {}, Storage: &fakeStorage{}, Supervisor: fake, Host: func() contract.Host { return contract.Host{ID: &hostID, Basis: "fixture"} }, SupervisorPaths: func(config.Source) (supervisor.Paths, error) {
				return supervisor.Paths{Home: home, Binary: "/bin/hostctl", Config: configRoot}, nil
			}}
			planned, exit := a.Run(Request{Command: "supervisor.plan", ConfigPath: configRoot, Operation: "enable"})
			if exit != 0 {
				t.Fatalf("plan exit=%d envelope=%+v", exit, planned)
			}
			planData, _ := json.Marshal(planned.Result)
			planPath := filepath.Join(t.TempDir(), "plan.json")
			if err := os.WriteFile(planPath, planData, 0o600); err != nil {
				t.Fatal(err)
			}
			applied, exit := a.Run(Request{Command: "supervisor.apply", ConfigPath: configRoot, PlanPath: planPath})
			if exit != tc.exit {
				t.Fatalf("apply exit=%d envelope=%+v", exit, applied)
			}
			encoded, err := json.Marshal(applied)
			if err != nil {
				t.Fatal(err)
			}
			var decoded struct {
				Result *struct {
					Mutated bool                     `json:"mutated"`
					Units   []supervisor.UnitOutcome `json:"units"`
				} `json:"result"`
				Errors []struct {
					Code    string `json:"code"`
					Details struct {
						Units []supervisor.UnitOutcome `json:"units"`
					} `json:"details"`
				} `json:"errors"`
			}
			if err := json.Unmarshal(encoded, &decoded); err != nil {
				t.Fatal(err)
			}
			if tc.err != nil {
				if len(decoded.Errors) != 1 || decoded.Errors[0].Code != "supervisor_apply_refused" || len(decoded.Errors[0].Details.Units) != len(tc.outcomes) {
					t.Fatalf("refusal envelope=%s", encoded)
				}
				return
			}
			if decoded.Result == nil || decoded.Result.Mutated != tc.mutated || len(decoded.Result.Units) != len(tc.outcomes) {
				t.Fatalf("result envelope=%s", encoded)
			}
			for i, unit := range decoded.Result.Units {
				if unit != tc.outcomes[i] {
					t.Fatalf("unit %d=%+v want %+v", i, unit, tc.outcomes[i])
				}
			}
		})
	}
}
