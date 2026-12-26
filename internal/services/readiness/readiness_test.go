package readiness

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/services/procfact"
)

func TestReadyReceiptMatchesKernelStart(t *testing.T) {
	now := time.Date(2026, 10, 8, 16, 0, 30, 0, time.UTC)
	started := now.Add(-time.Minute)
	path := writeReceipt(t, readyJSON(started, now))
	result := Evaluate(Spec{ReceiptPath: path, MaxAge: time.Minute, ExpectedApplicationID: "example-gateway"}, now, aliveAt(started))
	if !result.Ready || result.Verdict != "ready" || result.Process.Liveness != "alive" {
		t.Fatalf("result=%+v", result)
	}
}

func TestDeadPIDClaimingReadyIsStale(t *testing.T) {
	now := time.Date(2026, 10, 8, 16, 0, 30, 0, time.UTC)
	path := writeReceipt(t, readyJSON(now.Add(-time.Minute), now))
	result := Evaluate(Spec{ReceiptPath: path, MaxAge: time.Minute}, now, func(int) (procfact.Fact, error) {
		return procfact.Fact{Alive: false}, nil
	})
	if result.Ready || result.Verdict != "stale" || result.Process.Liveness != "dead" {
		t.Fatalf("result=%+v", result)
	}
}

func TestReusedPIDIsStale(t *testing.T) {
	now := time.Date(2026, 10, 8, 16, 0, 30, 0, time.UTC)
	claimed := now.Add(-time.Hour)
	path := writeReceipt(t, readyJSON(claimed, now))
	result := Evaluate(Spec{ReceiptPath: path, MaxAge: time.Minute}, now, aliveAt(now.Add(-time.Second)))
	if result.Ready || result.Verdict != "stale" || result.Process.Liveness != "reused" {
		t.Fatalf("result=%+v", result)
	}
}

func TestFreshStoppedReceiptWithDeadPIDIsStopped(t *testing.T) {
	now := time.Date(2026, 10, 8, 16, 0, 30, 0, time.UTC)
	body := []byte(`{"schema_version":"1","application_id":"example-gateway","phase":"stopped","pid":42,"pid_started_at":"2026-10-08T15:59:00Z","updated_at":"2026-10-08T16:00:30Z"}`)
	path := writeReceipt(t, body)
	result := Evaluate(Spec{ReceiptPath: path, MaxAge: time.Minute}, now, func(int) (procfact.Fact, error) {
		return procfact.Fact{Alive: false}, nil
	})
	if result.Ready || result.Verdict != "stopped" {
		t.Fatalf("result=%+v", result)
	}
}

func TestStaleAndFutureReceipts(t *testing.T) {
	now := time.Date(2026, 10, 8, 16, 0, 30, 0, time.UTC)
	stale := Evaluate(Spec{ReceiptPath: writeReceipt(t, readyJSON(now.Add(-time.Hour), now.Add(-2*time.Minute))), MaxAge: time.Minute}, now, aliveAt(now.Add(-time.Hour)))
	if stale.Verdict != "stale" || stale.Ready {
		t.Fatalf("stale=%+v", stale)
	}
	future := Evaluate(Spec{ReceiptPath: writeReceipt(t, readyJSON(now, now.Add(time.Minute))), MaxAge: time.Minute}, now, aliveAt(now))
	if future.Verdict != "indeterminate" || future.Ready {
		t.Fatalf("future=%+v", future)
	}
}

func TestStaleSignalOverridesFreshReceipt(t *testing.T) {
	now := time.Date(2026, 10, 8, 16, 0, 30, 0, time.UTC)
	body := []byte(`{"schema_version":"1","application_id":"example-gateway","phase":"ready","pid":42,"pid_started_at":"2026-10-08T15:59:00Z","updated_at":"2026-10-08T16:00:30Z","signals":[{"name":"event_loop","updated_at":"2026-10-08T15:00:00Z"}]}`)
	result := Evaluate(Spec{ReceiptPath: writeReceipt(t, body), MaxAge: time.Minute}, now, aliveAt(now.Add(-time.Minute)))
	if result.Verdict != "stale" || result.Ready || len(result.Signals) != 1 || result.Signals[0].State != "stale" {
		t.Fatalf("result=%+v", result)
	}
}

func TestIdentityMismatchIsNotReady(t *testing.T) {
	now := time.Date(2026, 10, 8, 16, 0, 30, 0, time.UTC)
	started := now.Add(-time.Minute)
	result := Evaluate(Spec{ReceiptPath: writeReceipt(t, readyJSON(started, now)), MaxAge: time.Minute, ExpectedApplicationID: "other"}, now, aliveAt(started))
	if result.Ready || result.Verdict != "mismatch" || result.ApplicationID.State != "mismatch" {
		t.Fatalf("result=%+v", result)
	}
}

