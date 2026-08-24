package app

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"hostctl/internal/config"
	"hostctl/internal/contract"
	"hostctl/internal/managedfiles/posix"
)

func TestManagedFilesDoctorVerifiesExactLinkWithoutEmittingContent(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	hostID := "darwin:LIVE"
	root := t.TempDir()
	sourceRoot := filepath.Join(t.TempDir(), "authority")
	if err := os.MkdirAll(filepath.Join(sourceRoot, "shell"), 0o700); err != nil {
		t.Fatal(err)
	}
	literal := []byte("managed-file-literal-that-must-not-be-emitted\n")
	sourcePath := filepath.Join(sourceRoot, "shell", "rc")
	if err := os.WriteFile(sourcePath, literal, 0o600); err != nil {
		t.Fatal(err)
	}
	targetPath := filepath.Join(t.TempDir(), "home", ".rc")
	if err := os.MkdirAll(filepath.Dir(targetPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sourcePath, targetPath); err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(literal))
	writeManagedFilesConfigFixture(t, root, hostID, sourceRoot, targetPath, digest)
	source := config.Resolve(root, &hostID, now)
	if source.Identity.State != "ready" {
		t.Fatalf("fixture source state=%s diagnostics=%+v", source.Identity.State, source.Identity.Diagnostics)
	}
	a := &App{Now: func() time.Time { return now }, ManagedFiles: posix.New("test")}
	envelope := contract.NewEnvelope("managed-files.doctor", now, contract.Host{ID: &hostID, Basis: "probe"}, source.Identity)
	envelope, exit := a.runManagedFiles(Request{Command: "managed-files.doctor", ConfigPath: root}, source, envelope)
	if exit != contract.ExitOK || !envelope.OK {
		t.Fatalf("doctor exit=%d envelope=%+v", exit, envelope)
	}
	encoded, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(encoded, bytes.TrimSpace(literal)) {
		t.Fatal("source content appeared in the envelope")
	}
	if err := os.WriteFile(sourcePath, []byte("changed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	envelope = contract.NewEnvelope("managed-files.doctor", now, contract.Host{ID: &hostID, Basis: "probe"}, source.Identity)
	envelope, exit = a.runManagedFiles(Request{Command: "managed-files.doctor", ConfigPath: root}, source, envelope)
	if exit != contract.ExitRefusal || envelope.OK || len(envelope.Errors) != 1 || envelope.Errors[0].Code != "managed_file_doctor_findings" {
		t.Fatalf("drift exit=%d envelope=%+v", exit, envelope)
	}
}

func writeManagedFilesConfigFixture(t *testing.T, root, hostID, authorityRoot, targetPath, digest string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, "storage"), 0o700); err != nil {
		t.Fatal(err)
	}
	storageFixture, err := os.ReadFile(filepath.Join("testdata", "storage-m5-v2.json"))
	if err != nil {
		t.Fatal(err)
	}
	storageFixture = bytes.ReplaceAll(storageFixture, []byte("__ROOT__/m5"), []byte(filepath.Join(root, "storage-root")))
	if err := os.WriteFile(filepath.Join(root, "storage", "ephemeral.json"), storageFixture, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "managed-files"), 0o700); err != nil {
		t.Fatal(err)
	}
	document := fmt.Sprintf(`{"schema_version":"1.0","host_id":%q,"reviewed_at":"2026-08-24T00:00:00Z","valid_until":"2027-08-24T00:00:00Z","authorities":{"docs":{"kind":"directory","root":%q}},"references":{"shell":{"source":{"authority":"docs","path":"shell/rc","kind":"regular_file","sha256":%q,"max_bytes":1024},"target":{"path":%q,"kind":"symlink","link_style":"absolute"},"expect":"current","description":"Shell config"}},"coverage":{"min_current":1}}`, hostID, authorityRoot, digest, targetPath)
	if err := os.WriteFile(filepath.Join(root, "managed-files", "managed-files.json"), []byte(document), 0o600); err != nil {
		t.Fatal(err)
	}
}
