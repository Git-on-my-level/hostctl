package app

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/lock"
	managedplan "github.com/Git-on-my-level/hostctl/internal/managedfiles/plan"
	"github.com/Git-on-my-level/hostctl/internal/managedfiles/posix"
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

func TestManagedFilesCollisionDefersOnlyItsReference(t *testing.T) {
	testHome := t.TempDir()
	t.Setenv("HOME", testHome)
	t.Setenv("XDG_STATE_HOME", filepath.Join(testHome, "state"))
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	hostID := "darwin:LIVE"
	root := t.TempDir()
	sourceRoot := filepath.Join(t.TempDir(), "authority")
	if err := os.MkdirAll(filepath.Join(sourceRoot, "shell"), 0o700); err != nil {
		t.Fatal(err)
	}
	content := []byte("source\n")
	sourcePath := filepath.Join(sourceRoot, "shell", "rc")
	if err := os.WriteFile(sourcePath, content, 0o600); err != nil {
		t.Fatal(err)
	}
	targetRoot := t.TempDir()
	collisionTarget := filepath.Join(targetRoot, "collision")
	collisionContent := []byte("unmanaged\n")
	if err := os.WriteFile(collisionTarget, collisionContent, 0o600); err != nil {
		t.Fatal(err)
	}
	absentTarget := filepath.Join(targetRoot, "absent")
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(content))
	writeManagedFilesConfigFixture(t, root, hostID, sourceRoot, collisionTarget, digest)
	document := fmt.Sprintf(`{"schema_version":"1.0","host_id":%q,"reviewed_at":"2026-08-24T00:00:00Z","valid_until":"2027-08-24T00:00:00Z","authorities":{"docs":{"kind":"directory","root":%q}},"references":{"collision":{"source":{"authority":"docs","path":"shell/rc","kind":"regular_file","sha256":%q,"max_bytes":1024},"target":{"path":%q,"kind":"symlink","link_style":"absolute"},"expect":"current","description":"Unmanaged collision"},"absent":{"source":{"authority":"docs","path":"shell/rc","kind":"regular_file","sha256":%q,"max_bytes":1024},"target":{"path":%q,"kind":"symlink","link_style":"absolute"},"expect":"current","description":"Safe absent target"}},"coverage":{"min_current":1}}`, hostID, sourceRoot, digest, collisionTarget, digest, absentTarget)
	if err := os.WriteFile(filepath.Join(root, "managed-files", "managed-files.json"), []byte(document), 0o600); err != nil {
		t.Fatal(err)
	}
	source := config.Resolve(root, &hostID, now)
	if source.Identity.State != "ready" {
		t.Fatalf("fixture source state=%s diagnostics=%+v", source.Identity.State, source.Identity.Diagnostics)
	}
	lockFixture := func() (io.Closer, error) { return io.NopCloser(bytes.NewReader(nil)), nil }
	a := &App{Now: func() time.Time { return now }, ManagedFiles: posix.New("test"), ManagedFilesSharedLock: lockFixture, ManagedFilesExclusiveLock: lockFixture}
	host := contract.Host{ID: &hostID, Basis: "probe"}

	envelope, exit := a.runManagedFilesPlan(Request{Command: "managed-files.plan", ConfigPath: root}, source, contract.NewEnvelope("managed-files.plan", now, host, source.Identity))
	if exit != contract.ExitPartial || envelope.OK || len(envelope.Errors) != 1 || envelope.Errors[0].Code != "managed_file_reference_refused" {
		t.Fatalf("plan exit=%d envelope=%+v", exit, envelope)
	}
	artifact := envelope.Result.(managedplan.Artifact)
	if artifact.ReferenceCount != 2 || artifact.DeferredCount != 1 || len(artifact.Actions) != 1 || artifact.Actions[0].Name != "absent" || len(artifact.Refusals) != 1 || artifact.Refusals[0].Name != "collision" || artifact.Refusals[0].TargetPath != collisionTarget || artifact.Refusals[0].State != "collision" {
		t.Fatalf("artifact=%+v", artifact)
	}
	encoded, err := json.Marshal(artifact)
	if err != nil {
		t.Fatal(err)
	}
	planPath := filepath.Join(t.TempDir(), "plan.json")
	if err := os.WriteFile(planPath, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	runtimeDir, err := lock.RuntimeDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}

	envelope, exit = a.runManagedFilesMutation(Request{Command: "managed-files.apply", ConfigPath: root, PlanPath: planPath}, source, contract.NewEnvelope("managed-files.apply", now, host, source.Identity))
	if exit != contract.ExitPartial || envelope.OK || len(envelope.Errors) != 1 || envelope.Errors[0].Code != "managed_file_reference_refused" {
		t.Fatalf("apply exit=%d envelope=%+v", exit, envelope)
	}
	if link, err := os.Readlink(absentTarget); err != nil || link != sourcePath {
		t.Fatalf("safe target link=%q err=%v", link, err)
	}
	if got, err := os.ReadFile(collisionTarget); err != nil || !bytes.Equal(got, collisionContent) {
		t.Fatalf("collision changed: content=%q err=%v", got, err)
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
