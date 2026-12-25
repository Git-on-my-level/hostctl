package app

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/packages"
)

type fakePackagesAdapter struct {
	snapshot packages.Snapshot
	err      error
}

func (*fakePackagesAdapter) ID() string      { return "packages/test" }
func (*fakePackagesAdapter) Manager() string { return "homebrew" }
func (*fakePackagesAdapter) Capabilities(now time.Time) contract.CapabilitySet {
	capability := func(constraints map[string]contract.Constraint) contract.Capability {
		return contract.Capability{Status: "supported", Executable: true, Constraints: constraints, ProbedAt: now.UTC().Format(time.RFC3339), ValidUntil: now.Add(time.Minute).UTC().Format(time.RFC3339), ProbeState: "complete"}
	}
	return contract.CapabilitySet{
		"package_list": capability(map[string]contract.Constraint{
			"authority": packages.Probe("homebrew", "/test/brew"), "enumeration_scope": packages.Implementation("authority_snapshot_projected_to_prescription", "test"), "version_source": packages.Implementation("installed_kegs", "test"), "network_access": packages.Implementation(false, "test"), "mutation": packages.Implementation(false, "test"),
		}),
		"package_presence": capability(map[string]contract.Constraint{
			"attribute_source": packages.Implementation("homebrew_installed_database", "test"), "prompt_risk": packages.Implementation(false, "test"), "version_semantics": packages.Implementation("set_of_installed_versions", "test"), "network_access": packages.Implementation(false, "test"), "mutation": packages.Implementation(false, "test"),
		}),
		"package_catalog_state": capability(map[string]contract.Constraint{
			"catalog_source": packages.Implementation("test_catalog", "test"), "freshness_semantics": packages.Implementation("current_in_installed_local_catalog", "test"), "network_access": packages.Implementation(false, "test"), "mutation": packages.Implementation(false, "test"),
		}),
	}
}
func (f *fakePackagesAdapter) Snapshot() (packages.Snapshot, error) { return f.snapshot, f.err }

func TestPackagesStatusAndDoctorProjectOneCompleteSnapshot(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	hostID := "darwin:LIVE"
	root := packageConfigFixture(t, hostID)
	source := config.Resolve(root, &hostID, now)
	if source.Identity.State != "ready" {
		t.Fatalf("fixture source state=%s diagnostics=%+v", source.Identity.State, source.Identity.Diagnostics)
	}
	identity := packages.Identity{Kind: "formula", Name: "git"}
	adapter := &fakePackagesAdapter{snapshot: packages.Snapshot{ObservedAt: now, Packages: map[packages.Identity]packages.Observed{identity: {Identity: identity, Versions: []string{"2.52.0", "2.51.1"}}}}}
	a := &App{Now: func() time.Time { return now }, Packages: adapter}

	envelope := contract.NewEnvelope("packages.status", now, contract.Host{ID: &hostID, Basis: "probe"}, source.Identity)
	envelope, exit := a.runPackages(Request{Command: "packages.status", All: true, ConfigPath: root}, source, envelope)
	if exit != contract.ExitOK || !envelope.OK {
		t.Fatalf("status exit=%d envelope=%+v", exit, envelope)
	}
	result := envelope.Result.(map[string]any)
	references := result["references"].([]packageReferenceResult)
	if len(references) != 2 || references[0].Name != "editor" || references[0].State != "absent" || references[1].Name != "version-control" || references[1].State != "present" {
		t.Fatalf("unexpected references: %+v", references)
	}
	if got := references[1].ObservedVersions; len(got) != 2 || got[0] != "2.51.1" || got[1] != "2.52.0" {
		t.Fatalf("versions not sorted: %+v", got)
	}

	envelope = contract.NewEnvelope("packages.doctor", now, contract.Host{ID: &hostID, Basis: "probe"}, source.Identity)
	envelope, exit = a.runPackages(Request{Command: "packages.doctor", ConfigPath: root}, source, envelope)
	if exit != contract.ExitRefusal || envelope.OK || len(envelope.Errors) != 1 || envelope.Errors[0].Code != "package_doctor_findings" {
		t.Fatalf("doctor exit=%d envelope=%+v", exit, envelope)
	}
}

func TestPackagesDoctorReportsCatalogDrift(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	hostID := "darwin:LIVE"
	root := packageConfigFixture(t, hostID)
	documentPath := filepath.Join(root, "packages", "packages.json")
	document, err := os.ReadFile(documentPath)
	if err != nil {
		t.Fatal(err)
	}
	document = bytes.Replace(document, []byte(`"expect":"present"`), []byte(`"expect":"catalog_current"`), 1)
	if err := os.WriteFile(documentPath, document, 0o600); err != nil {
		t.Fatal(err)
	}
	source := config.Resolve(root, &hostID, now)
	identity := packages.Identity{Kind: "formula", Name: "git"}
	adapter := &fakePackagesAdapter{snapshot: packages.Snapshot{ObservedAt: now, Packages: map[packages.Identity]packages.Observed{identity: {Identity: identity, Versions: []string{"2.52.0"}, CatalogState: "outdated"}}}}
	a := &App{Now: func() time.Time { return now }, Packages: adapter}
	envelope := contract.NewEnvelope("packages.doctor", now, contract.Host{ID: &hostID, Basis: "probe"}, source.Identity)
	envelope, exit := a.runPackages(Request{Command: "packages.doctor", ConfigPath: root}, source, envelope)
	if exit != contract.ExitRefusal || envelope.OK {
		t.Fatalf("doctor exit=%d envelope=%+v", exit, envelope)
	}
	result := envelope.Result.(map[string]any)
	findings := result["findings"].([]finding)
	if len(findings) != 3 || findings[1].Code != "package_outdated" {
		t.Fatalf("findings=%+v", findings)
	}
}

func TestPackagesSnapshotFailureDoesNotInventAbsence(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	hostID := "darwin:LIVE"
	root := packageConfigFixture(t, hostID)
	source := config.Resolve(root, &hostID, now)
	a := &App{Now: func() time.Time { return now }, Packages: &fakePackagesAdapter{err: packages.ErrSnapshotIncomplete}}
	envelope := contract.NewEnvelope("packages.status", now, contract.Host{ID: &hostID, Basis: "probe"}, source.Identity)
	envelope, exit := a.runPackages(Request{Command: "packages.status", ConfigPath: root}, source, envelope)
	if exit != contract.ExitRefusal || envelope.OK || envelope.Result != nil || len(envelope.Errors) != 1 || envelope.Errors[0].Code != "package_snapshot_indeterminate" {
		t.Fatalf("snapshot failure exit=%d envelope=%+v", exit, envelope)
	}
}

func packageConfigFixture(t *testing.T, hostID string) string {
	t.Helper()
	root := t.TempDir()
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
	if err := os.MkdirAll(filepath.Join(root, "packages"), 0o700); err != nil {
		t.Fatal(err)
	}
	document := `{"schema_version":"1.0","host_id":"` + hostID + `","reviewed_at":"2026-08-24T00:00:00Z","valid_until":"2027-08-24T00:00:00Z","manager":"homebrew","references":{"version-control":{"authority":{"name":"git","kind":"formula"},"expect":"present","description":"Version-control client"},"editor":{"authority":{"name":"visual-studio-code","kind":"cask"},"expect":"present","description":"Editor"}},"coverage":{"min_present":2}}`
	if err := os.WriteFile(filepath.Join(root, "packages", "packages.json"), []byte(document), 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}
