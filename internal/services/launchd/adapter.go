package launchd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"hostctl/internal/boundedexec"
	"hostctl/internal/contract"
	"hostctl/internal/services"
)

type Result struct {
	Output   []byte
	ExitCode int
	Err      error
}
type Runner interface {
	Run(context.Context, string, []string) Result
}

type Adapter struct {
	Runner  Runner
	Now     func() time.Time
	Timeout time.Duration
	UID     string
}

func New() *Adapter              { return &Adapter{} }
func (*Adapter) ID() string      { return "services/launchd-user" }
func (*Adapter) Manager() string { return "launchd_user" }

func (a *Adapter) Capabilities(now time.Time) contract.CapabilitySet {
	uid, uidErr := a.uid()
	available := uidErr == nil && probeDomain("user/"+uid, a.timeout())
	systemAvailable := probeDomain("system", a.timeout())
	status, state, proof := "supported", "complete", "launchctl-user-domain:"+uid
	if !available {
		status, state, proof = "unavailable", "failed", "launchctl-user-domain-unavailable"
	}
	capability := func(constraints map[string]contract.Constraint) contract.Capability {
		return contract.Capability{Status: status, Executable: available, Constraints: constraints, ProbedAt: now.UTC().Format(time.RFC3339), ValidUntil: now.Add(30 * time.Second).UTC().Format(time.RFC3339), ProbeState: state}
	}
	bounded := func(constraints map[string]contract.Constraint) map[string]contract.Constraint {
		return services.WithBoundedness(constraints, a.timeout(), "launchd-boundedexec@1")
	}
	systemStatus, systemState, systemProof := "supported", "complete", "launchctl-system-domain-unprivileged-read"
	if !systemAvailable {
		systemStatus, systemState, systemProof = "unavailable", "failed", "launchctl-system-domain-unavailable"
	}
	systemCapability := contract.Capability{Status: systemStatus, Executable: systemAvailable, ProbedAt: now.UTC().Format(time.RFC3339), ValidUntil: now.Add(30 * time.Second).UTC().Format(time.RFC3339), ProbeState: systemState,
		Constraints: services.WithSupervisorStateBoundary(bounded(map[string]contract.Constraint{
			"authority":         services.Probe("launchd_system", systemProof),
			"privilege":         services.Implementation("unprivileged_read_only", "launchctl-print-system-unprivileged@1"),
			"attribute_source":  services.Implementation("launchctl_print_system_exact_label", "launchctl-print-exact-unit@1"),
			"unit_type_check":   services.Implementation("launchdaemon_in_system_domain", "launchctl-system-type-check@1"),
			"absence_semantics": services.Implementation("launchctl_esrch", "launchctl-esrch-absent@1"),
			// Loaded state, pid and last exit come from the root supervisor. They
			// do not prove that the plist or the program it runs are the reviewed
			// bytes; managed-files root-owned copy targets carry that assurance.
			"program_integrity_verified": services.Implementation(false, "service-state-boundary@1"),
			"lifecycle_mutation":         services.Implementation("never", "launchctl-print-read-only@1"),
			"recovery_privilege":         services.Implementation("root_via_sudo_not_executed", "service-recovery-argv@1"),
			"prompt_risk":                services.Implementation(false, "launchctl-print-noninteractive@1"),
			"network_access":             services.Implementation(false, "launchctl-local-read@1"),
			"mutation":                   services.Implementation(false, "launchctl-print-read-only@1"),
		}))}
	return contract.CapabilitySet{
		"service_list": capability(bounded(map[string]contract.Constraint{
			"authority":         services.Probe("launchd_user", proof),
			"enumeration_scope": services.Implementation("prescription_exact_units", "launchctl-print-exact-unit@1"),
			"network_access":    services.Implementation(false, "launchctl-local-read@1"),
			"mutation":          services.Implementation(false, "launchctl-print-read-only@1"),
		})),
		"service_state": capability(services.WithSupervisorStateBoundary(bounded(map[string]contract.Constraint{
			"attribute_source":   services.Implementation("launchctl_print", "launchctl-print-exact-unit@1"),
			"activity_semantics": services.Implementation("launchd_state", "launchctl-state-parser@1"),
			"absence_semantics":  services.Implementation("launchctl_esrch", "launchctl-esrch-absent@1"),
			"prompt_risk":        services.Implementation(false, "launchctl-print-noninteractive@1"),
			"network_access":     services.Implementation(false, "launchctl-local-read@1"),
			"mutation":           services.Implementation(false, "launchctl-print-read-only@1"),
		}))),
		"system_service_state":  systemCapability,
		"application_readiness": services.ApplicationReadinessCapability(now),
		"service_diagnostics": capability(bounded(map[string]contract.Constraint{
			"identity_source":   services.Implementation("per_host_local_health_document", "service-health-contract@1"),
			"version_source":    services.Implementation("per_host_local_health_document", "service-health-contract@1"),
			"scheduling_source": services.Implementation("launchd_plist_plus_loaded_spawn_type", "launchd-scheduling-contract@1"),
			"health_scope":      services.Implementation("literal_loopback_http_status_and_top_level_fields", "service-health-contract@1"),
			"network_access":    services.Implementation("literal_loopback_only", "service-health-loopback@1"),
			"mutation":          services.Implementation(false, "service-diagnostics-read-only@1"),
		})),
	}
}

