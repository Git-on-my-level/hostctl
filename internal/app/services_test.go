package app

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/services"
	serviceconfig "github.com/Git-on-my-level/hostctl/internal/services/config"
	"github.com/Git-on-my-level/hostctl/internal/services/procfact"
)

type fakeServicesAdapter struct {
	snapshot services.Snapshot
	err      error
}

func (*fakeServicesAdapter) ID() string      { return "services/test" }
func (*fakeServicesAdapter) Manager() string { return "launchd_user" }
func (*fakeServicesAdapter) Capabilities(now time.Time) contract.CapabilitySet {
	capability := func(constraints map[string]contract.Constraint) contract.Capability {
		return contract.Capability{Status: "supported", Executable: true, Constraints: constraints, ProbedAt: now.UTC().Format(time.RFC3339), ValidUntil: now.Add(time.Minute).UTC().Format(time.RFC3339), ProbeState: "complete"}
	}
	return contract.CapabilitySet{
		"service_list":        capability(map[string]contract.Constraint{"authority": services.Probe("launchd_user", "test"), "enumeration_scope": services.Implementation("prescription_exact_units", "test"), "network_access": services.Implementation(false, "test"), "mutation": services.Implementation(false, "test")}),
		"service_state":       capability(map[string]contract.Constraint{"attribute_source": services.Implementation("test", "test"), "activity_semantics": services.Implementation("test", "test"), "absence_semantics": services.Implementation("test", "test"), "prompt_risk": services.Implementation(false, "test"), "network_access": services.Implementation(false, "test"), "mutation": services.Implementation(false, "test")}),
		"service_diagnostics": capability(map[string]contract.Constraint{"identity_source": services.Implementation("test", "test"), "version_source": services.Implementation("test", "test"), "scheduling_source": services.Implementation("test", "test"), "health_scope": services.Implementation("test", "test"), "network_access": services.Implementation("test", "test"), "mutation": services.Implementation(false, "test")}),
	}
}
func (f *fakeServicesAdapter) Observe(_ []services.Target) (services.Snapshot, error) {
	return f.snapshot, f.err
}

func TestServicesDoctorProjectsExactNativeState(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	hostID := "darwin:LIVE"
	root := writeServicesConfig(t, hostID)
	source := config.Resolve(root, &hostID, now)
	adapter := &fakeServicesAdapter{snapshot: services.Snapshot{ObservedAt: now, Services: map[string]services.Observation{(services.Target{Name: "com.example.unlock", Domain: "gui"}).Key(): {Name: "com.example.unlock", State: "loaded", Activity: "waiting"}, (services.Target{Name: "com.example.server", Domain: "gui"}).Key(): {Name: "com.example.server", State: "loaded", Activity: "running"}}}}
	a := &App{Now: func() time.Time { return now }, Services: adapter, Host: func() contract.Host { return contract.Host{ID: &hostID, Basis: "probe"} }}
	envelope := contract.NewEnvelope("services.doctor", now, contract.Host{ID: &hostID, Basis: "probe"}, source.Identity)
	envelope, exit := a.runServices(Request{Command: "services.doctor", ConfigPath: root}, source, envelope)
	if exit != contract.ExitOK || !envelope.OK {
		t.Fatalf("exit=%d envelope=%#v", exit, envelope)
	}
}

func TestServicesDoctorFailsUnmetRunningExpectation(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	hostID := "darwin:LIVE"
	root := writeServicesConfig(t, hostID)
	source := config.Resolve(root, &hostID, now)
	adapter := &fakeServicesAdapter{snapshot: services.Snapshot{ObservedAt: now, Services: map[string]services.Observation{(services.Target{Name: "com.example.unlock", Domain: "gui"}).Key(): {Name: "com.example.unlock", State: "loaded", Activity: "waiting"}, (services.Target{Name: "com.example.server", Domain: "gui"}).Key(): {Name: "com.example.server", State: "loaded", Activity: "waiting"}}}}
	a := &App{Now: func() time.Time { return now }, Services: adapter}
	envelope := contract.NewEnvelope("services.doctor", now, contract.Host{ID: &hostID, Basis: "probe"}, source.Identity)
	_, exit := a.runServices(Request{Command: "services.doctor", ConfigPath: root}, source, envelope)
	if exit != contract.ExitRefusal {
		t.Fatalf("exit=%d", exit)
	}
}

