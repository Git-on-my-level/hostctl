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
	"syscall"
	"time"

	"hostctl/internal/contract"
	"hostctl/internal/managedfiles"
	managedconfig "hostctl/internal/managedfiles/config"
)

// Adapter observes managed-file references with unprivileged POSIX reads.
// RootUID is the owner a root-owned copy must have; its zero value is root,
// and tests substitute their own uid because they cannot create root files.
type Adapter struct {
	Platform string
	RootUID  uint32
}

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
			// A root-owned copy is verified by unprivileged reads. Owner, mode and
			// ancestor ownership come from lstat; bytes come from a no-follow
			// open that must be the inode lstat saw. An unreadable copy is
			// indeterminate, never current.
			"copy_target_identity": managedfiles.Implementation("lstat_owner_mode_parent_chain_and_nofollow_sha256", "managed-files-copy-verify@1"),
			"copy_privilege":       managedfiles.Implementation("unprivileged_read_only", "managed-files-copy-verify@1"),
			"network_access":       managedfiles.Implementation(false, "managed-files-read-no-network@1"),
			"mutation":             managedfiles.Implementation(false, "managed-files-read-no-mutation@1"),
		}),
		"managed_file_plan": capability(map[string]contract.Constraint{
			"frozen_preconditions": managedfiles.Implementation("source_target_parent_identity", "managed-files-plan-binding@1"),
			"parent_gate":          managedfiles.Implementation("owner_not_group_or_world_writable", "managed-files-parent-gate@1"),
			"collision_policy":     managedfiles.Implementation("refuse_non_symlink", "managed-files-collision-refusal@1"),
			"copy_target_policy":   managedfiles.Implementation("verify_only_deferred_to_privileged_install_authority", "managed-files-copy-verify-only@1"),
			"network_access":       managedfiles.Implementation(false, "managed-files-plan-no-network@1"),
			"mutation":             managedfiles.Implementation(false, "managed-files-plan-read-only@1"),
		}),
		"managed_file_apply": capability(map[string]contract.Constraint{
			"class_lock":          managedfiles.Implementation("preprovisioned_exclusive_inode", "managed-files-lock@1"),
			"source_revalidation": managedfiles.Implementation("exact_sha256_before_mutation", "managed-files-source-recheck@1"),
			"atomic_replacement":  managedfiles.Implementation("same_parent_symlink_rename", "managed-files-atomic-link@1"),
			"copy_target_writes":  managedfiles.Implementation("never", "managed-files-copy-verify-only@1"),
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
	if reference.Target.VerifyOnly() {
		return a.inspectCopy(observation, reference)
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

// inspectCopy compares a root-owned copy target with the prescription: a
// regular file owned by root with the exact mode and the reviewed source bytes,
// under ancestors that no unprivileged user can rewrite. It only reads; a
// drifted copy is the privileged install authority's to repair.
func (a *Adapter) inspectCopy(observation managedfiles.Observation, reference managedconfig.Reference) managedfiles.Observation {
	target := reference.Target
	copyObservation := &managedfiles.CopyObservation{ExpectedOwner: target.Owner, ExpectedMode: target.Mode, ContentState: "not_read", ParentChain: "not_checked", Mismatches: []string{}, InstallAuthority: "privileged_external"}
	observation.Copy = copyObservation
	chain, unsafePath, err := a.parentChain(filepath.Dir(target.Path))
	if err != nil {
		return indeterminate(observation, "target_parent_lstat_failed")
	}
	copyObservation.ParentChain = chain
	if unsafePath != "" {
		copyObservation.UnsafeParent = &unsafePath
	}
	info, err := os.Lstat(target.Path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			observation.State = "absent"
			return observation
		}
		return indeterminate(observation, "target_lstat_failed")
	}
	kind := fileType(info)
	copyObservation.ObservedType = &kind
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return indeterminate(observation, "target_stat_unavailable")
	}
	uid := stat.Uid
	mode := fmt.Sprintf("%04o", uint32(stat.Mode)&0o7777)
	copyObservation.ObservedOwnerUID, copyObservation.ObservedMode = &uid, &mode
	if kind != "regular_file" {
		copyObservation.Mismatches = append(copyObservation.Mismatches, "type")
	}
	if uid != a.RootUID {
		copyObservation.Mismatches = append(copyObservation.Mismatches, "owner")
	}
	if chain != "safe" {
		copyObservation.Mismatches = append(copyObservation.Mismatches, "parent")
	}
	if uint32(stat.Mode)&0o7777 != target.PermissionBits() {
		copyObservation.Mismatches = append(copyObservation.Mismatches, "mode")
	}
	if kind == "regular_file" {
		size := info.Size()
		copyObservation.ObservedBytes = &size
		if size > reference.Source.MaxBytes {
			copyObservation.ContentState = "differs"
		} else {
			digest, state, reason := readCopy(target.Path, info, reference.Source.MaxBytes)
			if reason != "" {
				return indeterminate(observation, reason)
			}
			copyObservation.ContentState = state
			if digest != "" {
				copyObservation.ObservedDigest = &digest
				if digest == reference.Source.SHA256 {
					copyObservation.ContentState = "match"
				} else {
					copyObservation.ContentState = "differs"
				}
			}
		}
		if copyObservation.ContentState == "differs" {
			copyObservation.Mismatches = append(copyObservation.Mismatches, "content")
		}
	}
	observation.State = copyState(copyObservation)
	if observation.State == "current" && copyObservation.ContentState != "match" {
		return indeterminate(observation, "target_unreadable")
	}
	return observation
}

// copyState picks one state by severity; Mismatches still lists every drift.
func copyState(observation *managedfiles.CopyObservation) string {
	for _, pair := range [][2]string{{"type", "collision"}, {"owner", "wrong_owner"}, {"parent", "unsafe_parent"}, {"mode", "wrong_mode"}, {"content", "stale_copy"}} {
		for _, mismatch := range observation.Mismatches {
			if mismatch == pair[0] {
				return pair[1]
			}
		}
	}
	return "current"
}

// readCopy hashes a target that lstat reported as a regular file. It refuses
// to follow a final-component symlink or block on a FIFO swapped in after the
// lstat, and requires the opened file to be the one lstat saw. Permission
// denial is reported as unreadable content rather than as a match or a drift.
func readCopy(path string, initial fs.FileInfo, maxBytes int64) (digest, state, reason string) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, fs.ErrPermission) {
			return "", "unreadable", ""
		}
		return "", "", "target_open_failed"
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(initial, opened) || !opened.Mode().IsRegular() {
		return "", "", "target_identity_raced_before_read"
	}
	hash := sha256.New()
	written, err := io.Copy(hash, io.LimitReader(file, maxBytes+1))
	if err != nil {
		return "", "", "target_read_failed"
	}
	after, err := file.Stat()
	if err != nil || !os.SameFile(opened, after) || after.Size() != written {
		return "", "", "target_identity_raced_after_read"
	}
	if written > maxBytes {
		return "", "differs", ""
	}
	return fmt.Sprintf("sha256:%x", hash.Sum(nil)), "", ""
}

