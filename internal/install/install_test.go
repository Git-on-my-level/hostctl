package install_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstallerPlanIdempotencyUpgradeAndLegacyMigration(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(root, "scripts", "install.sh")
	fixtureDir := t.TempDir()
	v1 := fakeBinary(t, fixtureDir, "hostctl-v1", "v1.0.0")
	v2 := fakeBinary(t, fixtureDir, "hostctl-v2", "v2.0.0")

	prefix := filepath.Join(t.TempDir(), "prefix")
	plan := run(t, script, "--binary", v1, "--prefix", prefix, "--plan")
	if !strings.Contains(plan, "atomically replace") {
		t.Fatalf("plan omitted atomic swap: %s", plan)
	}
	if _, err := os.Stat(prefix); !os.IsNotExist(err) {
		t.Fatalf("plan mutated prefix: %v", err)
	}
	run(t, script, "--binary", v1, "--prefix", prefix)
	link := filepath.Join(prefix, "bin", "hostctl")
	firstTarget, err := os.Readlink(link)
	if err != nil {
		t.Fatal(err)
	}
	firstInfo, err := os.Stat(firstTarget)
	if err != nil {
		t.Fatal(err)
	}
	run(t, script, "--binary", v1, "--prefix", prefix)
	secondInfo, err := os.Stat(firstTarget)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(firstInfo, secondInfo) {
		t.Fatal("idempotent install replaced the binary inode")
	}
	run(t, script, "--binary", v2, "--prefix", prefix)
	secondTarget, err := os.Readlink(link)
	if err != nil {
		t.Fatal(err)
	}
	if secondTarget == firstTarget {
		t.Fatal("upgrade did not select a new immutable path")
	}
	oldTarget, err := os.Readlink(filepath.Join(prefix, "bin", "hostctl.old"))
	if err != nil || oldTarget != firstTarget {
		t.Fatalf("old target=%q err=%v want=%q", oldTarget, err, firstTarget)
	}

	legacyPrefix := filepath.Join(t.TempDir(), "prefix")
	if err := os.MkdirAll(filepath.Join(legacyPrefix, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(legacyPrefix, "lib", "hostctl"), 0o755); err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(legacyPrefix, "bin", "hostctl")
	data, err := os.ReadFile(v1)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy, data, 0o755); err != nil {
		t.Fatal(err)
	}
	run(t, script, "--binary", v2, "--prefix", legacyPrefix)
	oldInfo, err := os.Lstat(filepath.Join(legacyPrefix, "bin", "hostctl.old"))
	if err != nil || oldInfo.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("legacy previous copy was not preserved as a file: info=%v err=%v", oldInfo, err)
	}
}

func TestInstallerRefusesNonemptyStoreWithoutSentinel(t *testing.T) {
	root, _ := filepath.Abs(filepath.Join("..", ".."))
	script := filepath.Join(root, "scripts", "install.sh")
	fixtureDir := t.TempDir()
	binary := fakeBinary(t, fixtureDir, "hostctl", "v1.0.0")
	prefix := filepath.Join(t.TempDir(), "prefix")
	store := filepath.Join(prefix, "lib", "hostctl")
	if err := os.MkdirAll(store, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store, "foreign"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", script, "--binary", binary, "--prefix", prefix)
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "without the hostctl sentinel") {
		t.Fatalf("err=%v out=%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(prefix, "bin", "hostctl")); !os.IsNotExist(err) {
		t.Fatalf("refusal installed binary: %v", err)
	}
}

func fakeBinary(t *testing.T, dir, name, version string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	contents := "#!/bin/sh\nprintf '%s\\n' '{\"result\":{\"version\":\"" + version + "\"}}'\n"
	if err := os.WriteFile(path, []byte(contents), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func run(t *testing.T, script string, args ...string) string {
	t.Helper()
	cmd := exec.Command("sh", append([]string{script}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("install %v: %v: %s", args, err, out)
	}
	return string(out)
}
