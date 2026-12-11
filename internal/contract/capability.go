package contract

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/canonical"
)

type Constraint struct {
	Value        any     `json:"value"`
	Basis        string  `json:"basis"`
	Evidence     *string `json:"evidence"`
	EvidenceKind string  `json:"evidence_kind"`
}

func jsonUnmarshalExact(data []byte, dst any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(dst); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("trailing JSON")
	}
	return nil
}

type Capability struct {
	Status      string                `json:"status"`
	Executable  bool                  `json:"executable"`
	Constraints map[string]Constraint `json:"constraints"`
	ProbedAt    string                `json:"probed_at"`
	ValidUntil  string                `json:"valid_until"`
	ProbeState  string                `json:"probe_state"`
}

type CapabilitySet map[string]Capability

// stableCapability is the digest-bound projection of a capability: status,
// executability, and constraint values/bases/evidence, and nothing else.
type stableCapability struct {
	Status      string                `json:"status"`
	Executable  bool                  `json:"executable"`
	Constraints map[string]Constraint `json:"constraints"`
}

// StableDigest returns the capability projection digest a plan binds and apply
// re-derives. Per SPEC section 6 it MUST NOT cover probe_at, valid_until, or
// probe_state: probe freshness and plan perishability are different clocks, and
// binding a 30-second probe TTL into a 30-minute plan would make every
// human-approved plan unverifiable within seconds of being written. Freshness is
// checked separately, against the live probe, at apply time.
func (set CapabilitySet) StableDigest() (string, error) {
	stable := make(map[string]stableCapability, len(set))
	for name, capability := range set {
		constraints := capability.Constraints
		if constraints == nil {
			constraints = map[string]Constraint{}
		}
		stable[name] = stableCapability{Status: capability.Status, Executable: capability.Executable, Constraints: constraints}
	}
	return canonical.Digest(stable)
}

var StorageBaselines = map[string][]string{
	"free_space":        {"measurement_scope", "shared_free_pool", "allocation_unit_bytes", "lock_coverage"},
	"growth_rate":       {"observation_window", "noise_classification", "history_persistence", "lock_coverage"},
	"class_plan":        {"target_identity", "filesystem_boundary", "open_handle_probe", "tracked_content_probe", "ignored_content_probe", "reclaim_recoverability", "lock_coverage"},
	"class_apply":       {"target_identity", "filesystem_boundary", "open_handle_probe", "tracked_content_probe", "ignored_content_probe", "reclaim_recoverability", "lock_coverage"},
	"worktree_reclaim":  {"registered_worktree_probe", "tracked_content_probe", "ignored_content_probe", "open_handle_probe", "lock_coverage"},
	"clone_backed_copy": {"mechanism", "copy_on_write", "same_filesystem_required", "device_identity", "lock_coverage"},
}

var SecretBaselines = map[string][]string{
	"secret_list":     {"backing", "enumeration_scope"},
	"secret_presence": {"prompt_risk", "attribute_source"},
	"secret_verify":   {"prompt_risk", "receipt_check", "requires_interactive_session"},
	"secret_get":      {"backing", "hardware_backed", "encrypted_at_rest", "access_control", "requires_interactive_session", "unlock_state", "prompt_risk"},
	"secret_set":      {"backing", "hardware_backed", "encrypted_at_rest", "access_control", "requires_interactive_session", "unlock_state", "prompt_risk", "write_verification", "max_value_bytes", "value_encoding"},
}

var PackageBaselines = map[string][]string{
	"package_list":          {"authority", "enumeration_scope", "version_source", "network_access", "mutation"},
	"package_presence":      {"attribute_source", "prompt_risk", "version_semantics", "network_access", "mutation"},
	"package_catalog_state": {"catalog_source", "freshness_semantics", "network_access", "mutation"},
}

var ManagedFileBaselines = map[string][]string{
	"managed_file_list":    {"enumeration_scope", "source_authority", "network_access", "mutation"},
	"managed_file_status":  {"source_identity", "target_identity", "source_confinement", "observed_symlinks", "race_detection", "copy_target_identity", "copy_acl_inspection", "copy_observation_window", "copy_privilege", "network_access", "mutation"},
	"managed_file_plan":    {"frozen_preconditions", "parent_gate", "collision_policy", "copy_target_policy", "network_access", "mutation"},
	"managed_file_apply":   {"class_lock", "source_revalidation", "atomic_replacement", "copy_target_writes", "receipt", "network_access", "mutation"},
	"managed_file_reverse": {"class_lock", "exact_prior_state", "receipt", "reverse_order", "network_access", "mutation"},
}

var ServiceBaselines = map[string][]string{
	"service_list":          {"authority", "enumeration_scope", "network_access", "mutation"},
	"service_state":         {"attribute_source", "activity_semantics", "absence_semantics", "prompt_risk", "network_access", "mutation"},
	"service_diagnostics":   {"identity_source", "version_source", "scheduling_source", "health_scope", "network_access", "mutation"},
	"system_service_state":  {"authority", "privilege", "attribute_source", "absence_semantics", "program_integrity_verified", "lifecycle_mutation", "recovery_privilege", "network_access", "mutation"},
	"application_readiness": {"receipt_schema", "workload_readiness", "external_effect_verified", "pid_reuse_check", "network_access", "mutation", "receipt_command_execution"},
}

