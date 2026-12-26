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
	"syscall"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/boundedexec"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/services"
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
		if ctxErr != nil {
			return services.Snapshot{}, fmt.Errorf("launchd unit %s: %w: %w", name, services.ErrObservationIncomplete, ctxErr)
		}
		if result.Err != nil && result.ExitCode == 113 {
			out[target.Key()] = services.Observation{Name: name, State: "absent", Activity: "not_loaded"}
			continue
		}
		if result.Err != nil || len(result.Output) > services.MaxOutputBytes {
			return services.Snapshot{}, fmt.Errorf("launchd unit %s: %w", name, services.ErrObservationIncomplete)
		}
		observation, fields, err := parse(serviceTarget, name, result.Output)
		if err != nil {
			return services.Snapshot{}, err
		}
		if target.Domain == "system" {
			if err := requireSystemDaemon(serviceTarget, fields); err != nil {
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

var processTypePattern = regexp.MustCompile(`(?s)<key>\s*ProcessType\s*</key>\s*<string>\s*([^<\r\n]{1,64})\s*</string>`)

// jobFields holds the scalar fields of the top-level job block only. Nested
// blocks (arguments, environment, coalitions, event triggers, endpoints) repeat
// keys such as state and type, so a match anywhere in the output is not
// evidence about the job.
type jobFields map[string][]string

// topLevelFields parses the block launchctl printed for exactly target. The
// first line must be "<target> = {" and the block must close with a bare "}"
// at depth zero with nothing after it. Structure is recognised only from
// launchctl's own syntax: a block opens on a line ending in " = {" or " => {"
// and closes on a bare "}" or on an omitted value ("key => <tabs>}"). Program
// arguments and environment values are free text and may end in a brace, so
// any other line is content. A field counts only at depth one, and launchctl
// indents depth one with exactly one tab; a depth-one line indented any other
// way means the structure was not understood, and the answer is refused.
func topLevelFields(target string, output []byte) (jobFields, error) {
	if len(output) == 0 || bytes.IndexByte(output, 0) >= 0 {
		return nil, services.ErrObservationIncomplete
	}
	lines := strings.Split(strings.ReplaceAll(string(output), "\r\n", "\n"), "\n")
	if strings.TrimRight(lines[0], " \t") != target+" = {" {
		return nil, fmt.Errorf("launchd output is not the block for %s: %w", target, services.ErrObservationIncomplete)
	}
	fields := jobFields{}
	depth, closed := 1, false
	for _, line := range lines[1:] {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if closed {
			return nil, fmt.Errorf("launchd output for %s continues after its block: %w", target, services.ErrObservationIncomplete)
		}
		if strings.HasSuffix(trimmed, " = {") || strings.HasSuffix(trimmed, " => {") {
			if depth == 1 && !topLevelIndent(line) {
				return nil, fmt.Errorf("launchd output for %s has an unrecognised block layout: %w", target, services.ErrObservationIncomplete)
			}
			depth++
			continue
		}
		if trimmed == "}" || omittedValueCloser.MatchString(trimmed) {
			depth--
			if depth == 0 {
				if trimmed != "}" || line != "}" {
					return nil, fmt.Errorf("launchd output for %s closed its block irregularly: %w", target, services.ErrObservationIncomplete)
				}
				closed = true
			}
			continue
		}
		if depth != 1 {
			continue
		}
		if !topLevelIndent(line) {
			return nil, fmt.Errorf("launchd output for %s has a top-level line at an unexpected indent: %w", target, services.ErrObservationIncomplete)
		}
		if key, value, ok := strings.Cut(trimmed, " = "); ok {
			fields[key] = append(fields[key], strings.TrimSpace(value))
		}
	}
	if !closed {
		return nil, fmt.Errorf("launchd output for %s is truncated: %w", target, services.ErrObservationIncomplete)
	}
	return fields, nil
}

var omittedValueCloser = regexp.MustCompile(`=>\s+}$`)

func topLevelIndent(line string) bool {
	return strings.HasPrefix(line, "\t") && !strings.HasPrefix(line, "\t\t")
}

// single returns a top-level field that may appear at most once.
func (f jobFields) single(target, key string) (string, bool, error) {
	values := f[key]
	switch len(values) {
	case 0:
		return "", false, nil
	case 1:
		return values[0], true, nil
	default:
		return "", false, fmt.Errorf("launchd unit %s repeated top-level %s: %w", target, key, services.ErrObservationIncomplete)
	}
}

// requireSystemDaemon binds a system-domain observation to the namespace the
// prescription named. The top-level job block must report exactly one type,
// LaunchDaemon, and exactly one domain, system; nested blocks do not count.
func requireSystemDaemon(target string, fields jobFields) error {
	kind, kindOK, err := fields.single(target, "type")
	if err != nil {
		return err
	}
	domain, domainOK, err := fields.single(target, "domain")
	if err != nil {
		return err
	}
	if !kindOK || kind != "LaunchDaemon" || !domainOK || domain != "system" {
		return fmt.Errorf("launchd unit %s was not reported as a system-domain LaunchDaemon: %w", target, services.ErrObservationIncomplete)
	}
	return nil
}

func parse(target, name string, output []byte) (services.Observation, jobFields, error) {
	fields, err := topLevelFields(target, output)
	if err != nil {
		return services.Observation{}, nil, err
	}
	state, ok, err := fields.single(target, "state")
	if err != nil {
		return services.Observation{}, nil, err
	}
	if !ok {
		return services.Observation{}, nil, fmt.Errorf("launchd unit %s omitted top-level state: %w", target, services.ErrObservationIncomplete)
	}
	activity := state
	if activity == "not running" {
		activity = "waiting"
	}
	if activity != "running" && activity != "waiting" {
		return services.Observation{}, nil, fmt.Errorf("launchd unit %s reported unknown state: %w", target, services.ErrObservationIncomplete)
	}
	// Identity fields are consumed by domain-specific checks; a repeated one is
	// ambiguous in every domain.
	for _, key := range []string{"type", "domain"} {
		if _, _, err := fields.single(target, key); err != nil {
			return services.Observation{}, nil, err
		}
	}
	observation := services.Observation{Name: name, State: "loaded", Activity: activity}
	path, _, err := fields.single(target, "path")
	if err != nil {
		return services.Observation{}, nil, err
	}
	observation.PlistPath = path
	spawnType, _, err := fields.single(target, "spawn type")
	if err != nil {
		return services.Observation{}, nil, err
	}
	observation.SpawnType = spawnType
	if raw, ok, err := fields.single(target, "pid"); err != nil {
		return services.Observation{}, nil, err
	} else if ok {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 {
			return services.Observation{}, nil, fmt.Errorf("launchd unit %s reported an invalid pid: %w", target, services.ErrObservationIncomplete)
		}
		observation.SupervisorPID = &value
	}
	if raw, ok, err := fields.single(target, "last exit code"); err != nil {
		return services.Observation{}, nil, err
	} else if ok && raw != "(never exited)" {
		code, _, _ := strings.Cut(raw, ": ")
		value, err := strconv.Atoi(code)
		if err != nil {
			return services.Observation{}, nil, fmt.Errorf("launchd unit %s reported an unrecognised last exit code: %w", target, services.ErrObservationIncomplete)
		}
		observation.LastExitCode = &value
		if observation.Activity == "waiting" && value != 0 {
			observation.Activity = "failed"
		}
	}
	return observation, fields, nil
}

func processType(path, domain string) string {
	if !filepath.IsAbs(path) {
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
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return ""
	}
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return ""
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	if info, err := file.Stat(); err != nil || !info.Mode().IsRegular() || info.Size() > services.MaxOutputBytes {
		return ""
	}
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
