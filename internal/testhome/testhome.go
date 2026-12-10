// Package testhome runs a test binary against a throwaway home directory.
//
// hostctl resolves its runtime locks, maintenance state, config-source checkout
// and supervisor logs from the user's home directory and the XDG variables. A
// test that reached the real ones would contend with, read, or rewrite the
// state of an installed hostctl on the developer's machine. Every test package
// in this module therefore declares
//
//	func TestMain(m *testing.M) { testhome.Main(m) }
//
// and TestEveryTestPackageUsesTestHome fails when one does not, so a bare
// `go test ./...` or an editor's "run test" is as hermetic as `make test`.
package testhome

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// Prefix names every throwaway home this package creates.
const Prefix = "hostctl-test-home."

// toolchainVars are resolved before HOME moves and passed on explicitly, so a
// test that runs `go build` keeps the developer's build and module caches
// instead of starting cold (and offline) inside the throwaway home.
var toolchainVars = []string{"GOCACHE", "GOMODCACHE", "GOPATH"}

// stateVars are cleared so every per-user location falls back to the
// throwaway home rather than an inherited absolute path.
var stateVars = []string{"XDG_STATE_HOME", "XDG_DATA_HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_RUNTIME_DIR"}

// Marker names the throwaway home in the environment, so a test that
// re-executes its own binary with an inherited environment runs the child in
// the parent's home instead of creating (and, if killed, leaking) another.
const Marker = "HOSTCTL_TESTHOME"

// Main isolates the process, runs the tests and removes the throwaway home,
// whether the tests passed or failed. It never returns. A run that dies before
// its cleanup (a -timeout panic, a signal) leaves its home behind; the next
// run's Setup removes it once its creator is gone.
func Main(m *testing.M) {
	home, owned, err := Setup()
	if err != nil {
		fmt.Fprintf(os.Stderr, "testhome: refusing to run tests against the real home: %v\n", err)
		os.Exit(2)
	}
	if err := applyShortSkips(); err != nil {
		fmt.Fprintf(os.Stderr, "testhome: %v\n", err)
		if owned {
			_ = remove(home)
		}
		os.Exit(2)
	}
	code := m.Run()
	if owned {
		if err := remove(home); err != nil {
			fmt.Fprintf(os.Stderr, "testhome: remove throwaway home %s: %v\n", home, err)
			if code == 0 {
				code = 1
			}
		}
	}
	os.Exit(code)
}

// Setup points HOME at a new directory under a symlink-resolved TMPDIR and
// reports it and whether this process owns (and must remove) it. It fails
// closed: any isolation step it cannot complete is an error.
//
// Two cases create nothing. A child re-executed with the parent's environment
// reuses the parent's home. A child re-executed with no HOME at all has no
// real home to protect: it stays without one, so every home-relative lookup
// fails closed rather than finding a real path.
func Setup() (string, bool, error) {
	for _, name := range stateVars {
		if err := os.Unsetenv(name); err != nil {
			return "", false, err
		}
	}
	inherited := os.Getenv("HOME")
	if inherited == "" {
		if got, err := os.UserHomeDir(); err == nil {
			return "", false, fmt.Errorf("HOME is unset but home resolves to %q", got)
		}
		return "", false, nil
	}
	if marker := os.Getenv(Marker); marker != "" && marker == inherited && strings.HasPrefix(filepath.Base(marker), Prefix) {
		if info, err := os.Lstat(marker); err == nil && info.IsDir() {
			return marker, false, nil
		}
	}
	for _, name := range toolchainVars {
		if os.Getenv(name) != "" {
			continue
		}
		// Best effort: leaving a variable unset only costs a cold cache; it
		// reaches no real state.
		value, err := goEnv(name, inherited)
		if err != nil {
			continue
		}
		if err := os.Setenv(name, value); err != nil {
			return "", false, err
		}
	}
	// Salvage refuses symlinked ancestors, and macOS /var is a symlink, so the
	// temporary directory and everything under it must be a resolved path.
	tmp, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		return "", false, fmt.Errorf("resolve TMPDIR: %w", err)
	}
	if err := os.Setenv("TMPDIR", tmp+string(filepath.Separator)); err != nil {
		return "", false, err
	}
	sweep(tmp)
	created, err := os.MkdirTemp(tmp, Prefix+strconv.Itoa(os.Getpid())+"-")
	if err != nil {
		return "", false, fmt.Errorf("create throwaway home: %w", err)
	}
	home, err := filepath.EvalSymlinks(created)
	if err != nil {
		_ = os.RemoveAll(created)
		return "", false, fmt.Errorf("resolve throwaway home: %w", err)
	}
	for _, name := range []string{"HOME", Marker} {
		if err := os.Setenv(name, home); err != nil {
			_ = remove(home)
			return "", false, err
		}
	}
	if got, err := os.UserHomeDir(); err != nil || got != home {
		_ = remove(home)
		return "", false, fmt.Errorf("home resolves to %q, want %q (%v)", got, home, err)
	}
	return home, true, nil
}

