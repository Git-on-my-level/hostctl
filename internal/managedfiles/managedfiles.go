package managedfiles

import (
	"time"

	"github.com/Git-on-my-level/hostctl/internal/contract"
	managedconfig "github.com/Git-on-my-level/hostctl/internal/managedfiles/config"
)

const TargetLstatFailed = "target_lstat_failed"

type Observation struct {
	State           string  `json:"state"`
	SourcePath      string  `json:"source_path"`
	TargetPath      string  `json:"target_path"`
	ExpectedDigest  string  `json:"expected_digest"`
	ObservedDigest  *string `json:"observed_digest"`
	SourceBytes     *int64  `json:"source_bytes"`
	ObservedLink    *string `json:"observed_link"`
	IndeterminateBy *string `json:"indeterminate_by"`
	// ParentPath names the first unresolvable ancestor when an absent symlink target's immediate parent is missing.
	ParentPath string `json:"parent_path,omitempty"`
	// Copy is present only for verify-only root-owned copy targets.
	Copy *CopyObservation `json:"copy,omitempty"`
}

// CopyObservation is the observed identity of a root-owned copy target.
// Mismatches lists every attribute that differs from the prescription, so the
// single State never hides a second drift, including an unsafe parent behind
// an absent target. ContentState is "unreadable" when the bytes could not be
// read; hostctl never escalates to read them. ACLState is the target's ACL
// classification: none, no_unsafe_grant or unsafe_grant on Darwin,
// bounded_by_mode_mask on Linux, and not_read when the target was not reached.
// UnsafeReason names why UnsafeParent failed: symlink, not_directory, owner,
// group_or_world_write or acl.
type CopyObservation struct {
	ExpectedOwner    string   `json:"expected_owner"`
	ExpectedMode     string   `json:"expected_mode"`
	ObservedType     *string  `json:"observed_type"`
	ObservedOwnerUID *uint32  `json:"observed_owner_uid"`
	ObservedMode     *string  `json:"observed_mode"`
	ObservedDigest   *string  `json:"observed_digest"`
	ObservedBytes    *int64   `json:"observed_bytes"`
	ContentState     string   `json:"content_state"`
	ACLState         string   `json:"acl_state"`
	ParentChain      string   `json:"parent_chain"`
	UnsafeParent     *string  `json:"unsafe_parent"`
	UnsafeReason     *string  `json:"unsafe_reason"`
	Mismatches       []string `json:"mismatches"`
	InstallAuthority string   `json:"install_authority"`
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
