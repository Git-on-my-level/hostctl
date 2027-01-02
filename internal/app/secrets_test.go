package app

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/lock"
	"github.com/Git-on-my-level/hostctl/internal/secrets"
	secretconfig "github.com/Git-on-my-level/hostctl/internal/secrets/config"
)

type fakeSecretsAdapter struct {
	stored []byte
}

func (*fakeSecretsAdapter) ID() string                                    { return "secrets/test" }
func (*fakeSecretsAdapter) Capabilities(time.Time) contract.CapabilitySet { return nil }
func (*fakeSecretsAdapter) Assurance(secretconfig.Reference) map[string]contract.Constraint {
	return map[string]contract.Constraint{}
}
func (*fakeSecretsAdapter) WriteAssurance(secretconfig.Reference) map[string]contract.Constraint {
	return map[string]contract.Constraint{}
}
func (*fakeSecretsAdapter) Presence(secretconfig.Reference) (secrets.Presence, error) {
	return secrets.Presence{State: "absent", Attributes: map[string]any{"backing": "file"}}, nil
}
func (f *fakeSecretsAdapter) Get(secretconfig.Reference) (*secrets.Value, error) {
	return secrets.NewValue(f.stored), nil
}
func (f *fakeSecretsAdapter) Set(_ secretconfig.Reference, value *secrets.Value, _ bool) error {
	f.stored = append([]byte(nil), value.Bytes()...)
	return nil
}

func TestSecretSetNeverSerializesOrJournalsValue(t *testing.T) {
	now := time.Date(2026, 8, 24, 4, 0, 0, 0, time.UTC)
	hostID := "darwin:LIVE"
	root := t.TempDir()
	secretDir := filepath.Join(root, "secrets")
	storageDir := filepath.Join(root, "storage")
	if err := os.MkdirAll(secretDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(storageDir, 0o700); err != nil {
		t.Fatal(err)
	}
	storageFixture, err := os.ReadFile(filepath.Join("testdata", "storage-m5-v2.json"))
	if err != nil {
		t.Fatal(err)
	}
	storageFixture = bytes.ReplaceAll(storageFixture, []byte("__ROOT__/m5"), []byte(filepath.Join(root, "storage-root")))
	if err := os.WriteFile(filepath.Join(storageDir, "ephemeral.json"), storageFixture, 0o600); err != nil {
		t.Fatal(err)
	}
	document := `{"schema_version":"1.0","host_id":"darwin:LIVE","reviewed_at":"2026-08-24T00:00:00Z","valid_until":"2027-08-24T00:00:00Z","audit":{"record_accesses":true},"references":{"api":{"backing":"file","item":{"path":"/tmp/unused-secret-test-path"},"expect":{"min_length":1},"receipt":"salted_digest","verify":"non_interactive","require":{},"description":"test"}},"coverage":{"min_present":1}}`
	if err := os.WriteFile(filepath.Join(secretDir, "secrets.json"), []byte(document), 0o600); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(t.TempDir(), "home")
	t.Setenv("HOME", home)
	lockPath, err := lock.LockPath("secrets")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lockPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	literal := []byte("app-secret-literal-that-must-not-leak")
	adapter := &fakeSecretsAdapter{}
	a := &App{Now: func() time.Time { return now }, Secrets: adapter, Input: bytes.NewReader(literal)}
	source := config.Resolve(root, &hostID, now)
	if source.Identity.State != "ready" {
		t.Fatalf("fixture source state=%s diagnostics=%+v", source.Identity.State, source.Identity.Diagnostics)
	}
	envelope := contract.NewEnvelope("secrets.set", now, contract.Host{ID: &hostID, Basis: "probe"}, source.Identity)
	envelope, exit := a.runSecrets(Request{Command: "secrets.set", ConfigPath: root, SecretRef: "api", Attended: true}, source, envelope)
	if exit != contract.ExitOK || !envelope.OK {
		t.Fatalf("set exit=%d envelope=%+v", exit, envelope)
	}
	encoded, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(encoded, literal) {
		t.Fatal("secret appeared in the result envelope")
	}
	journal, err := secrets.DefaultJournal()
	if err != nil {
		t.Fatal(err)
	}
	journalBytes, err := os.ReadFile(journal.Path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(journalBytes, literal) {
		t.Fatal("secret appeared in the access journal or receipt")
	}
}

func TestReceiptUpgradesOnlyRecordedSecretAssurance(t *testing.T) {
	base := map[string]contract.Constraint{
		"encrypted_at_rest": secrets.Implementation(true, "base"),
		"access_control":    secrets.Unknown("unverified"),
	}
	receipt := &secrets.Receipt{Assurance: map[string]contract.Constraint{
		"access_control": secrets.Implementation("any_same_user_process", "verified write"),
	}}
	effective := effectiveSecretAssurance(base, receipt)
	if effective["access_control"].Value != "any_same_user_process" || effective["access_control"].Basis != "implementation" {
		t.Fatalf("effective assurance=%+v", effective)
	}
	if base["access_control"].Basis != "unknown" {
		t.Fatal("base assurance was mutated")
	}
}

func TestDoctorAbsentReceiptIsNotVerified(t *testing.T) {
	for receipt, verified := range map[string]bool{"salted_digest": false, "none": true} {
		t.Run(receipt, func(t *testing.T) {
			a := &App{Secrets: &presentSecretsAdapter{fakeSecretsAdapter{stored: []byte("value")}}}
			journal := secrets.Journal{Path: filepath.Join(t.TempDir(), "journal.jsonl")}
			ref := secretconfig.Reference{Name: "api", Backing: "file", Receipt: receipt, Verify: "non_interactive"}
			rows, findings, _ := a.doctorSecrets(contract.Envelope{Command: "secrets.doctor"}, nil, []secretconfig.Reference{ref}, journal)
			if len(rows) != 1 || rows[0].Verified != verified {
				t.Fatalf("rows=%+v", rows)
			}
			drift := false
			for _, f := range findings {
				drift = drift || f.Code == "secret_integrity_drift"
			}
			if drift == verified {
				t.Fatalf("findings=%+v", findings)
			}
		})
	}
}

type presentSecretsAdapter struct{ fakeSecretsAdapter }

func (*presentSecretsAdapter) Presence(secretconfig.Reference) (secrets.Presence, error) {
	return secrets.Presence{State: "present_unread"}, nil
}
func (*presentSecretsAdapter) Assurance(secretconfig.Reference) map[string]contract.Constraint {
	return map[string]contract.Constraint{}
}
