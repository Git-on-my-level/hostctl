package posix

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"hostctl/internal/contract"
	"hostctl/internal/managedfiles"
	managedconfig "hostctl/internal/managedfiles/config"
)

type Adapter struct{ Platform string }

func New(platform string) *Adapter { return &Adapter{Platform: platform} }

func (a *Adapter) ID() string { return "managed-files/" + a.Platform + "-posix" }

func (a *Adapter) Capabilities(now time.Time) contract.CapabilitySet {
	probed := now.UTC().Format(time.RFC3339)
	until := now.Add(30 * time.Second).UTC().Format(time.RFC3339)
	capability := func(constraints map[string]contract.Constraint) contract.Capability {
		return contract.Capability{Status: "supported", Executable: true, Constraints: constraints, ProbedAt: probed, ValidUntil: until, ProbeState: "complete"}
	}
	return contract.CapabilitySet{
		"managed_file_list": capability(map[string]contract.Constraint{
			"enumeration_scope": managedfiles.Implementation("prescribed_references", "managed-files-config-projection@1"),
			"source_authority":  managedfiles.Probe("local_directory", a.Platform+":os.OpenRoot"),
			"network_access":    managedfiles.Implementation(false, "managed-files-read-no-network@1"),
			"mutation":          managedfiles.Implementation(false, "managed-files-read-no-mutation@1"),
		}),
		"managed_file_status": capability(map[string]contract.Constraint{
			"source_identity":    managedfiles.Implementation("regular_file_sha256", "managed-files-source-digest@1"),
			"target_identity":    managedfiles.Implementation("lstat_and_readlink_text", "managed-files-target-lstat@1"),
			"source_confinement": managedfiles.Implementation("os_root_no_escape", "managed-files-root-confinement@1"),
			"observed_symlinks":  managedfiles.Implementation("refused", "managed-files-source-component-lstat@1"),
			"race_detection":     managedfiles.Implementation("source_identity_before_after", "managed-files-source-race@1"),
			"network_access":     managedfiles.Implementation(false, "managed-files-read-no-network@1"),
			"mutation":           managedfiles.Implementation(false, "managed-files-read-no-mutation@1"),
		}),
		"managed_file_plan": capability(map[string]contract.Constraint{
			"frozen_preconditions": managedfiles.Implementation("source_target_parent_identity", "managed-files-plan-binding@1"),
			"parent_gate":          managedfiles.Implementation("owner_not_group_or_world_writable", "managed-files-parent-gate@1"),
			"collision_policy":     managedfiles.Implementation("refuse_non_symlink", "managed-files-collision-refusal@1"),
			"network_access":       managedfiles.Implementation(false, "managed-files-plan-no-network@1"),
			"mutation":             managedfiles.Implementation(false, "managed-files-plan-read-only@1"),
		}),
		"managed_file_apply": capability(map[string]contract.Constraint{
			"class_lock":          managedfiles.Implementation("preprovisioned_exclusive_inode", "managed-files-lock@1"),
			"source_revalidation": managedfiles.Implementation("exact_sha256_before_mutation", "managed-files-source-recheck@1"),
			"atomic_replacement":  managedfiles.Implementation("same_parent_symlink_rename", "managed-files-atomic-link@1"),
			"receipt":             managedfiles.Implementation("durable_owner_only_state_machine", "managed-files-receipt@1"),
			"network_access":      managedfiles.Implementation(false, "managed-files-apply-no-network@1"),
			"mutation":            managedfiles.Implementation(true, "managed-files-apply-mutation@1"),
		}),
		"managed_file_reverse": capability(map[string]contract.Constraint{
			"class_lock":        managedfiles.Implementation("preprovisioned_exclusive_inode", "managed-files-lock@1"),
			"exact_prior_state": managedfiles.Implementation("absence_or_exact_link_text", "managed-files-reverse-prior@1"),
			"receipt":           managedfiles.Implementation("durable_owner_only_state_machine", "managed-files-receipt@1"),
			"reverse_order":     managedfiles.Implementation(true, "managed-files-reverse-order@1"),
			"network_access":    managedfiles.Implementation(false, "managed-files-reverse-no-network@1"),
			"mutation":          managedfiles.Implementation(true, "managed-files-reverse-mutation@1"),
		}),
	}
}

