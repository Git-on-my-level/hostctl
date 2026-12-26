package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const validDocument = `{"schema_version":"1.0","host_id":"linux:LIVE","reviewed_at":"2026-08-24T00:00:00Z","valid_until":"2027-08-24T00:00:00Z","authorities":{"docs":{"kind":"directory","root":"/srv/docs"}},"references":{"shell":{"source":{"authority":"docs","path":"shell/rc","kind":"regular_file","sha256":"sha256:0000000000000000000000000000000000000000000000000000000000000000","max_bytes":1024},"target":{"path":"/home/example/.rc","kind":"symlink","link_style":"absolute"},"expect":"current","description":"Shell config"}},"coverage":{"min_current":1}}`

func TestDecodeStrictManagedFilesConfig(t *testing.T) {
	config, err := Decode([]byte(validDocument))
	if err != nil || config.References["shell"].Name != "shell" || ExpectedSourcePath(config, config.References["shell"]) != "/srv/docs/shell/rc" {
		t.Fatalf("config=%+v err=%v", config, err)
	}
	for name, document := range map[string]string{
		"unknown":         strings.Replace(validDocument, `"coverage"`, `"unknown":true,"coverage"`, 1),
		"escape":          strings.Replace(validDocument, `"shell/rc"`, `"../rc"`, 1),
		"relative-root":   strings.Replace(validDocument, `"/srv/docs"`, `"srv/docs"`, 1),
		"relative-target": strings.Replace(validDocument, `"/home/example/.rc"`, `"home/example/.rc"`, 1),
		"uppercase-hash":  strings.Replace(validDocument, strings.Repeat("0", 64), strings.Repeat("A", 64), 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Decode([]byte(document)); err == nil {
				t.Fatal("invalid document succeeded")
			}
		})
	}
}

func TestManagedFilesConfigDeterministicValidationAndBoundedLoad(t *testing.T) {
	doc := `{"schema_version":"1.0","host_id":"linux:LIVE","reviewed_at":"2026-08-24T00:00:00Z","valid_until":"2027-08-24T00:00:00Z","authorities":{"docs":{"kind":"directory","root":"/srv/docs"}},"references":{"zeta":{"source":{"authority":"missing","path":"a","kind":"regular_file","sha256":"sha256:0000000000000000000000000000000000000000000000000000000000000000","max_bytes":1024},"target":{"path":"/tmp/z","kind":"symlink","link_style":"absolute"},"expect":"current","description":"z"},"alpha":{"source":{"authority":"missing","path":"b","kind":"regular_file","sha256":"sha256:0000000000000000000000000000000000000000000000000000000000000000","max_bytes":1024},"target":{"path":"/tmp/a","kind":"symlink","link_style":"absolute"},"expect":"current","description":"a"}},"coverage":{"min_current":1}}`
	for i := 0; i < 20; i++ {
		_, err := Decode([]byte(doc))
		var cfgErr *Error
		if !errors.As(err, &cfgErr) || cfgErr.Path != "/references/alpha/source" {
			t.Fatalf("iter %d: got %v, want deterministic error at /references/alpha/source", i, err)
		}
	}

	root := t.TempDir()
	dir := filepath.Join(root, "managed-files")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "managed-files.json")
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
	host := "linux:LIVE"
	_, _, err = Load(root, &host, time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC))
	var cfgErr *Error
	if !errors.As(err, &cfgErr) || cfgErr.Code != "managed_files_config_unreadable" {
		t.Fatalf("oversized Load err = %v, want managed_files_config_unreadable", err)
	}
}
