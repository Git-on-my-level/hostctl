package maintenance

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/localstate"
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

func testLockWait() *LockWait {
	return &LockWait{WaitedMS: 180000, DeadlineMS: 180000, Attempts: 93, HolderMode: "exclusive", HolderIdentity: "unknown"}
}

func skipCount(t *testing.T, a Admission) int {
	t.Helper()
	if a.ConsecutiveLockSkips == nil {
		t.Fatalf("no streak overlaid: %+v", a)
	}
	return *a.ConsecutiveLockSkips
}

func finishSkip(t *testing.T, store AdmissionStore, attempt Admission, at time.Time) (Admission, bool) {
	t.Helper()
	stored, superseded, err := store.CompleteWith(attempt, AdmissionCompletion{Outcome: "skipped", ExitCode: 0, Code: AdmissionLockContendedCode, LockWait: testLockWait(), At: at})
	if err != nil {
		t.Fatal(err)
	}
	return stored, superseded
}

func contendedSkip(t *testing.T, store AdmissionStore, id string, at time.Time) Admission {
	t.Helper()
	attempt, err := store.Begin(id, "", "digest", at)
	if err != nil {
		t.Fatal(err)
	}
	stored, superseded := finishSkip(t, store, attempt, at.Add(3*time.Minute))
	if superseded {
		t.Fatalf("skip %s superseded", id)
	}
	return stored
}

func admit(t *testing.T, store AdmissionStore, id string, at time.Time) Admission {
	t.Helper()
	attempt, err := store.Begin(id, "", "digest", at)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.RecordAdmitted(attempt, at); err != nil {
		t.Fatal(err)
	}
	return attempt
}

func streakOf(t *testing.T, store AdmissionStore) LockSkipStreak {
	t.Helper()
	streak, err := store.ReadStreak("")
	if err != nil {
		t.Fatal(err)
	}
	return streak
}

