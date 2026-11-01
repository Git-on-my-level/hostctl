package services

import "os"

// NativeInspection is the exact supervisor command an operator can run. Hostctl
// reports it and does not execute the recovery command. RecoveryPrivilege is
// "user" when the caller's own supervisor namespace can perform recovery and
// "root" when only the privileged supervisor can, in which case the argv names
// sudo rather than pretending the unprivileged caller could act.
type NativeInspection struct {
	State             string
	InspectArgv       []string
	RecoveryArgv      []string
	RecoveryExecuted  bool
	RecoveryPrivilege string
	Evidence          string
}

// InspectionArgv derives inspect and recovery argv from the typed manager,
// domain, and unit. RecoveryExecuted is always false.
func InspectionArgv(manager, domain, uid, unit string) NativeInspection {
	switch manager {
	case "launchd_user":
		if domain == "system" && unit != "" {
			target := "system/" + unit
			return NativeInspection{
				State:             "present",
				InspectArgv:       []string{"/bin/launchctl", "print", target},
				RecoveryArgv:      []string{"/usr/bin/sudo", "/bin/launchctl", "kickstart", "-k", target},
				RecoveryExecuted:  false,
				RecoveryPrivilege: "root",
				Evidence:          "native launchd inspection argv runs unprivileged; recovery of a system-domain daemon requires root, was derived from the prescribed unit, and was not executed",
			}
		}
		if (domain != "gui" && domain != "user") || !numeric(uid) || unit == "" {
			return NativeInspection{State: "unavailable", InspectArgv: []string{}, RecoveryArgv: []string{}, RecoveryPrivilege: "not_applicable", Evidence: "launchd inspection needs an exact gui or user domain and a numeric user id"}
		}
		target := domain + "/" + uid + "/" + unit
		return NativeInspection{
			State:             "present",
			InspectArgv:       []string{"/bin/launchctl", "print", target},
			RecoveryArgv:      []string{"/bin/launchctl", "kickstart", "-k", target},
			RecoveryExecuted:  false,
			RecoveryPrivilege: "user",
			Evidence:          "native launchd inspection and recovery argv were derived from the prescribed domain and unit and were not executed",
		}
	case "systemd_user":
		if domain != "" || unit == "" {
			return NativeInspection{State: "unavailable", InspectArgv: []string{}, RecoveryArgv: []string{}, RecoveryPrivilege: "not_applicable", Evidence: "systemd-user inspection does not take a launchd domain"}
		}
		path := systemctlPath()
		if path == "" {
			return NativeInspection{State: "unavailable", InspectArgv: []string{}, RecoveryArgv: []string{}, RecoveryPrivilege: "not_applicable", Evidence: "systemctl is unavailable"}
		}
		return NativeInspection{
			State:             "present",
			InspectArgv:       []string{path, "--user", "show", unit, "--property=LoadState,ActiveState,MainPID", "--no-pager"},
			RecoveryArgv:      []string{path, "--user", "restart", unit},
			RecoveryExecuted:  false,
			RecoveryPrivilege: "user",
			Evidence:          "native systemd inspection and recovery argv were derived from the prescribed unit and were not executed",
		}
	default:
		return NativeInspection{State: "unavailable", InspectArgv: []string{}, RecoveryArgv: []string{}, RecoveryPrivilege: "not_applicable", Evidence: "service manager inspection argv is unavailable"}
	}
}

func systemctlPath() string {
	for _, path := range []string{"/usr/bin/systemctl", "/bin/systemctl"} {
		info, err := os.Stat(path)
		if err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			return path
		}
	}
	return ""
}

func numeric(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
