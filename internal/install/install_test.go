package install_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Git-on-my-level/hostctl/internal/lock"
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
	if !strings.Contains(plan, "atomically replace") || !strings.Contains(plan, "install check") {
		t.Fatalf("plan omitted atomic swap or admission check: %s", plan)
	}
	if _, err := os.Stat(prefix); !os.IsNotExist(err) {
		t.Fatalf("plan mutated prefix: %v", err)
	}
	run(t, script, "--binary", v1, "--prefix", prefix)
	launcher := filepath.Join(prefix, "bin", "hostctl")
	resolvedLauncher := func() string {
		t.Helper()
		target, err := filepath.EvalSymlinks(launcher)
		if err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS == "darwin" {
			resolved, err := filepath.EvalSymlinks(filepath.Dir(launcher))
			if err != nil || target != filepath.Join(resolved, "hostctl") {
				t.Fatalf("Darwin launcher resolves to %q, want a regular file at %s: %v", target, launcher, err)
			}
		} else if info, err := os.Lstat(launcher); err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("Linux launcher is not a symlink: %v %v", info, err)
		}
		return target
	}
	firstPath := resolvedLauncher()
	firstInfo, err := os.Stat(launcher)
	if err != nil {
		t.Fatal(err)
	}
	run(t, script, "--binary", v1, "--prefix", prefix)
	sameInfo, err := os.Stat(launcher)
	if err != nil || !os.SameFile(firstInfo, sameInfo) {
		t.Fatalf("idempotent install replaced the binary inode: %v", err)
	}
	run(t, script, "--binary", v2, "--prefix", prefix)
	secondPath := resolvedLauncher()
	secondInfo, err := os.Stat(launcher)
	if err != nil || os.SameFile(firstInfo, secondInfo) {
		t.Fatalf("upgrade must replace the executable inode: %v", err)
	}
	if (firstPath == secondPath) != (runtime.GOOS == "darwin") {
		t.Fatalf("unexpected activation paths: first=%q second=%q", firstPath, secondPath)
	}
	previous := filepath.Join(prefix, "bin", "hostctl.old")
	if got, want := readFile(t, previous), readFile(t, v1); got != want {
		t.Fatal("upgrade did not preserve the previous executable")
	}
	if got, want := readFile(t, launcher), readFile(t, v2); got != want {
		t.Fatal("upgrade did not activate the new executable")
	}
	if runtime.GOOS != "darwin" {
		oldTarget, err := filepath.EvalSymlinks(previous)
		if err != nil || oldTarget != firstPath {
			t.Fatalf("Linux rollback target=%q err=%v want=%q", oldTarget, err, firstPath)
		}
	}

	run(t, script, "--binary", v1, "--prefix", prefix)
	if got, want := readFile(t, launcher), readFile(t, v1); got != want {
		t.Fatal("rollback did not activate the archived executable")
	}
	stagedCopies, err := filepath.Glob(filepath.Join(prefix, "lib", "hostctl", ".hostctl-stage.*"))
	if err != nil || len(stagedCopies) != 0 {
		t.Fatalf("rollback left staging copies: %v %v", stagedCopies, err)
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

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestDarwinInstallerMigratesCurrentVersionFromSymlink(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Darwin activation layout")
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(root, "scripts", "install.sh")
	binary := fakeBinary(t, t.TempDir(), "hostctl", "v1.0.0")
	prefix := filepath.Join(t.TempDir(), "prefix")
	run(t, script, "--binary", binary, "--prefix", prefix)
	launcher := filepath.Join(prefix, "bin", "hostctl")
	matches, err := filepath.Glob(filepath.Join(prefix, "lib", "hostctl", "hostctl-*"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("expected one immutable archive, got %v: %v", matches, err)
	}
	if err := os.Remove(launcher); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(matches[0], launcher); err != nil {
		t.Fatal(err)
	}
	run(t, script, "--binary", binary, "--prefix", prefix, "--plan")
	if _, err := os.Readlink(launcher); err != nil {
		t.Fatalf("plan modified legacy symlink: %v", err)
	}
	run(t, script, "--binary", binary, "--prefix", prefix)
	if info, err := os.Lstat(launcher); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("legacy symlink was not replaced by a regular executable: %v %v", info, err)
	}
	if got, want := readFile(t, launcher), readFile(t, binary); got != want {
		t.Fatal("migration changed the executable bytes")
	}
	if got, err := os.Readlink(launcher + ".old"); err != nil || got != matches[0] {
		t.Fatalf("migration did not preserve the prior install: %q %v", got, err)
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
	cmd.Env = append(os.Environ(), "HOME="+t.TempDir())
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
	return fakeBinaryCheck(t, dir, name, version, "pass")
}

func fakeBinaryCheck(t *testing.T, dir, name, version string, check string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	script := "#!/bin/sh\n"
	switch check {
	case "missing":
		script += "if [ \"$1\" = install ]; then\n"
		script += "  echo 'usage: hostctl [--config DIR] {help|explain|context|schema|version}' >&2\n"
		script += "  exit 1\n"
		script += "fi\n"
		script += "printf '%s\\n' '{\"result\":{\"version\":\"" + version + "\"}}'\n"
	case "refuse":
		script += "if [ \"$1\" = install ] && [ \"$2\" = check ]; then\n"
		script += "  printf '%s\\n' '{\"command\":\"install.check\",\"ok\":false}'\n"
		script += "  exit 2\n"
		script += "fi\n"
		script += "printf '%s\\n' '{\"result\":{\"version\":\"" + version + "\"}}'\n"
	default:
		script += "if [ \"$1\" = install ] && [ \"$2\" = check ]; then\n"
		script += "  printf '%s\\n' '{\"command\":\"install.check\",\"ok\":true}'\n"
		script += "  exit 0\n"
		script += "fi\n"
		script += "printf '%s\\n' '{\"result\":{\"version\":\"" + version + "\"}}'\n"
	}
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func runExpect(t *testing.T, script string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("sh", append([]string{script}, args...)...)
	cmd.Env = append(os.Environ(), "HOME="+t.TempDir())
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func statClassLocks(t *testing.T, runtimeDir string) (storage, secretsLock, managed os.FileInfo) {
	t.Helper()
	var err error
	if storage, err = os.Stat(filepath.Join(runtimeDir, "locks", "storage.lock")); err != nil {
		t.Fatal(err)
	}
	if secretsLock, err = os.Stat(filepath.Join(runtimeDir, "locks", "secrets.lock")); err != nil {
		t.Fatal(err)
	}
	if managed, err = os.Stat(filepath.Join(runtimeDir, "locks", "managed-files.lock")); err != nil {
		t.Fatal(err)
	}
	return
}

func run(t *testing.T, script string, args ...string) string {
	t.Helper()
	cmd := exec.Command("sh", append([]string{script}, args...)...)
	// The installer resolves its runtime directory from HOME when
	// --runtime-dir is not given. Point HOME at a scratch directory so a test
	// run never provisions anything in the developer's real home.
	cmd.Env = append(os.Environ(), "HOME="+t.TempDir())
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("install %v: %v: %s", args, err, out)
	}
	return string(out)
}

// TestInstallerProvisionsTheRuntimeLockInode covers the half of the exclusive
// locking contract that lives outside hostctl. SPEC section 6 requires the
// per-class lock inode to be pre-provisioned: hostctl never creates it, so if
// the installer does not, every apply refuses with an installation defect and
// `context` reports a broken host. The modes are part of the contract too -- an
// advisory lock on a file other users can replace is not a lock.
func TestInstallerProvisionsTheRuntimeLockInode(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(root, "scripts", "install.sh")
	binary := fakeBinary(t, t.TempDir(), "hostctl", "v1.0.0")
	prefix := filepath.Join(t.TempDir(), "prefix")
	runtimeDir := filepath.Join(t.TempDir(), "runtime")
	lockDir := filepath.Join(runtimeDir, "locks")
	lockPath := filepath.Join(lockDir, "storage.lock")

	plan := run(t, script, "--binary", binary, "--prefix", prefix, "--runtime-dir", runtimeDir, "--plan")
	if !strings.Contains(plan, lockDir) || !strings.Contains(plan, lockPath) {
		t.Fatalf("plan does not state the runtime lock provisioning: %s", plan)
	}
	if _, err := os.Stat(runtimeDir); !os.IsNotExist(err) {
		t.Fatalf("--plan created the runtime directory: %v", err)
	}

	run(t, script, "--binary", binary, "--prefix", prefix, "--runtime-dir", runtimeDir)
	dirInfo, err := os.Stat(lockDir)
	if err != nil {
		t.Fatalf("install did not create the lock directory: %v", err)
	}
	if !dirInfo.IsDir() || dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("lock directory mode is %v, want drwx------", dirInfo.Mode())
	}
	lockInfo, err := os.Stat(lockPath)
	if err != nil {
		t.Fatalf("install did not provision the storage class lock inode: %v", err)
	}
	if !lockInfo.Mode().IsRegular() || lockInfo.Mode().Perm() != 0o600 {
		t.Fatalf("lock inode mode is %v, want -rw-------", lockInfo.Mode())
	}

	// The provisioned inode is what internal/lock will flock, so it must
	// satisfy the runtime's own acceptance rules.
	held, err := lock.AcquireExclusiveAt(lockPath)
	if err != nil {
		t.Fatalf("the provisioned inode was not lockable by internal/lock: %v", err)
	}
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}

	// Reinstalling must keep the same inode: a lock file replaced under a
	// running holder would leave two processes locking different files.
	run(t, script, "--binary", binary, "--prefix", prefix, "--runtime-dir", runtimeDir)
	again, err := os.Stat(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(lockInfo, again) {
		t.Fatal("reinstalling replaced the lock inode")
	}
}

// TestInstallerRuntimeDirDefaultMatchesTheRuntimeScheme proves the installer and
// internal/lock resolve the same path from the same environment. If they ever
// disagree, apply refuses on every host with an installation defect that is
// really a path bug, and no test of either side alone would notice.
func TestInstallerRuntimeDirDefaultMatchesTheRuntimeScheme(t *testing.T) {
	if goos := runtime.GOOS; goos != "darwin" && goos != "linux" {
		t.Skipf("no runtime directory scheme for %s", goos)
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(root, "scripts", "install.sh")
	binary := fakeBinary(t, t.TempDir(), "hostctl", "v1.0.0")
	prefix := filepath.Join(t.TempDir(), "prefix")
	home := t.TempDir()

	cmd := exec.Command("sh", script, "--binary", binary, "--prefix", prefix)
	cmd.Env = append(os.Environ(), "HOME="+home)
	if runtime.GOOS == "linux" {
		cmd.Env = append(cmd.Env, "XDG_STATE_HOME="+filepath.Join(home, ".local", "state"))
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("install: %v: %s", err, out)
	}

	// Ask internal/lock where it would look, from the same environment the
	// installer just ran under. This is the actual cross-check: not "the
	// installer created some file" but "the installer created the file the
	// runtime will open".
	t.Setenv("HOME", home)
	if runtime.GOOS == "linux" {
		t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	}
	want, err := lock.LockPath("storage")
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(want)
	if err != nil {
		t.Fatalf("the installer's default scheme did not provision the inode internal/lock resolves (%s): %v", want, err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		t.Fatalf("provisioned lock inode mode is %v", info.Mode())
	}
}

func TestInstallerRefusesIncompatibleCandidateWithoutTouchingCurrentOrLocks(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(root, "scripts", "install.sh")
	fixtures := t.TempDir()
	current := fakeBinary(t, fixtures, "hostctl-v1", "v1.0.0")
	incompatible := fakeBinaryCheck(t, fixtures, "hostctl-v2", "v2.0.0", "refuse")
	prefix := filepath.Join(t.TempDir(), "prefix")
	runtimeDir := filepath.Join(t.TempDir(), "runtime")
	run(t, script, "--binary", current, "--prefix", prefix, "--runtime-dir", runtimeDir)
	link := filepath.Join(prefix, "bin", "hostctl")
	prior, err := os.Lstat(link)
	if err != nil {
		t.Fatal(err)
	}
	storage, secretsLock, managed := statClassLocks(t, runtimeDir)
	if _, err := os.Lstat(filepath.Join(prefix, "bin", "hostctl.old")); !os.IsNotExist(err) {
		t.Fatalf("current install should not have a previous binary yet: %v", err)
	}

	out, err := runExpect(t, script, "--binary", incompatible, "--prefix", prefix, "--runtime-dir", runtimeDir)
	if err == nil || !strings.Contains(out, "not compatible") {
		t.Fatalf("incompatible candidate err=%v out=%s", err, out)
	}
	currentEntry, err := os.Lstat(link)
	if err != nil || !os.SameFile(prior, currentEntry) {
		t.Fatalf("incompatible candidate replaced the active entry: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(prefix, "bin", "hostctl.old")); !os.IsNotExist(err) {
		t.Fatal("incompatible candidate preserved a previous binary that did not exist")
	}
	storageAfter, secretsAfter, managedAfter := statClassLocks(t, runtimeDir)
	if !os.SameFile(storage, storageAfter) || !os.SameFile(secretsLock, secretsAfter) || !os.SameFile(managed, managedAfter) {
		t.Fatal("incompatible candidate replaced a lock inode")
	}
}

func TestInstallerRefusesOlderCandidateLackingInstallCheck(t *testing.T) {
	root, _ := filepath.Abs(filepath.Join("..", ".."))
	script := filepath.Join(root, "scripts", "install.sh")
	fixtures := t.TempDir()
	current := fakeBinary(t, fixtures, "hostctl-v1", "v1.0.0")
	older := fakeBinaryCheck(t, fixtures, "hostctl-old", "v0.5.4", "missing")
	prefix := filepath.Join(t.TempDir(), "prefix")
	runtimeDir := filepath.Join(t.TempDir(), "runtime")
	run(t, script, "--binary", current, "--prefix", prefix, "--runtime-dir", runtimeDir)
	launcher := filepath.Join(prefix, "bin", "hostctl")
	prior, err := os.Lstat(launcher)
	if err != nil {
		t.Fatal(err)
	}
	storage, secretsLock, managed := statClassLocks(t, runtimeDir)
	out, err := runExpect(t, script, "--binary", older, "--prefix", prefix, "--runtime-dir", runtimeDir)
	if err == nil || !strings.Contains(out, "does not implement install check") {
		t.Fatalf("older candidate err=%v out=%s", err, out)
	}
	currentEntry, err := os.Lstat(launcher)
	if err != nil || !os.SameFile(prior, currentEntry) {
		t.Fatalf("older candidate replaced the active entry: %v", err)
	}
	storageAfter, secretsAfter, managedAfter := statClassLocks(t, runtimeDir)
	if !os.SameFile(storage, storageAfter) || !os.SameFile(secretsLock, secretsAfter) || !os.SameFile(managed, managedAfter) {
		t.Fatal("older candidate replaced a lock inode")
	}
}

func TestInstallerPlanOfIncompatibleCandidateWritesNothing(t *testing.T) {
	root, _ := filepath.Abs(filepath.Join("..", ".."))
	script := filepath.Join(root, "scripts", "install.sh")
	incompatible := fakeBinaryCheck(t, t.TempDir(), "hostctl", "v2.0.0", "refuse")
	prefix := filepath.Join(t.TempDir(), "prefix")
	runtimeDir := filepath.Join(t.TempDir(), "runtime")
	out, err := runExpect(t, script, "--binary", incompatible, "--prefix", prefix, "--runtime-dir", runtimeDir, "--plan")
	if err == nil {
		t.Fatalf("incompatible plan succeeded: %s", out)
	}
	if _, err := os.Stat(prefix); !os.IsNotExist(err) {
		t.Fatalf("incompatible plan mutated prefix: %v", err)
	}
	if _, err := os.Stat(runtimeDir); !os.IsNotExist(err) {
		t.Fatalf("incompatible plan mutated runtime dir: %v", err)
	}
}

func TestExplicitCandidateCheckDoesNotProvision(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(root, "scripts", "install.sh")
	binary := fakeBinary(t, t.TempDir(), "hostctl", "v1.0.0")
	base := t.TempDir()
	prefix := filepath.Join(base, "prefix")
	runtimeDir := filepath.Join(base, "runtime")
	out := run(t, script, "--binary", binary, "--prefix", prefix, "--runtime-dir", runtimeDir, "--check")
	if !strings.Contains(out, `"command":"install.check"`) || !strings.Contains(out, `"ok":true`) {
		t.Fatal(out)
	}
	entries, err := os.ReadDir(base)
	if err != nil || len(entries) != 0 {
		t.Fatalf("preflight created state: %v %v", entries, err)
	}
	cmd := exec.Command("sh", script, "--binary", binary, "--prefix", prefix, "--runtime-dir", runtimeDir, "--check", "--plan")
	if err := cmd.Run(); err == nil {
		t.Fatal("accepted conflicting modes")
	}
}

func TestInstallerRefusesLockSymlink(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(root, "scripts", "install.sh")
	binary := fakeBinary(t, t.TempDir(), "hostctl", "v1.0.0")
	runtimeDir := filepath.Join(t.TempDir(), "runtime")
	lockPath := filepath.Join(runtimeDir, "locks", "storage.lock")
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "keep")
	if err := os.WriteFile(target, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, lockPath); err != nil {
		t.Fatal(err)
	}
	out, err := runExpect(t, script, "--binary", binary, "--prefix", filepath.Join(t.TempDir(), "prefix"), "--runtime-dir", runtimeDir)
	if err == nil || !strings.Contains(out, "symlinked runtime path") {
		t.Fatalf("err=%v out=%s", err, out)
	}
	after, err := os.Stat(target)
	if err != nil || after.Mode() != before.Mode() || readFile(t, target) != "keep" {
		t.Fatalf("symlink target changed: %v %v", after, err)
	}
	if info, err := os.Lstat(lockPath); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("lock path is no longer the symlink: %v %v", info, err)
	}
}