func probeDomain(domain string, timeout time.Duration) bool {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	_, err := boundedexec.Run(ctx, "", nil, timeout, "/bin/launchctl", "print", domain)
	return err == nil
}

// serviceTarget is the exact launchctl service target for one prescribed
// reference. The system domain has no per-user component.
func serviceTarget(domain, uid, name string) (string, bool) {
	switch domain {
	case "gui", "user":
		return domain + "/" + uid + "/" + name, true
	case "system":
		return "system/" + name, true
	default:
		return "", false
	}
}

func (a *Adapter) Observe(targets []services.Target) (services.Snapshot, error) {
	return a.ObserveContext(context.Background(), targets)
}

func (a *Adapter) ObserveContext(parent context.Context, targets []services.Target) (services.Snapshot, error) {
	uid, err := a.uid()
	if err != nil {
		return services.Snapshot{}, services.ErrAuthorityUnavailable
	}
	if parent == nil {
		parent = context.Background()
	}
	classCtx, classCancel := context.WithTimeout(parent, 2*time.Minute)
	defer classCancel()
	out := make(map[string]services.Observation, len(targets))
	for _, target := range targets {
		serviceTarget, ok := serviceTarget(target.Domain, uid, target.Name)
		if !ok {
			return services.Snapshot{}, fmt.Errorf("launchd unit %s selected an invalid domain: %w", target.Name, services.ErrObservationIncomplete)
		}
		name := target.Name
		ctx, cancel := context.WithTimeout(classCtx, a.timeout())
		result := a.runner().Run(ctx, "/bin/launchctl", []string{"print", serviceTarget})
		ctxErr := ctx.Err()
		cancel()
		if result.Err != nil && result.ExitCode == 113 {
			out[target.Key()] = services.Observation{Name: name, State: "absent", Activity: "not_loaded"}
			continue
		}
		if ctxErr != nil {
			return services.Snapshot{}, fmt.Errorf("launchd unit %s: %w: %w", name, services.ErrObservationIncomplete, ctxErr)
		}
		if result.Err != nil || len(result.Output) > services.MaxOutputBytes {
			return services.Snapshot{}, fmt.Errorf("launchd unit %s: %w", name, services.ErrObservationIncomplete)
		}
		observation, err := parse(name, result.Output)
		if err != nil {
			return services.Snapshot{}, err
		}
		if target.Domain == "system" {
			if err := requireSystemDaemon(name, result.Output); err != nil {
				return services.Snapshot{}, err
			}
		}
		if target.Diagnostics != nil {
			observation.Diagnostics = &services.DiagnosticObservation{}
			if target.Diagnostics.HealthURL != "" {
				observation.Diagnostics.Health = services.ProbeHealth(classCtx, *target.Diagnostics, observation.Activity == "running")
				if observation.Diagnostics.Health != nil {
					observation.Diagnostics.Identity = observation.Diagnostics.Health.Identity
					observation.Diagnostics.Version = observation.Diagnostics.Health.Version
				}
			}
			if target.Diagnostics.ExpectedProcessType != "" {
				observation.ProcessType = processType(observation.PlistPath, target.Domain)
				if observation.ProcessType != "" {
					observation.Diagnostics.ProcessType = services.StringPointer(observation.ProcessType)
					observation.Diagnostics.ProcessProof = "launchd ProcessType read from the exact native plist path"
				} else {
					observation.Diagnostics.ProcessProof = "launchd ProcessType was unavailable from the exact native plist path"
				}
			}
		}
		out[target.Key()] = observation
	}
	return services.Snapshot{ObservedAt: a.now().UTC(), Services: out}, nil
}