func TestRunningSupervisorDoesNotMakeMissingReceiptReady(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	hostID := "darwin:LIVE"
	root := writeServicesConfig(t, hostID)
	missing := filepath.Join(t.TempDir(), "application-readiness.json")
	document := `{"schema_version":"1.0","host_id":"` + hostID + `","reviewed_at":"2026-08-24T00:00:00Z","valid_until":"2027-08-24T00:00:00Z","manager":"launchd_user","references":{"gateway":{"authority":{"name":"ai.example.gateway","kind":"agent","domain":"gui"},"expect":"running","description":"gateway","readiness":{"receipt_path":"` + missing + `","max_age_seconds":60},"orientation":{"files":[{"role":"log","path":"/var/log/example-gateway.log"}]}}},"coverage":{"min_satisfied":1}}`
	if err := os.WriteFile(filepath.Join(root, "services", "services.json"), []byte(document), 0o600); err != nil {
		t.Fatal(err)
	}
	source := config.Resolve(root, &hostID, now)
	supervisorPID := 28438
	adapter := &fakeServicesAdapter{snapshot: services.Snapshot{ObservedAt: now, Services: map[string]services.Observation{(services.Target{Name: "ai.example.gateway", Domain: "gui"}).Key(): {Name: "ai.example.gateway", State: "loaded", Activity: "running", SupervisorPID: &supervisorPID}}}}
	a := &App{Now: func() time.Time { return now }, Services: adapter, Host: func() contract.Host { return contract.Host{ID: &hostID, Basis: "probe"} }, ProcessLookup: func(int) (procfact.Fact, error) {
		t.Fatal("missing receipt must not consult the process table")
		return procfact.Fact{}, nil
	}}
	envelope := contract.NewEnvelope("services.doctor", now, contract.Host{ID: &hostID, Basis: "probe"}, source.Identity)
	envelope, exit := a.runServices(Request{Command: "services.doctor", ConfigPath: root}, source, envelope)
	if exit == contract.ExitOK || envelope.OK {
		t.Fatal("doctor treated a missing receipt as healthy")
	}
	base := envelope.Result.(map[string]any)
	results := base["references"].([]serviceReferenceResult)
	if len(results) != 1 || !results[0].Satisfied || results[0].Readiness == nil || results[0].Readiness.Verdict != "missing" || results[0].SupervisorPID == nil || *results[0].SupervisorPID != 28438 {
		t.Fatalf("results=%#v", results)
	}
	if len(results[0].Orientation.Files) != 2 || results[0].Orientation.NativeInspection.RecoveryExecuted {
		t.Fatalf("orientation=%#v", results[0].Orientation)
	}
	found := false
	for _, item := range base["findings"].([]finding) {
		if item.Code == "application_readiness_missing" {
			found = true
		}
	}
	if !found {
		t.Fatalf("findings=%#v", base["findings"])
	}
}

func TestProjectServicesDoesNotTreatLoadedFailureAsSatisfied(t *testing.T) {
	config, err := serviceconfig.Decode([]byte(`{"schema_version":"1.0","host_id":"host","reviewed_at":"2026-08-24T00:00:00Z","valid_until":"2027-08-24T00:00:00Z","manager":"launchd_user","references":{"unit":{"authority":{"name":"com.example.unit","kind":"agent"},"expect":"loaded","description":"unit"}},"coverage":{"min_satisfied":1}}`))
	if err != nil {
		t.Fatal(err)
	}
	results, err := projectServices(serviceconfig.SortedReferences(config), services.Snapshot{Services: map[string]services.Observation{(services.Target{Name: "com.example.unit", Domain: "gui"}).Key(): {Name: "com.example.unit", State: "loaded", Activity: "failed"}}}, "launchd_user", "501", time.Date(2026, 8, 24, 0, 0, 0, 0, time.UTC), nil)
	if err != nil || len(results) != 1 || results[0].Satisfied {
		t.Fatalf("results=%#v err=%v", results, err)
	}
}

func TestProjectDiagnosticSchedulingRequiresLoadedAuthorityCorroboration(t *testing.T) {
	configured := "Background"
	tests := []struct {
		name        string
		observation services.Observation
		wantState   string
	}{
		{name: "match", observation: services.Observation{ProcessType: "Background", SpawnType: "background (5)"}, wantState: "match"},
		{name: "disk-only-is-unavailable", observation: services.Observation{ProcessType: "Background"}, wantState: "unavailable"},
		{name: "configured-mismatch", observation: services.Observation{ProcessType: "Interactive", SpawnType: "interactive (4)"}, wantState: "mismatch"},
		{name: "loaded-correlation-unknown", observation: services.Observation{ProcessType: "Background", SpawnType: "custom (9)"}, wantState: "unavailable"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := projectDiagnosticScheduling(configured, test.observation)
			if got.State != test.wantState {
				t.Fatalf("scheduling=%#v", got)
			}
			if got.Source != "launchd_exact_plist_and_loaded_authority" {
				t.Fatalf("source=%q", got.Source)
			}
		})
	}
}

func TestDiagnosticFindingsDoNotCallUnavailableEvidenceDrift(t *testing.T) {
	findings := []finding{}
	appendServiceDiagnosticFindings(&findings, serviceReferenceResult{
		Name: "gateway",
		Diagnostics: &serviceDiagnosticsResult{
			Identity:   diagnosticComparison{Expected: services.StringPointer("gateway"), State: "unavailable", Evidence: "health document omitted daemon_id"},
			Version:    diagnosticComparison{Expected: services.StringPointer("1.2.3"), Observed: services.StringPointer("1.2.2"), State: "mismatch", Evidence: "version differed"},
			Scheduling: diagnosticScheduling{State: "not_configured", Source: "native_supervisor_scheduling", Evidence: "not configured"},
			Health:     diagnosticHealth{State: "not_configured", Evidence: "not configured"},
		},
	})
	got := make(map[string]bool, len(findings))
	for _, finding := range findings {
		got[finding.Code] = true
	}
	if !got["service_identity_unavailable"] || got["service_identity_drift"] || !got["service_version_drift"] {
		t.Fatalf("findings=%#v", findings)
	}
}

func writeServicesConfig(t *testing.T, hostID string) string {
	t.Helper()
	root := packageConfigFixture(t, hostID)
	directory := filepath.Join(root, "services")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	document := `{"schema_version":"1.0","host_id":"` + hostID + `","reviewed_at":"2026-08-24T00:00:00Z","valid_until":"2027-08-24T00:00:00Z","manager":"launchd_user","references":{"server":{"authority":{"name":"com.example.server","kind":"agent"},"expect":"running","description":"server"},"unlock":{"authority":{"name":"com.example.unlock","kind":"agent"},"expect":"loaded","description":"unlock"}},"coverage":{"min_satisfied":2}}`
	if err := os.WriteFile(filepath.Join(directory, "services.json"), []byte(document), 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}
