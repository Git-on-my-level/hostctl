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
