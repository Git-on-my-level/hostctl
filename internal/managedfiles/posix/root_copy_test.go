package posix

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	managedconfig "github.com/Git-on-my-level/hostctl/internal/managedfiles/config"
)

type copyFixture struct {
	config    *managedconfig.Config
	reference managedconfig.Reference
	target    string
	content   []byte
}

// newCopyFixture builds a reviewed source and a copy target under a directory
// with a safe ancestor chain. Tests cannot create root-owned files, so the adapter's
// RootUID is set to the test's own uid; every other check is the real one.
func newCopyFixture(t *testing.T) copyFixture {
	t.Helper()
	root := safeFixtureRoot(t)
	authority := filepath.Join(root, "config")
	if err := os.MkdirAll(filepath.Join(authority, "guard"), 0o700); err != nil {
		t.Fatal(err)
	}
	content := []byte("#!/usr/bin/python3\nprint('guard')\n")
	if err := os.WriteFile(filepath.Join(authority, "guard", "guard.py"), content, 0o600); err != nil {
		t.Fatal(err)
	}
	installed := filepath.Join(root, "libexec", "guard")
	if err := os.MkdirAll(installed, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(installed, "guard.py")
	if err := os.WriteFile(target, content, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0o755); err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(content))
	config := &managedconfig.Config{Authorities: map[string]managedconfig.Authority{"config": {Kind: "directory", Root: authority}}}
	reference := managedconfig.Reference{Name: "guard", Source: managedconfig.Source{Authority: "config", Path: "guard/guard.py", Kind: "regular_file", SHA256: digest, MaxBytes: 4096}, Target: managedconfig.Target{Path: target, Kind: managedconfig.TargetRootOwnedCopy, Owner: "root", Mode: "0755"}, Expect: "current"}
	return copyFixture{config: config, reference: reference, target: target, content: content}
}

func ownAdapter() *Adapter { return &Adapter{Platform: "test", RootUID: uint32(os.Getuid())} }

func TestInspectRootOwnedCopyMatches(t *testing.T) {
	fixture := newCopyFixture(t)
	observed := ownAdapter().Inspect(fixture.config, fixture.reference)
	if observed.State != "current" || observed.Copy == nil || observed.ObservedLink != nil {
		t.Fatalf("observation=%+v copy=%+v", observed, observed.Copy)
	}
	copyObservation := observed.Copy
	if copyObservation.ContentState != "match" || copyObservation.ParentChain != "safe" || len(copyObservation.Mismatches) != 0 || *copyObservation.ObservedMode != "0755" || *copyObservation.ObservedDigest != fixture.reference.Source.SHA256 || copyObservation.InstallAuthority != "privileged_external" {
		t.Fatalf("copy=%+v", copyObservation)
	}
}

func TestInspectRootOwnedCopyIsStaleAfterSourceChange(t *testing.T) {
	fixture := newCopyFixture(t)
	// The reviewed source and prescription moved on; the installed copy did not.
	changed := []byte("#!/usr/bin/python3\nprint('guard v2')\n")
	if err := os.WriteFile(filepath.Join(fixture.config.Authorities["config"].Root, "guard", "guard.py"), changed, 0o600); err != nil {
		t.Fatal(err)
	}
	fixture.reference.Source.SHA256 = fmt.Sprintf("sha256:%x", sha256.Sum256(changed))
	observed := ownAdapter().Inspect(fixture.config, fixture.reference)
	if observed.State != "stale_copy" || observed.Copy.ContentState != "differs" || !reflect.DeepEqual(observed.Copy.Mismatches, []string{"content"}) {
		t.Fatalf("observation=%+v copy=%+v", observed, observed.Copy)
	}
}

func TestInspectRootOwnedCopyWrongOwner(t *testing.T) {
	fixture := newCopyFixture(t)
	adapter := &Adapter{Platform: "test", RootUID: uint32(os.Getuid()) + 1}
	observed := adapter.Inspect(fixture.config, fixture.reference)
	if observed.State != "wrong_owner" || observed.Copy.ObservedOwnerUID == nil || *observed.Copy.ObservedOwnerUID != uint32(os.Getuid()) {
		t.Fatalf("observation=%+v copy=%+v", observed, observed.Copy)
	}
	if !contains(observed.Copy.Mismatches, "owner") {
		t.Fatalf("mismatches=%v", observed.Copy.Mismatches)
	}
}

