package app

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"hostctl/internal/config"
	"hostctl/internal/contract"
	managedconfig "hostctl/internal/managedfiles/config"
	managedplan "hostctl/internal/managedfiles/plan"
	"hostctl/internal/managedfiles/posix"
)

func writeRootCopyConfigFixture(t *testing.T, root, hostID, authorityRoot, targetPath, digest string) {
	t.Helper()
	writeManagedFilesConfigFixture(t, root, hostID, authorityRoot, targetPath, digest)
	document := fmt.Sprintf(`{"schema_version":"1.0","host_id":%q,"reviewed_at":"2026-08-24T00:00:00Z","valid_until":"2027-08-24T00:00:00Z","authorities":{"docs":{"kind":"directory","root":%q}},"references":{"guard":{"source":{"authority":"docs","path":"shell/rc","kind":"regular_file","sha256":%q,"max_bytes":1024},"target":{"path":%q,"kind":"root_owned_copy","owner":"root","mode":"0644"},"expect":"current","description":"Root watchdog config"}},"coverage":{"min_current":1}}`, hostID, authorityRoot, digest, targetPath)
	if err := os.WriteFile(filepath.Join(root, "managed-files", "managed-files.json"), []byte(document), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestManagedFilesDoctorReportsRootCopyDriftAndPlanDefersIt(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	hostID := "darwin:LIVE"
	root := t.TempDir()
	sourceRoot := filepath.Join(t.TempDir(), "authority")
	if err := os.MkdirAll(filepath.Join(sourceRoot, "shell"), 0o700); err != nil {
		t.Fatal(err)
	}
	content := []byte("{\"threshold\": 1}\n")
	if err := os.WriteFile(filepath.Join(sourceRoot, "shell", "rc"), content, 0o600); err != nil {
		t.Fatal(err)
	}
	installRoot, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(installRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	targetPath := filepath.Join(installRoot, "guard.json")
	if err := os.WriteFile(targetPath, []byte("{\"threshold\": 0}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(content))
	writeRootCopyConfigFixture(t, root, hostID, sourceRoot, targetPath, digest)
	source := config.Resolve(root, &hostID, now)
	if source.Identity.State != "ready" {
		t.Fatalf("fixture source state=%s diagnostics=%+v", source.Identity.State, source.Identity.Diagnostics)
	}
	a := &App{Now: func() time.Time { return now }, ManagedFiles: &posix.Adapter{Platform: "test", RootUID: uint32(os.Getuid())}}
	host := contract.Host{ID: &hostID, Basis: "probe"}

	envelope, exit := a.runManagedFiles(Request{Command: "managed-files.doctor", ConfigPath: root}, source, contract.NewEnvelope("managed-files.doctor", now, host, source.Identity))
	if exit != contract.ExitRefusal || envelope.OK {
		t.Fatalf("stale doctor exit=%d envelope=%+v", exit, envelope)
	}
	findings := envelope.Result.(map[string]any)["findings"].([]finding)
	if len(findings) != 2 || findings[0].Code != "managed_file_copy_stale" || findings[1].Code != "managed_file_coverage_unmet" {
		t.Fatalf("findings=%+v", findings)
	}

	envelope, exit = a.runManagedFilesPlan(Request{Command: "managed-files.plan", ConfigPath: root}, source, contract.NewEnvelope("managed-files.plan", now, host, source.Identity))
	if exit != contract.ExitOK {
		t.Fatalf("plan exit=%d envelope=%+v", exit, envelope)
	}
	artifact := envelope.Result.(managedplan.Artifact)
	if len(artifact.Actions) != 0 || len(artifact.PrivilegedInstallRequired) != 1 || artifact.PrivilegedInstallRequired[0].State != "stale_copy" {
		t.Fatalf("artifact=%+v", artifact)
	}
	if len(envelope.Warnings) == 0 || envelope.Warnings[len(envelope.Warnings)-1].Code != "managed_file_privileged_install_required" {
		t.Fatalf("warnings=%+v", envelope.Warnings)
	}

	// A forged action against a verify-only reference is refused before any
	// mutation, even though the plan's own shape and digest would validate.
	prescription, _, err := managedconfig.Load(root, &hostID, now)
	if err != nil {
		t.Fatal(err)
	}
	forged := artifact
	forged.Actions = []managedplan.Action{{Name: "guard", SourcePath: managedconfig.ExpectedSourcePath(prescription, prescription.References["guard"]), SourceSHA256: digest, TargetPath: targetPath, DesiredLinkText: managedconfig.ExpectedSourcePath(prescription, prescription.References["guard"])}}
	if err := validateManagedFileActions(forged, prescription); err == nil {
		t.Fatal("an action naming a root-owned copy was accepted")
	}

	if err := os.WriteFile(targetPath, content, 0o644); err != nil {
		t.Fatal(err)
	}
	envelope, exit = a.runManagedFiles(Request{Command: "managed-files.doctor", ConfigPath: root}, source, contract.NewEnvelope("managed-files.doctor", now, host, source.Identity))
	if exit != contract.ExitOK || !envelope.OK {
		t.Fatalf("current doctor exit=%d envelope=%+v", exit, envelope)
	}
}
