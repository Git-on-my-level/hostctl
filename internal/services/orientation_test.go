package services

import "testing"

func TestInspectionArgvDoesNotExecuteRecovery(t *testing.T) {
	got := InspectionArgv("launchd_user", "gui", "501", "ai.example.gateway")
	if got.State != "present" || got.RecoveryExecuted {
		t.Fatalf("inspection=%#v", got)
	}
	if len(got.InspectArgv) != 3 || got.InspectArgv[0] != "/bin/launchctl" || got.InspectArgv[2] != "gui/501/ai.example.gateway" {
		t.Fatalf("inspect=%#v", got.InspectArgv)
	}
	if len(got.RecoveryArgv) != 4 || got.RecoveryArgv[1] != "kickstart" {
		t.Fatalf("recovery=%#v", got.RecoveryArgv)
	}
	unavailable := InspectionArgv("launchd_user", "system", "501", "ai.example.gateway")
	if unavailable.State != "unavailable" || len(unavailable.InspectArgv) != 0 || unavailable.RecoveryExecuted {
		t.Fatalf("unavailable=%#v", unavailable)
	}
}

func TestSystemdInspectionRejectsLaunchdDomain(t *testing.T) {
	got := InspectionArgv("systemd_user", "gui", "", "example.service")
	if got.State != "unavailable" || got.RecoveryExecuted {
		t.Fatalf("inspection=%#v", got)
	}
}
