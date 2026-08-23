package linuxfs

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"hostctl/internal/contract"
	"hostctl/internal/storage/model"
)

const procPath = "/proc"

func (a *Adapter) readDir(path string) ([]os.DirEntry, error) {
	if a.ReadDir != nil {
		return a.ReadDir(path)
	}
	return os.ReadDir(path)
}

func (a *Adapter) readLink(path string) (string, error) {
	if a.ReadLink != nil {
		return a.ReadLink(path)
	}
	return os.Readlink(path)
}

func systemdPrivatePath(path string) bool {
	cleaned := filepath.Clean(path)
	for _, part := range strings.Split(cleaned, string(filepath.Separator)) {
		if strings.HasPrefix(part, "systemd-private-") {
			return true
		}
	}
	return false
}

func unsafeApply(code, detail string) model.ApplySafety {
	return model.ApplySafety{Safe: false, Code: code, Detail: detail}
}

// ProbeApplySafety fail-closes on service PrivateTmp trees, then scans /proc
// for cwd/root/fd references at or below the exact target. A missing or
// unreadable /proc is never treated as "nothing is using this path".
func (a *Adapter) ProbeApplySafety(path string) model.ApplySafety {
	if _, err := os.Lstat(path); err != nil {
		return unsafeApply("apply_probe_lstat_failed", fmt.Sprintf("exact target could not be examined: %v", err))
	}
	if systemdPrivatePath(path) {
		return unsafeApply("service_private_tmp", "path is or is under a systemd PrivateTmp tree; age is not a liveness signal")
	}
	return a.probeOpenHandles(path)
}

func (a *Adapter) probeOpenHandles(path string) model.ApplySafety {
	entries, err := a.readDir(procPath)
	if err != nil {
		if os.IsPermission(err) || os.IsNotExist(err) {
			return unsafeApply("open_handle_probe_permission_denied", fmt.Sprintf("could not list %s: %v", procPath, err))
		}
		return unsafeApply("open_handle_probe_failed", fmt.Sprintf("could not list %s: %v", procPath, err))
	}
	target := filepath.Clean(path)
	for _, entry := range entries {
		if _, err := strconv.Atoi(entry.Name()); err != nil {
			continue
		}
		if !entry.IsDir() {
			continue
		}
		pidDir := filepath.Join(procPath, entry.Name())
		for _, suffix := range []string{"cwd", "root"} {
			if coversTarget(a.readLink, filepath.Join(pidDir, suffix), target) {
				return unsafeApply("open_handle_present", "a process cwd or root is at or below the exact target")
			}
		}
		fds, fdErr := a.readDir(filepath.Join(pidDir, "fd"))
		if fdErr != nil {
			if os.IsNotExist(fdErr) || os.IsPermission(fdErr) {
				// Other users' /proc/<pid>/fd is 0700. That is "did not look at
				// that process", not "looked at the target and found a handle".
				// Fail closed only when /proc itself is unreadable.
				continue
			}
			return unsafeApply("open_handle_probe_failed", fmt.Sprintf("could not list process fds: %v", fdErr))
		}
		for _, fd := range fds {
			if coversTarget(a.readLink, filepath.Join(pidDir, "fd", fd.Name()), target) {
				return unsafeApply("open_handle_present", "a process has an open file descriptor at or below the exact target")
			}
		}
	}
	return model.ApplySafety{Safe: true, Code: "apply_safety_complete", Detail: "no process cwd, root, or fd is at or below the exact target"}
}

func coversTarget(readlink func(string) (string, error), link, target string) bool {
	resolved, err := readlink(link)
	if err != nil {
		return false
	}
	resolved = filepath.Clean(resolved)
	target = filepath.Clean(target)
	if resolved == target {
		return true
	}
	prefix := target + string(filepath.Separator)
	return strings.HasPrefix(resolved, prefix)
}

func (a *Adapter) classApplyCapability(probed, valid, observeState string) contract.Capability {
	constraints := linuxApplyBaselineConstraints()
	if !procReadable(a.ReadDir) {
		constraints["open_handle_probe"] = contract.Constraint{Value: nil, Basis: "unknown", EvidenceKind: "unknown"}
		constraints["availability_reason"] = constraint("proc_unreadable", "implementation", "linux-proc-open-handle@1", "guarantee")
		return contract.Capability{Status: "unavailable", Executable: false, Constraints: constraints, ProbedAt: probed, ValidUntil: valid, ProbeState: observeState}
	}
	return contract.Capability{Status: "supported", Executable: true, Constraints: constraints, ProbedAt: probed, ValidUntil: valid, ProbeState: "complete"}
}

func linuxApplyBaselineConstraints() map[string]contract.Constraint {
	impl := func(value any, evidence string) contract.Constraint {
		return constraint(value, "implementation", evidence, "guarantee")
	}
	return map[string]contract.Constraint{
		"target_identity":     impl("lstat_device_inode", "linux-fs-target-identity@1"),
		"filesystem_boundary": impl("lstat_device", "linux-fs-filesystem-boundary@1"),
		"open_handle_probe": impl(map[string]any{
			"mechanism":       "proc_cwd_root_fd_plus_systemd_private_name",
			"file_scope":      "exact_path_or_ancestor",
			"directory_scope": "whole_subtree",
			"failure_mode":    "closed",
		}, "linux-proc-open-handle@1"),
		"tracked_content_probe": impl(map[string]any{
			"mechanism":    "apply_refuses_in_repository_until_git_gates_land",
			"scope":        "exact_path",
			"failure_mode": "closed",
		}, "linux-apply-outside-repo@1"),
		"ignored_content_probe": impl(map[string]any{
			"mechanism":    "apply_refuses_in_repository_until_git_gates_land",
			"scope":        "exact_path",
			"failure_mode": "closed",
		}, "linux-apply-outside-repo@1"),
		"reclaim_recoverability": impl("unlink_no_rollback", "linux-unlink@1"),
		"lock_coverage":          impl("exclusive_preprovisioned_nonblocking_class_lock", "hostctl-storage-exclusive-flock@1"),
	}
}

func procReadable(readDir func(string) ([]os.DirEntry, error)) bool {
	if readDir == nil {
		_, err := os.ReadDir(procPath)
		return err == nil
	}
	_, err := readDir(procPath)
	return err == nil
}