var statePattern = regexp.MustCompile(`(?m)^\s*state = ([^\r\n]+)\s*$`)
var exitPattern = regexp.MustCompile(`(?m)^\s*last exit code = (-?[0-9]+)\s*$`)
var pathPattern = regexp.MustCompile(`(?m)^\s*path = ([^\r\n]+)\s*$`)
var spawnTypePattern = regexp.MustCompile(`(?m)^\s*spawn type = ([^\r\n]+)\s*$`)
var processTypePattern = regexp.MustCompile(`(?s)<key>\s*ProcessType\s*</key>\s*<string>\s*([^<\r\n]{1,64})\s*</string>`)
var pidPattern = regexp.MustCompile(`(?m)^[ \t]*pid = ([0-9]+)\s*$`)
var typePattern = regexp.MustCompile(`(?m)^\s*type = ([^\r\n]+)\s*$`)
var domainPattern = regexp.MustCompile(`(?m)^\s*domain = ([^\r\n]+)\s*$`)

// requireSystemDaemon binds a system-domain observation to the namespace the
// prescription named. launchctl reports both the job type and its domain; an
// answer that omits either, or names another, is not the prescribed daemon.
func requireSystemDaemon(name string, output []byte) error {
	typeMatch := typePattern.FindSubmatch(output)
	domainMatch := domainPattern.FindSubmatch(output)
	if len(typeMatch) != 2 || strings.TrimSpace(string(typeMatch[1])) != "LaunchDaemon" || len(domainMatch) != 2 || strings.TrimSpace(string(domainMatch[1])) != "system" {
		return fmt.Errorf("launchd unit %s was not reported as a system-domain LaunchDaemon: %w", name, services.ErrObservationIncomplete)
	}
	return nil
}

func parse(name string, output []byte) (services.Observation, error) {
	if len(output) == 0 || bytes.IndexByte(output, 0) >= 0 {
		return services.Observation{}, services.ErrObservationIncomplete
	}
	match := statePattern.FindSubmatch(output)
	if len(match) != 2 {
		return services.Observation{}, fmt.Errorf("launchd unit %s omitted state: %w", name, services.ErrObservationIncomplete)
	}
	activity := strings.TrimSpace(string(match[1]))
	if activity == "not running" {
		activity = "waiting"
	}
	if activity != "running" && activity != "waiting" {
		return services.Observation{}, fmt.Errorf("launchd unit %s reported unknown state: %w", name, services.ErrObservationIncomplete)
	}
	observation := services.Observation{Name: name, State: "loaded", Activity: activity}
	if match := pathPattern.FindSubmatch(output); len(match) == 2 {
		observation.PlistPath = strings.TrimSpace(string(match[1]))
	}
	if match := spawnTypePattern.FindSubmatch(output); len(match) == 2 {
		observation.SpawnType = strings.TrimSpace(string(match[1]))
	}
	if match := pidPattern.FindSubmatch(output); len(match) == 2 {
		value, err := strconv.Atoi(string(match[1]))
		if err != nil || value < 1 {
			return services.Observation{}, services.ErrObservationIncomplete
		}
		observation.SupervisorPID = &value
	}
	if match := exitPattern.FindSubmatch(output); len(match) == 2 {
		value, err := strconv.Atoi(string(match[1]))
		if err != nil {
			return services.Observation{}, services.ErrObservationIncomplete
		}
		observation.LastExitCode = &value
		if observation.Activity == "waiting" && value != 0 {
			observation.Activity = "failed"
		}
	}
	return observation, nil
}

func processType(path, domain string) string {
	if path == "" {
		return ""
	}
	root := "/Library/LaunchDaemons"
	if domain != "system" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		root = filepath.Join(home, "Library", "LaunchAgents")
	}
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return ""
	}
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, services.MaxOutputBytes+1))
	if err != nil || len(data) == 0 || len(data) > services.MaxOutputBytes || bytes.IndexByte(data, 0) >= 0 {
		return ""
	}
	match := processTypePattern.FindSubmatch(data)
	if len(match) != 2 {
		return ""
	}
	return strings.TrimSpace(string(match[1]))
}

func (a *Adapter) uid() (string, error) {
	if a.UID != "" {
		return a.UID, nil
	}
	current, err := user.Current()
	if err != nil || current.Uid == "" {
		return "", errors.New("uid unavailable")
	}
	return current.Uid, nil
}
func (a *Adapter) timeout() time.Duration {
	if a.Timeout > 0 {
		return a.Timeout
	}
	return 5 * time.Second
}
func (a *Adapter) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}
func (a *Adapter) runner() Runner {
	if a.Runner != nil {
		return a.Runner
	}
	return systemRunner{}
}

type systemRunner struct{}

func (systemRunner) Run(ctx context.Context, path string, args []string) Result {
	stdout, stderr, err := boundedexec.RunSeparate(ctx, "", nil, 0, services.MaxOutputBytes, path, args...)
	output := append(stdout, stderr...)
	exitCode := 0
	if err != nil {
		exitCode = -1
		var exitErr interface{ ExitCode() int }
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
		}
	}
	return Result{Output: output, ExitCode: exitCode, Err: err}
}
