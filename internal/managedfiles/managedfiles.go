package managedfiles

import (
	"time"

	"hostctl/internal/contract"
	managedconfig "hostctl/internal/managedfiles/config"
)

type Observation struct {
	State           string  `json:"state"`
	SourcePath      string  `json:"source_path"`
	TargetPath      string  `json:"target_path"`
	ExpectedDigest  string  `json:"expected_digest"`
	ObservedDigest  *string `json:"observed_digest"`
	SourceBytes     *int64  `json:"source_bytes"`
	ObservedLink    *string `json:"observed_link"`
	IndeterminateBy *string `json:"indeterminate_by"`
}

type Adapter interface {
	ID() string
	Capabilities(time.Time) contract.CapabilitySet
	Inspect(*managedconfig.Config, managedconfig.Reference) Observation
}

func Evidence(value string) *string { return &value }

func Implementation(value any, evidence string) contract.Constraint {
	return contract.Constraint{Value: value, Basis: "implementation", Evidence: Evidence(evidence), EvidenceKind: "guarantee"}
}

func Probe(value any, evidence string) contract.Constraint {
	return contract.Constraint{Value: value, Basis: "probe", Evidence: Evidence(evidence), EvidenceKind: "direct"}
}

type Unsupported struct{ Platform string }

func (u Unsupported) ID() string { return "managed-files/unsupported-" + u.Platform }
func (u Unsupported) Capabilities(now time.Time) contract.CapabilitySet {
	probed := now.UTC().Format(time.RFC3339)
	until := now.Add(30 * time.Second).UTC().Format(time.RFC3339)
	capability := func() contract.Capability {
		return contract.Capability{Status: "unavailable", Executable: false, Constraints: map[string]contract.Constraint{}, ProbedAt: probed, ValidUntil: until, ProbeState: "failed"}
	}
	return contract.CapabilitySet{"managed_file_list": capability(), "managed_file_status": capability(), "managed_file_plan": capability(), "managed_file_apply": capability(), "managed_file_reverse": capability()}
}
func (Unsupported) Inspect(config *managedconfig.Config, reference managedconfig.Reference) Observation {
	reason := "platform_adapter_unavailable"
	return Observation{State: "indeterminate", SourcePath: managedconfig.ExpectedSourcePath(config, reference), TargetPath: reference.Target.Path, ExpectedDigest: reference.Source.SHA256, IndeterminateBy: &reason}
}
