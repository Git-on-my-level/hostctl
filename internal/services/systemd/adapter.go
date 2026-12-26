package systemd

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/boundedexec"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/services"
)

type Runner interface {
	Run(context.Context, string, []string) ([]byte, error)
}
type Adapter struct {
	Runner  Runner
	Now     func() time.Time
	Timeout time.Duration
}

func New() *Adapter              { return &Adapter{} }
func (*Adapter) ID() string      { return "services/systemd-user" }
func (*Adapter) Manager() string { return "systemd_user" }

func (a *Adapter) Capabilities(now time.Time) contract.CapabilitySet {
	path, available := systemctlExecutable()
	available = available && probeManager(path, a.timeout())
	status, state, proof := "supported", "complete", "systemctl-user-manager"
	if !available {
		status, state, proof = "unavailable", "failed", "systemctl-not-found"
	}
	capability := func(constraints map[string]contract.Constraint) contract.Capability {
		return contract.Capability{Status: status, Executable: available, Constraints: constraints, ProbedAt: now.UTC().Format(time.RFC3339), ValidUntil: now.Add(30 * time.Second).UTC().Format(time.RFC3339), ProbeState: state}
	}
	bounded := func(constraints map[string]contract.Constraint) map[string]contract.Constraint {
		return services.WithBoundedness(constraints, a.timeout(), "systemd-boundedexec@1")
	}
	return contract.CapabilitySet{
		"service_list": capability(bounded(map[string]contract.Constraint{"authority": services.Probe("systemd_user", proof), "enumeration_scope": services.Implementation("prescription_exact_units", "systemctl-show-exact-unit@1"), "network_access": services.Implementation(false, "systemctl-local-read@1"), "mutation": services.Implementation(false, "systemctl-show-read-only@1")})),
		"service_state": capability(services.WithSupervisorStateBoundary(bounded(map[string]contract.Constraint{
			"attribute_source":   services.Implementation("systemctl_show", "systemctl-show-exact-unit@1"),
			"activity_semantics": services.Implementation("systemd_active_state", "systemctl-active-state@1"),
			"absence_semantics":  services.Implementation("load_state_not_found", "systemctl-load-state@1"),
			"prompt_risk":        services.Implementation(false, "systemctl-user-noninteractive@1"),
			"network_access":     services.Implementation(false, "systemctl-local-read@1"),
			"mutation":           services.Implementation(false, "systemctl-show-read-only@1"),
		}))),
		// The system manager is not observed by this adapter. Its unprivileged
		// read surface has not been recorded on a real host, so the capability
		// is declared unavailable rather than inferred from the user manager.
		"system_service_state": {Status: "unavailable", Executable: false, ProbedAt: now.UTC().Format(time.RFC3339), ValidUntil: now.Add(30 * time.Second).UTC().Format(time.RFC3339), ProbeState: "failed", Constraints: map[string]contract.Constraint{
			"authority":                  services.Implementation("systemd_system_not_observed", "systemd-system-scope@1"),
			"privilege":                  services.Implementation("not_applicable", "systemd-system-scope@1"),
			"attribute_source":           services.Implementation("not_supported_for_systemd_user", "systemd-system-scope@1"),
			"absence_semantics":          services.Implementation("not_supported_for_systemd_user", "systemd-system-scope@1"),
			"program_integrity_verified": services.Implementation(false, "service-state-boundary@1"),
			"lifecycle_mutation":         services.Implementation("never", "systemctl-show-read-only@1"),
			"recovery_privilege":         services.Implementation("not_applicable", "systemd-system-scope@1"),
			"network_access":             services.Implementation(false, "systemctl-local-read@1"),
			"mutation":                   services.Implementation(false, "systemctl-show-read-only@1"),
		}},
		"application_readiness": services.ApplicationReadinessCapability(now),
		"service_diagnostics": capability(bounded(map[string]contract.Constraint{
			"identity_source":   services.Implementation("per_host_local_health_document", "service-health-contract@1"),
			"version_source":    services.Implementation("per_host_local_health_document", "service-health-contract@1"),
			"scheduling_source": services.Implementation("not_supported_for_systemd_user", "service-scheduling-platform-scope@1"),
			"health_scope":      services.Implementation("literal_loopback_http_status_and_top_level_fields", "service-health-contract@1"),
			"network_access":    services.Implementation("literal_loopback_only", "service-health-loopback@1"),
			"mutation":          services.Implementation(false, "service-diagnostics-read-only@1"),
		})),
	}
}

