package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/schema"
)

func documentFixtures(t *testing.T) map[string]string {
	t.Helper()
	storage, err := os.ReadFile("testdata/agreement/valid-bounded-tree.json")
	if err != nil {
		t.Fatal(err)
	}
	header := `"schema_version":"1.0","host_id":"darwin:AGREEMENT","reviewed_at":"2026-08-01T00:00:00Z","valid_until":"2027-08-01T00:00:00Z"`
	return map[string]string{
		"host.json":                        `{` + header + `}`,
		"storage/ephemeral.json":           string(storage),
		"packages/packages.json":           `{` + header + `,"manager":"dpkg","references":{"git":{"authority":{"name":"git","kind":"deb"},"expect":"present","description":"Git"}},"coverage":{"min_present":1}}`,
		"services/services.json":           `{` + header + `,"manager":"systemd_user","references":{"worker":{"authority":{"name":"example.service","kind":"service"},"expect":"running","description":"Worker"}},"coverage":{"min_satisfied":1}}`,
		"managed-files/managed-files.json": `{` + header + `,"authorities":{"docs":{"kind":"directory","root":"/srv/docs"}},"references":{"shell":{"source":{"authority":"docs","path":"shell/rc","kind":"regular_file","sha256":"sha256:0000000000000000000000000000000000000000000000000000000000000000","max_bytes":1024},"target":{"path":"/var/tmp/example/.rc","kind":"symlink","link_style":"absolute"},"expect":"current","description":"Shell config"}},"coverage":{"min_current":1}}`,
		"secrets/secrets.json":             `{` + header + `,"audit":{"record_accesses":true},"references":{"api":{"backing":"os_keychain","item":{"service":"example","account":"current_user"},"expect":{"min_length":1},"receipt":"length_only","verify":"non_interactive","require":{},"description":"API"}},"coverage":{"min_present":1}}`,
		"workspace/workspace.json":         `{` + header + `,"root":"/srv/workspaces","min_free_bytes":1,"max_reserved_bytes":1024,"max_workspace_bytes":512,"max_workspaces":2,"lease_seconds":300,"retention_seconds":60}`,
	}
}

func writeDocument(t *testing.T, root, relative, data string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(relative))
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func lintNow() time.Time { return time.Date(2026, 9, 12, 0, 0, 0, 0, time.UTC) }

func TestLintEverySupportedDocumentWithoutStorage(t *testing.T) {
	v, err := schema.NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	for path, data := range documentFixtures(t) {
		t.Run(path, func(t *testing.T) {
			root := t.TempDir()
			writeDocument(t, root, path, data)
			report := Lint(root, lintNow())
			if len(report.Diagnostics) != 0 {
				t.Fatalf("%+v", report.Diagnostics)
			}
			if len(report.Documents) != 7 || report.HostID != "darwin:AGREEMENT" {
				t.Fatalf("%+v", report)
			}
			valid := 0
			for _, doc := range report.Documents {
				if doc.State == "valid" {
					valid++
				} else if doc.State != "absent" {
					t.Fatalf("%+v", doc)
				}
			}
			if valid != 1 {
				t.Fatalf("validated %d documents", valid)
			}
			encoded, _ := json.Marshal(report)
			if findings := v.ValidateJSON("hostctl/config-lint/1.0", encoded); len(findings) != 0 {
				t.Fatal(findings)
			}
			if strings.HasPrefix(path, "storage/") && (report.ClassCount != 1 || report.Classes[0].Name != "cache") {
				t.Fatalf("storage summary changed: %+v", report)
			}
		})
	}
}

func TestLintRejectsEachMalformedClassAlongsideValidStorage(t *testing.T) {
	fixtures := documentFixtures(t)
	for path, original := range fixtures {
		for name, data := range map[string]string{
			"malformed":           `{broken`,
			"unknown":             strings.Replace(original, `{`, `{"unexpected":"do-not-echo-this",`, 1),
			"duplicate":           strings.Replace(original, `{`, `{"host_id":"other",`, 1),
			"bad-window":          strings.ReplaceAll(original, "2027-08-01T00:00:00Z", "2025-08-01T00:00:00Z"),
			"unsupported-version": strings.ReplaceAll(strings.ReplaceAll(original, `"1.0"`, `"99.0"`), `"2.0"`, `"99.0"`),
		} {
			t.Run(path+"/"+name, func(t *testing.T) {
				root := t.TempDir()
				writeDocument(t, root, "storage/ephemeral.json", fixtures["storage/ephemeral.json"])
				writeDocument(t, root, path, data)
				report := Lint(root, lintNow())
				if len(report.Diagnostics) == 0 {
					t.Fatalf("invalid %s accepted", path)
				}
				if path != "storage/ephemeral.json" {
					b, _ := json.Marshal(report.Diagnostics)
					if strings.Contains(string(b), "do-not-echo-this") {
						t.Fatal("non-storage decoder leaked document contents")
					}
				}
			})
		}
	}
}