func TestAdmissionLockSkipStreakCountsAndAdmissionResetsIt(t *testing.T) {
	now := admissionFixture(t)
	store, err := ScopedAdmissionStore("")
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 3; i++ {
		got := contendedSkip(t, store, fmt.Sprintf("skip-%d", i), now.Add(time.Duration(i)*time.Hour))
		if skipCount(t, got) != i || got.LockWait == nil || got.Code != AdmissionLockContendedCode {
			t.Fatalf("skip %d stored %+v", i, got)
		}
	}
	// An interrupted attempt and a non-contention refusal carry the streak.
	if _, err := store.Begin("interrupted", "", "digest", now.Add(4*time.Hour)); err != nil {
		t.Fatal(err)
	}
	refused, err := store.Begin("refused", "", "digest", now.Add(5*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	stored, _, err := store.CompleteWith(refused, AdmissionCompletion{Outcome: "refused", ExitCode: 5, Code: "storage_lock_wait_interrupted", At: now.Add(5 * time.Hour)})
	if err != nil || skipCount(t, stored) != 3 || stored.LastAdmittedAt != "" {
		t.Fatalf("refusal changed streak: %+v err=%v", stored, err)
	}
	at := now.Add(6 * time.Hour)
	admitted := admit(t, store, "admitted", at)
	if s := streakOf(t, store); s.ConsecutiveLockSkips != 0 || s.LastAdmittedAt != at.Format(time.RFC3339Nano) || s.LastAdmittedID != "admitted" {
		t.Fatalf("admission did not reset the streak: %+v", s)
	}
	if err := store.Complete(admitted, "admitted", 0, "", at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	got := contendedSkip(t, store, "skip-after", now.Add(7*time.Hour))
	if skipCount(t, got) != 1 || got.LastAdmittedAt != at.Format(time.RFC3339Nano) {
		t.Fatalf("streak did not restart from the admission: %+v", got)
	}
}

// F1: a long admitted run must not leave a stale streak, in either order of
// its completion and a newer waiter's skip.
func TestAdmissionLongRunAndNewerWaiterInterleavings(t *testing.T) {
	for _, order := range []string{"admitted_completes_first", "skip_recorded_first"} {
		t.Run(order, func(t *testing.T) {
			now := admissionFixture(t)
			store, err := ScopedAdmissionStore("")
			if err != nil {
				t.Fatal(err)
			}
			contendedSkip(t, store, "s1", now)
			contendedSkip(t, store, "s2", now.Add(time.Hour))
			// A acquires the lock at 2h and runs ten minutes.
			a := admit(t, store, "A", now.Add(2*time.Hour))
			// B begins five minutes later, waits three minutes, and skips.
			b, err := store.Begin("B", "", "digest", now.Add(2*time.Hour+5*time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			skipAt := now.Add(2*time.Hour + 8*time.Minute)
			aDone := now.Add(2*time.Hour + 10*time.Minute)
			if order == "admitted_completes_first" {
				if err := store.Complete(a, "admitted", 0, "", aDone); err != nil {
					t.Fatal(err)
				}
				finishSkip(t, store, b, skipAt.Add(3*time.Minute))
			} else {
				got, superseded := finishSkip(t, store, b, skipAt)
				if superseded || skipCount(t, got) != 1 {
					t.Fatalf("B skip: superseded=%v %+v", superseded, got)
				}
				if err := store.Complete(a, "admitted", 0, "", aDone); err != nil {
					t.Fatal(err)
				}
			}
			if s := streakOf(t, store); s.ConsecutiveLockSkips != 1 || s.LastAdmittedID != "A" {
				t.Fatalf("stale streak after an admission: %+v", s)
			}
		})
	}
}

// A skip whose wait began before an admission was recorded did not observe
// starvation: the host admitted a run during that wait.
func TestAdmissionSkipWhoseWaitSpannedAnAdmissionIsNotCounted(t *testing.T) {
	now := admissionFixture(t)
	store, err := ScopedAdmissionStore("")
	if err != nil {
		t.Fatal(err)
	}
	contendedSkip(t, store, "s1", now)
	waiter, err := store.Begin("waiter", "", "digest", now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	// Another invocation is admitted during the waiter's wait.
	other, err := store.Begin("other", "", "digest", now.Add(time.Hour+time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.RecordAdmitted(other, now.Add(time.Hour+time.Minute)); err != nil {
		t.Fatal(err)
	}
	got, superseded := finishSkip(t, store, waiter, now.Add(time.Hour+3*time.Minute))
	if !superseded || skipCount(t, got) != 0 {
		t.Fatalf("superseded=%v got=%+v", superseded, got)
	}
	if s := streakOf(t, store); s.LastSkipID != "waiter" || s.LockWait == nil {
		t.Fatalf("skip evidence not recorded: %+v", s)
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
	wait := testLockWait()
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
	if _, err := store.ReadStreak(""); !os.IsNotExist(err) {
		t.Fatalf("rejected completions wrote a streak: %v", err)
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
	original := []byte(`{"schema_version":"1.0","last":{"id":"run","config_digest":"d","started_at":"2026-01-01T00:00:00Z","outcome":"running"},"consecutive_failures":0,"consecutive_no_progress":0,"interrupted_runs":0}`)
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

// preChangeAdmission is the receipt struct of the release before the
// lock-skip streak existed, copied verbatim. A rolled-back binary decodes the
// receipt strictly with exactly this shape.
type preChangeAdmission struct {
	SchemaVersion   string `json:"schema_version"`
	ID              string `json:"id"`
	Scope           string `json:"scope,omitempty"`
	ConfigDigest    string `json:"config_digest,omitempty"`
	StartedAt       string `json:"started_at"`
	CompletedAt     string `json:"completed_at,omitempty"`
	Outcome         string `json:"outcome"`
	ExitCode        *int   `json:"exit_code,omitempty"`
	Code            string `json:"code,omitempty"`
	StorageLockPath string `json:"storage_lock_path"`
}

// F2(b): whatever this build writes, the previous release still decodes.
func TestAdmissionReceiptStaysDecodableByThePreviousRelease(t *testing.T) {
	now := admissionFixture(t)
	store, err := ScopedAdmissionStore("")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < LockStarvedAfter; i++ {
		contendedSkip(t, store, fmt.Sprintf("skip-%d", i), now.Add(time.Duration(i)*time.Hour))
		var old preChangeAdmission
		if err := localstate.Read(store.Path, &old); err != nil {
			t.Fatalf("previous release cannot decode the receipt this build wrote: %v", err)
		}
		if old.Outcome != "skipped" || old.Code != AdmissionLockContendedCode {
			t.Fatalf("old=%+v", old)
		}
	}
	admit(t, store, "admitted", now.Add(4*time.Hour))
	var old preChangeAdmission
	if err := localstate.Read(store.Path, &old); err != nil || old.Outcome != "attempted" {
		t.Fatalf("old=%+v err=%v", old, err)
	}
}

// F2(a): a present receipt this build cannot decode (for example one written
// by a different release) is replaced, but I/O and ownership faults stay fatal.
func TestAdmissionReplacesUndecodableReceiptButNotInsecureOne(t *testing.T) {
	now := admissionFixture(t)
	store, err := ScopedAdmissionStore("")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Begin("first", "", "digest", now); err != nil {
		t.Fatal(err)
	}
	for _, foreign := range []string{
		`{"schema_version":"1.0","id":"x","started_at":"2026-01-01T00:00:00Z","outcome":"skipped","storage_lock_path":"/l","future_field":1}`,
		`{"schema_version":"9.9","id":"x","started_at":"2026-01-01T00:00:00Z","outcome":"attempted","storage_lock_path":"/l"}`,
		`{broken`,
	} {
		if err := os.WriteFile(store.Path, []byte(foreign), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Read(); err == nil {
			t.Fatalf("foreign receipt read as valid: %s", foreign)
		}
		now = now.Add(time.Minute)
		attempt, err := store.Begin("after-"+foreign[:5], "", "digest", now)
		if err != nil {
			t.Fatalf("undecodable receipt wedged admission: %v", err)
		}
		if current, err := store.Read(); err != nil || current.ID != attempt.ID {
			t.Fatalf("undecodable receipt not replaced: %+v err=%v", current, err)
		}
	}
	// An insecure receipt is not "undecodable": it is never replaced.
	if err := os.Chmod(store.Path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Begin("insecure", "", "digest", now.Add(time.Hour)); err == nil {
		t.Fatal("insecure receipt was replaced")
	}
}

func TestAdmissionUndecodableStreakIsReplacedAndMarked(t *testing.T) {
	now := admissionFixture(t)
	store, err := ScopedAdmissionStore("")
	if err != nil {
		t.Fatal(err)
	}
	contendedSkip(t, store, "s1", now)
	if err := os.WriteFile(store.StreakPath, []byte(`{"schema_version":"2.0"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ReadStreak(""); err == nil {
		t.Fatal("foreign streak read as valid")
	}
	got := contendedSkip(t, store, "s2", now.Add(time.Hour))
	if skipCount(t, got) != 1 {
		t.Fatalf("got=%+v", got)
	}
	if s := streakOf(t, store); s.ReplacedUnreadableAt == "" {
		t.Fatalf("replacement not marked: %+v", s)
	}
}

// Ported from the review autofix (bed4cf9): an admission recorded with an
// earlier clock reading must not move last_admitted_at backwards, though it
// still resets the count.
func TestOlderAdmissionDoesNotMoveLastAdmittedAtBackwards(t *testing.T) {
	now := admissionFixture(t)
	store, err := ScopedAdmissionStore("")
	if err != nil {
		t.Fatal(err)
	}
	later := now.Add(2 * time.Hour)
	admit(t, store, "newer", later)
	contendedSkip(t, store, "skip", later.Add(time.Hour))
	older, err := store.Begin("older", "", "digest", now)
	if err != nil {
		t.Fatal(err)
	}
	streak, err := store.RecordAdmitted(older, now.Add(90*time.Minute))
	if err != nil || streak.ConsecutiveLockSkips != 0 || streak.LastAdmittedAt != later.Format(time.RFC3339Nano) || streak.LastAdmittedID != "newer" {
		t.Fatalf("streak=%+v err=%v", streak, err)
	}
}