func TestInspectRootOwnedCopyWrongMode(t *testing.T) {
	fixture := newCopyFixture(t)
	if err := os.Chmod(fixture.target, 0o644); err != nil {
		t.Fatal(err)
	}
	observed := ownAdapter().Inspect(fixture.config, fixture.reference)
	if observed.State != "wrong_mode" || *observed.Copy.ObservedMode != "0644" || !reflect.DeepEqual(observed.Copy.Mismatches, []string{"mode"}) || observed.Copy.ContentState != "match" {
		t.Fatalf("observation=%+v copy=%+v", observed, observed.Copy)
	}
}

func TestInspectRootOwnedCopyMissing(t *testing.T) {
	fixture := newCopyFixture(t)
	if err := os.Remove(fixture.target); err != nil {
		t.Fatal(err)
	}
	observed := ownAdapter().Inspect(fixture.config, fixture.reference)
	if observed.State != "absent" || observed.Copy == nil || observed.Copy.ObservedType != nil {
		t.Fatalf("observation=%+v copy=%+v", observed, observed.Copy)
	}
}

func TestInspectRootOwnedCopyRefusesSymlinkTarget(t *testing.T) {
	fixture := newCopyFixture(t)
	if err := os.Remove(fixture.target); err != nil {
		t.Fatal(err)
	}
	// A link back into the user-writable config checkout is the hazard that
	// root-owned copies exist to avoid; it must never read as current.
	if err := os.Symlink(filepath.Join(fixture.config.Authorities["config"].Root, "guard", "guard.py"), fixture.target); err != nil {
		t.Fatal(err)
	}
	observed := ownAdapter().Inspect(fixture.config, fixture.reference)
	if observed.State != "collision" || *observed.Copy.ObservedType != "symlink" || observed.Copy.ContentState != "not_read" {
		t.Fatalf("observation=%+v copy=%+v", observed, observed.Copy)
	}
}

func TestInspectRootOwnedCopyRefusesWritableParent(t *testing.T) {
	fixture := newCopyFixture(t)
	parent := filepath.Dir(fixture.target)
	if err := os.Chmod(parent, 0o775); err != nil {
		t.Fatal(err)
	}
	observed := ownAdapter().Inspect(fixture.config, fixture.reference)
	if observed.State != "unsafe_parent" || observed.Copy.ParentChain != "unsafe" || observed.Copy.UnsafeParent == nil || *observed.Copy.UnsafeParent != parent {
		t.Fatalf("observation=%+v copy=%+v", observed, observed.Copy)
	}
}

func TestInspectRootOwnedCopyUnreadableIsIndeterminate(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads files regardless of mode")
	}
	fixture := newCopyFixture(t)
	fixture.reference.Target.Mode = "0000"
	if err := os.Chmod(fixture.target, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(fixture.target, 0o600) })
	observed := ownAdapter().Inspect(fixture.config, fixture.reference)
	if observed.State != "indeterminate" || observed.IndeterminateBy == nil || *observed.IndeterminateBy != "target_unreadable" || observed.Copy.ContentState != "unreadable" {
		t.Fatalf("observation=%+v copy=%+v", observed, observed.Copy)
	}
	// Once another drift is certain, unreadable bytes do not hide it.
	fixture.reference.Target.Mode = "0644"
	if observed := ownAdapter().Inspect(fixture.config, fixture.reference); observed.State != "wrong_mode" {
		t.Fatalf("observation=%+v copy=%+v", observed, observed.Copy)
	}
}

