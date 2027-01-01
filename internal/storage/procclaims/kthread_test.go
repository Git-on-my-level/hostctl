package procclaims

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Real records: kthreadd (flags 2129984 = 0x208040) and an ordinary process.
const (
	kthreadStat = "2 (kthreadd) S 0 0 0 0 -1 2129984 0 0 0 0 0 0 0 0 20 0 1 0 2 0 0\n"
	userStat    = "2 (kthreadd) S 0 0 0 0 -1 4194560 0 0 0 0 0 0 0 0 20 0 1 0 2 0 0\n"
)

func TestKernelThreadRequiresTheKernelFlag(t *testing.T) {
	for name, tc := range map[string]struct {
		stat string
		want bool
	}{
		"kthreadd":                {kthreadStat, true},
		"parentheses in name":     {"9 (a) b (c) I 2 0 0 0 -1 69238880 0", true},
		"user process, same name": {userStat, false},
		"flag forged in the name": {"9 (x) S 0 0 0 0 -1 2129984 0) S 1 9 9 0 -1 4194560 0", false},
		"short record":            {"2 (kthreadd) S 0 0 0 0 -1", false},
		"flags not a number":      {"2 (kthreadd) S 0 0 0 0 -1 x 0", false},
		"no command name":         {"garbage", false},
		"empty":                   {"", false},
	} {
		if got := KernelThread([]byte(tc.stat)); got != tc.want {
			t.Errorf("%s: got %t want %t", name, got, tc.want)
		}
	}
}

// Newer kernels fail the open of a kernel thread's environ. The fixture omits
// the file, which takes the same path as ESRCH.
func TestObserveProcFSReadsAKernelThreadWithNoEnviron(t *testing.T) {
	observe := func(p fakeProc) (Observation, error) {
		proc := writeFakeProc(t, map[string]fakeProc{"2": p})
		if err := os.Remove(filepath.Join(proc, "2", "environ")); err != nil {
			t.Fatal(err)
		}
		return ObserveProcFS(context.Background(), proc, 0)
	}
	if obs, err := observe(fakeProc{cwd: "/", stat: kthreadStat}); err != nil || obs.Inspected != 1 || obs.Exited != 0 {
		t.Fatalf("kernel thread: %+v %v", obs, err)
	}
	if obs, err := observe(fakeProc{cwd: "/", stat: userStat}); err == nil {
		t.Fatalf("a live user process with no environ was accepted: %+v", obs)
	}
	if obs, err := observe(fakeProc{cwd: "/", cmdline: "a\x00", stat: kthreadStat}); err == nil {
		t.Fatalf("a process with arguments and no environ was accepted: %+v", obs)
	}
}

// A process that exits part-way through being read releases its memory first
// and becomes a zombie, or disappears, only later. It is an exit, not a
// failure, and the rest of the table is still observed.
func TestObserveProcFSSkipsAProcessExitingMidScan(t *testing.T) {
	for name, finish := range map[string]func(dir string) error{
		"entry removed": os.RemoveAll,
		"becomes a zombie": func(dir string) error {
			next := filepath.Join(filepath.Dir(dir), "next-stat")
			if err := os.WriteFile(next, []byte("50 (worker) Z 1 50"), 0o644); err != nil {
				return err
			}
			return os.Rename(next, filepath.Join(dir, "stat"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			work := t.TempDir()
			proc := writeFakeProc(t, map[string]fakeProc{
				"50": {cwd: work, stat: userStat},
				"51": {cwd: work, cmdline: "a\x00"},
			})
			dir := filepath.Join(proc, "50")
			if err := os.Remove(filepath.Join(dir, "environ")); err != nil {
				t.Fatal(err)
			}
			finished := make(chan error, 1)
			go func() {
				time.Sleep(30 * time.Millisecond)
				finished <- finish(dir)
			}()
			obs, err := ObserveProcFS(context.Background(), proc, 0)
			if finishErr := <-finished; finishErr != nil {
				t.Fatal(finishErr)
			}
			if err != nil || obs.Exited != 1 || obs.Inspected != 1 || obs.Processes[0].PID != 51 {
				t.Fatalf("%+v %v", obs, err)
			}
		})
	}
}

func TestObserveProcFSExitWaitHonoursTheContext(t *testing.T) {
	proc := writeFakeProc(t, map[string]fakeProc{"52": {noCwd: true, cmdline: "a\x00"}})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := ObserveProcFS(ctx, proc, 0); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err=%v", err)
	}
}
