package lock

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAcquireAdmissionRejectsSymlinkedParent(t *testing.T) {
	root := t.TempDir()
	linkTarget := filepath.Join(root, "target")
	if err := os.MkdirAll(linkTarget, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", filepath.Join(root, "home"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "state"))
	dir, err := LockDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(linkTarget, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := AcquireAdmission(); err == nil {
		t.Fatal("admission lock followed a symlinked parent")
	}
}

func TestAcquireAdmissionTimesOutWhenHeld(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", filepath.Join(root, "home"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "state"))
	first, err := AcquireAdmission()
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	started := time.Now()
	if _, err := AcquireAdmission(); !errors.Is(err, ErrAdmissionLockHeld) {
		t.Fatalf("err=%v, want ErrAdmissionLockHeld", err)
	}
	if elapsed := time.Since(started); elapsed >= 3*time.Second {
		t.Fatalf("admission wait was not bounded: %s", elapsed)
	}
}
