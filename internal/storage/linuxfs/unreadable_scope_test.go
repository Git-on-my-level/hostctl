package linuxfs

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/storage/model"
)

// deniedProc is a fake /proc holding the caller's readable pid 8 and pid 7,
// whose cwd, root and descriptors the kernel denies the caller. command is
// pid 7's short name and euid the caller.
func deniedProc(t *testing.T, euid int, command string) *Adapter {
	t.Helper()
	a := New()
	a.ProcVisibility = visibleProc
	a.ApplyToolProbe = func(context.Context, string) error { return nil }
	a.processClaims = nil
	a.EUID = func() int { return euid }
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

// The kernel denies an unprivileged caller another user's process, and its own
// when that process is non-dumpable or holds a capability the caller lacks.
// Every account on a systemd host has two of the latter. Such a process is
// outside the check, and the verdict says how many were not read.
func TestUnprivilegedScanSkipsAProcessTheKernelDeniesIt(t *testing.T) {
	for _, command := range []string{"systemd", "(sd-pam)", "ssh-agent"} {
		t.Run(command, func(t *testing.T) {
			a := deniedProc(t, 1000, command)
			if verdict := a.ProbeApplySafety(t.TempDir()); !verdict.Safe || verdict.Code != "apply_safety_complete" {
				t.Fatalf("an unreadable process refused the target: %+v", verdict)
			}
			verdict := a.ProbeOpenHandles(context.Background(), t.TempDir(), true)
			if !verdict.Safe || !strings.Contains(verdict.Detail, "1 processes could not be read by this account") {
				t.Fatalf("the verdict does not say what was not inspected: %+v", verdict)
			}
		})
	}
}

// Everything that keeps an unreadable process inside the check still refuses.
func TestUnreadableProcessInsideTheCheckStillRefuses(t *testing.T) {
	cases := map[string]*Adapter{
		// A privileged caller is permitted to read everything, so a denial is a fault.
		"privileged caller": deniedProc(t, 0, "sleep"),
		// A build tool writes where its arguments say, and those cannot be read.
		"cargo": deniedProc(t, 1000, "cargo"),
		"make":  deniedProc(t, 1000, "make"),
	}
	unknownCommand := deniedProc(t, 1000, "sleep")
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

// A reference the caller can read refuses whatever else it could not read,
// and still says what it did not inspect.
func TestUnreadableProcessDoesNotHideAReadableReference(t *testing.T) {
	target := t.TempDir()
	a := deniedProc(t, 1000, "systemd")
	a.ReadLink = func(path string) (string, error) {
		if strings.HasPrefix(path, "/proc/7/") {
			return "", os.ErrPermission
		}
		if path == "/proc/8/cwd" {
			return target, nil
		}
		return "/unrelated", nil
	}
	verdict := a.ProbeOpenHandles(context.Background(), target, true)
	if verdict.Safe || verdict.Code != "open_handle_present" || !strings.Contains(verdict.Detail, "1 processes could not be read") {
		t.Fatalf("verdict = %+v", verdict)
	}
}

// The capability is what made every removal refuse for an ordinary account:
// one unreadable process made class_apply and worktree_reclaim unavailable.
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
	set := project(t, deniedProc(t, 1000, "systemd"))
	for _, name := range []string{"class_apply", "worktree_reclaim"} {
		c := set[name]
		if c.Status != "supported" || !c.Executable {
			t.Fatalf("%s = %+v", name, c)
		}
		scope := c.Constraints["open_handle_probe"].Value.(map[string]any)
		if scope["unreadable_scope"] == nil || scope["failure_mode"] != "closed" {
			t.Fatalf("%s open-handle scope = %+v", name, scope)
		}
	}
	// A build tool the caller cannot read refuses a candidate. It is not a
	// fact about whether this process can read /proc, so the capability
	// stays supported while one runs.
	if c := project(t, deniedProc(t, 1000, "cargo"))["class_apply"]; c.Status != "supported" {
		t.Fatalf("an unreadable build tool made class_apply %+v", c)
	}
	privileged := project(t, deniedProc(t, 0, "sleep"))
	if c := privileged["class_apply"]; c.Status != "unavailable" || c.Constraints["availability_reason"].Value != "proc_visibility_incomplete" {
		t.Fatalf("a process root could not read left class_apply %+v", c)
	}
}

// An exiting process releases its memory map before its files, and procfs
// then denies its descriptors. A git or make that exits during the scan must
// not refuse the target, for either kind of caller.
func TestScanSkipsAProcessThatDeniedAReadAndThenExited(t *testing.T) {
	for name, euid := range map[string]int{"unprivileged": 1000, "privileged": 0} {
		t.Run(name, func(t *testing.T) {
			a := deniedProc(t, euid, "git")
			readDir := a.ReadDir
			a.ReadDir = func(path string) ([]os.DirEntry, error) {
				if strings.HasPrefix(path, "/proc/7") {
					return nil, os.ErrNotExist
				}
				return readDir(path)
			}
			if verdict := a.ProbeOpenHandles(context.Background(), t.TempDir(), true); !verdict.Safe {
				t.Fatalf("an exited process refused the target: %+v", verdict)
			}
		})
	}
}
