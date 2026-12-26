package linuxfs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/storage/model"
)

func TestProbeApplySafetyRefusesSystemdPrivateTemp(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "var", "tmp", "systemd-private-abc-caddy.service-XYZ", "tmp")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	a := New()
	a.ProcVisibility = visibleProc
	privilegedCaller(a)
	a.ReadDir = func(string) ([]os.DirEntry, error) { return nil, nil }
	a.ReadLink = func(string) (string, error) { return "", os.ErrNotExist }
	verdict := a.ProbeApplySafety(target)
	if verdict.Safe || verdict.Code != "service_private_tmp" {
		t.Fatalf("systemd-private verdict = %+v", verdict)
	}
}

func TestProbeApplySafetyDetectsProcessCwdUnderTarget(t *testing.T) {
	target := t.TempDir()
	a := New()
	a.ProcVisibility = visibleProc
	privilegedCaller(a)
	a.ReadDir = func(path string) ([]os.DirEntry, error) {
		if path == "/proc" {
			return []os.DirEntry{fakeDir("1"), fakeDir("self"), fakeDir("stat")}, nil
		}
		return nil, nil
	}
	a.ReadLink = func(path string) (string, error) {
		if path == "/proc/1/cwd" {
			return filepath.Join(target, "nested"), nil
		}
		return "", os.ErrNotExist
	}
	verdict := a.ProbeApplySafety(target)
	if verdict.Safe || verdict.Code != "open_handle_present" {
		t.Fatalf("cwd under target verdict = %+v", verdict)
	}
}

