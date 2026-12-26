package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func packageDocument(manager, kind string) []byte {
	return []byte(fmt.Sprintf(`{
  "schema_version":"1.0","host_id":"linux:test","reviewed_at":"2026-01-01T00:00:00Z","valid_until":"2027-01-01T00:00:00Z",
  "manager":%q,
  "references":{"version-control":{"authority":{"name":"git","kind":%q},"expect":"present","description":"Version control"}},
  "coverage":{"min_present":1}}
`, manager, kind))
}

func TestDecodeStrictPackagesConfig(t *testing.T) {
	config, err := Decode(packageDocument("dpkg", "deb"))
	if err != nil {
		t.Fatal(err)
	}
	if config.References["version-control"].Name != "version-control" {
		t.Fatalf("reference name was not bound: %+v", config.References["version-control"])
	}
	invalid := append([]byte(nil), packageDocument("dpkg", "deb")...)
	invalid[len(invalid)-3] = ','
	if _, err := Decode(invalid); err == nil {
		t.Fatal("malformed config was accepted")
	}
}

func TestDecodeRejectsManagerKindMismatchAndDuplicateAuthority(t *testing.T) {
	if _, err := Decode(packageDocument("homebrew", "deb")); err == nil {
		t.Fatal("homebrew deb reference was accepted")
	}
	document := []byte(`{
  "schema_version":"1.0","host_id":"darwin:test","reviewed_at":"2026-01-01T00:00:00Z","valid_until":"2027-01-01T00:00:00Z",
  "manager":"homebrew",
  "references":{
    "one":{"authority":{"name":"git","kind":"formula"},"expect":"present","description":"one"},
    "two":{"authority":{"name":"git","kind":"formula"},"expect":"present","description":"two"}},
  "coverage":{"min_present":1}}`)
	if _, err := Decode(document); err == nil {
		t.Fatal("duplicate authority identity was accepted")
	}
}

func TestLoadBindsHostAndValidity(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "packages"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "packages", "packages.json"), packageDocument("dpkg", "deb"), 0o644); err != nil {
		t.Fatal(err)
	}
	host := "linux:test"
	if _, _, err := Load(root, &host, time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	wrong := "linux:other"
	_, _, err := Load(root, &wrong, time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC))
	var configErr *Error
	if !errors.As(err, &configErr) || configErr.Code != "packages_config_host_mismatch" {
		t.Fatalf("host mismatch error=%v", err)
	}
}

func TestPackagesConfigDeterministicValidationAndBoundedLoad(t *testing.T) {
	doc := []byte(`{"schema_version":"1.0","host_id":"linux:test","reviewed_at":"2026-01-01T00:00:00Z","valid_until":"2027-01-01T00:00:00Z","manager":"dpkg","references":{"zeta":{"authority":{"name":"git","kind":"formula"},"expect":"present","description":"z"},"alpha":{"authority":{"name":"curl","kind":"formula"},"expect":"present","description":"a"}},"coverage":{"min_present":1}}`)
	for i := 0; i < 20; i++ {
		_, err := Decode(doc)
		var cfgErr *Error
		if !errors.As(err, &cfgErr) || cfgErr.Path != "/references/alpha/authority/kind" {
			t.Fatalf("iter %d: got %v, want deterministic error at /references/alpha/authority/kind", i, err)
		}
	}

	root := t.TempDir()
	dir := filepath.Join(root, "packages")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "packages.json")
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
	if !errors.As(err, &cfgErr) || cfgErr.Code != "packages_config_unreadable" {
		t.Fatalf("oversized Load err = %v, want packages_config_unreadable", err)
	}
}
