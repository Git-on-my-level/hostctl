//go:build linux

package procclaims

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func TestProcFSReadsAnExternalCargoTarget(t *testing.T) {
	parent := t.TempDir()
	target := filepath.Join(parent, "child")
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(executable, "-test.run=^TestProcFSClaimChild$")
	cmd.Dir = parent
	cmd.Env = []string{"HOSTCTL_PROC_TEST_CHILD=1", "CARGO_TARGET_DIR=child/target"}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	if line, err := bufio.NewReader(stdout).ReadString('\n'); line != "ready\n" || err != nil {
		t.Fatalf("process did not start: %q, %v", line, err)
	}
	pidDir := filepath.Join("/proc", strconv.Itoa(cmd.Process.Pid))
	cwd, err := os.Readlink(filepath.Join(pidDir, "cwd"))
	if err != nil {
		t.Fatal(err)
	}
	if claim, err := ProcFSClaims(pidDir, cwd, []string{target}); !claim || err != nil {
		t.Fatalf("native procfs claim=%t err=%v", claim, err)
	}
	if claim, err := ProcFSClaims(pidDir, cwd, []string{filepath.Join(parent, "sibling")}); claim || err != nil {
		t.Fatalf("procfs sibling claim=%t err=%v", claim, err)
	}
}

func TestProcFSClaimChild(t *testing.T) {
	if os.Getenv("HOSTCTL_PROC_TEST_CHILD") != "1" {
		return
	}
	fmt.Println("ready")
	time.Sleep(5 * time.Second)
}
