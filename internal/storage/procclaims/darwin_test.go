//go:build darwin

package procclaims

import (
	"context"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestDarwinProcessBuildEnvironment(t *testing.T) {
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(parent, "checkout")
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(executable, "-test.run=^TestDarwinClaimChild$")
	cmd.Dir = parent
	cmd.Env = []string{"HOSTCTL_PROC_TEST_CHILD=1", "CARGO_BUILD_TARGET_DIR=" + filepath.Join(path, "build")}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	pid := cmd.Process.Pid
	cwd, err := darwinCwd(pid)
	if err != nil || cwd != parent {
		t.Fatalf("cwd=%q err=%v", cwd, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if claim, err := ScanDarwin(ctx, path); !claim || err != nil {
		t.Fatalf("native claim=%t err=%v", claim, err)
	}
	if claim, err := ScanDarwin(ctx, filepath.Join(parent, "other")); claim || err != nil {
		t.Fatalf("container sibling claim=%t err=%v", claim, err)
	}
}

func TestDarwinTruncatedArgs(t *testing.T) {
	args := binary.NativeEndian.AppendUint32(nil, 2)
	args = append(args, "/bin/cargo\x00\x00cargo\x00build"...)
	if _, err := parseDarwinArgs(args); err == nil {
		t.Fatal("truncated Darwin argv was accepted")
	}
}

func TestDarwinClaimChild(t *testing.T) {
	if os.Getenv("HOSTCTL_PROC_TEST_CHILD") != "1" {
		return
	}
	time.Sleep(10 * time.Second)
}

func TestDarwinRedactedCargoEnvironmentFailsClosed(t *testing.T) {
	args := binary.NativeEndian.AppendUint32(nil, 2)
	args = append(args, "/bin/cargo\x00\x00cargo\x00build\x00"...)
	p, err := parseDarwinArgs(args)
	if err != nil {
		t.Fatal(err)
	}
	p.cwd = "/parent"
	if claim, err := p.claims("/parent/checkout"); claim || err == nil {
		t.Fatalf("redacted Cargo environment: claim=%t err=%v", claim, err)
	}
}
