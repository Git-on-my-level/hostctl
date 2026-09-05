package config

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestClassIdentityWithoutStorageAndStrictManifest(t *testing.T) {
	root := t.TempDir()
	os.Mkdir(filepath.Join(root, "secrets"), 0700)
	hostID := "linux:TEST"
	now := time.Date(2026, 9, 4, 0, 0, 0, 0, time.UTC)
	header := `{"schema_version":"1.0","host_id":"linux:TEST","reviewed_at":"2026-09-01T00:00:00Z","valid_until":"2027-01-01T00:00:00Z"}`
	os.WriteFile(filepath.Join(root, "secrets", "secrets.json"), []byte(header), 0600)
	if s := ResolveClass(root, &hostID, now, "secrets"); s.Identity.State != "ready" || s.Storage != nil {
		t.Fatal(s)
	}
	if s := ResolveClass(root, &hostID, now, "host"); s.Identity.State != "ready" {
		t.Fatal(s)
	}
	for _, bad := range []string{header[:len(header)-1] + `,"unknown":true}`, `{"host_id":"linux:TEST","host_id":"linux:OTHER"}`, `{invalid`} {
		os.WriteFile(filepath.Join(root, "host.json"), []byte(bad), 0600)
		if s := ResolveClass(root, &hostID, now, "secrets"); s.Identity.State == "ready" {
			t.Fatal(fmt.Sprint(s))
		}
	}
	os.WriteFile(filepath.Join(root, "host.json"), []byte(header), 0600)
	if s := ResolveClass(root, &hostID, now.AddDate(2, 0, 0), "secrets"); s.Identity.State != "stale" {
		t.Fatal(s)
	}
}

func TestClassIdentityRejectsMalformedClassEnvelope(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "packages", "packages.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"host_id":123,"reviewed_at":"2026-09-01T00:00:00Z","valid_until":"2027-01-01T00:00:00Z"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	hostID := "linux:TEST"
	source := ResolveClass(root, &hostID, time.Date(2026, 9, 4, 0, 0, 0, 0, time.UTC), "packages")
	if source.Identity.State != "malformed" || len(source.Identity.Diagnostics) != 1 || source.Identity.Diagnostics[0].Code != "config_identity_invalid" {
		t.Fatalf("malformed class identity was not rejected: %+v", source.Identity)
	}
}
