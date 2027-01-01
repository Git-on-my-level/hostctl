package configsource

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func advanceRemote(t *testing.T, remote, marker string) string {
	t.Helper()
	writePrescription(t, remote, "linux:ONE", marker)
	git(t, remote, "add", ".")
	git(t, remote, "commit", "-m", marker)
	return refValue(t, remote, "HEAD")
}

func writeGitLock(t *testing.T, checkout, name string, age time.Duration) string {
	t.Helper()
	path := filepath.Join(checkout, ".git", name)
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-age)
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeTestActivationJournal(t *testing.T, paths Paths, from, to string) {
	t.Helper()
	journal := activationJournal{
		SchemaVersion: activationJournalSchemaVersion,
		From:          from,
		To:            to,
		StartedAt:     time.Now().UTC().Format(time.RFC3339Nano),
	}
	if err := writeActivationJournal(paths, journal); err != nil {
		t.Fatal(err)
	}
}

func fetchReviewed(t *testing.T, paths Paths, want string) {
	t.Helper()
	got, err := fetchRef(context.Background(), paths.Checkout, "main")
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("fetched %s want %s", got, want)
	}
}

func TestUpdateRecoversInterruptedActivationWithStaleHEADLock(t *testing.T) {
	now := time.Date(2026, 12, 31, 8, 0, 0, 0, time.UTC)
	remote := newRemote(t, "linux:ONE")
	paths := testPaths(filepath.Join(t.TempDir(), "managed"))
	initial, err := Init(paths, remote, "main", now)
	if err != nil {
		t.Fatal(err)
	}
	from := *initial.AppliedCommit
	to := advanceRemote(t, remote, "next")
	fetchReviewed(t, paths, to)
	git(t, paths.Checkout, "checkout", to, "--", ".")
	if head := refValue(t, paths.Checkout, "HEAD"); head != from {
		t.Fatalf("fixture moved HEAD to %s want %s", head, from)
	}
	headLock := writeGitLock(t, paths.Checkout, "HEAD.lock", staleGitLockAge+time.Minute)
	indexLock := writeGitLock(t, paths.Checkout, "index.lock", staleGitLockAge+time.Minute)
	writeTestActivationJournal(t, paths, from, to)

	updated, err := Update(paths, now.Add(2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if updated.CheckoutCommit == nil || updated.AppliedCommit == nil || *updated.CheckoutCommit != to || *updated.AppliedCommit != to || !updated.InSync || updated.CheckoutClean == nil || !*updated.CheckoutClean {
		t.Fatalf("recovered status=%+v", updated)
	}
	for _, path := range []string{headLock, indexLock, activationJournalPath(paths)} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("recovery left %s: %v", path, err)
		}
	}
}

