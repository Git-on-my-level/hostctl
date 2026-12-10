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
	"hostctl/internal/storage/procclaims"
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
	// A bounded ReadDir reports an empty directory as io.EOF. An exiting
	// process's /proc/<pid>/fd is empty once its files are released, and an
	// empty listing is an answer, not a failure to look.
	if errors.Is(err, io.EOF) && len(entries) == 0 {
		return []os.DirEntry{}, nil
	}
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
	// The kernel reports resolved paths, so a candidate below a symlinked
	// directory is compared in its resolved spelling as well as the planned one.
	targets, err := procclaims.Spellings(path)
	if err != nil {
		return unsafeApply("open_handle_probe_failed", err.Error())
	}
	handle, skipped, err := a.scanProcessReferences(targets)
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
	detail := "no process cwd, root, fd, or explicit build target is at or below the exact target"
	if skipped > 0 {
		detail += fmt.Sprintf("; %d processes of other users could not be read by this account and were not inspected", skipped)
	}
	return model.ApplySafety{Safe: true, Code: "apply_safety_complete", Detail: detail}
}

type procProbeError struct {
	permission bool
	// buildTool is a per-candidate refusal: another user's known build tool,
	// whose destinations this caller cannot read. It is not incomplete proc
	// visibility, and a capability probe does not record it.
	buildTool bool
	detail    string
}

func (e *procProbeError) Error() string { return e.detail }

type processReferenceScanResult struct {
	detail  string
	skipped int
	err     error
}

// scanProcessReferences takes one bounded snapshot of /proc's numeric entries
// and inspects each entry exactly once. targets are the candidate's spellings;
// none performs the same scan for capability admission without comparing link
// destinations.
//
// A process that disappears during the scan is ordinary procfs churn and may be
// skipped. A process that still exists but denies or omits cwd/root/fd state is
// different: the adapter did not look. For the caller's own process, and for
// every process when the caller is privileged, the scan fails closed. A process
// of another user that an unprivileged caller is not permitted to read is
// outside this check, as it is on Darwin: it is counted in skipped and not
// inspected, unless it is a known build tool, whose destinations cannot be
// read and which therefore refuses the candidate. Capability admission passes
// no targets and does not record that tool; the per-candidate gate still
// refuses while it is live. A build tool that has already gone is skipped, and
// an exited leader whose other tasks are still leaving gets the exit settle.
// A process that is simply running refuses at once.
func (a *Adapter) scanProcessReferences(targets []string) (string, int, error) {
	timeout := a.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	results := make(chan processReferenceScanResult, 1)
	go func() {
		detail, skipped, err := a.scanProcessReferencesSync(targets, timeout)
		results <- processReferenceScanResult{detail: detail, skipped: skipped, err: err}
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case result := <-results:
		return result.detail, result.skipped, result.err
	case <-timer.C:
		return "", 0, &procProbeError{detail: fmt.Sprintf("process reference scan exceeded %s", timeout)}
	}
}

func (a *Adapter) scanProcessReferencesSync(targets []string, timeout time.Duration) (string, int, error) {
	deadline := a.probeNow().Add(timeout)
	checkDeadline := func(scope string) error {
		if !a.probeNow().Before(deadline) {
			return &procProbeError{detail: fmt.Sprintf("process reference scan exceeded %s before %s", timeout, scope)}
		}
		return nil
	}
	if err := checkDeadline(procPath); err != nil {
		return "", 0, err
	}
	if err := a.procVisibility(); err != nil {
		return "", 0, err
	}
	entries, err := a.readDir(procPath)
	if err != nil {
		return "", 0, newProcProbeError(fmt.Sprintf("could not list %s: %v", procPath, err), err)
	}
	if err := checkDeadline(procPath); err != nil {
		return "", 0, err
	}
	skipped := 0
	for _, entry := range entries {
		if _, err := strconv.Atoi(entry.Name()); err != nil {
			continue
		}
		if !entry.IsDir() {
			continue
		}
		pidDir := filepath.Join(procPath, entry.Name())
		if err := checkDeadline(pidDir); err != nil {
			return "", 0, err
		}
		detail, err := a.inspectProcess(pidDir, targets, checkDeadline)
		if err != nil {
			var probeErr *procProbeError
			if errors.As(err, &probeErr) && probeErr.permission {
				outside, scopeErr := a.otherUserProcess(pidDir)
				if outside {
					skipped++
					continue
				}
				if buildToolRefusal(scopeErr) {
					// No candidate: the tool is not a capability fact.
					if len(targets) == 0 {
						skipped++
						continue
					}
					// One look. A process that is simply running will still
					// be running after exitSettle, and waiting for each one
					// can outlast the scan deadline and replace this refusal
					// with a timeout. Settle only an exited leader whose
					// other tasks may still be leaving.
					gone, settling, onceErr := a.processExitRace(pidDir)
					if onceErr != nil {
						return "", 0, onceErr
					}
					if gone {
						continue
					}
					if !settling {
						return "", 0, scopeErr
					}
				}
				// A process that is exiting has released its memory map, and
				// procfs then presents it as owned by root and unreadable even
				// to its own user. That is churn, not a process nobody looked
				// at, so it is skipped once it is verifiably gone.
				vanished, _, verifyErr := a.processGone(pidDir)
				if verifyErr != nil {
					return "", 0, verifyErr
				}
				if vanished {
					continue
				}
				if scopeErr != nil {
					return "", 0, scopeErr
				}
			}
			return "", 0, err
		}
		if detail != "" {
			return detail, 0, nil
		}
	}
	if err := checkDeadline(procPath); err != nil {
		return "", 0, err
	}
	return "", skipped, nil
}

