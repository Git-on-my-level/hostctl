package supervisor

import (
	"errors"
	"fmt"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/Git-on-my-level/hostctl/internal/config"
)

const (
	darwinSystemUnitDir = "/Library/LaunchDaemons"
	linuxSystemUnitDir  = "/etc/systemd/system"
)

// SystemOwner is a resolved non-root account. The caller looks it up; derivation
// only consumes already-resolved identity and never probes the host.
type SystemOwner struct {
	Name string
	UID  int
	GID  int
	Home string
}

// DeriveSystemStorage builds boot-persistent native units for `storage auto`.
// It interpolates only escaped or already-safe values and performs no I/O.
func DeriveSystemStorage(goos string, spec config.Supervisor, paths Paths, owner SystemOwner) ([]Artifact, error) {
	if err := validateSystemDerivation(paths, owner, true); err != nil {
		return nil, err
	}
	switch goos {
	case "darwin":
		return deriveDarwinSystemStorage(spec, paths, owner)
	case "linux":
		return deriveLinuxSystemStorage(spec, paths, owner)
	default:
		return nil, fmt.Errorf("no supported system supervisor on %s", goos)
	}
}

// DeriveSystemConfigSource builds boot-persistent native units for
// `config source update`. Config path is unused; argv stays enrolled-update only.
func DeriveSystemConfigSource(goos string, paths Paths, owner SystemOwner) ([]Artifact, error) {
	if err := validateSystemDerivation(paths, owner, false); err != nil {
		return nil, err
	}
	switch goos {
	case "darwin":
		return deriveDarwinSystemConfigSource(paths, owner)
	case "linux":
		return deriveLinuxSystemConfigSource(paths, owner)
	default:
		return nil, fmt.Errorf("no supported system supervisor on %s", goos)
	}
}

func validateSystemDerivation(paths Paths, owner SystemOwner, requireConfig bool) error {
	if owner.UID == 0 || owner.Name == "root" {
		return errors.New("system owner must not be root")
	}
	if owner.UID < 0 || owner.GID < 0 {
		return errors.New("system owner ids must be non-negative")
	}
	if !systemAccountName(owner.Name) {
		return errors.New("system owner name is not a safe account")
	}
	if err := canonicalInterpPath(owner.Home); err != nil {
		return fmt.Errorf("system owner home: %w", err)
	}
	if owner.Home == "/" {
		return errors.New("system owner home must not be filesystem root")
	}
	if paths.Home != owner.Home {
		return errors.New("system owner home does not match supervisor paths")
	}
	if paths.Binary == "" || (requireConfig && paths.Config == "") {
		return errors.New("supervisor host paths incomplete")
	}
	if err := canonicalInterpPath(paths.Binary); err != nil {
		return fmt.Errorf("supervisor binary: %w", err)
	}
	if requireConfig {
		if err := canonicalInterpPath(paths.Config); err != nil {
			return fmt.Errorf("supervisor config: %w", err)
		}
	}
	return nil
}

// systemAccountName matches config.posixAccountName: portable login shape, not
// a host lookup. Duplicated because derivation must not import config internals.
func systemAccountName(name string) bool {
	if name == "" || name == "root" {
		return false
	}
	if strings.ContainsAny(name, "/\\ \t\r\n\x00;|$`&<>(){}[]!#*?'\"") || strings.Contains(name, "..") {
		return false
	}
	if name[0] == '-' {
		return false
	}
	if len(name) > 32 {
		return false
	}
	allDigits := true
	for i, r := range name {
		switch {
		case r >= '0' && r <= '9':
		default:
			allDigits = false
		}
		if i == 0 {
			if r != '_' && (r < 'a' || r > 'z') {
				return false
			}
			continue
		}
		if r != '_' && r != '-' && (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			return false
		}
	}
	return !allDigits
}

func canonicalInterpPath(p string) error {
	if !utf8.ValidString(p) || p == "" || !path.IsAbs(p) || path.Clean(p) != p {
		return errors.New("path must be absolute and canonical")
	}
	if hasControl(p) {
		return errors.New("path contains control characters")
	}
	return nil
}

func xmlEscape(v string) (string, error) {
	if hasControl(v) {
		return "", errors.New("value contains control characters")
	}
	return xml(v), nil
}

func systemdEscape(v string) (string, error) {
	if hasControl(v) || strings.ContainsAny(v, `%$\\`) {
		return "", errors.New("path is not safe for systemd interpolation")
	}
	return systemdQuote(v), nil
}

func hasControl(v string) bool {
	for _, r := range v {
		if r < 32 || r == 127 {
			return true
		}
	}
	return false
}

func systemStorageLabel(uid int) string {
	return fmt.Sprintf("dev.hostctl.storage-auto.%d", uid)
}

func systemConfigSourceLabel(uid int) string {
	return fmt.Sprintf("%s.%d", ConfigSourceLabel, uid)
}

func systemStorageService(uid int) string {
	return fmt.Sprintf("hostctl-storage-auto-%d.service", uid)
}

