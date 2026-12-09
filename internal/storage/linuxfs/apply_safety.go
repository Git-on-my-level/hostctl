package linuxfs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"hostctl/internal/boundedfs"
	"hostctl/internal/contract"
	"hostctl/internal/storage/darwinapfs"
	"hostctl/internal/storage/model"
	"hostctl/internal/vcs/gittool"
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
	if err := a.procVisibility(); err != nil {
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
				if procEntryAbsent(linkErr) {
					vanished, verifyErr := a.processGone(pidDir)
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
			if procEntryAbsent(fdErr) {
				vanished, verifyErr := a.processGone(pidDir)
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
				// ENOENT is this descriptor closing between enumeration and
				// readlink; it no longer holds anything. ESRCH is the task
				// being torn down. The kernel drops the memory map before it
				// closes files, so an empty maps read cannot stand in for a
				// descriptor the scan did not see. Skip that hold only once
				// the process is a single-task zombie, as cwd, root, and maps do.
				if os.IsNotExist(linkErr) {
					continue
				}
				if errors.Is(linkErr, syscall.ESRCH) {
					vanished, verifyErr := a.processGone(pidDir)
					if verifyErr != nil {
						return "", verifyErr
					}
					if vanished {
						processVanished = true
						break
					}
				}
				return "", newProcProbeError(fmt.Sprintf("could not inspect process fd %s: %v", link, linkErr), linkErr)
			}
			if target != "" && pathCoversTarget(resolved, target) {
				return "a process has an open file descriptor at or below the exact target", nil
			}
		}
		if processVanished {
			continue
		}
		mapsPath := filepath.Join(pidDir, "maps")
		if err := checkDeadline(mapsPath); err != nil {
			return "", err
		}
		maps, mapsErr := a.readProcFile(mapsPath)
		if err := checkDeadline(mapsPath); err != nil {
			return "", err
		}
		if mapsErr != nil {
			if procEntryAbsent(mapsErr) {
				vanished, verifyErr := a.processGone(pidDir)
				if verifyErr != nil {
					return "", verifyErr
				}
				if vanished {
					continue
				}
			}
			return "", newProcProbeError(fmt.Sprintf("could not read process mappings at %s: %v", mapsPath, mapsErr), mapsErr)
		}
		if target != "" && mappingsCoverTarget(maps, target) {
			return "a process has a file mapped into memory at or below the exact target", nil
		}
		if a.processClaims != nil {
			claimed, err := a.processClaims(pidDir, cwd, target)
			if deadlineErr := checkDeadline(pidDir); deadlineErr != nil {
				return "", deadlineErr
			}
			if err != nil {
				vanished, verifyErr := a.processGone(pidDir)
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

// procVisibility proves that listing /proc names every process. A procfs
// mounted with hidepid (noaccess, invisible or ptraceable) omits or hides
// other users' processes from a caller without CAP_SYS_PTRACE, so an empty
// answer from such a view means "did not look", not "nothing is using this".
func (a *Adapter) procVisibility() error {
	if a.ProcVisibility != nil {
		return a.ProcVisibility()
	}
	mountinfo, err := a.readProcFile("/proc/self/mountinfo")
	if err != nil {
		return newProcProbeError(fmt.Sprintf("could not read the /proc mount options: %v", err), err)
	}
	restricted, err := procHidesProcesses(mountinfo)
	if err != nil {
		return &procProbeError{detail: err.Error()}
	}
	if !restricted {
		return nil
	}
	status, err := a.readProcFile("/proc/self/status")
	if err != nil {
		return newProcProbeError(fmt.Sprintf("could not read this process's capabilities: %v", err), err)
	}
	privileged, err := hasCapability(status, capSysPtrace)
	if err != nil {
		return &procProbeError{detail: err.Error()}
	}
	if !privileged {
		return &procProbeError{detail: "/proc is mounted with hidepid and this process lacks CAP_SYS_PTRACE; other users' processes are not visible"}
	}
	// The kernel checks CAP_SYS_PTRACE against each target's user namespace.
	// A capability held in a nested user namespace does not reach processes
	// outside it, so the bypass counts only in the initial user namespace.
	uidMap, err := a.readProcFile("/proc/self/uid_map")
	if err != nil {
		return newProcProbeError(fmt.Sprintf("could not read this process's user namespace mapping: %v", err), err)
	}
	if !initialUserNamespace(uidMap) {
		return &procProbeError{detail: "/proc is mounted with hidepid and CAP_SYS_PTRACE is held only in a nested user namespace; processes outside it are not visible"}
	}
	return nil
}

// initialUserNamespace reports whether a /proc/self/uid_map is the identity
// map of the initial user namespace: exactly one full-range 0 0 4294967295.
func initialUserNamespace(uidMap []byte) bool {
	lines := strings.Split(strings.TrimSpace(string(uidMap)), "\n")
	if len(lines) != 1 {
		return false
	}
	fields := strings.Fields(lines[0])
	return len(fields) == 3 && fields[0] == "0" && fields[1] == "0" && fields[2] == "4294967295"
}

const capSysPtrace = 19

// procHidesProcesses reads the topmost procfs mounted at /proc and reports
// whether its hidepid option restricts what an unprivileged caller sees.
func procHidesProcesses(mountinfo []byte) (bool, error) {
	found := false
	restricted := false
	for _, line := range strings.Split(string(mountinfo), "\n") {
		fields := strings.Fields(line)
		separator := -1
		for i, field := range fields {
			if field == "-" {
				separator = i
				break
			}
		}
		if separator < 6 || len(fields) < separator+4 || fields[4] != procPath || fields[separator+1] != "proc" {
			continue
		}
		found, restricted = true, false
		for _, option := range strings.Split(fields[separator+3], ",") {
			value, ok := strings.CutPrefix(option, "hidepid=")
			if !ok {
				continue
			}
			switch value {
			case "0", "off":
				restricted = false
			case "1", "2", "4", "noaccess", "invisible", "ptraceable":
				restricted = true
			default:
				return false, fmt.Errorf("unrecognised procfs hidepid value %q", value)
			}
		}
	}
	if !found {
		return false, fmt.Errorf("no procfs is mounted at %s in this mount namespace", procPath)
	}
	return restricted, nil
}

// hasCapability reads the effective capability set from /proc/self/status.
func hasCapability(status []byte, capability uint) (bool, error) {
	for _, line := range strings.Split(string(status), "\n") {
		value, ok := strings.CutPrefix(line, "CapEff:")
		if !ok {
			continue
		}
		mask, err := strconv.ParseUint(strings.TrimSpace(value), 16, 64)
		if err != nil {
			return false, fmt.Errorf("malformed CapEff in /proc/self/status")
		}
		return mask&(1<<capability) != 0, nil
	}
	return false, fmt.Errorf("/proc/self/status has no CapEff line")
}

// exitSettle bounds how long the scan waits for a process that looks like it
// is exiting to reach a verifiable state. A process in exit releases its
// memory (empty argv, unreadable environ) before it becomes a zombie; the
// gap is normally microseconds. After this bound the process refuses.
const (
	exitSettle     = 100 * time.Millisecond
	exitSettlePoll = 5 * time.Millisecond
)

// processGone reports whether a process whose state could not be read holds
// nothing: it has vanished from /proc, or it is an exited process awaiting
// its parent's wait (state Z or X) whose only task is its leader. Such a
// zombie has released its descriptors, working directory, root and memory
// map, which is why those reads fail or come back empty. A zombie leader with
// live threads is not gone: those threads still share its descriptor table,
// so that case stays indeterminate. A process still running is re-checked
// for at most exitSettle in case it is mid-exit; any read error is
// indeterminate.
func (a *Adapter) processGone(pidDir string) (bool, error) {
	started := a.probeNow()
	for {
		gone, live, err := a.processGoneOnce(pidDir)
		if gone || err != nil || !live {
			return gone, err
		}
		if a.probeNow().Sub(started) >= exitSettle {
			return false, nil
		}
		time.Sleep(exitSettlePoll)
	}
}

// processGoneOnce returns live=true only when the process is in a running
// state and could still be on its way to exit.
func (a *Adapter) processGoneOnce(pidDir string) (gone, live bool, err error) {
	_, err = a.readDir(pidDir)
	if procEntryAbsent(err) {
		return true, false, nil
	}
	if err != nil {
		return false, false, newProcProbeError(fmt.Sprintf("could not verify whether process %s still exists: %v", pidDir, err), err)
	}
	stat, err := a.readProcFile(filepath.Join(pidDir, "stat"))
	if procEntryAbsent(err) {
		return true, false, nil
	}
	if err != nil {
		return false, false, newProcProbeError(fmt.Sprintf("could not read process state at %s: %v", pidDir, err), err)
	}
	state, ok := processState(stat)
	if !ok {
		return false, false, &procProbeError{detail: fmt.Sprintf("process state at %s is malformed", pidDir)}
	}
	if state != "Z" && state != "X" {
		return false, true, nil
	}
	tasks, err := a.readDir(filepath.Join(pidDir, "task"))
	if procEntryAbsent(err) {
		return true, false, nil
	}
	if err != nil {
		return false, false, newProcProbeError(fmt.Sprintf("could not list tasks of exited process %s: %v", pidDir, err), err)
	}
	return len(tasks) == 1 && tasks[0].Name() == filepath.Base(pidDir), false, nil
}

// procEntryAbsent is true when a /proc read failed because the process has
// gone: ENOENT once its entry is removed, ESRCH while it is being torn down.
func procEntryAbsent(err error) bool {
	return err != nil && (os.IsNotExist(err) || errors.Is(err, syscall.ESRCH))
}

// processState returns the state field of a /proc/<pid>/stat record. The
// command name in parentheses may itself contain spaces and parentheses, so
// the state is the first field after the last ')'.
func processState(stat []byte) (string, bool) {
	text := string(stat)
	end := strings.LastIndexByte(text, ')')
	if end < 0 {
		return "", false
	}
	fields := strings.Fields(text[end+1:])
	if len(fields) == 0 || len(fields[0]) != 1 {
		return "", false
	}
	return fields[0], true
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

// applyCapabilities projects class_apply and worktree_reclaim. Both depend on
// the same two facts: the system Git the shared gates execute is a usable
// executable, and a complete /proc scan is possible for this process. Either
// failing makes both unavailable, because every apply-time gate would refuse.
func (a *Adapter) applyCapabilities(probed, valid string) (contract.Capability, contract.Capability) {
	applyConstraints := linuxApplyBaselineConstraints()
	worktreeConstraints := linuxWorktreeReclaimConstraints()
	toolEvidence := "linux-apply-tool-path-probe@1:system-git"
	tool := constraint([]string{gittool.Path}, "probe", toolEvidence, "direct")
	applyConstraints["apply_probe_tools"], worktreeConstraints["apply_probe_tools"] = tool, tool
	status, state, reason, evidence := "supported", "complete", "", ""
	ctx, cancel := context.WithTimeout(context.Background(), a.timeout())
	toolErr := a.applyToolProbe()(ctx, gittool.Path)
	timedOut := ctx.Err() != nil
	cancel()
	switch {
	case timedOut:
		status, state, reason, evidence = "unavailable", "timeout", "system_git_probe_timeout", toolEvidence+"-timeout"
	case toolErr != nil:
		reason = "system_git_probe_failed"
		if errors.Is(toolErr, fs.ErrNotExist) {
			reason = "system_git_missing"
		} else if errors.Is(toolErr, fs.ErrPermission) {
			reason = "system_git_permission_denied"
		}
		status, state, evidence = "unavailable", "failed", toolEvidence+"-"+reason
	}
	if status == "supported" {
		if _, err := a.scanProcessReferences(""); err != nil {
			unknown := contract.Constraint{Value: nil, Basis: "unknown", EvidenceKind: "unknown"}
			applyConstraints["open_handle_probe"], worktreeConstraints["open_handle_probe"] = unknown, unknown
			status, state, reason, evidence = "unavailable", "failed", "proc_visibility_incomplete", "linux-proc-open-handle@5"
		}
	}
	if status != "supported" {
		why := constraint(reason, "probe", evidence, "direct")
		applyConstraints["availability_reason"], worktreeConstraints["availability_reason"] = why, why
	}
	executable := status == "supported"
	return contract.Capability{Status: status, Executable: executable, Constraints: applyConstraints, ProbedAt: probed, ValidUntil: valid, ProbeState: state},
		contract.Capability{Status: status, Executable: executable, Constraints: worktreeConstraints, ProbedAt: probed, ValidUntil: valid, ProbeState: state}
}

func linuxOpenHandleConstraint() contract.Constraint {
	return constraint(map[string]any{
		"mechanism":       "proc_cwd_root_fd_maps_argv_build_env_plus_systemd_private_name",
		"file_scope":      "exact_path_or_ancestor",
		"directory_scope": "whole_subtree",
		"process_scope":   "every_pid_in_proc_one_snapshot_vanished_or_exited_single_task_pids_skipped_unreadable_pids_refuse",
		"path_namespace":  "paths_as_resolved_in_hostctl_mount_namespace",
		"proc_visibility": "hidepid_restricted_proc_refuses_unless_CAP_SYS_PTRACE_in_initial_user_namespace",
		"failure_mode":    "closed",
	}, "implementation", "linux-proc-open-handle@5", "guarantee")
}

func linuxApplyBaselineConstraints() map[string]contract.Constraint {
	impl := func(value any, evidence string) contract.Constraint {
		return constraint(value, "implementation", evidence, "guarantee")
	}
	constraints := map[string]contract.Constraint{
		"target_identity":        impl("lstat_device_inode", "linux-fs-target-identity@1"),
		"filesystem_boundary":    impl("lstat_device", "linux-fs-filesystem-boundary@1"),
		"open_handle_probe":      linuxOpenHandleConstraint(),
		"reclaim_recoverability": impl("unlink_no_rollback", "linux-unlink@1"),
		"lock_coverage":          impl("exclusive_preprovisioned_nonblocking_class_lock", "hostctl-storage-exclusive-flock@1"),
	}
	for name, value := range darwinapfs.GitContentProbeConstraints() {
		constraints[name] = value
	}
	return constraints
}

// linuxWorktreeReclaimConstraints is the apply baseline plus the shared
// destroy-scope gates, exactly as the Darwin projection composes them.
func linuxWorktreeReclaimConstraints() map[string]contract.Constraint {
	constraints := linuxApplyBaselineConstraints()
	for name, value := range darwinapfs.WorktreeReclaimConstraints() {
		constraints[name] = value
	}
	constraints["ignored_content_admission"] = constraint("native_git_allowlist_credentials_fresh_primary_copy_max_256_MiB_explicit_ephemeral_ignored_disposal_two_minute_deadline_read_only", "implementation", "native-git-ignored-admission@2", "guarantee")
	return constraints
}

// maxProcMapsBytes bounds one process's mapping table. A larger table is not
// truncated into a partial answer: the scan refuses.
const maxProcMapsBytes = 64 << 20

func (a *Adapter) readProcFile(path string) ([]byte, error) {
	if a.ReadProcFile != nil {
		return a.ReadProcFile(path)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxProcMapsBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxProcMapsBytes {
		return nil, fmt.Errorf("%s exceeds %d bytes", path, maxProcMapsBytes)
	}
	return data, nil
}

// mappingsCoverTarget reports whether any file-backed mapping in a
// /proc/<pid>/maps table is at or below target. Each line is
// "address perms offset dev inode [pathname]"; the kernel escapes a newline in
// the pathname as \012 and appends " (deleted)" to an unlinked file. Both the
// raw and the unescaped, suffix-stripped forms are compared, so neither
// decoration can hide a match.
func mappingsCoverTarget(maps []byte, target string) bool {
	for _, line := range strings.Split(string(maps), "\n") {
		path, ok := mappingPath(line)
		if !ok {
			continue
		}
		candidates := []string{path, strings.ReplaceAll(path, `\012`, "\n")}
		for _, candidate := range candidates {
			if pathCoversTarget(candidate, target) || pathCoversTarget(strings.TrimSuffix(candidate, " (deleted)"), target) {
				return true
			}
		}
	}
	return false
}

func mappingPath(line string) (string, bool) {
	rest := line
	for field := 0; field < 5; field++ {
		rest = strings.TrimLeft(rest, " \t")
		end := strings.IndexAny(rest, " \t")
		if end < 0 {
			return "", false
		}
		rest = rest[end:]
	}
	rest = strings.TrimLeft(rest, " \t")
	if !strings.HasPrefix(rest, "/") {
		return "", false
	}
	return rest, true
}
