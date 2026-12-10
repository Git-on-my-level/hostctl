package linuxfs

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"hostctl/internal/contract"
	"hostctl/internal/storage/model"
)

// otherUserProc is a fake /proc holding the caller's readable pid 8 and pid 7,
// whose cwd the caller is not permitted to read. owner is the user procfs presents for pid
// 7, command its short name, and euid the caller.
func otherUserProc(t *testing.T, euid, owner int, command string) *Adapter {
	t.Helper()
	a := New()
	a.ProcVisibility = visibleProc
	a.ApplyToolProbe = func(context.Context, string) error { return nil }
	a.processClaims = nil
	a.EUID = func() int { return euid }
	a.ProcOwner = func(pidDir string) (int, error) {
		if pidDir == "/proc/7" {
			return owner, nil
		}
		return euid, nil
	}
	a.ReadDir = func(path string) ([]os.DirEntry, error) {
		if path == procPath {
			return []os.DirEntry{fakeDir("7"), fakeDir("8")}, nil
		}
		return []os.DirEntry{}, nil
	}
	a.ReadLink = func(path string) (string, error) {
		if strings.HasPrefix(path, "/proc/7/") {
			return "", os.ErrPermission
		}
		return "/unrelated", nil
	}
	a.ReadProcFile = func(path string) ([]byte, error) {
		if path == "/proc/7/stat" {
			return []byte("7 (" + command + ") S 1 7 7 0 -1"), nil
		}
		return nil, nil
	}
	return a
}

// An unprivileged caller cannot read another user's process. Such a process is
// outside the check, as on Darwin, and the verdict says how many were not read.
func TestUnprivilegedScanSkipsAnotherUsersUnreadableProcess(t *testing.T) {
	for name, owner := range map[string]int{"root": 0, "another account": 1001} {
		t.Run(name, func(t *testing.T) {
			a := otherUserProc(t, 1000, owner, "systemd")
			if verdict := a.ProbeApplySafety(t.TempDir()); !verdict.Safe || verdict.Code != "apply_safety_complete" {
				t.Fatalf("another user's unreadable process refused the target: %+v", verdict)
			}
			verdict := a.ProbeOpenHandles(context.Background(), t.TempDir(), true)
			if !verdict.Safe {
				t.Fatalf("open-handle verdict = %+v", verdict)
			}
			if !strings.Contains(verdict.Detail, "1 processes of other users could not be read") {
				t.Fatalf("the verdict does not say what was not inspected: %q", verdict.Detail)
			}
		})
	}
}

// Everything that keeps an unreadable process inside the check still refuses.
func TestUnreadableProcessInsideTheCheckStillRefuses(t *testing.T) {
	cases := map[string]*Adapter{
		// The caller's own process, including one procfs presents as the caller's.
		"own process": otherUserProc(t, 1000, 1000, "sleep"),
		// A privileged caller is permitted to read everything, so a denial is a fault.
		"privileged caller": otherUserProc(t, 0, 1001, "sleep"),
		// A build tool writes where its arguments say, and those cannot be read.
		"another user's cargo": otherUserProc(t, 1000, 0, "cargo"),
		"another user's make":  otherUserProc(t, 1000, 1001, "make"),
	}
	unknownOwner := otherUserProc(t, 1000, 0, "sleep")
	unknownOwner.ProcOwner = func(string) (int, error) { return 0, errors.New("owner unavailable") }
	cases["owner unknown"] = unknownOwner
	unknownCommand := otherUserProc(t, 1000, 0, "sleep")
	unknownCommand.ReadProcFile = func(string) ([]byte, error) { return nil, os.ErrPermission }
	cases["command unreadable"] = unknownCommand
	for name, a := range cases {
		t.Run(name, func(t *testing.T) {
			verdict := a.ProbeApplySafety(t.TempDir())
			if verdict.Safe || verdict.Code != "open_handle_probe_permission_denied" {
				t.Fatalf("verdict = %+v", verdict)
			}
		})
	}
}