func TestMissingMalformedSymlinkFIFOAndOversize(t *testing.T) {
	now := time.Date(2026, 10, 8, 16, 0, 0, 0, time.UTC)
	missing := Evaluate(Spec{ReceiptPath: filepath.Join(t.TempDir(), "absent.json"), MaxAge: time.Minute}, now, panicLookup(t))
	if missing.Verdict != "missing" || missing.Receipt.State != "missing" {
		t.Fatalf("missing=%+v", missing)
	}
	malformed := Evaluate(Spec{ReceiptPath: writeReceipt(t, []byte(`{"schema_version":"1","command":"rm"}`)), MaxAge: time.Minute}, now, panicLookup(t))
	if malformed.Verdict != "malformed" {
		t.Fatalf("malformed=%+v", malformed)
	}
	dir := t.TempDir()
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(filepath.Join(dir, "target.json"), link); err != nil {
		t.Fatal(err)
	}
	if got := Evaluate(Spec{ReceiptPath: link, MaxAge: time.Minute}, now, panicLookup(t)); got.Verdict != "malformed" {
		t.Fatalf("symlink=%+v", got)
	}
	fifo := filepath.Join(dir, "fifo.json")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := Evaluate(Spec{ReceiptPath: fifo, MaxAge: time.Minute}, now, panicLookup(t)); got.Verdict != "malformed" {
		t.Fatalf("fifo=%+v", got)
	}
	over := writeReceipt(t, append([]byte{'x'}, bytesRepeat(MaxReceiptBytes)...))
	if got := Evaluate(Spec{ReceiptPath: over, MaxAge: time.Minute}, now, panicLookup(t)); got.Verdict != "malformed" {
		t.Fatalf("oversize=%+v", got)
	}
}

func TestRelativePathAndUnknownPhaseAreMalformed(t *testing.T) {
	now := time.Date(2026, 10, 8, 16, 0, 0, 0, time.UTC)
	if got := Evaluate(Spec{ReceiptPath: "receipt.json", MaxAge: time.Minute}, now, panicLookup(t)); got.Verdict != "malformed" {
		t.Fatalf("relative=%+v", got)
	}
	body := []byte(`{"schema_version":"1","application_id":"example-gateway","phase":"running","pid":42,"pid_started_at":"2026-10-08T16:00:00Z","updated_at":"2026-10-08T16:00:00Z"}`)
	if got := Evaluate(Spec{ReceiptPath: writeReceipt(t, body), MaxAge: time.Minute}, now, panicLookup(t)); got.Verdict != "malformed" {
		t.Fatalf("phase=%+v", got)
	}
}

func TestLookupFailureIsIndeterminate(t *testing.T) {
	now := time.Date(2026, 10, 8, 16, 0, 30, 0, time.UTC)
	started := now.Add(-time.Second)
	result := Evaluate(Spec{ReceiptPath: writeReceipt(t, readyJSON(started, now)), MaxAge: time.Minute}, now, func(int) (procfact.Fact, error) {
		return procfact.Fact{}, os.ErrPermission
	})
	if result.Ready || result.Verdict != "indeterminate" || result.Process.Liveness != "indeterminate" {
		t.Fatalf("result=%+v", result)
	}
}

func aliveAt(started time.Time) procfact.Inspector {
	return func(int) (procfact.Fact, error) {
		return procfact.Fact{Alive: true, StartedAt: started, StartKnown: true}, nil
	}
}

func panicLookup(t *testing.T) procfact.Inspector {
	t.Helper()
	return func(int) (procfact.Fact, error) {
		t.Fatal("process lookup is not part of this receipt failure")
		return procfact.Fact{}, nil
	}
}

func writeReceipt(t *testing.T, body []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "application-readiness.json")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func readyJSON(started, updated time.Time) []byte {
	return []byte(`{"schema_version":"1","application_id":"example-gateway","revision":"abc","phase":"ready","pid":42,"pid_started_at":"` + started.UTC().Format(time.RFC3339) + `","updated_at":"` + updated.UTC().Format(time.RFC3339) + `"}`)
}

func bytesRepeat(n int) []byte {
	return make([]byte, n)
}

func TestFreshnessIndeterminateSignalTakesPrecedenceOverStale(t *testing.T) {
	now := time.Date(2026, 10, 8, 16, 0, 30, 0, time.UTC)
	staleSig := Signal{Name: "old", UpdatedAt: now.Add(-10 * time.Minute).Format(time.RFC3339Nano), State: "stale"}
	futureSig := Signal{Name: "future", UpdatedAt: now.Add(10 * time.Minute).Format(time.RFC3339Nano), State: "indeterminate"}
	for _, order := range [][]Signal{{staleSig, futureSig}, {futureSig, staleSig}} {
		got := freshness(now, now, time.Minute, order)
		if got.State != "indeterminate" {
			t.Fatalf("freshness(%+v) = %+v, want indeterminate", order, got)
		}
	}
}