// parentChain checks every ancestor from the filesystem root to dir. Each must
// be a real directory owned by root (or by the expected owner) and writable by
// neither group nor world; otherwise an unprivileged user could replace the
// copy without touching its bytes. A missing ancestor is reported, not unsafe.
func (a *Adapter) parentChain(dir string) (string, string, error) {
	current := string(filepath.Separator)
	components := strings.Split(strings.TrimPrefix(dir, current), string(filepath.Separator))
	paths := []string{current}
	for _, component := range components {
		if component == "" {
			continue
		}
		current = filepath.Join(current, component)
		paths = append(paths, current)
	}
	for _, path := range paths {
		info, err := os.Lstat(path)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return "missing", path, nil
			}
			return "", "", err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return "", "", errors.New("ancestor stat unavailable")
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() || (stat.Uid != 0 && stat.Uid != a.RootUID) || uint32(stat.Mode)&0o022 != 0 {
			return "unsafe", path, nil
		}
	}
	return "safe", "", nil
}

func fileType(info fs.FileInfo) string {
	mode := info.Mode()
	switch {
	case mode&os.ModeSymlink != 0:
		return "symlink"
	case mode.IsRegular():
		return "regular_file"
	case mode.IsDir():
		return "directory"
	default:
		return "other"
	}
}

func indeterminate(observation managedfiles.Observation, reason string) managedfiles.Observation {
	observation.State = "indeterminate"
	observation.IndeterminateBy = &reason
	return observation
}
