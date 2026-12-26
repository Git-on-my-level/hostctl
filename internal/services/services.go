package services

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/services/procfact"
)

const MaxOutputBytes = 2 * 1024 * 1024

const (
	MaxHealthBodyBytes = 64 * 1024
	HealthTimeout      = 2 * time.Second
)

var (
	ErrAuthorityUnavailable  = errors.New("service authority is unavailable")
	ErrObservationIncomplete = errors.New("service observation is incomplete")
)

type Observation struct {
	Name         string
	State        string
	Activity     string
	LastExitCode *int
	// SupervisorPID is the native job pid. On launchd it can be a wrapper, not
	// the application process named by a readiness receipt.
	SupervisorPID *int
	// PlistPath and ProcessType are populated by the launchd adapter when its
	// exact native unit configuration can be read. They are never inferred from
	// a PID or from whether a unit is running.
	PlistPath   string
	ProcessType string
	SpawnType   string
	Diagnostics *DiagnosticObservation
}

// DiagnosticSpec is per-host desired data translated from the services
// prescription. It contains no executable or credential surface.
type DiagnosticSpec struct {
	ExpectedIdentity    string
	ExpectedVersion     string
	ExpectedProcessType string
	HealthURL           string
	HealthStatus        int
	HealthIdentityField string
	HealthVersionField  string
}

// DiagnosticObservation contains only facts directly returned by the service's
// local health document or by the native supervisor's configuration. A missing
// field is deliberately nil: consumers must distinguish unavailable evidence
// from a value that happened to be empty.
type DiagnosticObservation struct {
	Health       *HealthObservation
	Identity     *string
	Version      *string
	ProcessType  *string
	SpawnType    string
	ProcessProof string
}

type HealthObservation struct {
	URL        string
	State      string
	StatusCode *int
	Identity   *string
	Version    *string
	Evidence   string
}

type Snapshot struct {
	ObservedAt time.Time
	Services   map[string]Observation
}

// Target identifies one exact unit in the native supervisor authority. Domain
// is empty for supervisors without multiple user namespaces and is an explicit
// launchd namespace such as "gui" or "user" on Darwin.
type Target struct {
	Name        string
	Domain      string
	Diagnostics *DiagnosticSpec
}

func (t Target) Key() string {
	if t.Domain == "" {
		return t.Name
	}
	return t.Domain + "\x00" + t.Name
}

type Adapter interface {
	ID() string
	Manager() string
	Capabilities(time.Time) contract.CapabilitySet
	Observe([]Target) (Snapshot, error)
}

func evidence(value string) *string { return &value }

func Implementation(value any, proof string) contract.Constraint {
	return contract.Constraint{Value: value, Basis: "implementation", Evidence: evidence(proof), EvidenceKind: "guarantee"}
}

func Probe(value any, proof string) contract.Constraint {
	return contract.Constraint{Value: value, Basis: "probe", Evidence: evidence(proof), EvidenceKind: "direct"}
}

// WithBoundedness makes the finite authority and output bounds visible to
// consumers. Process-group cancellation is platform-qualified, and kernel I/O
// may outlive a context even though the probe fails closed at that boundary.
func WithBoundedness(constraints map[string]contract.Constraint, timeout time.Duration, proof string) map[string]contract.Constraint {
	constraints["authority_timeout_ms"] = Implementation(timeout.Milliseconds(), proof)
	constraints["output_limit_bytes"] = Implementation(MaxOutputBytes, proof)
	constraints["process_cancellation"] = Implementation("process_group_on_supported_unix", proof)
	constraints["kernel_io_deadline"] = Implementation("uninterruptible_io_may_continue", proof)
	return constraints
}

// WithSupervisorStateBoundary makes the retained-authority boundary visible
// to capability consumers. A native supervisor can prove unit state; it cannot,
// by itself, prove that the workload is ready or producing its intended effect.
func WithSupervisorStateBoundary(constraints map[string]contract.Constraint) map[string]contract.Constraint {
	for name, constraint := range map[string]contract.Constraint{
		"observation_scope":           Implementation("native_supervisor_state_only", "service-state-boundary@1"),
		"workload_readiness_verified": Implementation(false, "service-state-boundary@1"),
		"external_effect_verified":    Implementation(false, "service-state-boundary@1"),
	} {
		constraints[name] = constraint
	}
	return constraints
}

