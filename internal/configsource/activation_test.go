package configsource

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// interruptActivation reproduces a checkout killed mid-write: the next commit
// is fetched, its journal is recorded, one file it changes is half-written,
// and git's index.lock is left behind. HEAD still names the old commit.
func interruptActivation(t *testing.T, paths Paths, remote string) (from, to string) {
	t.Helper()
	before := Inspect(paths, nil)
	if before.CheckoutCommit == nil {
		t.Fatalf("no checkout commit: %+v", before)
	}
	from = *before.CheckoutCommit
	writePrescription(t, remote, "darwin:ONE", "next")
	git(t, remote, "add", ".")
	git(t, remote, "commit", "-m", "next")
	var err error
	to, err = fetchRef(context.Background(), paths.Checkout, "main")
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(activationJournal{From: from, To: to, StartedAt: "2026-11-14T21:28:10Z"})
	if err := os.WriteFile(activationJournalPath(paths), data, 0o600); err != nil {
		t.Fatal(err)
	}
	half := filepath.Join(paths.Checkout, "hosts", "fixture", "storage", "ephemeral.json")
	if err := os.WriteFile(half, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(paths.Checkout, ".git", "index.lock")
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * staleIndexLockAge)
	if err := os.Chtimes(lock, old, old); err != nil {
		t.Fatal(err)
	}
	return from, to
}

func TestUpdateRecoversInterruptedActivation(t *testing.T) {
	now := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	remote := newRemote(t, "darwin:ONE")
	paths := testPaths(filepath.Join(t.TempDir(), "managed"))
	if _, err := Init(paths, remote, "main", now); err != nil {
		t.Fatal(err)
	}
	_, to := interruptActivation(t, paths, remote)
	if dirty := Inspect(paths, nil); dirty.State != "dirty" {
		t.Fatalf("fixture not dirty: %+v", dirty)
	}
	updated, err := Update(paths, now.Add(time.Hour))
	if err != nil {
		t.Fatalf("update after interrupted activation: %v", err)
	}
	if updated.State != "ready" || updated.CheckoutCommit == nil || *updated.CheckoutCommit != to || updated.CheckoutClean == nil || !*updated.CheckoutClean {
		t.Fatalf("updated=%+v want clean at %s", updated, to)
	}
	if _, err := os.Stat(activationJournalPath(paths)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("journal left behind: %v", err)
	}
	if _, err := os.Stat(filepath.Join(paths.Checkout, ".git", "index.lock")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("index.lock left behind: %v", err)
	}
}

