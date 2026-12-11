package secrets

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/contract"
)

func TestJournalRecordsAccessAndReceiptWithoutValue(t *testing.T) {
	literal := []byte("journal-secret-literal-that-must-not-leak")
	journal := Journal{Path: filepath.Join(t.TempDir(), "journal", "secrets.access.jsonl"), Now: func() time.Time { return time.Unix(1, 0) }}
	value := NewValue(literal)
	defer value.Destroy()
	if err := journal.RecordAccess("example", "verify", "started", "secrets.doctor", "request-id"); err != nil {
		t.Fatal(err)
	}
	if err := journal.RecordReceipt("example", "salted_digest", value, false, map[string]contract.Constraint{"access_control": Implementation("any_same_user_process", "test")}); err != nil {
		t.Fatal(err)
	}
	receipt, err := journal.LatestReceipt("example")
	if err != nil {
		t.Fatal(err)
	}
	if receipt == nil || !VerifyReceipt(receipt, value) {
		t.Fatal("receipt did not verify")
	}
	if got := receipt.Assurance["access_control"]; got.Basis != "implementation" || got.Value != "any_same_user_process" {
		t.Fatalf("receipt assurance=%+v", got)
	}
	data, err := os.ReadFile(journal.Path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, literal) {
		t.Fatal("journal contains the secret value")
	}
	info, err := os.Stat(journal.Path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("journal mode=%v err=%v", info.Mode().Perm(), err)
	}

	changed := NewValue([]byte("different-secret-literal"))
	defer changed.Destroy()
	if VerifyReceipt(receipt, changed) {
		t.Fatal("changed value satisfied the receipt")
	}
}
