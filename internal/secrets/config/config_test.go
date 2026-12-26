package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDecodeStrictSecretsConfig(t *testing.T) {
	document := []byte(fmt.Sprintf(`{
  "schema_version":"1.0","host_id":"linux:test","reviewed_at":"2026-01-01T00:00:00Z","valid_until":"2027-01-01T00:00:00Z",
  "audit":{"record_accesses":true},
  "references":{"api":{"backing":"file","item":{"path":%q},"expect":{"min_length":20},"receipt":"length_only","verify":"non_interactive","require":{"hardware_backed":false},"description":"test"}},
  "coverage":{"min_present":1}}
`, t.TempDir()+"/api"))
	config, err := Decode(document)
	if err != nil {
		t.Fatal(err)
	}
	if config.References["api"].Name != "api" {
		t.Fatalf("reference name was not bound: %+v", config.References["api"])
	}

	unknown := append([]byte(nil), document...)
	unknown[len(unknown)-3] = ','
	if _, err := Decode(unknown); err == nil {
		t.Fatal("malformed config was accepted")
	}
}

func TestSecretsConfigDeterministicValidationAndBoundedLoad(t *testing.T) {
	doc := []byte(`{"schema_version":"1.0","host_id":"linux:test","reviewed_at":"2026-01-01T00:00:00Z","valid_until":"2027-01-01T00:00:00Z","audit":{"record_accesses":true},"references":{"zeta":{"backing":"bogus","item":{},"expect":{},"receipt":"none","verify":"never","require":{},"description":"z"},"alpha":{"backing":"bogus","item":{},"expect":{},"receipt":"none","verify":"never","require":{},"description":"a"}},"coverage":{"min_present":1}}`)
	for i := 0; i < 20; i++ {
		_, err := Decode(doc)
		var cfgErr *Error
		if !errors.As(err, &cfgErr) || cfgErr.Path != "/references/alpha/backing" {
			t.Fatalf("iter %d: got %v, want deterministic error at /references/alpha/backing", i, err)
		}
	}

	root := t.TempDir()
	dir := filepath.Join(root, "secrets")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "secrets.json")
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxPrescriptionBytes + 1); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	host := "linux:test"
	_, _, err = Load(root, &host, time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC))
	var cfgErr *Error
	if !errors.As(err, &cfgErr) || cfgErr.Code != "secrets_config_unreadable" {
		t.Fatalf("oversized Load err = %v, want secrets_config_unreadable", err)
	}
}
