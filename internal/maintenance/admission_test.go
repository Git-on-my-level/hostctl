package maintenance

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func admissionFixture(t *testing.T) time.Time {
	t.Helper()
	root := t.TempDir()
	t.Setenv("HOME", filepath.Join(root, "home"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "state"))
	if err := os.MkdirAll(filepath.Join(root, "home"), 0700); err != nil {
		t.Fatal(err)
	}
	return time.Now().UTC().Truncate(time.Microsecond)
}

func TestAdmissionLatestAttemptWinsAndOlderCompletionCannotOverwrite(t *testing.T) {
	now := admissionFixture(t)
	store, err := ScopedAdmissionStore("targets")
	if err != nil {
		t.Fatal(err)
	}
	older, err := store.Begin("older", "targets", "sha256:old", now)
	if err != nil {
		t.Fatal(err)
	}
	newer, err := store.Begin("newer", "targets", "sha256:new", now.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Complete(older, "refused", 2, "apply_lock_unavailable", now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	current, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if current.ID != newer.ID || current.Outcome != "attempted" {
		t.Fatalf("older completion replaced newer attempt: %+v", current)
	}
	if err := store.Complete(newer, "refused", 2, "apply_lock_unavailable", now.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	current, err = store.Read()
	if err != nil || current.ID != newer.ID || current.Outcome != "refused" || current.Code != "apply_lock_unavailable" {
		t.Fatalf("newer completion not retained: %+v err=%v", current, err)
	}
}

func TestAdmissionConcurrentBeginsRetainNewestTimestamp(t *testing.T) {
	now := admissionFixture(t)
	store, err := ScopedAdmissionStore("targets")
	if err != nil {
		t.Fatal(err)
	}
	const attempts = 12
	var wg sync.WaitGroup
	for i := 0; i < attempts; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := store.Begin(fmt.Sprintf("attempt-%02d", i), "targets", "digest", now.Add(time.Duration(i)*time.Second)); err != nil {
				t.Errorf("begin %d: %v", i, err)
			}
		}()
	}
	wg.Wait()
	current, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if current.ID != "attempt-11" || current.StartedAt != now.Add(11*time.Second).Format(time.RFC3339Nano) {
		t.Fatalf("latest concurrent attempt lost: %+v", current)
	}
}

func contendedSkip(t *testing.T, store AdmissionStore, id string, at time.Time) Admission {
	t.Helper()
	attempt, err := store.Begin(id, "", "digest", at)
	if err != nil {
		t.Fatal(err)
	}
	wait := &LockWait{WaitedMS: 180000, DeadlineMS: 180000, Attempts: 93, HolderMode: "exclusive", HolderIdentity: "unknown"}
	stored, superseded, err := store.CompleteWith(attempt, AdmissionCompletion{Outcome: "skipped", ExitCode: 0, Code: AdmissionLockContendedCode, LockWait: wait, At: at.Add(3 * time.Minute)})
	if err != nil || superseded {
		t.Fatalf("skip not recorded: superseded=%v err=%v", superseded, err)
	}
	return stored
}

func TestAdmissionLockSkipStreakCountsAndAdmissionResetsIt(t *testing.T) {
	now := admissionFixture(t)
	store, err := ScopedAdmissionStore("")
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 3; i++ {
		got := contendedSkip(t, store, fmt.Sprintf("skip-%d", i), now.Add(time.Duration(i)*time.Hour))
		if got.ConsecutiveLockSkips != i || got.LockWait == nil || got.Code != AdmissionLockContendedCode {
			t.Fatalf("skip %d stored %+v", i, got)
		}
	}
	// An interrupted attempt and a non-contention refusal carry the streak; they
	// are neither admissions nor contention skips.
	interrupted, err := store.Begin("interrupted", "", "digest", now.Add(4*time.Hour))
	if err != nil || interrupted.ConsecutiveLockSkips != 3 {
		t.Fatalf("begin did not carry streak: %+v err=%v", interrupted, err)
	}
	refused, err := store.Begin("refused", "", "digest", now.Add(5*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	stored, _, err := store.CompleteWith(refused, AdmissionCompletion{Outcome: "refused", ExitCode: 5, Code: "storage_lock_wait_interrupted", At: now.Add(5 * time.Hour)})
	if err != nil || stored.ConsecutiveLockSkips != 3 || stored.LastAdmittedAt != "" || stored.LockWait != nil {
		t.Fatalf("refusal changed streak: %+v err=%v", stored, err)
	}
	admitted, err := store.Begin("admitted", "", "digest", now.Add(6*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	at := now.Add(6*time.Hour + time.Minute)
	stored, _, err = store.CompleteWith(admitted, AdmissionCompletion{Outcome: "admitted", ExitCode: 0, At: at})
	if err != nil || stored.ConsecutiveLockSkips != 0 || stored.LastAdmittedAt != at.Format(time.RFC3339Nano) {
		t.Fatalf("admission did not reset streak: %+v err=%v", stored, err)
	}
	got := contendedSkip(t, store, "skip-after", now.Add(7*time.Hour))
	if got.ConsecutiveLockSkips != 1 || got.LastAdmittedAt != at.Format(time.RFC3339Nano) {
		t.Fatalf("streak did not restart from the admission: %+v", got)
	}
}

func TestAdmittedCompletionResetsStreakCopiedOntoNewerAttempt(t *testing.T) {
	now := admissionFixture(t)
	store, err := ScopedAdmissionStore("")
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= LockStarvedAfter; i++ {
		contendedSkip(t, store, fmt.Sprintf("skip-%d", i), now.Add(time.Duration(i)*time.Hour))
	}
	holder, err := store.Begin("holder", "", "digest", now.Add(4*time.Hour))
	if err != nil || holder.ConsecutiveLockSkips != LockStarvedAfter {
		t.Fatalf("holder=%+v err=%v", holder, err)
	}
	// The holder already owns the storage lock. A later invocation publishes
	// its attempt and copies the streak before the holder can record admission.
	newer, err := store.Begin("newer", "", "digest", now.Add(5*time.Hour))
	if err != nil || newer.ID == holder.ID || newer.ConsecutiveLockSkips != LockStarvedAfter || newer.Outcome != "attempted" {
		t.Fatalf("newer begin=%+v err=%v", newer, err)
	}
	refused, superseded, err := store.CompleteWith(holder, AdmissionCompletion{Outcome: "refused", ExitCode: 5, Code: "storage_lock_wait_interrupted", At: now.Add(5*time.Hour + time.Minute)})
	if err != nil || !superseded || refused.ID != newer.ID || refused.Outcome != "attempted" || refused.ConsecutiveLockSkips != LockStarvedAfter {
		t.Fatalf("refusal cleared or overwrote the newer attempt: superseded=%v stored=%+v err=%v", superseded, refused, err)
	}
	at := now.Add(5*time.Hour + 2*time.Minute)
	admitted, superseded, err := store.CompleteWith(holder, AdmissionCompletion{Outcome: "admitted", ExitCode: 0, At: at})
	if err != nil || !superseded {
		t.Fatalf("admitted completion was not applied as a superseded streak reset: superseded=%v err=%v stored=%+v", superseded, err, admitted)
	}
	if admitted.ID != newer.ID || admitted.Outcome != "attempted" || admitted.ConsecutiveLockSkips != 0 || admitted.LastAdmittedAt != at.Format(time.RFC3339Nano) {
		t.Fatalf("admitted run left the copied streak in place: %+v", admitted)
	}
	got := contendedSkip(t, store, "after", now.Add(6*time.Hour))
	if got.ConsecutiveLockSkips != 1 || got.LastAdmittedAt != at.Format(time.RFC3339Nano) {
		t.Fatalf("next skip counted from the stale streak: %+v", got)
	}
}

func TestAdmittedCompletionClearsStreakLeftBySupersedingSkip(t *testing.T) {
	now := admissionFixture(t)
	store, err := ScopedAdmissionStore("")
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= LockStarvedAfter; i++ {
		contendedSkip(t, store, fmt.Sprintf("skip-%d", i), now.Add(time.Duration(i)*time.Hour))
	}
	holder, err := store.Begin("holder", "", "digest", now.Add(4*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	newer, err := store.Begin("newer", "", "digest", now.Add(5*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	wait := &LockWait{WaitedMS: 180000, DeadlineMS: 180000, Attempts: 93, HolderMode: "exclusive", HolderIdentity: "unknown"}
	skipped, superseded, err := store.CompleteWith(newer, AdmissionCompletion{Outcome: "skipped", ExitCode: 0, Code: AdmissionLockContendedCode, LockWait: wait, At: now.Add(5*time.Hour + 3*time.Minute)})
	if err != nil || superseded || skipped.ConsecutiveLockSkips != LockStarvedAfter+1 || skipped.ID != newer.ID {
		t.Fatalf("superseding skip=%+v superseded=%v err=%v", skipped, superseded, err)
	}
	at := now.Add(6 * time.Hour)
	stored, superseded, err := store.CompleteWith(holder, AdmissionCompletion{Outcome: "admitted", ExitCode: 0, At: at})
	if err != nil || !superseded || stored.ID != newer.ID || stored.Outcome != "skipped" || stored.ConsecutiveLockSkips != 0 || stored.LastAdmittedAt != at.Format(time.RFC3339Nano) {
		t.Fatalf("admission did not clear the skip that replaced it: superseded=%v stored=%+v err=%v", superseded, stored, err)
	}
	current, err := store.Read()
	if err != nil || current.ConsecutiveLockSkips != 0 || current.ID != newer.ID {
		t.Fatalf("disk receipt=%+v err=%v", current, err)
	}
}

func TestOlderAdmissionDoesNotMoveLastAdmittedAtBackwards(t *testing.T) {
	now := admissionFixture(t)
	store, err := ScopedAdmissionStore("")
	if err != nil {
		t.Fatal(err)
	}
	older, err := store.Begin("older", "", "digest", now)
	if err != nil {
		t.Fatal(err)
	}
	newer, err := store.Begin("newer", "", "digest", now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	later := now.Add(2 * time.Hour)
	stored, superseded, err := store.CompleteWith(newer, AdmissionCompletion{Outcome: "admitted", ExitCode: 0, At: later})
	if err != nil || superseded || stored.ConsecutiveLockSkips != 0 || stored.LastAdmittedAt != later.Format(time.RFC3339Nano) {
		t.Fatalf("newer admission=%+v superseded=%v err=%v", stored, superseded, err)
	}
	earlier := now.Add(90 * time.Minute)
	stored, superseded, err = store.CompleteWith(older, AdmissionCompletion{Outcome: "admitted", ExitCode: 0, At: earlier})
	if err != nil || !superseded || stored.ID != newer.ID || stored.Outcome != "admitted" || stored.LastAdmittedAt != later.Format(time.RFC3339Nano) || stored.ConsecutiveLockSkips != 0 {
		t.Fatalf("older admission rewrote the newer one: superseded=%v stored=%+v err=%v", superseded, stored, err)
	}
}

func TestAdmissionLockWaitEvidenceOnlyOnContentionSkip(t *testing.T) {
	now := admissionFixture(t)
	store, err := ScopedAdmissionStore("")
	if err != nil {
		t.Fatal(err)
	}
	attempt, err := store.Begin("a", "", "digest", now)
	if err != nil {
		t.Fatal(err)
	}
	wait := &LockWait{Attempts: 1, HolderMode: "exclusive", HolderIdentity: "unknown"}
	if _, _, err := store.CompleteWith(attempt, AdmissionCompletion{Outcome: "admitted", LockWait: wait, At: now}); err == nil {
		t.Fatal("admitted run accepted lock-wait evidence")
	}
	if _, _, err := store.CompleteWith(attempt, AdmissionCompletion{Outcome: "skipped", Code: AdmissionLockContendedCode, At: now}); err == nil {
		t.Fatal("contention skip accepted without lock-wait evidence")
	}
	bad := *wait
	bad.HolderIdentity = "pid 42"
	if _, _, err := store.CompleteWith(attempt, AdmissionCompletion{Outcome: "skipped", Code: AdmissionLockContendedCode, LockWait: &bad, At: now}); err == nil {
		t.Fatal("a guessed holder identity was recorded")
	}
	current, err := store.Read()
	if err != nil || current.Outcome != "attempted" {
		t.Fatalf("rejected completions changed the receipt: %+v err=%v", current, err)
	}
}

func TestAdmissionSkipNeverTouchesExecutionReceipt(t *testing.T) {
	now := admissionFixture(t)
	execution, err := DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(execution.Path), 0o700); err != nil {
		t.Fatal(err)
	}
	original := []byte(`{"schema_version":"1.0","last":{"id":"run","config_digest":"d","started_at":"2026-01-01T00:00:00Z","completed_at":"2026-01-01T00:01:00Z","outcome":"running"},"consecutive_failures":0,"consecutive_no_progress":0,"interrupted_runs":0}`)
	if err := os.WriteFile(execution.Path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := ScopedAdmissionStore("")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < LockStarvedAfter; i++ {
		contendedSkip(t, store, fmt.Sprintf("skip-%d", i), now.Add(time.Duration(i)*time.Hour))
	}
	after, err := os.ReadFile(execution.Path)
	if err != nil || string(after) != string(original) {
		t.Fatalf("contention skips rewrote the whole-host execution receipt (begun-but-unfinished evidence): err=%v\n%s", err, after)
	}
}
