package linuxfs

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/Git-on-my-level/hostctl/internal/storage/procclaims"
)

// emptyArgvProc reports one live process (pid 2) with no arguments, whose
// task flags are the given value.
func emptyArgvProc(t *testing.T, flags string) *Adapter {
	t.Helper()
	a := closedWorldAdapter(t)
	a.processClaims = func(string, string, []string) (bool, error) { return false, procclaims.ErrNoArguments }
	a.ReadDir = func(path string) ([]os.DirEntry, error) {
		if path == procPath {
			return []os.DirEntry{fakeDir("2")}, nil
		}
		return nil, nil
	}
	a.ReadLink = func(string) (string, error) { return "/", nil }
	a.ReadProcFile = func(path string) ([]byte, error) {
		if path == "/proc/2/stat" {
			return []byte("2 (kthreadd) S 0 0 0 0 -1 " + flags + " 0 0\n"), nil
		}
		return nil, nil
	}
	return a
}

func TestLinuxScanAcceptsEmptyArgvOnlyFromAKernelThread(t *testing.T) {
	target := t.TempDir()
	if v := emptyArgvProc(t, "2129984").ProbeOpenHandles(context.Background(), target, true); !v.Safe {
		t.Fatalf("a kernel thread blocked reclaim: %+v", v)
	}
	v := emptyArgvProc(t, "4194560").ProbeOpenHandles(context.Background(), target, true)
	if v.Safe || v.Code != "open_handle_probe_failed" || !strings.Contains(v.Detail, "argument list is empty") {
		t.Fatalf("a live user process with no arguments was accepted: %+v", v)
	}
}

// The flag excuses only the missing arguments, never a reference.
func TestLinuxScanStillComparesAKernelThreadsReferences(t *testing.T) {
	target := t.TempDir()
	resolved, err := filepath.EvalSymlinks(target)
	if err != nil {
		t.Fatal(err)
	}
	for _, link := range []string{"/proc/2/cwd", "/proc/2/root", "/proc/2/fd/3"} {
		a := emptyArgvProc(t, "2129984")
		readDir := a.ReadDir
		a.ReadDir = func(path string) ([]os.DirEntry, error) {
			if path == "/proc/2/fd" {
				return []os.DirEntry{fakeFile("3")}, nil
			}
			return readDir(path)
		}
		a.ReadLink = func(path string) (string, error) {
			if path == link {
				return filepath.Join(resolved, "held"), nil
			}
			return "/", nil
		}
		if v := a.ProbeOpenHandles(context.Background(), target, true); v.Safe || v.Code != "open_handle_present" {
			t.Fatalf("%s: %+v", link, v)
		}
	}
}

// A process that passes its cwd, root and descriptor reads and then exits
// fails its metadata read with ENOENT or ESRCH. It is skipped only once it is
// verifiably gone.
func TestLinuxScanMetadataReadOfAProcessExitingMidScan(t *testing.T) {
	for _, readErr := range []error{os.ErrNotExist, syscall.ESRCH} {
		for _, exits := range []bool{true, false} {
			a := emptyArgvProc(t, "4194560")
			failed := false
			a.processClaims = func(string, string, []string) (bool, error) {
				failed = true
				return false, readErr
			}
			readDir := a.ReadDir
			a.ReadDir = func(path string) ([]os.DirEntry, error) {
				if path == "/proc/2" && failed && exits {
					return nil, readErr
				}
				return readDir(path)
			}
			if v := a.ProbeOpenHandles(context.Background(), t.TempDir(), true); v.Safe != exits {
				t.Fatalf("%v exits=%t: %+v", readErr, exits, v)
			}
		}
	}
}