func probeManager(path string, timeout time.Duration) bool {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	_, err := boundedexec.Run(ctx, "", nil, timeout, path, "--user", "show-environment")
	return err == nil
}

func (a *Adapter) Observe(targets []services.Target) (services.Snapshot, error) {
	return a.ObserveContext(context.Background(), targets)
}

func (a *Adapter) ObserveContext(parent context.Context, targets []services.Target) (services.Snapshot, error) {
	path, available := systemctlExecutable()
	if !available {
		return services.Snapshot{}, services.ErrAuthorityUnavailable
	}
	if parent == nil {
		parent = context.Background()
	}
	classCtx, classCancel := context.WithTimeout(parent, 2*time.Minute)
	defer classCancel()
	out := make(map[string]services.Observation, len(targets))
	for _, target := range targets {
		if target.Domain != "" {
			return services.Snapshot{}, fmt.Errorf("systemd unit %s selected an unsupported domain: %w", target.Name, services.ErrObservationIncomplete)
		}
		name := target.Name
		ctx, cancel := context.WithTimeout(classCtx, a.timeout())
		data, runErr := a.runner().Run(ctx, path, []string{"--user", "show", name, "--property=LoadState,ActiveState,SubState,Result,MainPID", "--no-pager"})
		ctxErr := ctx.Err()
		cancel()
		if ctxErr != nil {
			return services.Snapshot{}, fmt.Errorf("systemd unit %s: %w: %w", name, services.ErrObservationIncomplete, ctxErr)
		}
		if runErr != nil || len(data) > services.MaxOutputBytes {
			return services.Snapshot{}, fmt.Errorf("systemd unit %s: %w", name, services.ErrObservationIncomplete)
		}
		observation, parseErr := parse(name, data)
		if parseErr != nil {
			return services.Snapshot{}, parseErr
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
		}
		out[target.Key()] = observation
	}
	return services.Snapshot{ObservedAt: a.now().UTC(), Services: out}, nil
}

func systemctlExecutable() (string, bool) {
	for _, path := range []string{"/usr/bin/systemctl", "/bin/systemctl"} {
		info, err := os.Stat(path)
		if err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			return path, true
		}
	}
	return "", false
}

func parse(name string, data []byte) (services.Observation, error) {
	if len(data) == 0 || bytes.IndexByte(data, 0) >= 0 {
		return services.Observation{}, services.ErrObservationIncomplete
	}
	fields := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 || parts[0] == "" {
			return services.Observation{}, services.ErrObservationIncomplete
		}
		if _, dup := fields[parts[0]]; dup {
			return services.Observation{}, services.ErrObservationIncomplete
		}
		fields[parts[0]] = parts[1]
	}
	load, ok := fields["LoadState"]
	if !ok {
		return services.Observation{}, services.ErrObservationIncomplete
	}
	if load == "not-found" {
		return services.Observation{Name: name, State: "absent", Activity: "not_loaded"}, nil
	}
	if load != "loaded" {
		return services.Observation{}, fmt.Errorf("systemd unit %s load state %s: %w", name, load, services.ErrObservationIncomplete)
	}
	active, ok := fields["ActiveState"]
	if !ok {
		return services.Observation{}, services.ErrObservationIncomplete
	}
	activity := "other"
	if active == "active" {
		activity = "running"
	} else if active == "inactive" {
		activity = "waiting"
	} else if active == "failed" {
		activity = "failed"
	}
	observation := services.Observation{Name: name, State: "loaded", Activity: activity}
	if raw, ok := fields["MainPID"]; ok && raw != "" && raw != "0" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 {
			return services.Observation{}, fmt.Errorf("systemd unit %s main pid: %w", name, services.ErrObservationIncomplete)
		}
		observation.SupervisorPID = &value
	}
	return observation, nil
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

func (systemRunner) Run(ctx context.Context, path string, args []string) ([]byte, error) {
	stdout, _, err := boundedexec.RunSeparate(ctx, "", nil, 0, services.MaxOutputBytes, path, args...)
	if err != nil {
		return nil, err
	}
	return stdout, nil
}