// sweep removes throwaway homes left in dir by test processes that died before
// their cleanup ran. It removes an entry only when every check passes on that
// entry immediately before removal: the name is Prefix, a creator pid and a
// dash; the pid is not this process; the entry is a real directory (not a
// symlink) owned by this user; and the kernel reports no process with that
// pid. A live or unverifiable creator keeps its directory, so pid reuse can
// only delay a removal, never cause a wrong one. Errors are ignored: sweeping
// is housekeeping, never a precondition for running tests.
//
// The pid check is only as wide as this process's pid namespace. Test runs in
// separate pid namespaces (two containers, or a container and its host) must
// not share one TMPDIR as the same user: each would see the other's creator
// as gone. make test-linux gives its container a private /tmp.
func sweep(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if pid, ok := creatorPID(entry.Name()); ok && pid != os.Getpid() {
			path := filepath.Join(dir, entry.Name())
			if stale(path, pid) {
				_ = remove(path)
			}
		}
	}
}

func creatorPID(name string) (int, bool) {
	rest, ok := strings.CutPrefix(name, Prefix)
	if !ok {
		return 0, false
	}
	digits, _, ok := strings.Cut(rest, "-")
	if !ok || digits == "" || strings.TrimLeft(digits, "0123456789") != "" {
		return 0, false
	}
	pid, err := strconv.Atoi(digits)
	if err != nil || pid <= 0 {
		return 0, false
	}
	return pid, true
}

func stale(path string, pid int) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Getuid() {
		return false
	}
	return syscall.Kill(pid, 0) == syscall.ESRCH
}

// shortSkipsApplied records that applyShortSkips set -test.skip for this
// binary, so TestShortSkipsTakeEffect can tell a skip that stopped working
// from a run that never asked for one.
var shortSkipsApplied bool

// applyShortSkips leaves this package's shortSkips out of a -short run by
// setting -test.skip, and says so on stderr (shown with -v or on failure; make
// test-fast also says it). It never touches a run without -short, and leaves an
// explicit -skip from the caller alone rather than silently widening it.
func applyShortSkips() error {
	flag.Parse()
	if !testing.Short() {
		return nil
	}
	dir, err := packageDir()
	if err != nil {
		return fmt.Errorf("locate package for -short: %w", err)
	}
	names := shortSkips[dir]
	if len(names) == 0 {
		return nil
	}
	skip := flag.Lookup("test.skip")
	if skip == nil {
		return fmt.Errorf("-short: this Go toolchain has no -test.skip flag")
	}
	if skip.Value.String() != "" {
		fmt.Fprintf(os.Stderr, "testhome: -short: %s's %d slow tests run because -skip was given explicitly\n", dir, len(names))
		return nil
	}
	if err := skip.Value.Set("^(" + strings.Join(names, "|") + ")$"); err != nil {
		return err
	}
	shortSkipsApplied = true
	fmt.Fprintf(os.Stderr, "testhome: -short skips %d slow tests in %s; make test runs them\n", len(names), dir)
	return nil
}

// packageDir is the module-relative directory of the package under test, which
// `go test` makes the working directory of the test binary.
func packageDir() (string, error) {
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for dir := wd; ; dir = filepath.Dir(dir) {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			rel, err := filepath.Rel(dir, wd)
			return filepath.ToSlash(rel), err
		}
		if filepath.Dir(dir) == dir {
			return "", fmt.Errorf("no go.mod above %s", wd)
		}
	}
}

// goEnv asks the toolchain for a value while HOME is still the real one, and
// falls back to Go's documented defaults when no go command is on PATH (which
// `go test` normally guarantees by prepending GOROOT/bin).
func goEnv(name, realHome string) (string, error) {
	if out, err := exec.Command("go", "env", name).Output(); err == nil {
		if value := strings.TrimSpace(string(out)); value != "" {
			return value, nil
		}
	}
	switch name {
	case "GOCACHE":
		cache, err := os.UserCacheDir()
		if err != nil {
			return "", fmt.Errorf("resolve GOCACHE: %w", err)
		}
		return filepath.Join(cache, "go-build"), nil
	case "GOPATH":
		if realHome == "" {
			return "", fmt.Errorf("resolve GOPATH: no home directory")
		}
		return filepath.Join(realHome, "go"), nil
	case "GOMODCACHE":
		gopath := os.Getenv("GOPATH")
		if gopath == "" {
			var err error
			if gopath, err = goEnv("GOPATH", realHome); err != nil {
				return "", err
			}
		}
		return filepath.Join(filepath.SplitList(gopath)[0], "pkg", "mod"), nil
	}
	return "", fmt.Errorf("no default for %s", name)
}

// remove deletes the throwaway home, first restoring owner write permission on
// directories a test left read-only. It refuses any path that is not one this
// package created.
func remove(home string) error {
	if !strings.HasPrefix(filepath.Base(home), Prefix) || !filepath.IsAbs(home) {
		return fmt.Errorf("refusing to remove %q: not a throwaway home", home)
	}
	if err := os.RemoveAll(home); err == nil {
		return nil
	}
	_ = filepath.WalkDir(home, func(path string, entry os.DirEntry, err error) error {
		if err == nil && entry.IsDir() && entry.Type()&os.ModeSymlink == 0 {
			_ = os.Chmod(path, 0o700)
		}
		return nil
	})
	return os.RemoveAll(home)
}