// inspectProcess reads one process's cwd, root, descriptors, mappings and
// build destinations. A non-empty detail names a reference at or below a
// target. An error means the process was not fully read; a vanished or exited
// process returns neither.
func (a *Adapter) inspectProcess(pidDir string, targets []string, checkDeadline func(string) error) (string, error) {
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
			seen := ""
			if procEntryAbsent(linkErr) {
				vanished, observed, verifyErr := a.processGone(pidDir)
				seen = observed
				if verifyErr != nil {
					return "", verifyErr
				}
				if vanished {
					processVanished = true
					break
				}
			}
			return "", newProcProbeError(fmt.Sprintf("could not inspect process %s: %v%s", link, linkErr, seen), linkErr)
		}
		if suffix == "cwd" {
			cwd = resolved
		}
		if procclaims.Covers(targets, resolved) {
			return "a process cwd or root is at or below the exact target", nil
		}
	}
	if processVanished {
		return "", nil
	}
	if err := checkDeadline(filepath.Join(pidDir, "fd")); err != nil {
		return "", err
	}
	fds, fdErr := a.readDir(filepath.Join(pidDir, "fd"))
	if err := checkDeadline(filepath.Join(pidDir, "fd")); err != nil {
		return "", err
	}
	if fdErr != nil {
		seen := ""
		if procEntryAbsent(fdErr) {
			vanished, observed, verifyErr := a.processGone(pidDir)
			seen = observed
			if verifyErr != nil {
				return "", verifyErr
			}
			if vanished {
				return "", nil
			}
		}
		return "", newProcProbeError(fmt.Sprintf("could not list process fds at %s: %v%s", pidDir, fdErr, seen), fdErr)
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
			seen := ""
			if errors.Is(linkErr, syscall.ESRCH) {
				vanished, observed, verifyErr := a.processGone(pidDir)
				seen = observed
				if verifyErr != nil {
					return "", verifyErr
				}
				if vanished {
					processVanished = true
					break
				}
			}
			return "", newProcProbeError(fmt.Sprintf("could not inspect process fd %s: %v%s", link, linkErr, seen), linkErr)
		}
		if procclaims.Covers(targets, resolved) {
			return "a process has an open file descriptor at or below the exact target", nil
		}
	}
	if processVanished {
		return "", nil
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
		seen := ""
		if procEntryAbsent(mapsErr) {
			vanished, observed, verifyErr := a.processGone(pidDir)
			seen = observed
			if verifyErr != nil {
				return "", verifyErr
			}
			if vanished {
				return "", nil
			}
		}
		return "", newProcProbeError(fmt.Sprintf("could not read process mappings at %s: %v%s", mapsPath, mapsErr, seen), mapsErr)
	}
	if mappingsCoverTarget(maps, targets) {
		return "a process has a file mapped into memory at or below the exact target", nil
	}
	if a.processClaims != nil {
		claimed, err := a.processClaims(pidDir, cwd, targets)
		if deadlineErr := checkDeadline(pidDir); deadlineErr != nil {
			return "", deadlineErr
		}
		if err != nil {
			vanished, seen, verifyErr := a.processGone(pidDir)
			if verifyErr != nil {
				return "", verifyErr
			}
			if vanished {
				return "", nil
			}
			return "", newProcProbeError(fmt.Sprintf("could not verify process metadata at %s: %v%s", pidDir, err, seen), err)
		}
		if len(targets) != 0 && claimed {
			return "a process working directory or explicit build target is at or below the exact target", nil
		}
	}
	return "", nil
}

