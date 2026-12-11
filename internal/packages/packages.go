package packages

import (
	"errors"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/contract"
	packageconfig "github.com/Git-on-my-level/hostctl/internal/packages/config"
)

const MaxOutputBytes = 4 * 1024 * 1024

var (
	ErrAuthorityUnavailable = errors.New("package authority is unavailable")
	ErrSnapshotIncomplete   = errors.New("package authority snapshot is incomplete")
	ErrManagerMismatch      = errors.New("package prescription manager does not match the adapter")
)

type Identity struct {
	Kind string
	Name string
}

type Observed struct {
	Identity     Identity
	Versions     []string
	CatalogState string
}

type Snapshot struct {
	ObservedAt time.Time
	Packages   map[Identity]Observed
}

// AuthorityCount excludes alternate lookup names for the same native package.
func (snapshot Snapshot) AuthorityCount() int {
	seen := map[Identity]bool{}
	for key, item := range snapshot.Packages {
		identity := item.Identity
		if identity == (Identity{}) {
			identity = key
		}
		seen[identity] = true
	}
	return len(seen)
}

type Adapter interface {
	ID() string
	Manager() string
	Capabilities(time.Time) contract.CapabilitySet
	Snapshot() (Snapshot, error)
}

func Evidence(value string) *string { return &value }

func Implementation(value any, evidence string) contract.Constraint {
	return contract.Constraint{Value: value, Basis: "implementation", Evidence: Evidence(evidence), EvidenceKind: "guarantee"}
}

func Probe(value any, evidence string) contract.Constraint {
	return contract.Constraint{Value: value, Basis: "probe", Evidence: Evidence(evidence), EvidenceKind: "direct"}
}

// WithBoundedness exposes the limits that materially qualify every package
// authority snapshot. The process-group guarantee is platform-qualified and
// the kernel-I/O limitation is explicit: a deadline cannot preempt an
// uninterruptible syscall.
func WithBoundedness(constraints map[string]contract.Constraint, timeout time.Duration, evidence string) map[string]contract.Constraint {
	constraints["authority_timeout_ms"] = Implementation(timeout.Milliseconds(), evidence)
	constraints["output_limit_bytes"] = Implementation(MaxOutputBytes, evidence)
	constraints["process_cancellation"] = Implementation("process_group_on_supported_unix", evidence)
	constraints["kernel_io_deadline"] = Implementation("uninterruptible_io_may_continue", evidence)
	return constraints
}

func IdentityFor(reference packageconfig.Reference) Identity {
	return Identity{Kind: reference.Authority.Kind, Name: reference.Authority.Name}
}