var SupervisorBaselines = map[string][]string{
	"supervisor_state": {"authority", "unit_identity", "native_state", "execution_receipt", "workload_readiness", "mutation"},
}

func ValidateCapabilities(set CapabilitySet, baselines map[string][]string, now time.Time) error {
	for name, required := range baselines {
		capability, ok := set[name]
		if !ok {
			return fmt.Errorf("missing capability %q", name)
		}
		if capability.Status != "supported" && capability.Status != "degraded" && capability.Status != "unavailable" {
			return fmt.Errorf("capability %s has invalid status", name)
		}
		for key, c := range capability.Constraints {
			switch c.Basis {
			case "probe":
				if c.Evidence == nil || *c.Evidence == "" || c.EvidenceKind != "direct" {
					return fmt.Errorf("capability %s constraint %s labels %s evidence as probed", name, key, c.EvidenceKind)
				}
			case "implementation":
				if c.Evidence == nil || *c.Evidence == "" || c.EvidenceKind != "guarantee" {
					return fmt.Errorf("capability %s constraint %s lacks implementation guarantee", name, key)
				}
			case "config":
				if c.Evidence == nil || c.EvidenceKind != "config" {
					return fmt.Errorf("capability %s constraint %s has invalid config evidence", name, key)
				}
			case "inferred":
				if c.EvidenceKind != "inferred" {
					return fmt.Errorf("capability %s constraint %s has invalid inferred evidence", name, key)
				}
			case "unknown":
				if c.Evidence != nil || c.EvidenceKind != "unknown" {
					return fmt.Errorf("capability %s constraint %s has invalid unknown evidence", name, key)
				}
			default:
				return fmt.Errorf("capability %s constraint %s has invalid basis %s", name, key, c.Basis)
			}
		}
		probed, err := time.Parse(time.RFC3339, capability.ProbedAt)
		if err != nil {
			return fmt.Errorf("capability %s has invalid probed_at", name)
		}
		until, err := time.Parse(time.RFC3339, capability.ValidUntil)
		if err != nil || !until.After(probed) {
			return fmt.Errorf("capability %s has invalid evidence interval", name)
		}
		if capability.Status == "supported" {
			if !capability.Executable {
				return fmt.Errorf("capability %s is supported but not executable", name)
			}
			if capability.ProbeState != "complete" {
				return fmt.Errorf("capability %s is supported after probe %s", name, capability.ProbeState)
			}
			if !now.Before(until) {
				return fmt.Errorf("capability %s uses expired evidence", name)
			}
			for _, key := range required {
				c, exists := capability.Constraints[key]
				if !exists {
					return fmt.Errorf("capability %s omits baseline assurance %s", name, key)
				}
				if c.Basis != "probe" && c.Basis != "implementation" {
					return fmt.Errorf("capability %s baseline %s has weak basis %s", name, key, c.Basis)
				}
				if c.Evidence == nil || *c.Evidence == "" {
					return fmt.Errorf("capability %s baseline %s lacks evidence", name, key)
				}
				if c.Basis == "probe" && c.EvidenceKind != "direct" {
					return fmt.Errorf("capability %s baseline %s labels %s evidence as probed", name, key, c.EvidenceKind)
				}
				if c.Basis == "implementation" && c.EvidenceKind != "guarantee" {
					return fmt.Errorf("capability %s baseline %s lacks implementation guarantee", name, key)
				}
			}
		}
	}
	return nil
}

type RequirementResult struct {
	Requirement string  `json:"requirement"`
	Matched     bool    `json:"matched"`
	Actual      any     `json:"actual"`
	Basis       *string `json:"basis"`
}

func MatchRequirement(set CapabilitySet, expression string) (RequirementResult, error) {
	parts := strings.SplitN(expression, "=", 2)
	if len(parts) != 2 {
		return RequirementResult{}, fmt.Errorf("requirement must be capability.constraint=JSON-value")
	}
	path := strings.Split(parts[0], ".")
	if len(path) != 2 || path[0] == "" || path[1] == "" {
		return RequirementResult{}, fmt.Errorf("requirement path must name one capability and constraint")
	}
	var wanted any
	if err := jsonUnmarshalExact([]byte(parts[1]), &wanted); err != nil {
		return RequirementResult{}, fmt.Errorf("requirement value is not valid JSON: %w", err)
	}
	r := RequirementResult{Requirement: expression}
	capability, ok := set[path[0]]
	if !ok {
		return r, nil
	}
	c, ok := capability.Constraints[path[1]]
	if !ok {
		return r, nil
	}
	r.Actual = c.Value
	r.Basis = &c.Basis
	actualJSON, actualErr := json.Marshal(c.Value)
	wantedJSON, wantedErr := json.Marshal(wanted)
	r.Matched = actualErr == nil && wantedErr == nil && (c.Basis == "probe" || c.Basis == "implementation") && bytes.Equal(actualJSON, wantedJSON)
	return r, nil
}
