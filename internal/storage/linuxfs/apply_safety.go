package linuxfs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"hostctl/internal/boundedfs"
	"hostctl/internal/contract"
	"hostctl/internal/storage/model"
)

const procPath = "/proc"

func (a *Adapter) readDir(path string) ([]os.DirEntry, error) {
	entries, err := a.readDirSource(path)
	if err != nil {
		return nil, err
	}
	if len(entries) > boundedfs.MaxEntries {
		return nil, fmt.Errorf("directory %s contains more than %d entries", path, boundedfs.MaxEntries)
	}
	return entries, nil
}

func (a *Adapter) readDirSource(path string) ([]os.DirEntry, error) {
	if a.ReadDir != nil {
		return a.ReadDir(path)
	}
	directory, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer directory.Close()
	entries, err := directory.ReadDir(boundedfs.MaxEntries + 1)
	if err != nil {
		return nil, err
	}
	return entries, nil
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
// for cwd/root/fd and build targets at or below the exact target. A missing or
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
	handle, err := a.scanProcessReferences(filepath.Clean(path))
	if err != nil {
		var probeErr *procProbeError
		if errors.As(err, &probeErr) && probeErr.permission {
			return unsafeApply("open_handle_probe_permission_denied", probeErr.Error())
		}
		return unsafeApply("open_handle_probe_failed", err.Error())
	}
	if handle != "" {
		return unsafeApply("open_handle_present", handle)
	}
	return model.ApplySafety{Safe: true, Code: "apply_safety_complete", Detail: "no process cwd, root, fd, or explicit build target is at or below the exact target"}
}

type procProbeError struct {
	permission bool
	detail     string
}

func (e *procProbeError) Error() string { return e.detail }

type processReferenceScanResult struct {
	detail string
	err    error
}

// scanProcessReferences takes one bounded snapshot of /proc's numeric entries
// and inspects each entry exactly once. An empty target performs the same scan
// for capability admission without comparing link destinations.
//
// A process that disappears during the scan is ordinary procfs churn and may be
// skipped. A process that still exists but denies or omits cwd/root/fd state is
// different: the adapter did not look, so the scan fails closed.
func (a *Adapter) scanProcessReferences(target string) (string, error) {
	timeout := a.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	results := make(chan processReferenceScanResult, 1)
	go func() {
		detail, err := a.scanProcessReferencesSync(target, timeout)
		results <- processReferenceScanResult{detail: detail, err: err}
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case result := <-results:
		return result.detail, result.err
	case <-timer.C:
		return "", &procProbeError{detail: fmt.Sprintf("process reference scan exceeded %s", timeout)}
	}
}