func systemStorageTimer(uid int) string {
	return fmt.Sprintf("hostctl-storage-auto-%d.timer", uid)
}

func systemConfigSourceService(uid int) string {
	return fmt.Sprintf("hostctl-config-source-update-%d.service", uid)
}

func systemConfigSourceTimer(uid int) string {
	return fmt.Sprintf("hostctl-config-source-update-%d.timer", uid)
}

func deriveDarwinSystemStorage(spec config.Supervisor, paths Paths, owner SystemOwner) ([]Artifact, error) {
	label := systemStorageLabel(owner.UID)
	home, err := xmlEscape(owner.Home)
	if err != nil {
		return nil, err
	}
	argv := storageAutoArgv(spec, paths)
	var xmlArgs strings.Builder
	for _, arg := range argv {
		escaped, err := xmlEscape(arg)
		if err != nil {
			return nil, err
		}
		xmlArgs.WriteString("<string>")
		xmlArgs.WriteString(escaped)
		xmlArgs.WriteString("</string>")
	}
	user, err := xmlEscape(owner.Name)
	if err != nil {
		return nil, err
	}
	logs, err := xmlEscape(path.Join(owner.Home, "Library/Logs/hostctl"))
	if err != nil {
		return nil, err
	}
	c := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<!-- %s -->
<key>Label</key><string>%s</string>
<key>UserName</key><string>%s</string>
<key>ProgramArguments</key><array>%s</array>
<key>StartCalendarInterval</key><dict><key>Hour</key><integer>%d</integer><key>Minute</key><integer>%d</integer></dict>
<key>WorkingDirectory</key><string>%s</string>
<key>EnvironmentVariables</key><dict><key>PATH</key><string>/usr/bin:/bin:/usr/sbin:/sbin</string><key>HOME</key><string>%s</string></dict>
<key>ProcessType</key><string>Background</string>
<key>LowPriorityIO</key><true/>
<key>StandardOutPath</key><string>%s/storage-auto.log</string><key>StandardErrorPath</key><string>%s/storage-auto.err.log</string>
</dict></plist>
`, Marker, label, user, xmlArgs.String(), spec.Schedule.Hour, spec.Schedule.Minute, home, home, logs, logs)
	if spec.ResourcePriority != nil && *spec.ResourcePriority == "normal" {
		c = strings.Replace(c, "<key>ProcessType</key><string>Background</string>\n<key>LowPriorityIO</key><true/>", "<key>ProcessType</key><string>Standard</string>\n<key>LowPriorityIO</key><false/>", 1)
	}
	if spec.Schedule.IntervalMinutes != nil {
		c = strings.Replace(c, "<key>WorkingDirectory</key>", fmt.Sprintf("<key>StartInterval</key><integer>%d</integer>\n<key>WorkingDirectory</key>", *spec.Schedule.IntervalMinutes*60), 1)
	}
	return []Artifact{{label, path.Join(darwinSystemUnitDir, label+".plist"), c}}, nil
}

func deriveDarwinSystemConfigSource(paths Paths, owner SystemOwner) ([]Artifact, error) {
	label := systemConfigSourceLabel(owner.UID)
	home, err := xmlEscape(owner.Home)
	if err != nil {
		return nil, err
	}
	user, err := xmlEscape(owner.Name)
	if err != nil {
		return nil, err
	}
	logs, err := xmlEscape(path.Join(owner.Home, "Library/Logs/hostctl"))
	if err != nil {
		return nil, err
	}
	c := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<!-- %s -->
<key>Label</key><string>%s</string>
<key>UserName</key><string>%s</string>
<key>ProgramArguments</key><array>%s</array>
<key>StartInterval</key><integer>%d</integer>
<key>StartCalendarInterval</key><dict><key>Hour</key><integer>%d</integer><key>Minute</key><integer>%d</integer></dict>
<key>ExitTimeOut</key><integer>%d</integer>
<key>WorkingDirectory</key><string>%s</string>
<key>EnvironmentVariables</key><dict><key>PATH</key><string>/usr/bin:/bin:/usr/sbin:/sbin</string><key>HOME</key><string>%s</string></dict>
<key>ProcessType</key><string>Background</string>
<key>LowPriorityIO</key><true/>
<key>StandardOutPath</key><string>%s/config-source-update.log</string><key>StandardErrorPath</key><string>%s/config-source-update.err.log</string>
</dict></plist>
`, Marker, label, user, configSourceXMLArgs(paths.Binary), ConfigSourceIntervalMinutes*60, ConfigSourceHour, ConfigSourceMinute, ConfigSourceTimeoutSeconds, home, home, logs, logs)
	return []Artifact{{label, path.Join(darwinSystemUnitDir, label+".plist"), c}}, nil
}

