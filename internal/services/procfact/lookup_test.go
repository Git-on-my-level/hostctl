package procfact

import (
	"os"
	"testing"
	"time"
)

func TestLookupCurrentProcess(t *testing.T) {
	if !Available() {
		t.Fatal("process table is unavailable; readiness checks must be explicit, not skipped")
	}
	fact, err := Lookup(os.Getpid())
	if err != nil || !fact.Alive || !fact.StartKnown {
		t.Fatalf("fact=%#v err=%v", fact, err)
	}
	now := time.Now()
	if fact.StartedAt.After(now.Add(2*time.Second)) || fact.StartedAt.Before(now.Add(-6*time.Hour)) {
		t.Fatalf("start %s is not a plausible kernel start for this test process", fact.StartedAt)
	}
}

func TestLookupMissingPIDIsNotAnError(t *testing.T) {
	const missing = 1<<30 - 1
	alive, err := signalAlive(missing)
	if err != nil {
		t.Fatal(err)
	}
	if alive {
		t.Skip("chosen missing pid exists on this host")
	}
	fact, err := Lookup(missing)
	if err != nil || fact.Alive || fact.StartKnown {
		t.Fatalf("fact=%#v err=%v", fact, err)
	}
}