func (a *Adapter) scanProcessReferencesSync(target string, timeout time.Duration) (string, error) {
	deadline := a.probeNow().Add(timeout)
	checkDeadline := func(scope string) error {
		if !a.probeNow().Before(deadline) {
			return &procProbeError{detail: fmt.Sprintf("process reference scan exceeded %s before %s", timeout, scope)}
		}
		return nil
	}
	if err := checkDeadline(procPath); err != nil {
		return "", err
	}
	entries, err := a.readDir(procPath)
	if err != nil {
		return "", newProcProbeError(fmt.Sprintf("could not list %s: %v", procPath, err), err)
	}
	if err := checkDeadline(procPath); err != nil {
		return "", err
	}
	for _, entry := range entries {
		if _, err := strconv.Atoi(entry.Name()); err != nil {
			continue
		}
		if !entry.IsDir() {
			continue
		}
		pidDir := filepath.Join(procPath, entry.Name())
		if err := checkDeadline(pidDir); err != nil {
			return "", err
		}
		processVanished := false
		var cwd string
		for _, suffix := range []string{"cwd", "root"} {
			link := filepath.Join(pidDir, suffix)
			if err := checkDeadline(link); err != nil {
				return "", err
			}
			resolved, linkErr := a.readLink(link)
			if err := checkDeadline(link); err != nil {
				return "", err
			}
			if linkErr != nil {
				if os.IsNotExist(linkErr) {
					vanished, verifyErr := a.processVanished(pidDir)
					if verifyErr != nil {
						return "", verifyErr
					}
					if vanished {
						processVanished = true
						break
					}
				}
				return "", newProcProbeError(fmt.Sprintf("could not inspect process %s: %v", link, linkErr), linkErr)
			}
			if suffix == "cwd" {
				cwd = resolved
			}
			if target != "" && pathCoversTarget(resolved, target) {
				return "a process cwd or root is at or below the exact target", nil
			}
		}
		if processVanished {
			continue
		}
		if err := checkDeadline(filepath.Join(pidDir, "fd")); err != nil {
			return "", err
		}
		fds, fdErr := a.readDir(filepath.Join(pidDir, "fd"))
		if err := checkDeadline(filepath.Join(pidDir, "fd")); err != nil {
			return "", err
		}
		if fdErr != nil {
			if os.IsNotExist(fdErr) {
				vanished, verifyErr := a.processVanished(pidDir)
				if verifyErr != nil {
					return "", verifyErr
				}
				if vanished {
					continue
				}
			}
			return "", newProcProbeError(fmt.Sprintf("could not list process fds at %s: %v", pidDir, fdErr), fdErr)
		}
		for _, fd := range fds {
			link := filepath.Join(pidDir, "fd", fd.Name())
			if err := checkDeadline(link); err != nil {
				return "", err
			}
			resolved, linkErr := a.readLink(link)
			if err := checkDeadline(link); err != nil {
				return "", err
			}
			if linkErr != nil {
				// The descriptor may close between directory enumeration and
				// readlink. That exact descriptor then no longer holds anything.
				if os.IsNotExist(linkErr) {
					continue
				}
				return "", newProcProbeError(fmt.Sprintf("could not inspect process fd %s: %v", link, linkErr), linkErr)
			}
			if target != "" && pathCoversTarget(resolved, target) {
				return "a process has an open file descriptor at or below the exact target", nil
			}
		}
		if a.processClaims != nil {
			claimed, err := a.processClaims(pidDir, cwd, target)
			if deadlineErr := checkDeadline(pidDir); deadlineErr != nil {
				return "", deadlineErr
			}
			if err != nil {
				vanished, verifyErr := a.processVanished(pidDir)
				if verifyErr != nil {
					return "", verifyErr
				}
				if vanished {
					continue
				}
				return "", newProcProbeError(fmt.Sprintf("could not verify process metadata at %s: %v", pidDir, err), err)
			}
			if target != "" && claimed {
				return "a process working directory or explicit build target is at or below the exact target", nil
			}
		}
	}
	if err := checkDeadline(procPath); err != nil {
		return "", err
	}
	return "", nil
}

func (a *Adapter) probeNow() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

func (a *Adapter) processVanished(pidDir string) (bool, error) {
	_, err := a.readDir(pidDir)
	if err == nil {
		return false, nil
	}
	if os.IsNotExist(err) {
		return true, nil
	}
	return false, newProcProbeError(fmt.Sprintf("could not verify whether process %s still exists: %v", pidDir, err), err)
}

func newProcProbeError(detail string, err error) error {
	return &procProbeError{permission: os.IsPermission(err), detail: detail}
}

func pathCoversTarget(resolved, target string) bool {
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
	if _, err := a.scanProcessReferences(""); err != nil {
		constraints["open_handle_probe"] = contract.Constraint{Value: nil, Basis: "unknown", EvidenceKind: "unknown"}
		constraints["availability_reason"] = constraint("proc_visibility_incomplete", "implementation", "linux-proc-open-handle@4", "guarantee")
		return contract.Capability{Status: "unavailable", Executable: false, Constraints: constraints, ProbedAt: probed, ValidUntil: valid, ProbeState: "failed"}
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
			"mechanism":       "proc_cwd_root_fd_argv_build_env_plus_systemd_private_name",
			"file_scope":      "exact_path_or_ancestor",
			"directory_scope": "whole_subtree",
			"failure_mode":    "closed",
		}, "linux-proc-open-handle@4"),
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

// ProbeOpenHandles is the open-handle gate alone; see the darwin adapter.
func (a *Adapter) ProbeOpenHandles(ctx context.Context, path string, _ bool) model.ApplySafety {
	if err := ctx.Err(); err != nil {
		return unsafeApply("open_handle_probe_failed", "open-handle probe did not start before its deadline")
	}
	return a.probeOpenHandles(path)
}
