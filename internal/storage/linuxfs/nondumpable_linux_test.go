//go:build linux

package linuxfs

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const nonDumpableHolderEnv = "HOSTCTL_TEST_NONDUMPABLE_HOLDER"

// TestNonDumpableHolder is the child of the test below: a process of the
// caller's own user that the kernel hides from it, as it hides ssh-agent or
// systemd's (sd-pam). It does nothing unless that test started it.
func TestNonDumpableHolder(t *testing.T) {
	if os.Getenv(nonDumpableHolderEnv) != "1" {
		t.Skip("helper process for TestRealProcNonDumpableOwnProcess")
	}
	if err := unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err != nil {
		fmt.Println("failed:", err)
		return
	}
	fmt.Println("ready")
	time.Sleep(time.Minute)
}

// This pins the scope against the real kernel, in both halves of the Linux
// gate. An unprivileged caller is denied its own non-dumpable process, so
// that process is outside the check even with its working directory inside
// the target: the target passes and the verdict says a process was not read.
// A privileged caller either reads it and refuses, or is denied and refuses.
func TestRealProcNonDumpableOwnProcess(t *testing.T) {
	a := requireRealProc(t)
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestNonDumpableHolder$")
	cmd.Env = append(os.Environ(), nonDumpableHolderEnv+"=1")
	cmd.Dir = dir
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot start a holder process: %v", err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "ready" {
		t.Fatalf("holder did not become non-dumpable: %q %v", line, err)
	}
	if _, err := os.Readlink(fmt.Sprintf("/proc/%d/cwd", cmd.Process.Pid)); err == nil && os.Geteuid() != 0 {
		t.Fatal("the kernel let an unprivileged caller read a non-dumpable process")
	}
	verdict := a.ProbeOpenHandles(context.Background(), dir, true)
	if os.Geteuid() == 0 {
		if verdict.Safe {
			t.Fatalf("a privileged caller passed a target holding a process cwd: %+v", verdict)
		}
		return
	}
	if !verdict.Safe || !strings.Contains(verdict.Detail, "could not be read by this account") {
		t.Fatalf("verdict = %+v", verdict)
	}
}
