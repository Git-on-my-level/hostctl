package configsource

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/schema"
)

func TestUpdateLastAttemptSuccess(t *testing.T) {
	now := time.Date(2026, 9, 8, 4, 0, 0, 0, time.UTC)
	remote := newRemote(t, "linux:ONE")
	paths := testPaths(filepath.Join(t.TempDir(), "managed"))
	if _, err := Init(paths, remote, "main", now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(LastAttemptPath(paths)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("init wrote last-attempt receipt: %v", err)
	}
	writePrescription(t, remote, "linux:ONE", "next")
	git(t, remote, "add", ".")
	git(t, remote, "commit", "-m", "next")
	updated, err := Update(paths, now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	receipt := readLastAttempt(t, paths)
	started, err := time.Parse(time.RFC3339Nano, receipt.StartedAt)
	if err != nil {
		t.Fatal(err)
	}
	finished, err := time.Parse(time.RFC3339Nano, receipt.FinishedAt)
	if err != nil {
		t.Fatal(err)
	}
	if !finished.After(started) {
		t.Fatal("completion timestamp did not include update execution time")
	}
	if !receipt.OK || receipt.Outcome != "succeeded" || len(receipt.Codes) != 0 || receipt.AppliedCommit == nil || updated.AppliedCommit == nil || *receipt.AppliedCommit != *updated.AppliedCommit {
		t.Fatalf("success receipt=%+v status=%+v", receipt, updated)
	}
	assertLastAttemptOwnerOnly(t, paths)
	assertReceiptMatchesSchema(t, paths)
	if strings.Contains(string(lastAttemptBytes(t, paths)), remote) {
		t.Fatal("success receipt stored remote")
	}
}

func TestUpdateLastAttemptFetchFailure(t *testing.T) {
	now := time.Date(2026, 9, 8, 4, 0, 0, 0, time.UTC)
	remote := newRemote(t, "linux:ONE")
	paths := testPaths(filepath.Join(t.TempDir(), "managed"))
	if _, err := Init(paths, remote, "main", now); err != nil {
		t.Fatal(err)
	}
	orig := gitExec
	t.Cleanup(func() { gitExec = orig })
	gitExec = func(ctx context.Context, dir string, args ...string) (string, error) {
		for _, arg := range args {
			if arg == "fetch" {
				return "", errors.New("reviewed ref fetch denied")
			}
		}
		return orig(ctx, dir, args...)
	}
	_, err := Update(paths, now.Add(time.Hour))
	if err == nil {
		t.Fatal("fetch failure succeeded")
	}
	receipt := readLastAttempt(t, paths)
	if receipt.OK || receipt.Outcome != "failed" || len(receipt.Codes) != 1 || receipt.Codes[0] != "config_source_operation_failed" || receipt.AppliedCommit != nil {
		t.Fatalf("fetch failure receipt=%+v", receipt)
	}
	raw := lastAttemptBytes(t, paths)
	if strings.Contains(string(raw), remote) || strings.Contains(string(raw), "reviewed ref fetch denied") {
		t.Fatalf("fetch failure receipt stored raw input: %s", raw)
	}
	assertReceiptMatchesSchema(t, paths)
}

func TestUpdateLastAttemptFinalVerificationFailure(t *testing.T) {
	now := time.Date(2026, 9, 8, 4, 0, 0, 0, time.UTC)
	remote := newRemote(t, "linux:ONE")
	paths := testPaths(filepath.Join(t.TempDir(), "managed"))
	if _, err := Init(paths, remote, "main", now); err != nil {
		t.Fatal(err)
	}
	orig := gitExec
	t.Cleanup(func() { gitExec = orig })
	observations := 0
	gitExec = func(ctx context.Context, dir string, args ...string) (string, error) {
		if len(args) > 0 && args[0] == "status" {
			observations++
			if observations == 2 {
				return "", errors.New("final observation unavailable")
			}
		}
		return orig(ctx, dir, args...)
	}
	_, err := Update(paths, now.Add(time.Hour))
	var sourceErr *Error
	if !errors.As(err, &sourceErr) || sourceErr.Code != "config_source_checkout_untrusted" {
		t.Fatalf("final verification err=%v", err)
	}
	receipt := readLastAttempt(t, paths)
	if receipt.OK || receipt.Outcome != "refused" || len(receipt.Codes) != 1 || receipt.Codes[0] != "config_source_checkout_untrusted" || receipt.AppliedCommit != nil {
		t.Fatalf("final verification receipt=%+v", receipt)
	}
	raw := lastAttemptBytes(t, paths)
	if strings.Contains(string(raw), remote) || strings.Contains(string(raw), "final observation unavailable") {
		t.Fatalf("final verification receipt stored raw input: %s", raw)
	}
	assertReceiptMatchesSchema(t, paths)
}

func TestUpdateLastAttemptOverlapDoesNotOverwriteWinner(t *testing.T) {
	now := time.Date(2026, 9, 8, 4, 0, 0, 0, time.UTC)
	remote := newRemote(t, "linux:ONE")
	paths := testPaths(filepath.Join(t.TempDir(), "managed"))
	if _, err := Init(paths, remote, "main", now); err != nil {
		t.Fatal(err)
	}
	if _, err := Update(paths, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	before := lastAttemptBytes(t, paths)
	info, err := os.Lstat(LastAttemptPath(paths))
	if err != nil {
		t.Fatal(err)
	}
	held, err := holdUpdateLock(t, paths)
	if err != nil {
		t.Fatal(err)
	}
	defer held()
	_, err = Update(paths, now.Add(2*time.Hour))
	var sourceErr *Error
	if !errors.As(err, &sourceErr) || sourceErr.Code != "config_source_update_in_progress" {
		t.Fatalf("overlap err=%v", err)
	}
	after := lastAttemptBytes(t, paths)
	if string(before) != string(after) {
		t.Fatalf("overlap overwrote in-flight receipt\nbefore=%s\nafter=%s", before, after)
	}
	later, err := os.Lstat(LastAttemptPath(paths))
	if err != nil || later.ModTime() != info.ModTime() {
		t.Fatalf("overlap changed receipt mtime before=%v after=%v err=%v", info.ModTime(), later.ModTime(), err)
	}
}

func TestUpdateLastAttemptOverlapWithoutPriorReceiptWritesNothing(t *testing.T) {
	now := time.Date(2026, 9, 8, 4, 0, 0, 0, time.UTC)
	remote := newRemote(t, "linux:ONE")
	paths := testPaths(filepath.Join(t.TempDir(), "managed"))
	if _, err := Init(paths, remote, "main", now); err != nil {
		t.Fatal(err)
	}
	held, err := holdUpdateLock(t, paths)
	if err != nil {
		t.Fatal(err)
	}
	defer held()
	_, err = Update(paths, now.Add(time.Hour))
	var sourceErr *Error
	if !errors.As(err, &sourceErr) || sourceErr.Code != "config_source_update_in_progress" {
		t.Fatalf("overlap err=%v", err)
	}
	if _, err := os.Lstat(LastAttemptPath(paths)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("overlap wrote a receipt: %v", err)
	}
}

func TestReadOnlyConfigSourcePathsDoNotWriteLastAttempt(t *testing.T) {
	now := time.Date(2026, 9, 8, 4, 0, 0, 0, time.UTC)
	remote := newRemote(t, "linux:ONE")
	paths := testPaths(filepath.Join(t.TempDir(), "managed"))
	if _, err := Init(paths, remote, "main", now); err != nil {
		t.Fatal(err)
	}
	state, err := ReadState(paths)
	if err != nil {
		t.Fatal(err)
	}
	plan := UpdatePlan(paths, state)
	if len(plan.Actions) != 6 {
		t.Fatalf("plan=%+v", plan)
	}
	Inspect(paths, nil)
	if _, err := os.Lstat(LastAttemptPath(paths)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read-only path wrote last-attempt receipt: %v", err)
	}
}

func TestUpdateLastAttemptWriteFailureDoesNotReportSuccess(t *testing.T) {
	now := time.Date(2026, 9, 8, 4, 0, 0, 0, time.UTC)
	remote := newRemote(t, "linux:ONE")
	paths := testPaths(filepath.Join(t.TempDir(), "managed"))
	if _, err := Init(paths, remote, "main", now); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(LastAttemptPath(paths), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := Update(paths, now.Add(time.Hour))
	var sourceErr *Error
	if !errors.As(err, &sourceErr) || sourceErr.Code != "config_source_receipt_write_failed" || sourceErr.Refusal {
		t.Fatalf("receipt write failure err=%T %v", err, err)
	}
}

func TestWriteLastAttemptRefusesSymlink(t *testing.T) {
	paths := testPaths(filepath.Join(t.TempDir(), "managed"))
	if err := os.MkdirAll(paths.Base, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(paths.Base, "elsewhere")
	if err := os.WriteFile(target, []byte("nope\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, LastAttemptPath(paths)); err != nil {
		t.Fatal(err)
	}
	commit := "0123456789abcdef0123456789abcdef01234567"
	err := writeLastAttempt(paths, LastAttempt{
		SchemaVersion: LastAttemptSchemaVersion,
		StartedAt:     time.Date(2026, 9, 8, 4, 0, 0, 0, time.UTC).Format(time.RFC3339Nano),
		FinishedAt:    time.Date(2026, 9, 8, 4, 0, 0, 0, time.UTC).Format(time.RFC3339Nano),
		OK:            true,
		Outcome:       "succeeded",
		Codes:         []string{},
		AppliedCommit: &commit,
	})
	if err == nil {
		t.Fatal("symlink last-attempt was replaced")
	}
	data, err := os.ReadFile(target)
	if err != nil || string(data) != "nope\n" {
		t.Fatalf("symlink target mutated: %s err=%v", data, err)
	}
}

func readLastAttempt(t *testing.T, paths Paths) LastAttempt {
	t.Helper()
	assertLastAttemptOwnerOnly(t, paths)
	data := lastAttemptBytes(t, paths)
	if len(data) > lastAttemptMaxBytes {
		t.Fatalf("receipt bytes=%d", len(data))
	}
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	var attempt LastAttempt
	if err := decoder.Decode(&attempt); err != nil {
		t.Fatalf("decode receipt: %v", err)
	}
	return attempt
}

func lastAttemptBytes(t *testing.T, paths Paths) []byte {
	t.Helper()
	data, err := os.ReadFile(LastAttemptPath(paths))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func assertLastAttemptOwnerOnly(t *testing.T, paths Paths) {
	t.Helper()
	info, err := os.Lstat(LastAttemptPath(paths))
	if err != nil {
		t.Fatal(err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		t.Fatalf("receipt mode=%v", info.Mode())
	}
}

func assertReceiptMatchesSchema(t *testing.T, paths Paths) {
	t.Helper()
	v, err := schema.NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	if findings := v.ValidateJSON("hostctl/config-source-last-attempt/1.0", lastAttemptBytes(t, paths)); len(findings) != 0 {
		t.Fatalf("receipt schema: %v", findings)
	}
}