// A reference the caller can read refuses whoever owns the other processes.
func TestOtherUserScopeDoesNotHideAReadableReference(t *testing.T) {
	target := t.TempDir()
	a := otherUserProc(t, 1000, 0, "systemd")
	a.ReadLink = func(path string) (string, error) {
		if strings.HasPrefix(path, "/proc/7/") {
			return "", os.ErrPermission
		}
		if path == "/proc/8/cwd" {
			return target, nil
		}
		return "/unrelated", nil
	}
	if verdict := a.ProbeApplySafety(target); verdict.Safe || verdict.Code != "open_handle_present" {
		t.Fatalf("verdict = %+v", verdict)
	}
}

// The capability is what made every removal refuse for an ordinary account:
// one unreadable root process made class_apply and worktree_reclaim
// unavailable.
func TestApplyCapabilitiesSupportedForAnUnprivilegedCaller(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	observation := &model.Observation{CapacityReference: "1:0", AllocationUnit: 4096, Facts: map[string]model.Fact{"shared_free_pool": {Known: true, Value: false, Evidence: "x", ProbeState: "complete"}}}
	project := func(t *testing.T, a *Adapter) contract.CapabilitySet {
		t.Helper()
		a.Now = func() time.Time { return now }
		set := a.Capabilities(observation, nil, now)
		if err := contract.ValidateCapabilities(set, contract.StorageBaselines, now); err != nil {
			t.Fatal(err)
		}
		return set
	}
	set := project(t, otherUserProc(t, 1000, 0, "systemd"))
	for _, name := range []string{"class_apply", "worktree_reclaim"} {
		c := set[name]
		if c.Status != "supported" || !c.Executable {
			t.Fatalf("%s = %+v", name, c)
		}
		scope := c.Constraints["open_handle_probe"].Value.(map[string]any)
		if scope["other_user_scope"] == nil || scope["failure_mode"] != "closed" {
			t.Fatalf("%s open-handle scope = %+v", name, scope)
		}
	}
	own := project(t, otherUserProc(t, 1000, 1000, "sleep"))
	if c := own["class_apply"]; c.Status != "unavailable" || c.Constraints["availability_reason"].Value != "proc_visibility_incomplete" {
		t.Fatalf("an unreadable own process left class_apply %+v", c)
	}
}

// A live build tool of another user refuses the candidate whose destination
// it might be writing, and that is the whole of the rule. The capability
// probe has no candidate: recording the tool makes class_apply unavailable
// for its validity window after the tool has gone. Darwin leaves the same
// process to the per-target gate.
func TestCapabilityProbeIgnoresAnotherUsersLiveBuildTool(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	observation := &model.Observation{CapacityReference: "1:0", AllocationUnit: 4096, Facts: map[string]model.Fact{"shared_free_pool": {Known: true, Value: false, Evidence: "x", ProbeState: "complete"}}}
	for _, command := range []string{"git", "go", "make", "cargo"} {
		t.Run(command, func(t *testing.T) {
			a := otherUserProc(t, 1000, 0, command)
			a.Now = func() time.Time { return now }
			started := time.Now()
			set := a.Capabilities(observation, nil, now)
			if elapsed := time.Since(started); elapsed >= exitSettle {
				t.Fatalf("capability probe waited on a live %s for %s", command, elapsed)
			}
			if err := contract.ValidateCapabilities(set, contract.StorageBaselines, now); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"class_apply", "worktree_reclaim"} {
				c := set[name]
				if c.Status != "supported" || !c.Executable || c.ProbeState != "complete" {
					t.Fatalf("%s = %+v", name, c)
				}
				if c.Constraints["open_handle_probe"].Basis != "implementation" || c.Constraints["availability_reason"].Value != nil {
					t.Fatalf("%s recorded the build tool as incomplete proc visibility: %+v", name, c.Constraints)
				}
			}
			verdict := a.ProbeOpenHandles(context.Background(), t.TempDir(), true)
			if verdict.Safe || verdict.Code != "open_handle_probe_permission_denied" || !strings.Contains(verdict.Detail, "known build process") {
				t.Fatalf("per-candidate verdict = %+v", verdict)
			}
		})
	}
}

