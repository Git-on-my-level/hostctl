package testhome

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
)

// TestSweepRemovesOnlyHomesOfDeadCreators guards the one deletion this package
// performs outside its own home: everything that is not provably a leftover of
// a dead test process must survive.
func TestSweepRemovesOnlyHomesOfDeadCreators(t *testing.T) {
	dir := t.TempDir()
	child := exec.Command("/bin/sh", "-c", "exit 0")
	if err := child.Run(); err != nil {
		t.Fatal(err)
	}
	dead := child.Process.Pid
	if err := syscallKill0(dead); err == nil {
		t.Skipf("pid %d was reused before the sweep could be checked", dead)
	}
	mk := func(name string) string {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Join(path, "Library", "locked"), 0o700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	deadHome := mk(Prefix + strconv.Itoa(dead) + "-123")
	// A test may leave a read-only directory; the sweep must still remove it.
	if err := os.Chmod(filepath.Join(deadHome, "Library"), 0o500); err != nil {
		t.Fatal(err)
	}
	keep := []string{
		mk(Prefix + strconv.Itoa(os.Getpid()) + "-1"),  // this process
		mk(Prefix + strconv.Itoa(os.Getppid()) + "-1"), // a live process
		mk(Prefix + "AbC123"),                          // make's TEST_ENV mktemp name
		mk(Prefix + "12x-1"),                           // not a pid
		mk("other." + strconv.Itoa(dead) + "-1"),       // not ours
	}
	target := mk("target")
	link := filepath.Join(dir, Prefix+strconv.Itoa(dead)+"-link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, Prefix+strconv.Itoa(dead)+"-file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	keep = append(keep, target, link, file)

	sweep(dir)

	if _, err := os.Lstat(deadHome); !os.IsNotExist(err) {
		t.Fatalf("home of dead creator survived: %v", err)
	}
	for _, path := range keep {
		if _, err := os.Lstat(path); err != nil {
			t.Errorf("sweep removed %s: %v", path, err)
		}
	}
	if _, err := os.Stat(filepath.Join(target, "Library", "locked")); err != nil {
		t.Errorf("sweep followed a symlink into %s: %v", target, err)
	}
}

func TestCreatorPID(t *testing.T) {
	for name, want := range map[string]int{
		Prefix + "42-abc":  42,
		Prefix + "42-":     42,
		Prefix + "42":      0,
		Prefix + "-42-x":   0,
		Prefix + "0-x":     0,
		Prefix + "4a-x":    0,
		"x" + Prefix + "1": 0,
	} {
		got, ok := creatorPID(name)
		if got != want || ok != (want != 0) {
			t.Errorf("creatorPID(%q) = %d, %t; want %d", name, got, ok, want)
		}
	}
}

func syscallKill0(pid int) error { return syscall.Kill(pid, 0) }
