package secrets

import (
	"bytes"
	"errors"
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

func TestJournalRefusesSymlinkedFileAndDirectory(t *testing.T) {
	dir := t.TempDir()
	realFile := filepath.Join(dir, "real.jsonl")
	if err := os.WriteFile(realFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	linkFile := filepath.Join(dir, "link.jsonl")
	if err := os.Symlink(realFile, linkFile); err != nil {
		t.Fatal(err)
	}
	j := Journal{Path: linkFile, Now: func() time.Time { return time.Unix(1, 0) }}
	if err := j.RecordAccess("example", "verify", "started", "secrets.doctor", "req"); err == nil {
		t.Fatal("RecordAccess followed symlinked journal file")
	} else if !errors.Is(err, ErrInsecureStore) {
		t.Fatalf("symlinked journal file error=%v", err)
	}
	if _, err := j.LatestReceipt("example"); err == nil {
		t.Fatal("LatestReceipt followed symlinked journal file")
	}

	realDir := filepath.Join(dir, "realdir")
	if err := os.Mkdir(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(dir, "linkdir")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}
	jDir := Journal{Path: filepath.Join(linkDir, "secrets.access.jsonl"), Now: func() time.Time { return time.Unix(1, 0) }}
	if err := jDir.RecordAccess("example", "verify", "started", "secrets.doctor", "req"); err == nil {
		t.Fatal("RecordAccess wrote into symlinked journal directory")
	} else if !errors.Is(err, ErrInsecureStore) {
		t.Fatalf("symlinked journal directory error=%v", err)
	}
}

func TestNilReceiptDoesNotVerify(t *testing.T) {
	value := NewValue([]byte("value"))
	defer value.Destroy()
	if VerifyReceipt(nil, value) {
		t.Fatal("absent receipt verified")
	}
	if !VerifyReceipt(&Receipt{Mode: "none"}, value) {
		t.Fatal("none receipt did not verify")
	}
}