func deriveLinuxSystemStorage(spec config.Supervisor, paths Paths, owner SystemOwner) ([]Artifact, error) {
	home, binary, configPath, user, group, logDir, err := linuxSystemFields(paths, owner)
	if err != nil {
		return nil, err
	}
	stdout, err := systemdPathAssignment(path.Join(logDir, "storage-auto.log"))
	if err != nil {
		return nil, fmt.Errorf("standard output: %w", err)
	}
	stderr, err := systemdPathAssignment(path.Join(logDir, "storage-auto.err.log"))
	if err != nil {
		return nil, fmt.Errorf("standard error: %w", err)
	}
	var execParts []string
	for _, arg := range spec.WrapperArgv {
		escaped, err := systemdEscape(arg)
		if err != nil {
			return nil, fmt.Errorf("wrapper argv: %w", err)
		}
		execParts = append(execParts, escaped)
	}
	execParts = append(execParts, binary, "--config", configPath, "storage", "auto")
	serviceName := systemStorageService(owner.UID)
	timerName := systemStorageTimer(owner.UID)
	service := fmt.Sprintf("# %s\n[Unit]\nDescription=hostctl storage scheduled one-shot\n[Service]\nType=oneshot\nUser=%s\nGroup=%s\nEnvironment=%s\nWorkingDirectory=%s\nExecStart=%s\nNice=10\nIOSchedulingClass=idle\nStandardOutput=append:%s\nStandardError=append:%s\n", Marker, user, group, systemdQuote("HOME="+owner.Home), home, strings.Join(execParts, " "), stdout, stderr)
	if spec.ResourcePriority != nil && *spec.ResourcePriority == "normal" {
		service = strings.Replace(service, "Nice=10\nIOSchedulingClass=idle\n", "Nice=0\nIOSchedulingClass=best-effort\nIOSchedulingPriority=4\n", 1)
	}
	timer := fmt.Sprintf("# %s\n[Unit]\nDescription=hostctl storage schedule\n[Timer]\nOnCalendar=*-*-* %02d:%02d:00\nPersistent=true\nUnit=%s\n[Install]\nWantedBy=timers.target\n", Marker, spec.Schedule.Hour, spec.Schedule.Minute, serviceName)
	if spec.Schedule.IntervalMinutes != nil {
		timer = strings.Replace(timer, "Persistent=true", fmt.Sprintf("OnUnitActiveSec=%ds\nPersistent=true", *spec.Schedule.IntervalMinutes*60), 1)
	}
	return []Artifact{
		{serviceName, path.Join(linuxSystemUnitDir, serviceName), service},
		{timerName, path.Join(linuxSystemUnitDir, timerName), timer},
	}, nil
}

func deriveLinuxSystemConfigSource(paths Paths, owner SystemOwner) ([]Artifact, error) {
	home, binary, _, user, group, logDir, err := linuxSystemFields(paths, owner)
	if err != nil {
		return nil, err
	}
	stdout, err := systemdPathAssignment(path.Join(logDir, "config-source-update.log"))
	if err != nil {
		return nil, fmt.Errorf("standard output: %w", err)
	}
	stderr, err := systemdPathAssignment(path.Join(logDir, "config-source-update.err.log"))
	if err != nil {
		return nil, fmt.Errorf("standard error: %w", err)
	}
	serviceName := systemConfigSourceService(owner.UID)
	timerName := systemConfigSourceTimer(owner.UID)
	execStart := binary
	for _, token := range ConfigSourceArgv() {
		execStart += " " + token
	}
	service := fmt.Sprintf("# %s\n[Unit]\nDescription=hostctl config source scheduled one-shot\n[Service]\nType=oneshot\nTimeoutStartSec=%d\nUser=%s\nGroup=%s\nEnvironment=%s\nWorkingDirectory=%s\nExecStart=%s\nNice=10\nIOSchedulingClass=idle\nStandardOutput=append:%s\nStandardError=append:%s\n", Marker, ConfigSourceTimeoutSeconds, user, group, systemdQuote("HOME="+owner.Home), home, execStart, stdout, stderr)
	timer := fmt.Sprintf("# %s\n[Unit]\nDescription=hostctl config source schedule\n[Timer]\nOnCalendar=*-*-* %02d:%02d:00\nOnUnitActiveSec=%ds\nPersistent=true\nUnit=%s\n[Install]\nWantedBy=timers.target\n", Marker, ConfigSourceHour, ConfigSourceMinute, ConfigSourceIntervalMinutes*60, serviceName)
	return []Artifact{
		{serviceName, path.Join(linuxSystemUnitDir, serviceName), service},
		{timerName, path.Join(linuxSystemUnitDir, timerName), timer},
	}, nil
}

func linuxSystemFields(paths Paths, owner SystemOwner) (home, binary, configPath, user, group, logDir string, err error) {
	home, err = systemdPathAssignment(owner.Home)
	if err != nil {
		return "", "", "", "", "", "", err
	}
	binary, err = systemdEscape(paths.Binary)
	if err != nil {
		return "", "", "", "", "", "", err
	}
	if paths.Config != "" {
		configPath, err = systemdEscape(paths.Config)
		if err != nil {
			return "", "", "", "", "", "", err
		}
	}
	logDir = path.Join(owner.Home, ".local/state/hostctl")
	user = owner.Name
	group = fmt.Sprintf("%d", owner.GID)
	return home, binary, configPath, user, group, logDir, nil
}
