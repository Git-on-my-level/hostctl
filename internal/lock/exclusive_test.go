package lock

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// provision creates a lock inode the way the installer does.
func provision(t *testing.T, dir, class string) string {
	t.Helper()
	path := filepath.Join(dir, class+".lock")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestAcquireExclusiveDistinguishesAbsentFromHeld is the whole point of the
// error taxonomy: "hostctl is not installed properly" and "another hostctl is
// running" have opposite remediations, and a caller that cannot tell them apart
// will tell an operator to wait for a lock that will never be released.
func TestAcquireExclusiveDistinguishesAbsentFromHeld(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "storage.lock")

	held, err := AcquireExclusiveAt(missing)
	if !errors.Is(err, ErrLockInodeAbsent) {
		if held != nil {
			_ = held.Close()
		}
		t.Fatalf("absent inode gave err=%v, want ErrLockInodeAbsent", err)
	}
	// Fail-closed: refusing must not have provisioned the inode as a side
	// effect. A command that repairs its own lock cannot detect a broken
	// install, and a read-only command must create nothing at all.
	if _, err := os.Lstat(missing); !os.IsNotExist(err) {
		t.Fatalf("a refused acquisition created the lock inode: %v", err)
	}

	path := provision(t, dir, "storage")
	first, err := AcquireExclusiveAt(path)
	if err != nil {
		t.Fatal(err)
	}
	if first.Path() != path {
		t.Fatalf("Path()=%q want %q", first.Path(), path)
	}
	second, err := AcquireExclusiveAt(path)
	if !errors.Is(err, ErrLockHeld) {
		if second != nil {
			_ = second.Close()
		}
		_ = first.Close()
		t.Fatalf("contended acquisition gave err=%v, want ErrLockHeld", err)
	}
	if errors.Is(err, ErrLockInodeAbsent) {
		_ = first.Close()
		t.Fatal("contention was reported as an installation defect")
	}

	// Release makes the lock available again: contention is transient, and a
	// second run after the first finishes must succeed.
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	third, err := AcquireExclusiveAt(path)
	if err != nil {
		t.Fatalf("lock was not released on close: %v", err)
	}
	if err := third.Close(); err != nil {
		t.Fatal(err)
	}
	if err := third.Close(); err != nil {
		t.Fatalf("double close should be a no-op: %v", err)
	}
}

// TestExclusiveLockIsReleasedWhenTheHolderDies proves the kernel-release
// property SPEC section 6 relies on: a killed apply must not wedge the class.
func TestExclusiveLockIsReleasedWhenTheHolderDies(t *testing.T) {
	dir := t.TempDir()
	path := provision(t, dir, "storage")

	// A subprocess is the only honest way to test process death: the test
	// binary re-executes itself as a helper that takes the lock, announces it,
	// and then waits to be killed.
	helper, announced := startLockHolder(t, path)
	defer func() {
		_ = helper.Process.Kill()
		_ = helper.Wait()
	}()
	<-announced

	if _, err := AcquireExclusiveAt(path); !errors.Is(err, ErrLockHeld) {
		t.Fatalf("lock held by a live subprocess gave err=%v, want ErrLockHeld", err)
	}
	if err := helper.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = helper.Wait()

	acquired, err := AcquireExclusiveAt(path)
	if err != nil {
		t.Fatalf("lock survived the death of its holder: %v", err)
	}
	if err := acquired.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestAcquireExclusiveRefusesAnUntrustworthyInode: a lock file the group or the
// world can write is not a lock, and a directory is not an inode we flock.
func TestAcquireExclusiveRefusesAnUntrustworthyInode(t *testing.T) {
	dir := t.TempDir()
	loose := filepath.Join(dir, "loose.lock")
	if err := os.WriteFile(loose, nil, 0o666); err != nil {
		t.Fatal(err)
	}
	if _, err := AcquireExclusiveAt(loose); !errors.Is(err, ErrLockInodeInsecure) {
		t.Fatalf("world-writable lock gave err=%v, want ErrLockInodeInsecure", err)
	}
	asDir := filepath.Join(dir, "dir.lock")
	if err := os.Mkdir(asDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := AcquireExclusiveAt(asDir); err == nil {
		t.Fatal("a directory was accepted as a lock inode")
	}
}

// TestLockPathSchemeIsDeterministic pins the path scheme `context` reports and
// the installer provisions. If these three ever disagree, apply refuses on every
// host with an "installation defect" that is really a path bug.
func TestLockPathSchemeIsDeterministic(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skipf("no runtime directory scheme for %s", runtime.GOOS)
	}
	path, err := LockPath("storage")
	if err != nil {
		t.Fatal(err)
	}
	dir, err := LockDir()
	if err != nil {
		t.Fatal(err)
	}
	runtimeDir, err := RuntimeDir()
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(path) {
		t.Fatalf("lock path %q is not absolute", path)
	}
	if got, want := path, filepath.Join(dir, "storage.lock"); got != want {
		t.Fatalf("lock path=%q want=%q", got, want)
	}
	if got, want := dir, filepath.Join(runtimeDir, "locks"); got != want {
		t.Fatalf("lock dir=%q want=%q", got, want)
	}
	if !strings.HasSuffix(runtimeDir, filepath.Join("hostctl", "runtime")) {
		t.Fatalf("runtime dir %q does not end in hostctl/runtime", runtimeDir)
	}
	switch runtime.GOOS {
	case "darwin":
		if !strings.Contains(runtimeDir, filepath.Join("Library", "Application Support")) {
			t.Fatalf("darwin runtime dir %q is not under Application Support", runtimeDir)
		}
	case "linux":
		t.Setenv("XDG_STATE_HOME", "/xdg/state")
		overridden, err := RuntimeDir()
		if err != nil {
			t.Fatal(err)
		}
		if overridden != "/xdg/state/hostctl/runtime" {
			t.Fatalf("XDG_STATE_HOME was not honoured: %q", overridden)
		}
		t.Setenv("XDG_STATE_HOME", "relative")
		if _, err := RuntimeDir(); err == nil {
			t.Fatal("a relative XDG_STATE_HOME was accepted")
		}
	}

	// Resolving a lock path must never touch the filesystem: `context` reports
	// this path on a host with no hostctl runtime directory at all.
	if _, err := os.Lstat(dir); err == nil {
		t.Logf("runtime lock dir exists on this host: %s", dir)
	}
}

// TestJournalPathSchemeIsDeterministic pins the apply journal to the same
// runtime root as the lock, and to the same class-name rule. Unlike the lock
// inode the journal is not pre-provisioned, so resolving its path must not
// create anything either -- a read-only dry run reports this path.
func TestJournalPathSchemeIsDeterministic(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skipf("no runtime directory scheme for %s", runtime.GOOS)
	}
	path, err := JournalPath("storage")
	if err != nil {
		t.Fatal(err)
	}
	dir, err := JournalDir()
	if err != nil {
		t.Fatal(err)
	}
	runtimeDir, err := RuntimeDir()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := path, filepath.Join(dir, "storage.journal"); got != want {
		t.Fatalf("journal path=%q want=%q", got, want)
	}
	if got, want := dir, filepath.Join(runtimeDir, "journal"); got != want {
		t.Fatalf("journal dir=%q want=%q", got, want)
	}
	for _, class := range []string{"", ".", "..", "../escape", "a/b", "Storage"} {
		if _, err := JournalPath(class); err == nil {
			t.Fatalf("class %q was accepted as a journal path component", class)
		}
	}
	if _, err := os.Lstat(dir); err == nil {
		t.Logf("runtime journal dir exists on this host: %s", dir)
	}
}