// otherUserProcess reports whether a process the caller was not permitted to
// read is outside this check: the caller is unprivileged, the kernel presents
// the process as owned by another user, and it is not a known build tool. A
// privileged caller reads every process, so nothing is outside its check. The
// caller's own process stays inside it, so its unreadable state refuses. A
// build tool of another user refuses because the directory it writes to is
// named in arguments this caller cannot read.
func (a *Adapter) otherUserProcess(pidDir string) (bool, error) {
	euid := os.Geteuid()
	if a.EUID != nil {
		euid = a.EUID()
	}
	if euid == 0 {
		return false, nil
	}
	owner := procclaims.ProcFSOwner
	if a.ProcOwner != nil {
		owner = a.ProcOwner
	}
	uid, err := owner(pidDir)
	if err != nil || uid == euid {
		return false, nil
	}
	stat, err := a.readProcFile(filepath.Join(pidDir, "stat"))
	if err != nil {
		return false, nil
	}
	command, ok := processCommand(stat)
	if !ok {
		return false, &procProbeError{detail: fmt.Sprintf("process state at %s is malformed", pidDir)}
	}
	if err := procclaims.OtherUserCommand(command); err != nil {
		return false, &procProbeError{permission: true, buildTool: true, detail: fmt.Sprintf("could not inspect process %s (%s) of user %d: %v", pidDir, command, uid, err)}
	}
	return true, nil
}

// buildToolRefusal reports the per-candidate refusal for another user's known
// build tool. A malformed process state is a different error and stays inside
// the check.
func buildToolRefusal(err error) bool {
	var probeErr *procProbeError
	return errors.As(err, &probeErr) && probeErr.buildTool
}

// processCommand is the kernel's short command name from a /proc/<pid>/stat
// record: the text between the first "(" and the last ")".
func processCommand(stat []byte) (string, bool) {
	record := string(stat)
	start, end := strings.IndexByte(record, '('), strings.LastIndexByte(record, ')')
	if start < 0 || end <= start {
		return "", false
	}
	return record[start+1 : end], true
}

func (a *Adapter) probeNow() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

// procVisibility proves that listing /proc names every process. A procfs
// mounted with hidepid (noaccess, invisible or ptraceable) hides or omits
// processes the caller cannot ptrace. Whether a capability lifts that for
// every process depends on user-namespace ancestry that procfs files cannot
// prove, so any hidepid restriction makes the view incomplete: an empty
// answer from it means "did not look", not "nothing is using this".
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
	if restricted {
		return &procProbeError{detail: "/proc is mounted with hidepid; processes this caller cannot ptrace are not visible"}
	}
	return nil
}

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

// exitSettle bounds how long the scan waits for a process that looks like it
// is exiting to reach a verifiable state. A process in exit releases its
// memory (empty argv, unreadable environ) before it becomes a zombie; the
// gap is normally microseconds, but on a CPU-starved host an exiting process
// or its last threads can wait hundreds of milliseconds to be scheduled: with
// 100ms, a stress run measured exits still settling at the bound, and none
// at 500ms. After this bound the process refuses.
const (
	exitSettle     = 500 * time.Millisecond
	exitSettlePoll = 5 * time.Millisecond
)

// processExitRace reports whether a process that denied a read has already
// gone, or is an exited leader whose other tasks may still be releasing its
// descriptors. Any other live state is a running process: waiting exitSettle
// does not change the refusal, and the caller returns it without sleeping.
func (a *Adapter) processExitRace(pidDir string) (gone, settling bool, err error) {
	gone, live, observed, err := a.processGoneOnce(pidDir)
	if err != nil || gone || !live {
		return gone, false, err
	}
	return false, strings.HasPrefix(observed, exitedLeaderPrefix), nil
}

// processGone reports whether a process whose state could not be read holds
// nothing: it has vanished from /proc, or it is an exited process awaiting
// its parent's wait (state Z or X) whose only task is its leader. Such a
// zombie has released its descriptors, working directory, root and memory
// map, which is why those reads fail or come back empty. A zombie leader with
// other tasks is not gone: those threads still share its descriptor table.
// Both it and a process still running are re-checked for at most exitSettle
// in case they are mid-exit, and stay indeterminate after that; any read
// error is indeterminate.
func (a *Adapter) processGone(pidDir string) (bool, string, error) {
	started := a.probeNow()
	for {
		gone, live, observed, err := a.processGoneOnce(pidDir)
		if gone || err != nil {
			return gone, "", err
		}
		waited := a.probeNow().Sub(started)
		if !live {
			return false, "; it is " + observed, nil
		}
		if waited >= exitSettle {
			return false, fmt.Sprintf("; it was still %s after %s", observed, waited.Round(time.Millisecond)), nil
		}
		time.Sleep(exitSettlePoll)
	}
}