func TestUpdateRecordsCompletedActivationFromJournal(t *testing.T) {
	now := time.Date(2026, 12, 31, 8, 0, 0, 0, time.UTC)
	remote := newRemote(t, "linux:ONE")
	paths := testPaths(filepath.Join(t.TempDir(), "managed"))
	initial, err := Init(paths, remote, "main", now)
	if err != nil {
		t.Fatal(err)
	}
	from := *initial.AppliedCommit
	to := advanceRemote(t, remote, "next")
	fetchReviewed(t, paths, to)
	git(t, paths.Checkout, "checkout", "--detach", to)
	writeTestActivationJournal(t, paths, from, to)

	updated, err := Update(paths, now.Add(2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if updated.AppliedCommit == nil || *updated.AppliedCommit != to || updated.CheckoutCommit == nil || *updated.CheckoutCommit != to || !updated.InSync {
		t.Fatalf("recorded status=%+v", updated)
	}
	if _, err := os.Lstat(activationJournalPath(paths)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("activation journal remains: %v", err)
	}
}

func TestUpdateRecoversLegacyInterruptedActivationWithoutJournal(t *testing.T) {
	now := time.Date(2026, 12, 31, 8, 0, 0, 0, time.UTC)
	remote := newRemote(t, "linux:ONE")
	paths := testPaths(filepath.Join(t.TempDir(), "managed"))
	initial, err := Init(paths, remote, "main", now)
	if err != nil {
		t.Fatal(err)
	}
	from := *initial.AppliedCommit
	to := advanceRemote(t, remote, "next")
	fetchReviewed(t, paths, to)
	git(t, paths.Checkout, "checkout", to, "--", ".")
	if head := refValue(t, paths.Checkout, "HEAD"); head != from {
		t.Fatalf("fixture moved HEAD to %s want %s", head, from)
	}
	headLock := writeGitLock(t, paths.Checkout, "HEAD.lock", staleGitLockAge+time.Minute)

	updated, err := Update(paths, now.Add(2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if updated.AppliedCommit == nil || *updated.AppliedCommit != to || updated.CheckoutCommit == nil || *updated.CheckoutCommit != to || !updated.InSync {
		t.Fatalf("legacy recovered status=%+v", updated)
	}
	if _, err := os.Lstat(headLock); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("legacy recovery left HEAD.lock: %v", err)
	}
	if _, err := os.Lstat(activationJournalPath(paths)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("legacy recovery left journal: %v", err)
	}
	if head := refValue(t, paths.Checkout, "HEAD"); head != to {
		t.Fatalf("legacy recovery HEAD=%s want %s", head, to)
	}
}

func TestUpdateRefusesHumanEditOnActivationPath(t *testing.T) {
	now := time.Date(2026, 12, 31, 8, 0, 0, 0, time.UTC)
	remote := newRemote(t, "linux:ONE")
	paths := testPaths(filepath.Join(t.TempDir(), "managed"))
	initial, err := Init(paths, remote, "main", now)
	if err != nil {
		t.Fatal(err)
	}
	from := *initial.AppliedCommit
	to := advanceRemote(t, remote, "next")
	fetchReviewed(t, paths, to)
	writeTestActivationJournal(t, paths, from, to)
	edited := filepath.Join(paths.Checkout, "hosts", "fixture", "storage", "ephemeral.json")
	if err := os.WriteFile(edited, []byte("human edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err = Update(paths, now.Add(2*time.Hour))
	var sourceErr *Error
	if !errors.As(err, &sourceErr) || sourceErr.Code != "config_source_checkout_dirty" || !sourceErr.Refusal {
		t.Fatalf("human edit err=%T %v", err, err)
	}
	data, readErr := os.ReadFile(edited)
	if readErr != nil || string(data) != "human edit\n" {
		t.Fatalf("human edit was overwritten: %q %v", data, readErr)
	}
	if _, statErr := os.Lstat(activationJournalPath(paths)); statErr != nil {
		t.Fatalf("refused recovery removed journal: %v", statErr)
	}
}

func TestUpdateRefusesTruncatedActivationPath(t *testing.T) {
	now := time.Date(2026, 12, 31, 8, 0, 0, 0, time.UTC)
	remote := newRemote(t, "linux:ONE")
	paths := testPaths(filepath.Join(t.TempDir(), "managed"))
	initial, err := Init(paths, remote, "main", now)
	if err != nil {
		t.Fatal(err)
	}
	from := *initial.AppliedCommit
	to := advanceRemote(t, remote, "next")
	fetchReviewed(t, paths, to)
	writeTestActivationJournal(t, paths, from, to)
	edited := filepath.Join(paths.Checkout, "hosts", "fixture", "storage", "ephemeral.json")
	if err := os.WriteFile(edited, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	_, err = Update(paths, now.Add(2*time.Hour))
	var sourceErr *Error
	if !errors.As(err, &sourceErr) || sourceErr.Code != "config_source_checkout_dirty" || !sourceErr.Refusal {
		t.Fatalf("truncated path err=%T %v", err, err)
	}
	data, readErr := os.ReadFile(edited)
	if readErr != nil || len(data) != 0 {
		t.Fatalf("truncated file changed: %q %v", data, readErr)
	}
}

func TestUpdateClearsStaleHEADLockOnCleanCheckout(t *testing.T) {
	now := time.Date(2026, 12, 31, 8, 0, 0, 0, time.UTC)
	remote := newRemote(t, "linux:ONE")
	paths := testPaths(filepath.Join(t.TempDir(), "managed"))
	if _, err := Init(paths, remote, "main", now); err != nil {
		t.Fatal(err)
	}
	to := advanceRemote(t, remote, "next")
	lock := writeGitLock(t, paths.Checkout, "HEAD.lock", staleGitLockAge+time.Minute)

	updated, err := Update(paths, now.Add(2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if updated.AppliedCommit == nil || *updated.AppliedCommit != to || !updated.InSync {
		t.Fatalf("updated status=%+v", updated)
	}
	if _, err := os.Lstat(lock); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale HEAD.lock remains: %v", err)
	}
}

func TestUpdateRefusesFreshGitLockBeforeWritingTree(t *testing.T) {
	now := time.Date(2026, 12, 31, 8, 0, 0, 0, time.UTC)
	remote := newRemote(t, "linux:ONE")
	paths := testPaths(filepath.Join(t.TempDir(), "managed"))
	initial, err := Init(paths, remote, "main", now)
	if err != nil {
		t.Fatal(err)
	}
	from := *initial.AppliedCommit
	advanceRemote(t, remote, "next")
	lock := writeGitLock(t, paths.Checkout, "HEAD.lock", 0)

	_, err = Update(paths, now.Add(2*time.Hour))
	if err == nil {
		t.Fatal("fresh git lock was removed and update succeeded")
	}
	if _, statErr := os.Lstat(lock); statErr != nil {
		t.Fatalf("fresh HEAD.lock was removed: %v", statErr)
	}
	if _, statErr := os.Lstat(activationJournalPath(paths)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("refused activation wrote journal: %v", statErr)
	}
	status := Inspect(paths, nil)
	if status.State != "ready" || status.CheckoutClean == nil || !*status.CheckoutClean || status.CheckoutCommit == nil || *status.CheckoutCommit != from {
		t.Fatalf("refused activation dirtied checkout: %+v", status)
	}
}
