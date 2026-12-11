package configsource

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
)

func TestInitPlanTouchesNothing(t *testing.T) {
	root := filepath.Join(t.TempDir(), "not-created")
	paths := testPaths(root)
	plan := InitPlan(paths, "/example/repo", "main")
	if plan.Operation != "init" || len(plan.Actions) != 4 {
		t.Fatalf("plan=%+v", plan)
	}
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("plan created cache: %v", err)
	}
}

func TestInitStatusUpdateAndDirtyRefusal(t *testing.T) {
	now := time.Date(2026, 8, 19, 12, 0, 0, 0, time.UTC)
	remote := newRemote(t, "darwin:ONE")
	paths := testPaths(filepath.Join(t.TempDir(), "managed"))
	status, err := Init(paths, remote, "main", now)
	if err != nil {
		t.Fatal(err)
	}
	if status.State != "ready" || !status.InSync || status.CheckoutClean == nil || !*status.CheckoutClean || status.CheckoutCommit == nil || status.AppliedCommit == nil || *status.CheckoutCommit != *status.AppliedCommit {
		t.Fatalf("initial status=%+v", status)
	}
	if status.AppliedAt == nil || *status.AppliedAt != now.UTC().Format(time.RFC3339Nano) {
		t.Fatalf("applied_at=%v want %s", status.AppliedAt, now.UTC().Format(time.RFC3339Nano))
	}
	withHost := Inspect(paths, ptr("darwin:ONE"))
	if withHost.PrescriptionPath == nil || withHost.BundleSHA256 == nil || withHost.LiveConfigSHA256 == nil || *withHost.BundleSHA256 != *withHost.LiveConfigSHA256 {
		t.Fatalf("host status=%+v", withHost)
	}
	if _, err := Init(paths, remote, "main", now); err != nil {
		t.Fatalf("idempotent init: %v", err)
	}

	writePrescription(t, remote, "darwin:ONE", "next")
	git(t, remote, "add", ".")
	git(t, remote, "commit", "-m", "next")
	updated, err := Update(paths, now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if updated.CheckoutCommit == nil || status.CheckoutCommit == nil || *updated.CheckoutCommit == *status.CheckoutCommit || *updated.CheckoutCommit != *updated.AppliedCommit {
		t.Fatalf("updated status=%+v initial=%+v", updated, status)
	}

	if err := os.WriteFile(filepath.Join(paths.Checkout, "dirty"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	dirty := Inspect(paths, nil)
	if dirty.State != "dirty" || dirty.CheckoutClean == nil || *dirty.CheckoutClean {
		t.Fatalf("dirty status=%+v", dirty)
	}
	_, err = Update(paths, now.Add(2*time.Hour))
	var sourceErr *Error
	if !errors.As(err, &sourceErr) || sourceErr.Code != "config_source_checkout_dirty" || !sourceErr.Refusal {
		t.Fatalf("dirty update err=%T %v", err, err)
	}
}

func TestCleanCheckoutAheadIsNotDirty(t *testing.T) {
	remote := newRemote(t, "linux:ONE")
	paths := testPaths(filepath.Join(t.TempDir(), "managed"))
	if _, err := Init(paths, remote, "main", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(paths.Checkout, "local"), []byte("local"), 0o600); err != nil {
		t.Fatal(err)
	}
	git(t, paths.Checkout, "add", ".")
	git(t, paths.Checkout, "-c", "user.name=hostctl-test", "-c", "user.email=hostctl@example.invalid", "commit", "-m", "cache commit")
	status := Inspect(paths, nil)
	if status.CheckoutClean == nil || !*status.CheckoutClean || status.State != "unapplied_checkout" || status.CheckoutRefRelation != "ahead_of_reviewed_ref" {
		t.Fatalf("ahead status=%+v", status)
	}
}

func TestUpdateRefusesNonFastForward(t *testing.T) {
	remote := newRemote(t, "linux:ONE")
	paths := testPaths(filepath.Join(t.TempDir(), "managed"))
	initial, err := Init(paths, remote, "main", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	git(t, remote, "-c", "user.name=hostctl-test", "-c", "user.email=hostctl@example.invalid", "commit", "--amend", "-m", "rewritten")
	_, err = Update(paths, time.Now())
	var sourceErr *Error
	if !errors.As(err, &sourceErr) || sourceErr.Code != "config_source_non_fast_forward" || !sourceErr.Refusal {
		t.Fatalf("non-fast-forward err=%T %v", err, err)
	}
	status := Inspect(paths, nil)
	if status.CheckoutCommit == nil || initial.CheckoutCommit == nil || *status.CheckoutCommit != *initial.CheckoutCommit || status.CheckoutClean == nil || !*status.CheckoutClean || status.InSync || status.CheckoutRefRelation != "diverged" {
		t.Fatalf("checkout changed or hid divergence: initial=%+v status=%+v", initial, status)
	}
}

func TestInspectAndUpdateRejectChangedOrigin(t *testing.T) {
	remote := newRemote(t, "linux:ONE")
	paths := testPaths(filepath.Join(t.TempDir(), "managed"))
	if _, err := Init(paths, remote, "main", time.Now()); err != nil {
		t.Fatal(err)
	}
	git(t, paths.Checkout, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "other"))
	status := Inspect(paths, nil)
	if status.State != "malformed" || len(status.Diagnostics) == 0 || !strings.Contains(status.Diagnostics[0], "origin") {
		t.Fatalf("changed origin status=%+v", status)
	}
	_, err := Update(paths, time.Now())
	var sourceErr *Error
	if !errors.As(err, &sourceErr) || sourceErr.Code != "config_source_checkout_untrusted" || !sourceErr.Refusal {
		t.Fatalf("changed origin update err=%T %v", err, err)
	}
}

func TestPrescriptionMatchesRejectsDuplicateHostIDKey(t *testing.T) {
	checkout := t.TempDir()
	path := filepath.Join(checkout, "hosts", "bad", "storage", "ephemeral.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"host_id":"darwin:ONE","host_id":"darwin:TWO"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := PrescriptionMatches(checkout, "darwin:ONE"); err == nil || !strings.Contains(err.Error(), "duplicate host_id") {
		t.Fatalf("duplicate host_id err=%v", err)
	}
}

func TestMissingAndDuplicateHostMatches(t *testing.T) {
	remote := newRemote(t, "darwin:ONE")
	paths := testPaths(filepath.Join(t.TempDir(), "managed"))
	if _, err := Init(paths, remote, "main", time.Now()); err != nil {
		t.Fatal(err)
	}
	missing := Inspect(paths, ptr("darwin:MISSING"))
	if missing.State != "ready" || missing.PrescriptionPath != nil || len(missing.Diagnostics) != 1 || !strings.Contains(missing.Diagnostics[0], "darwin:MISSING") {
		t.Fatalf("missing=%+v", missing)
	}
	second := filepath.Join(paths.Checkout, "hosts", "two", "storage")
	if err := os.MkdirAll(second, 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(paths.Checkout, "hosts", "fixture", "storage", "ephemeral.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(second, "ephemeral.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	duplicate, err := PrescriptionMatches(paths.Checkout, "darwin:ONE")
	if err != nil || len(duplicate) != 2 || !reflect.DeepEqual(duplicate, []string{filepath.Join(paths.Checkout, "hosts", "fixture", "storage", "ephemeral.json"), filepath.Join(second, "ephemeral.json")}) {
		t.Fatalf("duplicate=%v err=%v", duplicate, err)
	}
}

func testPaths(base string) Paths {
	return Paths{Base: base, Checkout: filepath.Join(base, "checkout"), State: filepath.Join(base, "state.json")}
}

func newRemote(t *testing.T, hostID string) string {
	t.Helper()
	root := t.TempDir()
	git(t, root, "init", "-b", "main")
	writePrescription(t, root, hostID, "initial")
	git(t, root, "add", ".")
	git(t, root, "-c", "user.name=hostctl-test", "-c", "user.email=hostctl@example.invalid", "commit", "-m", "initial")
	return root
}

func writePrescription(t *testing.T, root, hostID, marker string) {
	t.Helper()
	dir := filepath.Join(root, "hosts", "fixture", "storage")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	contents := `{"schema_version":"2.0","host_id":"` + hostID + `","marker":"` + marker + `"}`
	if err := os.WriteFile(filepath.Join(dir, "ephemeral.json"), []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
}

// git runs a fixture git command hermetically. GIT_CONFIG_NOSYSTEM alone still
// reads the invoking user's ~/.gitconfig, which is how a commit here could
// succeed on a developer's Mac and fail anywhere without a configured identity
// -- a container, a fresh CI runner, a new machine. Running the suite on Linux
// is what surfaced it. The global config is neutralised and the identity comes
// from the environment, so no call site has to remember to pass one.
func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command(gittool.Path, append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_AUTHOR_NAME=hostctl-test",
		"GIT_AUTHOR_EMAIL=hostctl@example.invalid",
		"GIT_COMMITTER_NAME=hostctl-test",
		"GIT_COMMITTER_EMAIL=hostctl@example.invalid",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func TestValidRefIgnoresPATHGitShim(t *testing.T) {
	dir := t.TempDir()
	shim := filepath.Join(dir, "git")
	if err := os.WriteFile(shim, []byte("#!/bin/sh\necho shimmed >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	if !validRef("main") {
		t.Fatal("validRef rejected main because PATH git failed")
	}
}
