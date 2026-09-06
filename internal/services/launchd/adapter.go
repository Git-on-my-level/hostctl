package launchd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/user"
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
	available := uidErr == nil && probeDomain("user", uid, a.timeout())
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
	}
}

func probeDomain(domain, uid string, timeout time.Duration) bool {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	_, err := boundedexec.Run(ctx, "", nil, timeout, "/bin/launchctl", "print", domain+"/"+uid)
	return err == nil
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
		if target.Domain != "gui" && target.Domain != "user" {
			return services.Snapshot{}, fmt.Errorf("launchd unit %s selected an invalid domain: %w", target.Name, services.ErrObservationIncomplete)
		}
		name := target.Name
		ctx, cancel := context.WithTimeout(classCtx, a.timeout())
		result := a.runner().Run(ctx, "/bin/launchctl", []string{"print", target.Domain + "/" + uid + "/" + name})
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
		out[target.Key()] = observation
	}
	return services.Snapshot{ObservedAt: a.now().UTC(), Services: out}, nil
}

var statePattern = regexp.MustCompile(`(?m)^\s*state = ([^\r\n]+)\s*$`)
var exitPattern = regexp.MustCompile(`(?m)^\s*last exit code = (-?[0-9]+)\s*$`)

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
