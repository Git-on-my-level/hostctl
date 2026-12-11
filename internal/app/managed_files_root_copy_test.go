package app

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	managedconfig "github.com/Git-on-my-level/hostctl/internal/managedfiles/config"
	managedplan "github.com/Git-on-my-level/hostctl/internal/managedfiles/plan"
	"github.com/Git-on-my-level/hostctl/internal/managedfiles/posix"
)

func writeRootCopyConfigFixture(t *testing.T, root, hostID, authorityRoot, targetPath, digest string) {
	t.Helper()
	writeManagedFilesConfigFixture(t, root, hostID, authorityRoot, targetPath, digest)
	document := fmt.Sprintf(`{"schema_version":"1.0","host_id":%q,"reviewed_at":"2026-08-24T00:00:00Z","valid_until":"2027-08-24T00:00:00Z","authorities":{"docs":{"kind":"directory","root":%q}},"references":{"guard":{"source":{"authority":"docs","path":"shell/rc","kind":"regular_file","sha256":%q,"max_bytes":1024},"target":{"path":%q,"kind":"root_owned_copy","owner":"root","mode":"0644"},"expect":"current","description":"Root watchdog config"}},"coverage":{"min_current":1}}`, hostID, authorityRoot, digest, targetPath)
	if err := os.WriteFile(filepath.Join(root, "managed-files", "managed-files.json"), []byte(document), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestVerifyOnlyIndeterminateRefusalStillMatchesPrescription(t *testing.T) {
	digest := "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	sourceRoot := "/authority"
	prescription := &managedconfig.Config{
		Authorities: map[string]managedconfig.Authority{"docs": {Root: sourceRoot}},
		References: map[string]managedconfig.Reference{
			"copy": {Name: "copy", Source: managedconfig.Source{Authority: "docs", Path: "a", SHA256: digest}, Target: managedconfig.Target{Path: "/opt/example/copy", Kind: managedconfig.TargetRootOwnedCopy, Owner: "root", Mode: "0644"}},
			"link": {Name: "link", Source: managedconfig.Source{Authority: "docs", Path: "b", SHA256: digest}, Target: managedconfig.Target{Path: "/home/link"}},
		},
	}
	sourcePath := managedconfig.ExpectedSourcePath(prescription, prescription.References["link"])
	artifact := managedplan.Artifact{
		ReferenceCount: 2,
		Actions:        []managedplan.Action{{Name: "link", SourcePath: sourcePath, SourceSHA256: digest, TargetPath: "/home/link", DesiredLinkText: sourcePath}},
		Refusals:       []managedplan.ReferenceRefusal{{Name: "copy", TargetPath: "/opt/example/copy", State: "indeterminate"}},
	}
	if err := validateManagedFileActions(artifact, prescription); err != nil {
		t.Fatal(err)
	}
	artifact.Refusals[0].State = "collision"
	if err := validateManagedFileActions(artifact, prescription); err == nil {
		t.Fatal("verify-only collision refusal was accepted")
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
	installRoot := safeFixtureRoot(t)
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

// safeFixtureRoot returns a fresh resolved directory whose every ancestor
// passes the copy parent-chain gate for the test's own uid. A sticky
// world-writable system temporary directory, such as /tmp on Linux, fails that
// gate by design, so the fixture falls back to the package working directory.
func safeFixtureRoot(t *testing.T) string {
	t.Helper()
	for _, base := range []string{os.TempDir(), "."} {
		absolute, err := filepath.Abs(base)
		if err != nil {
			continue
		}
		resolved, err := filepath.EvalSymlinks(absolute)
		if err != nil || !fixtureAncestorsSafe(resolved) {
			continue
		}
		dir, err := os.MkdirTemp(resolved, "root-copy-fixture-")
		if err != nil {
			continue
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		if err := os.Chmod(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	t.Skip("no temporary directory has an ancestor chain owned by root or this uid without group or world write")
	return ""
}

func fixtureAncestorsSafe(dir string) bool {
	for current := dir; ; current = filepath.Dir(current) {
		info, err := os.Lstat(current)
		if err != nil {
			return false
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || !info.IsDir() || (stat.Uid != 0 && int(stat.Uid) != os.Getuid()) || uint32(stat.Mode)&0o022 != 0 {
			return false
		}
		if current == filepath.Dir(current) {
			return true
		}
	}
}

func TestManagedFilesAbsentCopyCarriesUnsafeParentIntoDoctorAndPlan(t *testing.T) {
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
	installRoot := filepath.Join(safeFixtureRoot(t), "libexec")
	if err := os.Mkdir(installRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(installRoot, 0o775); err != nil {
		t.Fatal(err)
	}
	targetPath := filepath.Join(installRoot, "guard.json")
	writeRootCopyConfigFixture(t, root, hostID, sourceRoot, targetPath, fmt.Sprintf("sha256:%x", sha256.Sum256(content)))
	source := config.Resolve(root, &hostID, now)
	a := &App{Now: func() time.Time { return now }, ManagedFiles: &posix.Adapter{Platform: "test", RootUID: uint32(os.Getuid())}}
	host := contract.Host{ID: &hostID, Basis: "probe"}
	envelope, exit := a.runManagedFiles(Request{Command: "managed-files.doctor", ConfigPath: root}, source, contract.NewEnvelope("managed-files.doctor", now, host, source.Identity))
	if exit != contract.ExitRefusal {
		t.Fatalf("doctor exit=%d envelope=%+v", exit, envelope)
	}
	findings := envelope.Result.(map[string]any)["findings"].([]finding)
	if findings[0].Code != "managed_file_copy_absent" {
		t.Fatalf("findings=%+v", findings)
	}
	evidence := findings[0].Evidence
	if parent, _ := evidence["unsafe_parent"].(*string); parent == nil || *parent != installRoot || fmt.Sprint(evidence["mismatches"]) != "[parent]" {
		t.Fatalf("evidence=%+v", evidence)
	}
	envelope, exit = a.runManagedFilesPlan(Request{Command: "managed-files.plan", ConfigPath: root}, source, contract.NewEnvelope("managed-files.plan", now, host, source.Identity))
	if exit != contract.ExitOK {
		t.Fatalf("plan exit=%d envelope=%+v", exit, envelope)
	}
	install := envelope.Result.(managedplan.Artifact).PrivilegedInstallRequired[0]
	if install.State != "absent" || fmt.Sprint(install.Mismatches) != "[parent]" || install.UnsafeParent == nil || *install.UnsafeParent != installRoot {
		t.Fatalf("install=%+v", install)
	}
}
