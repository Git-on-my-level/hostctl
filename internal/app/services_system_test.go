package app

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/services"
)

func writeSystemDaemonServicesConfig(t *testing.T, hostID string) string {
	t.Helper()
	root := packageConfigFixture(t, hostID)
	directory := filepath.Join(root, "services")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	document := `{"schema_version":"1.0","host_id":"` + hostID + `","reviewed_at":"2026-08-24T00:00:00Z","valid_until":"2027-08-24T00:00:00Z","manager":"launchd_user","references":{"guard_root":{"authority":{"name":"com.example.guard-root","kind":"daemon","domain":"system"},"expect":"running","description":"root watchdog"}},"coverage":{"min_satisfied":1}}`
	if err := os.WriteFile(filepath.Join(directory, "services.json"), []byte(document), 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestServicesDoctorReportsSystemDaemonLikeAgents(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	hostID := "darwin:LIVE"
	key := (services.Target{Name: "com.example.guard-root", Domain: "system"}).Key()
	pid := 94549
	for _, test := range []struct {
		name        string
		observation services.Observation
		exit        int
		satisfied   bool
		finding     string
	}{
		{name: "absent", observation: services.Observation{Name: "com.example.guard-root", State: "absent", Activity: "not_loaded"}, exit: contract.ExitRefusal, finding: "service_absent"},
		{name: "loaded-not-running", observation: services.Observation{Name: "com.example.guard-root", State: "loaded", Activity: "waiting"}, exit: contract.ExitRefusal, finding: "service_expectation_unmet"},
		{name: "running", observation: services.Observation{Name: "com.example.guard-root", State: "loaded", Activity: "running", SupervisorPID: &pid}, exit: contract.ExitOK, satisfied: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := writeSystemDaemonServicesConfig(t, hostID)
			source := config.Resolve(root, &hostID, now)
			adapter := &fakeServicesAdapter{snapshot: services.Snapshot{ObservedAt: now, Services: map[string]services.Observation{key: test.observation}}}
			a := &App{Now: func() time.Time { return now }, Services: adapter}
			envelope := contract.NewEnvelope("services.doctor", now, contract.Host{ID: &hostID, Basis: "probe"}, source.Identity)
			envelope, exit := a.runServices(Request{Command: "services.doctor", ConfigPath: root}, source, envelope)
			if exit != test.exit {
				t.Fatalf("exit=%d envelope=%+v", exit, envelope)
			}
			result := envelope.Result.(map[string]any)
			reference := result["references"].([]serviceReferenceResult)[0]
			if reference.AuthorityKind != "daemon" || reference.AuthorityDomain == nil || *reference.AuthorityDomain != "system" || reference.Satisfied != test.satisfied {
				t.Fatalf("reference=%+v", reference)
			}
			inspection := reference.Orientation.NativeInspection
			if inspection.RecoveryPrivilege != "root" || inspection.RecoveryExecuted || len(inspection.RecoveryArgv) == 0 || inspection.RecoveryArgv[0] != "/usr/bin/sudo" || inspection.InspectArgv[2] != "system/com.example.guard-root" {
				t.Fatalf("inspection=%+v", inspection)
			}
			findings := result["findings"].([]finding)
			if test.finding == "" {
				if len(findings) != 0 {
					t.Fatalf("findings=%+v", findings)
				}
				return
			}
			found := false
			for _, item := range findings {
				found = found || item.Code == test.finding
			}
			if !found {
				t.Fatalf("findings=%+v want %s", findings, test.finding)
			}
		})
	}
}
