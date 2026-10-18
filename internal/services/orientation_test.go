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
	unavailable := InspectionArgv("launchd_user", "login", "501", "ai.example.gateway")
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

func TestSystemDaemonInspectionNamesSudoForRecovery(t *testing.T) {
	got := InspectionArgv("launchd_user", "system", "501", "com.example.root-guard")
	if got.State != "present" || got.RecoveryExecuted || got.RecoveryPrivilege != "root" {
		t.Fatalf("inspection=%#v", got)
	}
	if len(got.InspectArgv) != 3 || got.InspectArgv[0] != "/bin/launchctl" || got.InspectArgv[2] != "system/com.example.root-guard" {
		t.Fatalf("inspect=%#v", got.InspectArgv)
	}
	want := []string{"/usr/bin/sudo", "/bin/launchctl", "kickstart", "-k", "system/com.example.root-guard"}
	if len(got.RecoveryArgv) != len(want) {
		t.Fatalf("recovery=%#v", got.RecoveryArgv)
	}
	for i := range want {
		if got.RecoveryArgv[i] != want[i] {
			t.Fatalf("recovery=%#v", got.RecoveryArgv)
		}
	}
	if user := InspectionArgv("launchd_user", "gui", "501", "com.example.agent"); user.RecoveryPrivilege != "user" || user.RecoveryArgv[0] != "/bin/launchctl" {
		t.Fatalf("gui inspection=%#v", user)
	}
}