func TestLintAllDocumentsIdentityAndExpiry(t *testing.T) {
	root := t.TempDir()
	fixtures := documentFixtures(t)
	for path, data := range fixtures {
		writeDocument(t, root, path, data)
	}
	report := Lint(root, lintNow())
	if len(report.Diagnostics) != 0 || len(report.Documents) != 7 {
		t.Fatalf("%+v", report)
	}
	for _, doc := range report.Documents {
		if doc.State != "valid" {
			t.Fatalf("%+v", doc)
		}
	}
	writeDocument(t, root, "packages/packages.json", strings.ReplaceAll(fixtures["packages/packages.json"], "darwin:AGREEMENT", "other-host"))
	if report := Lint(root, lintNow()); len(report.Diagnostics) != 1 || report.Diagnostics[0].Code != "config_host_mismatch" {
		t.Fatalf("%+v", report)
	}
	writeDocument(t, root, "packages/packages.json", strings.ReplaceAll(fixtures["packages/packages.json"], "2027-08-01T00:00:00Z", "2026-08-15T00:00:00Z"))
	report = Lint(root, lintNow())
	canonicalRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	// Lint reports canonical paths, including when the temporary root's
	// ancestry uses macOS's /var alias. Keep asserting the exact document.
	if len(report.Diagnostics) != 0 || !report.Expired || len(report.Warnings) != 1 || report.Warnings[0].Path != filepath.Join(canonicalRoot, "packages/packages.json") {
		t.Fatalf("%+v", report)
	}
}

func TestPrescriptionIndexDoesNotReadOrValidateDocuments(t *testing.T) {
	root := t.TempDir()
	writeDocument(t, root, "secrets/secrets.json", "not a document")
	rows := Prescriptions(root)
	if rows[2].State != "present" || len(rows[2].Paths) != 1 {
		t.Fatal(rows)
	}
	for _, row := range Prescriptions("") {
		if row.State != "not_inspected" {
			t.Fatal(row)
		}
	}
	for _, row := range Prescriptions(filepath.Join(root, "missing")) {
		if row.State != "indeterminate" {
			t.Fatal(row)
		}
	}
	writeDocument(t, root, "storage/ephemeral.json", "{}")
	writeDocument(t, root, "storage/ephemeral.yaml", "{}")
	if row := Prescriptions(root)[1]; row.State != "ambiguous" || len(row.Paths) != 2 {
		t.Fatal(row)
	}
	if report := Lint(root, lintNow()); len(report.Diagnostics) == 0 {
		t.Fatal("ambiguous documents accepted")
	}
}

func TestLintInputBoundsAndSpecialFiles(t *testing.T) {
	root := t.TempDir()
	if report := Lint(root, lintNow()); len(report.Diagnostics) == 0 {
		t.Fatal("empty root accepted")
	}
	if err := os.Mkdir(filepath.Join(root, "workspace"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "workspace/workspace.json")
	if err := syscall.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readLintDocument(path, 64<<10); err == nil {
		t.Fatal("FIFO accepted")
	}
	if report := Lint(root, lintNow()); len(report.Diagnostics) == 0 {
		t.Fatal("FIFO accepted by lint")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	writeDocument(t, root, "workspace/workspace.json", strings.Repeat(" ", (64<<10)+1))
	if report := Lint(root, lintNow()); len(report.Diagnostics) == 0 || !report.Limited {
		t.Fatal("oversized document not reported as limited")
	}
}

func TestLintReportsAlreadyTruncatedStorageDiagnostics(t *testing.T) {
	root := t.TempDir()
	var fields []string
	for i := 0; i < MaxDiagnostics+10; i++ {
		fields = append(fields, fmt.Sprintf("%q:true", fmt.Sprintf("unknown_%d", i)))
	}
	writeDocument(t, root, "storage/ephemeral.json", "{"+strings.Join(fields, ",")+"}")
	report := Lint(root, lintNow())
	if !report.Limited || len(report.Diagnostics) != MaxDiagnostics || report.Diagnostics[MaxDiagnostics-1].Code != "config_diagnostics_truncated" {
		t.Fatalf("lost storage diagnostic bound: %+v", report)
	}
}

func TestLintUnresolvedSourceStillReportsEveryDocument(t *testing.T) {
	for _, root := range []string{"", filepath.Join(t.TempDir(), "missing")} {
		report := Lint(root, lintNow())
		if len(report.Diagnostics) == 0 || len(report.Documents) != 7 {
			t.Fatalf("missing source lost coverage: %+v", report)
		}
		for _, doc := range report.Documents {
			if doc.State != "not_inspected" || len(doc.Paths) != 0 {
				t.Fatalf("unresolved source invented a document observation: %+v", doc)
			}
		}
	}
}