func TestInspectRootOwnedCopyDefersToSourceDrift(t *testing.T) {
	fixture := newCopyFixture(t)
	fixture.reference.Source.SHA256 = "sha256:" + fmt.Sprintf("%064d", 0)
	if observed := ownAdapter().Inspect(fixture.config, fixture.reference); observed.State != "source_drift" || observed.Copy != nil {
		t.Fatalf("observation=%+v", observed)
	}
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// safeFixtureRoot returns a fresh resolved directory whose every ancestor
// passes the copy parent-chain gate for the test's own uid. A sticky
// world-writable system temporary directory, such as /tmp on Linux, fails that
// gate by design, so the fixture falls back to the package working directory.
func safeFixtureRoot(t *testing.T) string {
	t.Helper()
	for _, base := range []string{os.TempDir(), "."} {
		absolute, err := filepath.Abs(base)
		if err != nil {
			continue
		}
		resolved, err := filepath.EvalSymlinks(absolute)
		if err != nil || !fixtureAncestorsSafe(resolved) {
			continue
		}
		dir, err := os.MkdirTemp(resolved, "root-copy-fixture-")
		if err != nil {
			continue
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		if err := os.Chmod(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	t.Skip("no temporary directory has an ancestor chain owned by root or this uid without group or world write")
	return ""
}

func fixtureAncestorsSafe(dir string) bool {
	for current := dir; ; current = filepath.Dir(current) {
		info, err := os.Lstat(current)
		if err != nil {
			return false
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || !info.IsDir() || (stat.Uid != 0 && int(stat.Uid) != os.Getuid()) || uint32(stat.Mode)&0o022 != 0 {
			return false
		}
		if current == filepath.Dir(current) {
			return true
		}
	}
}

func TestInspectAbsentCopyKeepsUnsafeParent(t *testing.T) {
	fixture := newCopyFixture(t)
	parent := filepath.Dir(fixture.target)
	if err := os.Remove(fixture.target); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0o775); err != nil {
		t.Fatal(err)
	}
	observed := ownAdapter().Inspect(fixture.config, fixture.reference)
	if observed.State != "absent" || !reflect.DeepEqual(observed.Copy.Mismatches, []string{"parent"}) || observed.Copy.UnsafeParent == nil || *observed.Copy.UnsafeParent != parent || *observed.Copy.UnsafeReason != "group_or_world_write" {
		t.Fatalf("observation=%+v copy=%+v", observed, observed.Copy)
	}
}

func TestInspectRootOwnedCopyRefusesSymlinkedAncestor(t *testing.T) {
	fixture := newCopyFixture(t)
	installed := filepath.Dir(fixture.target)
	moved := installed + "-real"
	if err := os.Rename(installed, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, installed); err != nil {
		t.Fatal(err)
	}
	observed := ownAdapter().Inspect(fixture.config, fixture.reference)
	if observed.State != "unsafe_parent" || *observed.Copy.UnsafeParent != installed || *observed.Copy.UnsafeReason != "symlink" || observed.Copy.ObservedType != nil || observed.Copy.ContentState != "not_read" {
		t.Fatalf("observation=%+v copy=%+v", observed, observed.Copy)
	}
}

func TestRecheckPathsDetectsSwapsDuringObservation(t *testing.T) {
	fixture := newCopyFixture(t)
	adapter := ownAdapter()
	chain, reason := adapter.walkParents(filepath.Dir(fixture.target))
	defer chain.close()
	if reason != "" || !chain.pinned {
		t.Fatalf("chain=%+v reason=%s", chain, reason)
	}
	var stat unix.Stat_t
	if err := unix.Lstat(fixture.target, &stat); err != nil {
		t.Fatal(err)
	}
	if got := recheckPaths(chain.dirs, fixture.target, stat); got != "" {
		t.Fatalf("unchanged paths raced: %s", got)
	}
	replacement := fixture.target + ".new"
	if err := os.WriteFile(replacement, fixture.content, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, fixture.target); err != nil {
		t.Fatal(err)
	}
	if got := recheckPaths(chain.dirs, fixture.target, stat); got != "target_identity_raced_after_read" {
		t.Fatalf("replaced target was not detected: %q", got)
	}
	installed := filepath.Dir(fixture.target)
	if err := os.Rename(installed, installed+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(installed, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := recheckPaths(chain.dirs, fixture.target, stat); got != "target_parent_raced" {
		t.Fatalf("replaced parent was not detected: %q", got)
	}
}