// processGoneOnce returns live=true only when the process could still be on
// its way to exit: it is in a running state, or it is an exited leader whose
// other tasks have not finished exiting. observed describes what it saw
// when the process is not gone, for the refusal's detail.
func (a *Adapter) processGoneOnce(pidDir string) (gone, live bool, observed string, err error) {
	_, err = a.readDir(pidDir)
	if procEntryAbsent(err) {
		return true, false, "", nil
	}
	if err != nil {
		return false, false, "", newProcProbeError(fmt.Sprintf("could not verify whether process %s still exists: %v", pidDir, err), err)
	}
	stat, err := a.readProcFile(filepath.Join(pidDir, "stat"))
	if procEntryAbsent(err) {
		return true, false, "", nil
	}
	if err != nil {
		return false, false, "", newProcProbeError(fmt.Sprintf("could not read process state at %s: %v", pidDir, err), err)
	}
	state, ok := processState(stat)
	if !ok {
		return false, false, "", &procProbeError{detail: fmt.Sprintf("process state at %s is malformed", pidDir)}
	}
	if state != "Z" && state != "X" {
		return false, true, "in state " + state, nil
	}
	tasks, err := a.readDir(filepath.Join(pidDir, "task"))
	if procEntryAbsent(err) {
		return true, false, "", nil
	}
	if err != nil {
		return false, false, "", newProcProbeError(fmt.Sprintf("could not list tasks of exited process %s: %v", pidDir, err), err)
	}
	if len(tasks) == 1 && tasks[0].Name() == filepath.Base(pidDir) {
		return true, false, "", nil
	}
	// A leader that has exited while other tasks remain is what exit_group
	// looks like while the kernel tears down a multi-threaded process's other
	// threads, so it settles like a running process. Threads still there
	// after exitSettle may share its descriptors, and refuse.
	return false, true, fmt.Sprintf("%s (state %s) with %d tasks", exitedLeaderPrefix, state, len(tasks)), nil
}

// exitedLeaderPrefix is the processGoneOnce observation for a zombie leader
// whose other tasks have not finished exiting. processExitRace treats only
// that observation as an exit race.
const exitedLeaderPrefix = "an exited leader"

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
		// No target: verify that this process can read proc. Another user's
		// build tool is not incomplete proc visibility; the per-candidate
		// gate refuses for it.
		if _, _, err := a.scanProcessReferences(nil); err != nil {
			unknown := contract.Constraint{Value: nil, Basis: "unknown", EvidenceKind: "unknown"}
			applyConstraints["open_handle_probe"], worktreeConstraints["open_handle_probe"] = unknown, unknown
			status, state, reason, evidence = "unavailable", "failed", "proc_visibility_incomplete", "linux-proc-open-handle@7"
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
		"mechanism":        "proc_cwd_root_fd_maps_argv_build_env_plus_systemd_private_name",
		"file_scope":       "exact_path_or_ancestor",
		"directory_scope":  "whole_subtree",
		"process_scope":    "every_pid_in_proc_one_snapshot_vanished_or_exited_single_task_pids_skipped_unreadable_pids_refuse_except_other_user_pids_for_unprivileged_caller",
		"other_user_scope": "unprivileged_caller_skips_unreadable_other_user_pids_known_build_tool_refuses_privileged_caller_inspects_all",
		"path_namespace":   "paths_as_resolved_in_hostctl_mount_namespace",
		"proc_visibility":  "hidepid_restricted_proc_refuses",
		"failure_mode":     "closed",
	}, "implementation", "linux-proc-open-handle@7", "guarantee")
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
// /proc/<pid>/maps table is at or below one of the candidate's spellings. Each line is
// "address perms offset dev inode [pathname]"; the kernel escapes a newline in
// the pathname as \012 and appends " (deleted)" to an unlinked file. Both the
// raw and the unescaped, suffix-stripped forms are compared, so neither
// decoration can hide a match.
func mappingsCoverTarget(maps []byte, targets []string) bool {
	for _, line := range strings.Split(string(maps), "\n") {
		path, ok := mappingPath(line)
		if !ok {
			continue
		}
		candidates := []string{path, strings.ReplaceAll(path, `\012`, "\n")}
		for _, candidate := range candidates {
			if procclaims.Covers(targets, candidate) || procclaims.Covers(targets, strings.TrimSuffix(candidate, " (deleted)")) {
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