func TestUpdateStillRefusesLocalEditBesideInterruptedActivation(t *testing.T) {
	now := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	remote := newRemote(t, "darwin:ONE")
	paths := testPaths(filepath.Join(t.TempDir(), "managed"))
	if _, err := Init(paths, remote, "main", now); err != nil {
		t.Fatal(err)
	}
	interruptActivation(t, paths, remote)
	// A path the activation never touches: a human edit, not ours to discard.
	edit := filepath.Join(paths.Checkout, "local-note.md")
	if err := os.WriteFile(edit, []byte("keep me"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Update(paths, now.Add(time.Hour))
	var sourceErr *Error
	if !errors.As(err, &sourceErr) || sourceErr.Code != "config_source_checkout_dirty" || !sourceErr.Refusal {
		t.Fatalf("err=%T %v want checkout_dirty refusal", err, err)
	}
	if got, err := os.ReadFile(edit); err != nil || string(got) != "keep me" {
		t.Fatalf("local edit changed: %q %v", got, err)
	}
	if _, err := os.Stat(activationJournalPath(paths)); err != nil {
		t.Fatalf("journal must remain for inspection: %v", err)
	}
}

func TestUpdateRefusesDirtWithoutJournal(t *testing.T) {
	now := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	remote := newRemote(t, "darwin:ONE")
	paths := testPaths(filepath.Join(t.TempDir(), "managed"))
	if _, err := Init(paths, remote, "main", now); err != nil {
		t.Fatal(err)
	}
	interruptActivation(t, paths, remote)
	if err := os.Remove(activationJournalPath(paths)); err != nil {
		t.Fatal(err)
	}
	_, err := Update(paths, now.Add(time.Hour))
	var sourceErr *Error
	if !errors.As(err, &sourceErr) || sourceErr.Code != "config_source_checkout_dirty" {
		t.Fatalf("err=%T %v want checkout_dirty refusal", err, err)
	}
}

func TestActivationOutlivesSharedDeadline(t *testing.T) {
	now := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	remote := newRemote(t, "darwin:ONE")
	paths := testPaths(filepath.Join(t.TempDir(), "managed"))
	if _, err := Init(paths, remote, "main", now); err != nil {
		t.Fatal(err)
	}
	writePrescription(t, remote, "darwin:ONE", "next")
	git(t, remote, "add", ".")
	git(t, remote, "commit", "-m", "next")
	before := Inspect(paths, nil)
	to, err := fetchRef(context.Background(), paths.Checkout, "main")
	if err != nil {
		t.Fatal(err)
	}
	// The caller's deadline expires while the checkout is running.
	orig := gitActivationExec
	t.Cleanup(func() { gitActivationExec = orig })
	ctx, cancel := context.WithCancel(context.Background())
	gitActivationExec = func(actx context.Context, dir string, args ...string) (string, error) {
		cancel()
		if ctx.Err() == nil {
			t.Fatal("caller context not cancelled")
		}
		return orig(actx, dir, args...)
	}
	if err := activate(ctx, paths, *before.CheckoutCommit, to); err != nil {
		t.Fatalf("activation cancelled mid-checkout: %v", err)
	}
	after := Inspect(paths, nil)
	if after.CheckoutCommit == nil || *after.CheckoutCommit != to || after.CheckoutClean == nil || !*after.CheckoutClean {
		t.Fatalf("after=%+v want clean at %s", after, to)
	}
}

func TestUpdateRefusesHumanEditOnActivationPath(t *testing.T) {
	now := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	remote := newRemote(t, "darwin:ONE")
	paths := testPaths(filepath.Join(t.TempDir(), "managed"))
	if _, err := Init(paths, remote, "main", now); err != nil {
		t.Fatal(err)
	}
	interruptActivation(t, paths, remote)
	// Same path the activation changes, but content git could not have written.
	edited := filepath.Join(paths.Checkout, "hosts", "fixture", "storage", "ephemeral.json")
	if err := os.WriteFile(edited, []byte(`{"hand":"edit"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Update(paths, now.Add(time.Hour))
	var sourceErr *Error
	if !errors.As(err, &sourceErr) || sourceErr.Code != "config_source_checkout_dirty" {
		t.Fatalf("err=%T %v want checkout_dirty refusal", err, err)
	}
	if got, _ := os.ReadFile(edited); string(got) != `{"hand":"edit"}` {
		t.Fatalf("human edit discarded: %q", got)
	}
}

func TestUpdateLeavesFreshIndexLock(t *testing.T) {
	now := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	remote := newRemote(t, "darwin:ONE")
	paths := testPaths(filepath.Join(t.TempDir(), "managed"))
	if _, err := Init(paths, remote, "main", now); err != nil {
		t.Fatal(err)
	}
	interruptActivation(t, paths, remote)
	// A live git process outside hostctl may hold a fresh lock.
	lock := filepath.Join(paths.Checkout, ".git", "index.lock")
	fresh := time.Now()
	if err := os.Chtimes(lock, fresh, fresh); err != nil {
		t.Fatal(err)
	}
	_, err := Update(paths, now.Add(time.Hour))
	var sourceErr *Error
	if !errors.As(err, &sourceErr) || sourceErr.Code != "config_source_checkout_dirty" {
		t.Fatalf("err=%T %v want checkout_dirty refusal", err, err)
	}
	if _, err := os.Stat(lock); err != nil {
		t.Fatalf("fresh lock removed: %v", err)
	}
}

func TestUpdateRecordsActivationAfterDeadline(t *testing.T) {
	now := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	remote := newRemote(t, "darwin:ONE")
	paths := testPaths(filepath.Join(t.TempDir(), "managed"))
	if _, err := Init(paths, remote, "main", now); err != nil {
		t.Fatal(err)
	}
	writePrescription(t, remote, "darwin:ONE", "next")
	git(t, remote, "add", ".")
	git(t, remote, "commit", "-m", "next")
	orig := gitActivationExec
	t.Cleanup(func() { gitActivationExec = orig })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gitActivationExec = func(actx context.Context, dir string, args ...string) (string, error) {
		cancel() // the shared deadline expires while files are being written
		return orig(actx, dir, args...)
	}
	updated, err := UpdateContext(ctx, paths, now.Add(time.Hour))
	if err != nil {
		t.Fatalf("activation finished but update failed: %v", err)
	}
	state, err := readStateContext(context.Background(), paths)
	if err != nil {
		t.Fatal(err)
	}
	if updated.CheckoutCommit == nil || state.AppliedCommit != *updated.CheckoutCommit {
		t.Fatalf("applied=%s checkout=%v: activation not recorded", state.AppliedCommit, updated.CheckoutCommit)
	}
	gitActivationExec = orig
	if again, err := Update(paths, now.Add(2*time.Hour)); err != nil || again.State != "ready" {
		t.Fatalf("later update: %+v %v", again, err)
	}
}
