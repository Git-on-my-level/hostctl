package services

import (
	"errors"
	"time"

	"hostctl/internal/contract"
)

const MaxOutputBytes = 2 * 1024 * 1024

var (
	ErrAuthorityUnavailable  = errors.New("service authority is unavailable")
	ErrObservationIncomplete = errors.New("service observation is incomplete")
)

type Observation struct {
	Name         string
	State        string
	Activity     string
	LastExitCode *int
}

type Snapshot struct {
	ObservedAt time.Time
	Services   map[string]Observation
}

// Target identifies one exact unit in the native supervisor authority. Domain
// is empty for supervisors without multiple user namespaces and is an explicit
// launchd namespace such as "gui" or "user" on Darwin.
type Target struct {
	Name   string
	Domain string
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