// TestLockPathRejectsClassNamesThatAreNotIdentifiers keeps a class name from
// ever escaping the lock directory.
func TestLockPathRejectsClassNamesThatAreNotIdentifiers(t *testing.T) {
	for _, class := range []string{"", ".", "..", "../escape", "a/b", "Storage", "stor age", "stor.age"} {
		if _, err := LockPath(class); err == nil {
			t.Fatalf("class %q was accepted as a lock path component", class)
		}
	}
	if _, err := LockPath("storage"); err != nil {
		t.Fatalf("a plain class name was rejected: %v", err)
	}
	if _, err := LockPath("build-artifacts"); err != nil {
		t.Fatalf("a hyphenated class name was rejected: %v", err)
	}
}

// TestLockHolderHelper is not a test. It is the child half of
// TestExclusiveLockIsReleasedWhenTheHolderDies: it takes the exclusive lock,
// announces that it holds it, and blocks until the parent kills it.
func TestLockHolderHelper(t *testing.T) {
	path := os.Getenv("HOSTCTL_TEST_LOCK_PATH")
	if path == "" {
		t.Skip("not the lock-holder helper process")
	}
	held, err := AcquireExclusiveAt(path)
	if err != nil {
		fmt.Fprintf(os.Stdout, "error %v\n", err)
		os.Exit(1)
	}
	defer held.Close()
	fmt.Fprintln(os.Stdout, "held")
	select {}
}

func startLockHolder(t *testing.T, path string) (*exec.Cmd, <-chan struct{}) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=TestLockHolderHelper", "-test.v")
	cmd.Env = append(os.Environ(), "HOSTCTL_TEST_LOCK_PATH="+path)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	announced := make(chan struct{})
	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			if strings.Contains(scanner.Text(), "held") {
				close(announced)
				return
			}
		}
		// The child failed before announcing; unblock the parent so it fails
		// with a real assertion instead of hanging.
		close(announced)
	}()
	return cmd, announced
}

func TestVerifyFailsAfterInodeReplacement(t *testing.T) {
	dir := t.TempDir()
	path := provision(t, dir, "storage")
	first, err := AcquireExclusiveAt(path)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	provision(t, dir, "storage")
	if err := first.Verify(); !errors.Is(err, ErrLockInodeInsecure) {
		t.Fatalf("Verify after replacement=%v", err)
	}
	second, err := AcquireExclusiveAt(path)
	if err != nil {
		t.Fatal(err)
	}
	_ = second.Close()
}

func TestAcquireExclusiveRefusesGroupWritableParent(t *testing.T) {
	dir := t.TempDir()
	path := provision(t, dir, "storage")
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o700)
	held, err := AcquireExclusiveAt(path)
	if !errors.Is(err, ErrLockInodeInsecure) {
		_ = held.Close()
		t.Fatalf("err=%v", err)
	}
}
