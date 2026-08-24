package packages

import (
	"errors"
	"time"

	"hostctl/internal/contract"
	packageconfig "hostctl/internal/packages/config"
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

func IdentityFor(reference packageconfig.Reference) Identity {
	return Identity{Kind: reference.Authority.Kind, Name: reference.Authority.Name}
}