// Several live build tools of other users are ordinary on a shared host.
// Each one is already classified, and waiting exitSettle for a process that
// is simply running turns the refusal into a scan timeout.
func TestLiveBuildToolsDoNotStallTheScan(t *testing.T) {
	commands := []string{"git", "go", "make", "cargo", "rustc", "ninja"}
	a := otherUserProc(t, 1000, 0, "git")
	frozen := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	// probeNow does not advance, so an exit-settle loop never finishes and
	// the wall-clock scan deadline wins. A running build tool must refuse
	// before that.
	a.Now = func() time.Time { return frozen }
	a.Timeout = time.Second
	a.ProcOwner = func(pidDir string) (int, error) {
		if pidDir == "/proc/8" {
			return 1000, nil
		}
		return 0, nil
	}
	a.ReadDir = func(path string) ([]os.DirEntry, error) {
		if path != procPath {
			return []os.DirEntry{}, nil
		}
		entries := make([]os.DirEntry, 0, len(commands)+1)
		for i := range commands {
			entries = append(entries, fakeDir(strconv.Itoa(i+1)))
		}
		entries = append(entries, fakeDir("8"))
		return entries, nil
	}
	a.ReadLink = func(path string) (string, error) {
		if strings.HasPrefix(path, "/proc/8/") {
			return "/unrelated", nil
		}
		return "", os.ErrPermission
	}
	a.ReadProcFile = func(path string) ([]byte, error) {
		if !strings.HasSuffix(path, "/stat") {
			return nil, nil
		}
		pid := strings.TrimSuffix(strings.TrimPrefix(path, "/proc/"), "/stat")
		for i, command := range commands {
			if pid == strconv.Itoa(i+1) {
				return []byte(pid + " (" + command + ") S 1 " + pid + " " + pid + " 0 -1"), nil
			}
		}
		return []byte("8 (sleep) S 1 8 8 0 -1"), nil
	}
	started := time.Now()
	verdict := a.ProbeOpenHandles(context.Background(), t.TempDir(), true)
	if elapsed := time.Since(started); elapsed >= exitSettle {
		t.Fatalf("live build tools stalled the scan for %s: %+v", elapsed, verdict)
	}
	if verdict.Safe || verdict.Code != "open_handle_probe_permission_denied" || !strings.Contains(verdict.Detail, "known build process") || strings.Contains(verdict.Detail, "exceeded") {
		t.Fatalf("verdict = %+v", verdict)
	}
}

// An exiting process releases its memory map before its files, and procfs
// then presents it as root-owned and unreadable even to its own user. A git or
// make that exits during the scan must not refuse the target.
func TestScanSkipsAProcessThatDeniedAReadAndThenExited(t *testing.T) {
	gone := func(a *Adapter) {
		readDir := a.ReadDir
		a.ReadDir = func(path string) ([]os.DirEntry, error) {
			if strings.HasPrefix(path, "/proc/7") {
				return nil, os.ErrNotExist
			}
			return readDir(path)
		}
	}
	ownerGone := otherUserProc(t, 1000, 0, "git")
	ownerGone.ProcOwner = func(string) (int, error) { return 0, os.ErrNotExist }
	gone(ownerGone)
	buildTool := otherUserProc(t, 1000, 0, "git")
	gone(buildTool)
	for name, a := range map[string]*Adapter{"owner lookup finds nothing": ownerGone, "build tool exited": buildTool} {
		t.Run(name, func(t *testing.T) {
			if verdict := a.ProbeOpenHandles(context.Background(), t.TempDir(), true); !verdict.Safe {
				t.Fatalf("an exited process refused the target: %+v", verdict)
			}
		})
	}
}