// ProbeHealth performs one bounded, credential-free request to a literal
// loopback URL. Redirects are refused and the body is capped before decoding.
// The URL has already passed config validation, but the helper repeats the
// boundary checks because it is also a package-level test seam.
func ProbeHealth(parent context.Context, spec DiagnosticSpec, serviceRunning bool) *HealthObservation {
	if spec.HealthURL == "" {
		return nil
	}
	if !validHealthURL(spec.HealthURL) {
		return &HealthObservation{URL: spec.HealthURL, State: "unavailable", Evidence: "health URL failed the literal loopback-only validation"}
	}
	if !serviceRunning {
		return &HealthObservation{URL: spec.HealthURL, State: "unavailable", Evidence: "native supervisor reports the service is not running"}
	}
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, HealthTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, spec.HealthURL, nil)
	if err != nil {
		return &HealthObservation{URL: spec.HealthURL, State: "unavailable", Evidence: "health request could not be constructed"}
	}
	transport := &http.Transport{
		Proxy:             nil,
		DisableKeepAlives: true,
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Timeout:   HealthTimeout,
		Transport: transport,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return fmt.Errorf("redirects are not allowed for local health probes")
		},
	}
	response, err := client.Do(request)
	if err != nil {
		return &HealthObservation{URL: spec.HealthURL, State: "unavailable", Evidence: "local health request failed"}
	}
	defer response.Body.Close()
	body, readErr := io.ReadAll(io.LimitReader(response.Body, MaxHealthBodyBytes+1))
	if readErr != nil || len(body) > MaxHealthBodyBytes {
		return &HealthObservation{URL: spec.HealthURL, State: "unavailable", StatusCode: intPointer(response.StatusCode), Evidence: "local health response exceeded the bounded body or read failed"}
	}
	observation := &HealthObservation{URL: spec.HealthURL, StatusCode: intPointer(response.StatusCode), Evidence: "local health response status observed without credentials"}
	expectedStatus := spec.HealthStatus
	if expectedStatus == 0 {
		expectedStatus = http.StatusOK
	}
	if response.StatusCode == expectedStatus {
		observation.State = "healthy"
	} else {
		observation.State = "unhealthy"
		observation.Evidence = fmt.Sprintf("local health response status %d did not match expected status %d", response.StatusCode, expectedStatus)
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return observation
	}
	var document map[string]any
	decoder := json.NewDecoder(bytes.NewReader(body))
	if err := decoder.Decode(&document); err != nil || document == nil || decoder.Decode(new(any)) != io.EOF {
		// HTTP status remains authoritative for a status-only endpoint. The
		// identity and version fields stay unavailable rather than accepting
		// arbitrary response text into the envelope.
		return observation
	}
	identityField := spec.HealthIdentityField
	if identityField == "" {
		identityField = "identity"
	}
	versionField := spec.HealthVersionField
	if versionField == "" {
		versionField = "version"
	}
	if value, ok := document[identityField].(string); ok && diagnosticValue(value) {
		observation.Identity = StringPointer(value)
	}
	if value, ok := document[versionField].(string); ok && diagnosticValue(value) {
		observation.Version = StringPointer(value)
	}
	return observation
}

func validHealthURL(raw string) bool {
	if raw == "" || len(raw) > 2048 {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	if ip == nil || !ip.IsLoopback() {
		return false
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return false
		}
	}
	return true
}

func diagnosticValue(value string) bool {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" || trimmed != value || len(value) > 128 {
		return false
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func intPointer(value int) *int { return &value }

// ApplicationReadinessConstraints describes the receipt reader. It does not
// claim that every prescribed unit has a receipt, and it does not claim an
// external effect such as a delivered message.
func ApplicationReadinessConstraints() map[string]contract.Constraint {
	return map[string]contract.Constraint{
		"receipt_schema":            Implementation(SchemaName(), "application-readiness-receipt@1"),
		"workload_readiness":        Implementation("prescribed_receipt_only", "application-readiness-boundary@1"),
		"external_effect_verified":  Implementation(false, "application-readiness-boundary@1"),
		"pid_reuse_check":           Implementation("kernel_start_within_2s", "application-readiness-pid@1"),
		"network_access":            Implementation(false, "application-readiness-read-only@1"),
		"mutation":                  Implementation(false, "application-readiness-read-only@1"),
		"receipt_command_execution": Implementation(false, "application-readiness-no-exec@1"),
		"receipt_limit_bytes":       Implementation(64*1024, "application-readiness-bound@1"),
	}
}

func SchemaName() string { return "hostctl.application_readiness/v1" }

// ApplicationReadinessCapability is supported when this process can see a
// process table. It is independent of whether the supervisor domain is up.
func ApplicationReadinessCapability(now time.Time) contract.Capability {
	available := procfact.Available()
	status, state := "supported", "complete"
	if !available {
		status, state = "unavailable", "failed"
	}
	return contract.Capability{
		Status:      status,
		Executable:  available,
		Constraints: ApplicationReadinessConstraints(),
		ProbedAt:    now.UTC().Format(time.RFC3339),
		ValidUntil:  now.Add(30 * time.Second).UTC().Format(time.RFC3339),
		ProbeState:  state,
	}
}

// StringPointer is a small projection helper shared by platform adapters.
func StringPointer(value string) *string { return &value }
