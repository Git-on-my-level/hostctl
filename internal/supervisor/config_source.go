package supervisor

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/Git-on-my-level/hostctl/internal/config"
)

// Binary-contract cadence for the config-source one-shot. This is behaviour,
// not a second desired-state store: remote and ref stay in enrolled source
// state, and hosts that do not install this unit never fetch.
//
// ConfigSourceTimeoutSeconds leaves 360s for a 120s outer deadline, a 120s
// activation bound and a 60s finish-record bound, so a slow checkout under
// idle I/O finishes instead of being killed mid-write.
const (
	ConfigSourceLabel           = "dev.hostctl.config-source-update"
	ConfigSourceService         = "hostctl-config-source-update.service"
	ConfigSourceTimer           = "hostctl-config-source-update.timer"
	ConfigSourceTimeoutSeconds  = 360
	ConfigSourceHour            = 3
	ConfigSourceMinute          = 30
	ConfigSourceIntervalMinutes = 60
)

// ConfigSourceArgv is the exact program arguments after the binary. The unit
// must invoke existing Update, never init, storage auto, or a remote/ref flag.
func ConfigSourceArgv() []string {
	return []string{"config", "source", "update"}
}

// DeriveConfigSource builds the native unit that invokes `config source update`.
// It does not use the storage-auto prescription or previous-authority identity.
func DeriveConfigSource(adapter Adapter, p Paths) ([]Artifact, error) {
	if p.Home == "" || p.Binary == "" {
		return nil, errors.New("supervisor host paths incomplete")
	}
	switch adapter.ID() {
	case "supervisor/launchd-user":
		return deriveLaunchdConfigSource(p)
	case "supervisor/systemd-user":
		return deriveSystemdConfigSource(p)
	case "supervisor/launchd-system", "supervisor/systemd-system":
		if system, ok := adapter.(interface {
			DeriveConfigSource(Paths) ([]Artifact, error)
		}); ok {
			return system.DeriveConfigSource(p)
		}
		return nil, fmt.Errorf("system adapter %s cannot derive a config-source unit", adapter.ID())
	default:
		return nil, fmt.Errorf("no supported user supervisor for adapter %s", adapter.ID())
	}
}

func deriveLaunchdConfigSource(p Paths) ([]Artifact, error) {
	path := filepath.Join(p.Home, "Library/LaunchAgents/"+ConfigSourceLabel+".plist")
	logs := filepath.Join(p.Home, "Library/Logs/hostctl")
	args := configSourceXMLArgs(p.Binary)
	c := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<!-- %s -->
<key>Label</key><string>%s</string>
<key>ProgramArguments</key><array>%s</array>
<key>StartInterval</key><integer>%d</integer>
<key>StartCalendarInterval</key><dict><key>Hour</key><integer>%d</integer><key>Minute</key><integer>%d</integer></dict>
<key>ExitTimeOut</key><integer>%d</integer>
<key>WorkingDirectory</key><string>%s</string>
<key>EnvironmentVariables</key><dict><key>PATH</key><string>/usr/bin:/bin:/usr/sbin:/sbin</string></dict>
<key>ProcessType</key><string>Background</string>
<key>LowPriorityIO</key><true/>
<key>StandardOutPath</key><string>%s/config-source-update.log</string><key>StandardErrorPath</key><string>%s/config-source-update.err.log</string>
</dict></plist>
`, Marker, ConfigSourceLabel, args, ConfigSourceIntervalMinutes*60, ConfigSourceHour, ConfigSourceMinute, ConfigSourceTimeoutSeconds, xml(p.Home), xml(logs), xml(logs))
	return []Artifact{{ConfigSourceLabel, path, c}}, nil
}

func configSourceXMLArgs(binary string) string {
	parts := []string{xml(binary)}
	for _, token := range ConfigSourceArgv() {
		parts = append(parts, xml(token))
	}
	var b strings.Builder
	for _, part := range parts {
		b.WriteString("<string>")
		b.WriteString(part)
		b.WriteString("</string>")
	}
	return b.String()
}

func deriveSystemdConfigSource(p Paths) ([]Artifact, error) {
	dir := filepath.Join(p.Home, ".config/systemd/user")
	logs := filepath.Join(p.Home, ".local/state/hostctl")
	home, err := systemdPathAssignment(p.Home)
	if err != nil {
		return nil, fmt.Errorf("working directory: %w", err)
	}
	stdout, err := systemdPathAssignment(filepath.Join(logs, "config-source-update.log"))
	if err != nil {
		return nil, fmt.Errorf("standard output: %w", err)
	}
	stderr, err := systemdPathAssignment(filepath.Join(logs, "config-source-update.err.log"))
	if err != nil {
		return nil, fmt.Errorf("standard error: %w", err)
	}
	execStart := systemdQuote(p.Binary)
	for _, token := range ConfigSourceArgv() {
		execStart += " " + token
	}
	service := fmt.Sprintf("# %s\n[Unit]\nDescription=hostctl config source scheduled one-shot\n[Service]\nType=oneshot\nTimeoutStartSec=%d\nWorkingDirectory=%s\nExecStart=%s\nNice=10\nIOSchedulingClass=idle\nStandardOutput=append:%s\nStandardError=append:%s\n", Marker, ConfigSourceTimeoutSeconds, home, execStart, stdout, stderr)
	timer := fmt.Sprintf("# %s\n[Unit]\nDescription=hostctl config source schedule\n[Timer]\nOnCalendar=*-*-* %02d:%02d:00\nOnUnitActiveSec=%ds\nPersistent=true\nUnit=%s\n[Install]\nWantedBy=timers.target\n", Marker, ConfigSourceHour, ConfigSourceMinute, ConfigSourceIntervalMinutes*60, ConfigSourceService)
	return []Artifact{
		{ConfigSourceService, filepath.Join(dir, ConfigSourceService), service},
		{ConfigSourceTimer, filepath.Join(dir, ConfigSourceTimer), timer},
	}, nil
}

// BuildConfigSourcePlan freezes a derived config-source unit operation.
// Cutover and reverse are refused: there is no previous fetch authority to park.
func BuildConfigSourcePlan(operation string, adapter Adapter, paths Paths) (Plan, error) {
	switch operation {
	case "install", "enable", "disable", "remove":
	default:
		return Plan{}, fmt.Errorf("unknown operation %q", operation)
	}
	a, err := DeriveConfigSource(adapter, paths)
	if err != nil {
		return Plan{}, err
	}
	p := Plan{SchemaVersion: "1.0", Operation: operation, Adapter: adapter.ID(), Artifacts: a, Incumbent: config.PreviousAuthority{}}
	p.Digest = planDigest(p)
	return p, nil
}

func launchdLabel(a []Artifact) string {
	if len(a) > 0 && a[0].Name != "" {
		return a[0].Name
	}
	return "dev.hostctl.storage-auto"
}

func systemdTimerName(a []Artifact) string {
	for _, artifact := range a {
		if strings.HasSuffix(artifact.Name, ".timer") {
			return artifact.Name
		}
	}
	return "hostctl-storage-auto.timer"
}

func systemdServiceName(a []Artifact) string {
	for _, artifact := range a {
		if strings.HasSuffix(artifact.Name, ".service") {
			return artifact.Name
		}
	}
	return "hostctl-storage-auto.service"
}

func previousAuthorityRequired(s config.Supervisor) bool {
	return strings.TrimSpace(s.PreviousAuthority.Unit) != ""
}