func (a *Adapter) Inspect(config *managedconfig.Config, reference managedconfig.Reference) managedfiles.Observation {
	sourcePath := managedconfig.ExpectedSourcePath(config, reference)
	observation := managedfiles.Observation{State: "indeterminate", SourcePath: sourcePath, TargetPath: reference.Target.Path, ExpectedDigest: reference.Source.SHA256}
	authority := config.Authorities[reference.Source.Authority]
	rootInfo, err := os.Lstat(authority.Root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			observation.State = "source_missing"
			return observation
		}
		return indeterminate(observation, "authority_lstat_failed")
	}
	if rootInfo.Mode()&os.ModeSymlink != 0 || !rootInfo.IsDir() {
		return indeterminate(observation, "authority_not_real_directory")
	}
	root, err := os.OpenRoot(authority.Root)
	if err != nil {
		return indeterminate(observation, "authority_open_failed")
	}
	defer root.Close()
	components := strings.Split(reference.Source.Path, "/")
	for index := 1; index < len(components); index++ {
		partial := filepath.Join(components[:index]...)
		info, componentErr := root.Lstat(partial)
		if componentErr != nil {
			if errors.Is(componentErr, fs.ErrNotExist) {
				observation.State = "source_missing"
				return observation
			}
			return indeterminate(observation, "source_component_lstat_failed")
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return indeterminate(observation, "source_component_not_real_directory")
		}
	}
	initial, err := root.Lstat(reference.Source.Path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			observation.State = "source_missing"
			return observation
		}
		return indeterminate(observation, "source_lstat_failed")
	}
	if initial.Mode()&os.ModeSymlink != 0 || !initial.Mode().IsRegular() {
		return indeterminate(observation, "source_not_regular_file")
	}
	if initial.Size() > reference.Source.MaxBytes {
		return indeterminate(observation, "source_exceeds_bound")
	}
	file, err := root.Open(reference.Source.Path)
	if err != nil {
		return indeterminate(observation, "source_open_failed")
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(initial, opened) || !opened.Mode().IsRegular() {
		return indeterminate(observation, "source_identity_raced_before_read")
	}
	hash := sha256.New()
	written, err := io.Copy(hash, io.LimitReader(file, reference.Source.MaxBytes+1))
	if err != nil {
		return indeterminate(observation, "source_read_failed")
	}
	if written > reference.Source.MaxBytes {
		return indeterminate(observation, "source_exceeds_bound")
	}
	after, err := file.Stat()
	if err != nil || !os.SameFile(opened, after) || after.Size() != written {
		return indeterminate(observation, "source_identity_raced_after_read")
	}
	digest := fmt.Sprintf("sha256:%x", hash.Sum(nil))
	observation.ObservedDigest = &digest
	observation.SourceBytes = &written
	if digest != reference.Source.SHA256 {
		observation.State = "source_drift"
		return observation
	}
	targetInfo, err := os.Lstat(reference.Target.Path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			observation.State = "absent"
			return observation
		}
		return indeterminate(observation, "target_lstat_failed")
	}
	if targetInfo.Mode()&os.ModeSymlink == 0 {
		observation.State = "collision"
		return observation
	}
	link, err := os.Readlink(reference.Target.Path)
	if err != nil {
		return indeterminate(observation, "target_readlink_failed")
	}
	observation.ObservedLink = &link
	if link != sourcePath {
		observation.State = "wrong_link"
		return observation
	}
	observation.State = "current"
	return observation
}

func indeterminate(observation managedfiles.Observation, reason string) managedfiles.Observation {
	observation.State = "indeterminate"
	observation.IndeterminateBy = &reason
	return observation
}
