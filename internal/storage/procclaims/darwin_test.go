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
	cwd, err := (LiveDarwinTable{}).Cwd(pid)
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

// The kernel reports a working directory with its symbolic links resolved. A
// candidate reached through a linked directory must still find the process.
func TestDarwinScanSeesALiveCwdThroughASymlinkedAncestor(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(base, "srv", "project")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, "srv"), filepath.Join(base, "alias")); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sleep", "30")
	cmd.Dir = project
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	candidate := filepath.Join(base, "alias", "project")
	var claim bool
	for range 50 { // the child may not have changed directory yet
		if claim, err = ScanDarwin(ctx, candidate); claim || err != nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !claim || err != nil {
		t.Fatalf("process in %s missed for %s: claim=%t err=%v", project, candidate, claim, err)
	}
	if claim, err := ScanDarwin(ctx, filepath.Join(base, "alias", "other")); claim || err != nil {
		t.Fatalf("sibling claim=%t err=%v", claim, err)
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
	if claim, err := p.claims([]string{"/parent/checkout"}); claim || err == nil {
		t.Fatalf("redacted Cargo environment: claim=%t err=%v", claim, err)
	}
}

// TestLiveDarwinMechanismAndVanishedProcessAnswers runs against the live
// kernel and asserts only what holds on any host, however busy: the mechanism
// probe inspects this process alone, and the kernel's answers that the scan
// relies on to skip a vanished process are the ones it expects.
func TestLiveDarwinMechanismAndVanishedProcessAnswers(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := ScanDarwin(ctx, ""); err != nil {
		t.Fatalf("mechanism probe: %v", err)
	}
	table := LiveDarwinTable{}
	cmd := exec.Command("/bin/sh", "-c", "exit 0")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	listed, found, err := table.Lookup(pid)
	if err != nil || !found || listed.PID != pid {
		_ = cmd.Wait()
		t.Fatalf("live child lookup found=%t err=%v", found, err)
	}
	// Exited but not reaped: the kernel keeps a zombie or exiting record.
	deadline := time.Now().Add(20 * time.Second)
	for {
		proc, found, err := table.Lookup(pid)
		if err != nil {
			_ = cmd.Wait()
			t.Fatal(err)
		}
		if !found || proc.Zombie || proc.Exiting {
			break
		}
		if time.Now().After(deadline) {
			_ = cmd.Wait()
			t.Fatalf("child never exited: %+v", proc)
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = cmd.Wait()
	if proc, found, err := table.Lookup(pid); err != nil || (found && proc.Start == listed.Start) {
		t.Fatalf("reaped child still resolves as the same process: found=%t err=%v proc=%+v", found, err, proc)
	}
	if _, err := table.Cwd(pid); err == nil {
		if proc, found, _ := table.Lookup(pid); !found || proc.Start == listed.Start {
			t.Fatal("a reaped child's working directory was readable")
		}
	}
}

type staleListLiveDarwinTable struct {
	LiveDarwinTable
	snapshot []Process
}

func (t staleListLiveDarwinTable) List() ([]Process, error) { return t.snapshot, nil }

// TestLiveDarwinScanSkipsUnreapedChildAndClaimsLiveHolder pins the live kernel
// skip policy through Scan itself: a child that held a directory and exited
// unreaped (zombie) produces no claim — both when skipped from the live process
// list and when inspected from a pre-exit snapshot via live Lookup — while a
// live child holding another directory still claims.
func TestLiveDarwinScanSkipsUnreapedChildAndClaimsLiveHolder(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	exitedDir := filepath.Join(base, "exited")
	heldDir := filepath.Join(base, "held")
	for _, dir := range []string{exitedDir, heldDir} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	holder := exec.Command("/bin/sleep", "30")
	holder.Dir = heldDir
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Process.Kill(); _ = holder.Wait() }()

	exited := exec.Command("/bin/sh", "-c", "read _")
	exited.Dir = exitedDir
	stdin, err := exited.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := exited.Start(); err != nil {
		_ = stdin.Close()
		t.Fatal(err)
	}
	reaped := false
	defer func() {
		_ = stdin.Close()
		if !reaped {
			_ = exited.Process.Kill()
			_ = exited.Wait()
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Wait until both live children are observed in their working directories.
	waitClaim := func(dir string) {
		t.Helper()
		for range 100 {
			claimed, err := ScanDarwin(ctx, dir)
			if err != nil {
				t.Fatalf("ScanDarwin(%s): %v", dir, err)
			}
			if claimed {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("live child in %s was never observed by ScanDarwin", dir)
	}
	waitClaim(heldDir)
	waitClaim(exitedDir)

	table := LiveDarwinTable{}
	selfRow, found, err := table.Lookup(table.Self())
	if err != nil || !found {
		t.Fatalf("self lookup: found=%t err=%v", found, err)
	}
	preExitRow, found, err := table.Lookup(exited.Process.Pid)
	if err != nil || !found || preExitRow.Zombie || preExitRow.Exiting {
		t.Fatalf("pre-exit child lookup: found=%t err=%v proc=%+v", found, err, preExitRow)
	}

	// Let the child exit without reaping it so the kernel retains a zombie.
	if err := stdin.Close(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		proc, found, err := table.Lookup(exited.Process.Pid)
		if err != nil {
			t.Fatal(err)
		}
		if !found || proc.Zombie || proc.Exiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("exited child never became zombie/exiting: %+v", proc)
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Live ScanDarwin skips the unreaped zombie and returns no claim.
	if claimed, err := ScanDarwin(ctx, exitedDir); claimed || err != nil {
		t.Fatalf("ScanDarwin on unreaped child dir: claimed=%t err=%v, want false, nil", claimed, err)
	}
	// Feeding the pre-exit live row through List() forces inspect() to fail its
	// metadata read and verify zombie state through the live kernel Lookup.
	staleScan := Scanner{Table: staleListLiveDarwinTable{snapshot: []Process{selfRow, preExitRow}}}
	if claimed, err := staleScan.Scan(ctx, exitedDir); claimed || err != nil {
		t.Fatalf("stale-snapshot live Scan on unreaped child: claimed=%t err=%v, want false, nil", claimed, err)
	}
	// Meanwhile the real live holder still claims its directory.
	if claimed, err := ScanDarwin(ctx, heldDir); !claimed || err != nil {
		t.Fatalf("ScanDarwin on live holder dir: claimed=%t err=%v, want true, nil", claimed, err)
	}

	_ = exited.Wait()
	reaped = true
}