func TestProbeApplySafetyClearWhenProcShowsNoHandles(t *testing.T) {
	target := t.TempDir()
	if err := os.WriteFile(filepath.Join(target, "note"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	a := New()
	a.ProcVisibility = visibleProc
	privilegedCaller(a)
	a.processClaims = func(string, string, []string) (bool, error) { return false, nil }
	a.ReadProcFile = func(string) ([]byte, error) {
		return []byte("00400000-00452000 r-xp 00000000 08:02 173521 /usr/bin/unrelated\n"), nil
	}
	a.ReadDir = func(path string) ([]os.DirEntry, error) {
		if path == "/proc" {
			return []os.DirEntry{fakeDir("1")}, nil
		}
		return nil, nil
	}
	a.ReadLink = func(string) (string, error) { return "/unrelated", nil }
	verdict := a.ProbeApplySafety(filepath.Join(target, "note"))
	if !verdict.Safe || verdict.Code != "apply_safety_complete" {
		t.Fatalf("clear fixture verdict = %+v", verdict)
	}
}

func TestProbeApplySafetyFailsClosedOnUnreadableProcessFds(t *testing.T) {
	target := t.TempDir()
	a := New()
	a.ProcVisibility = visibleProc
	privilegedCaller(a)
	a.ReadDir = func(path string) ([]os.DirEntry, error) {
		switch path {
		case "/proc":
			return []os.DirEntry{fakeDir("1"), fakeDir("self")}, nil
		case "/proc/1/fd":
			return nil, os.ErrPermission
		case "/proc/self/fd":
			return []os.DirEntry{}, nil
		default:
			return nil, nil
		}
	}
	a.ReadLink = func(string) (string, error) { return "/unrelated", nil }
	verdict := a.ProbeApplySafety(target)
	if verdict.Safe || verdict.Code != "open_handle_probe_permission_denied" {
		t.Fatalf("foreign fd EACCES must make the probe indeterminate: %+v", verdict)
	}
}

func TestProbeApplySafetyFailsClosedOnUnreadableProcessFdLink(t *testing.T) {
	target := t.TempDir()
	a := New()
	a.ProcVisibility = visibleProc
	privilegedCaller(a)
	a.ReadDir = func(path string) ([]os.DirEntry, error) {
		switch path {
		case "/proc":
			return []os.DirEntry{fakeDir("7")}, nil
		case "/proc/7/fd":
			return []os.DirEntry{fakeFile("3")}, nil
		default:
			return nil, nil
		}
	}
	a.ReadLink = func(path string) (string, error) {
		if path == "/proc/7/fd/3" {
			return "", os.ErrPermission
		}
		return "/unrelated", nil
	}
	verdict := a.ProbeApplySafety(target)
	if verdict.Safe || verdict.Code != "open_handle_probe_permission_denied" {
		t.Fatalf("fd readlink EACCES must make the probe indeterminate: %+v", verdict)
	}
}

func TestProbeApplySafetyFailsClosedOnUnreadableProcessCwd(t *testing.T) {
	target := t.TempDir()
	a := New()
	a.ProcVisibility = visibleProc
	privilegedCaller(a)
	a.ReadDir = func(path string) ([]os.DirEntry, error) {
		if path == "/proc" {
			return []os.DirEntry{fakeDir("7")}, nil
		}
		return nil, nil
	}
	a.ReadLink = func(path string) (string, error) {
		if path == "/proc/7/cwd" {
			return "", os.ErrPermission
		}
		return "/unrelated", nil
	}
	verdict := a.ProbeApplySafety(target)
	if verdict.Safe || verdict.Code != "open_handle_probe_permission_denied" {
		t.Fatalf("cwd EACCES must make the probe indeterminate: %+v", verdict)
	}
}

func TestProbeApplySafetyFailsClosedOnUnreadableProcessRoot(t *testing.T) {
	target := t.TempDir()
	a := New()
	a.ProcVisibility = visibleProc
	privilegedCaller(a)
	a.ReadDir = func(path string) ([]os.DirEntry, error) {
		if path == "/proc" {
			return []os.DirEntry{fakeDir("7")}, nil
		}
		return nil, nil
	}
	a.ReadLink = func(path string) (string, error) {
		if path == "/proc/7/root" {
			return "", os.ErrPermission
		}
		return "/unrelated", nil
	}
	verdict := a.ProbeApplySafety(target)
	if verdict.Safe || verdict.Code != "open_handle_probe_permission_denied" {
		t.Fatalf("root EACCES must make the probe indeterminate: %+v", verdict)
	}
}

func TestProbeApplySafetySkipsGenuinelyVanishedProcess(t *testing.T) {
	target := t.TempDir()
	a := New()
	a.ProcVisibility = visibleProc
	privilegedCaller(a)
	a.processClaims = func(string, string, []string) (bool, error) { return false, nil }
	a.ReadProcFile = func(string) ([]byte, error) { return nil, nil }
	a.ReadDir = func(path string) ([]os.DirEntry, error) {
		switch path {
		case "/proc":
			return []os.DirEntry{fakeDir("7"), fakeDir("8")}, nil
		case "/proc/7":
			return nil, os.ErrNotExist
		case "/proc/8/fd":
			return nil, nil
		default:
			return nil, nil
		}
	}
	a.ReadLink = func(path string) (string, error) {
		if path == "/proc/7/cwd" {
			return "", os.ErrNotExist
		}
		return "/unrelated", nil
	}
	verdict := a.ProbeApplySafety(target)
	if !verdict.Safe || verdict.Code != "apply_safety_complete" {
		t.Fatalf("a process proven vanished may be skipped: %+v", verdict)
	}
}

func TestProbeApplySafetyDoesNotTreatMissingCwdOnLiveProcessAsVanished(t *testing.T) {
	target := t.TempDir()
	a := New()
	a.ProcVisibility = visibleProc
	privilegedCaller(a)
	a.ReadDir = func(path string) ([]os.DirEntry, error) {
		if path == "/proc" {
			return []os.DirEntry{fakeDir("7")}, nil
		}
		return nil, nil
	}
	a.ReadLink = func(path string) (string, error) {
		if path == "/proc/7/cwd" {
			return "", os.ErrNotExist
		}
		return "/unrelated", nil
	}
	a.ReadProcFile = func(path string) ([]byte, error) {
		if path == "/proc/7/stat" {
			return []byte("7 (worker) S 1 7 7 0 -1 0 0 0\n"), nil
		}
		return nil, nil
	}
	verdict := a.ProbeApplySafety(target)
	if verdict.Safe || verdict.Code != "open_handle_probe_failed" {
		t.Fatalf("missing cwd on a still-visible process is indeterminate: %+v", verdict)
	}
}

func TestProbeApplySafetyFailsClosedWhenProcUnreadable(t *testing.T) {
	target := t.TempDir()
	a := New()
	a.ProcVisibility = visibleProc
	privilegedCaller(a)
	a.ReadDir = func(string) ([]os.DirEntry, error) { return nil, os.ErrPermission }
	verdict := a.ProbeApplySafety(target)
	if verdict.Safe || verdict.Code != "open_handle_probe_permission_denied" {
		t.Fatalf("unreadable /proc verdict = %+v", verdict)
	}
}

func TestProbeApplySafetyFailsClosedWhenProcessScanTimesOut(t *testing.T) {
	target := t.TempDir()
	base := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	ticks := 0
	a := New()
	a.ProcVisibility = visibleProc
	privilegedCaller(a)
	a.Timeout = 2 * time.Second
	a.Now = func() time.Time {
		ticks++
		return base.Add(time.Duration(ticks) * time.Second)
	}
	a.ReadDir = func(path string) ([]os.DirEntry, error) {
		if path == "/proc" {
			return []os.DirEntry{fakeDir("7")}, nil
		}
		return nil, nil
	}
	a.ReadLink = func(string) (string, error) { return "/unrelated", nil }
	verdict := a.ProbeApplySafety(target)
	if verdict.Safe || verdict.Code != "open_handle_probe_failed" || !strings.Contains(verdict.Detail, "exceeded 2s") {
		t.Fatalf("timed-out process scan must be indeterminate: %+v", verdict)
	}
}

func TestProbeApplySafetyReturnsWhenProcReadBlocksPastDeadline(t *testing.T) {
	target := t.TempDir()
	blocked := make(chan struct{})
	a := New()
	a.ProcVisibility = visibleProc
	privilegedCaller(a)
	a.Timeout = 20 * time.Millisecond
	a.ReadDir = func(string) ([]os.DirEntry, error) {
		<-blocked
		return nil, nil
	}
	started := time.Now()
	verdict := a.ProbeApplySafety(target)
	close(blocked)
	if verdict.Safe || verdict.Code != "open_handle_probe_failed" || !strings.Contains(verdict.Detail, "exceeded 20ms") {
		t.Fatalf("blocked process scan must time out closed: %+v", verdict)
	}
	if elapsed := time.Since(started); elapsed > 200*time.Millisecond {
		t.Fatalf("blocked process scan returned after %s", elapsed)
	}
}

func TestLinuxClassApplyIsSupportedWhenProcReadable(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	a := New()
	a.ProcVisibility = visibleProc
	privilegedCaller(a)
	a.Now = func() time.Time { return now }
	a.ReadDir = func(path string) ([]os.DirEntry, error) {
		if path == "/proc" {
			return []os.DirEntry{}, nil
		}
		return nil, os.ErrNotExist
	}
	set := a.Capabilities(&model.Observation{CapacityReference: "1:0", AllocationUnit: 4096, Facts: map[string]model.Fact{"shared_free_pool": {Known: true, Value: false, Evidence: "x", ProbeState: "complete"}}}, nil, now)
	if err := contract.ValidateCapabilities(set, contract.StorageBaselines, now); err != nil {
		t.Fatal(err)
	}
	apply := set["class_apply"]
	if apply.Status != "supported" || !apply.Executable {
		t.Fatalf("class_apply = %+v", apply)
	}
	if apply.Constraints["open_handle_probe"].Basis != "implementation" {
		t.Fatalf("open_handle_probe = %+v", apply.Constraints["open_handle_probe"])
	}
}

func TestLinuxClassApplyIsUnavailableWhenProcessVisibilityIsIncomplete(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	a := New()
	a.ProcVisibility = visibleProc
	privilegedCaller(a)
	a.Now = func() time.Time { return now }
	a.ReadDir = func(path string) ([]os.DirEntry, error) {
		if path == "/proc" {
			return []os.DirEntry{fakeDir("1")}, nil
		}
		if path == "/proc/1/fd" {
			return nil, os.ErrPermission
		}
		return nil, nil
	}
	a.ReadLink = func(string) (string, error) { return "/unrelated", nil }
	set := a.Capabilities(&model.Observation{CapacityReference: "1:0", AllocationUnit: 4096, Facts: map[string]model.Fact{"shared_free_pool": {Known: true, Value: false, Evidence: "x", ProbeState: "complete"}}}, nil, now)
	if err := contract.ValidateCapabilities(set, contract.StorageBaselines, now); err != nil {
		t.Fatal(err)
	}
	apply := set["class_apply"]
	if apply.Status != "unavailable" || apply.Executable || apply.ProbeState != "failed" {
		t.Fatalf("class_apply = %+v", apply)
	}
	if got := apply.Constraints["open_handle_probe"]; got.Basis != "unknown" || got.Value != nil {
		t.Fatalf("open_handle_probe = %+v", got)
	}
}

func TestSystemdPrivateNameIsDetectedInAncestors(t *testing.T) {
	if !systemdPrivatePath("/var/tmp/systemd-private-x-chrony.service-yy/tmp/foo") {
		t.Fatal("expected systemd-private ancestor")
	}
	if systemdPrivatePath("/tmp/hc-fx/drop-apc-trashed") {
		t.Fatal("ordinary fixture must not look private")
	}
}

type fakeEnt struct {
	name  string
	isDir bool
}

func (e fakeEnt) Name() string               { return e.name }
func (e fakeEnt) IsDir() bool                { return e.isDir }
func (e fakeEnt) Type() os.FileMode          { return 0 }
func (e fakeEnt) Info() (os.FileInfo, error) { return nil, os.ErrNotExist }

func fakeDir(name string) os.DirEntry  { return fakeEnt{name: name, isDir: true} }
func fakeFile(name string) os.DirEntry { return fakeEnt{name: name} }

func visibleProc() error { return nil }

// privilegedCaller makes the adapter act as root over a fake /proc of running
// processes. Root is permitted to read every process, so one that denies a
// read is a fault and must refuse.
func privilegedCaller(a *Adapter) {
	a.EUID = func() int { return 0 }
	a.ReadProcFile = func(path string) ([]byte, error) {
		if strings.HasSuffix(path, "/stat") {
			return []byte("1 (sleep) S 0 1 1 0 -1"), nil
		}
		return nil, nil
	}
}

func TestProbeApplySafetyProcessGoneRespectsScanDeadline(t *testing.T) {
	target := t.TempDir()
	a := New()
	a.ProcVisibility = visibleProc
	privilegedCaller(a)
	a.Timeout = 40 * time.Millisecond
	a.ReadDir = func(path string) ([]os.DirEntry, error) {
		if path == "/proc" {
			return []os.DirEntry{fakeDir("7")}, nil
		}
		return nil, nil
	}
	a.ReadLink = func(path string) (string, error) {
		if path == "/proc/7/cwd" {
			return "", os.ErrNotExist
		}
		return "/unrelated", nil
	}
	a.ReadProcFile = func(path string) ([]byte, error) {
		if path == "/proc/7/stat" {
			return []byte("7 (worker) S 1 7 7 0 -1 0 0 0\n"), nil
		}
		return nil, nil
	}
	started := time.Now()
	verdict := a.ProbeApplySafety(target)
	elapsed := time.Since(started)
	if verdict.Safe || verdict.Code != "open_handle_probe_failed" {
		t.Fatalf("verdict = %+v", verdict)
	}
	if elapsed > 250*time.Millisecond {
		t.Fatalf("processGone outran scan deadline: elapsed=%s (exitSettle=%s)", elapsed, exitSettle)
	}
}
