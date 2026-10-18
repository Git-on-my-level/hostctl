package plan

import (
	"path/filepath"
	"testing"
	"time"

	"hostctl/internal/contract"
	"hostctl/internal/managedfiles"
	managedconfig "hostctl/internal/managedfiles/config"
)

func TestBuildNeverActsOnRootOwnedCopies(t *testing.T) {
	sourceRoot := t.TempDir()
	host, digest, configPath := "linux:fixture", "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "/config/host"
	copyTarget := func(path string) managedconfig.Target {
		return managedconfig.Target{Path: path, Kind: managedconfig.TargetRootOwnedCopy, Owner: "root", Mode: "0644"}
	}
	prescription := &managedconfig.Config{Authorities: map[string]managedconfig.Authority{"docs": {Root: sourceRoot}}, References: map[string]managedconfig.Reference{
		"current": {Name: "current", Source: managedconfig.Source{Authority: "docs", Path: "a", SHA256: digest}, Target: copyTarget("/opt/example/a")},
		"stale":   {Name: "stale", Source: managedconfig.Source{Authority: "docs", Path: "b", SHA256: digest}, Target: copyTarget("/opt/example/b")},
		"owner":   {Name: "owner", Source: managedconfig.Source{Authority: "docs", Path: "c", SHA256: digest}, Target: copyTarget("/opt/example/c")},
		"missing": {Name: "missing", Source: managedconfig.Source{Authority: "docs", Path: "d", SHA256: digest}, Target: copyTarget("/opt/example/d")},
		"drift":   {Name: "drift", Source: managedconfig.Source{Authority: "docs", Path: "e", SHA256: digest}, Target: copyTarget("/opt/example/e")},
	}}
	input := BuildInput{HostID: host, AdapterID: "adapter", Now: time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC), Source: contract.Config{Source: &configPath, Digest: &digest}, Prescription: prescription, Capabilities: contract.CapabilitySet{"x": {Status: "supported", Constraints: map[string]contract.Constraint{}}},
		Observations: map[string]managedfiles.Observation{
			"current": {State: "current", SourcePath: filepath.Join(sourceRoot, "a")},
			"stale":   {State: "stale_copy", SourcePath: filepath.Join(sourceRoot, "b")},
			"owner":   {State: "wrong_owner", SourcePath: filepath.Join(sourceRoot, "c")},
			"missing": {State: "absent", SourcePath: filepath.Join(sourceRoot, "d")},
			"drift":   {State: "source_drift", SourcePath: filepath.Join(sourceRoot, "e")},
		}}
	artifact, err := Build(input)
	if err != nil {
		t.Fatal(err)
	}
	if len(artifact.Actions) != 0 || artifact.AlreadyCurrentCount != 1 || artifact.DeferredCount != 4 || len(artifact.PrivilegedInstallRequired) != 3 {
		t.Fatalf("artifact=%+v", artifact)
	}
	want := []PrivilegedInstall{{Name: "missing", TargetPath: "/opt/example/d", State: "absent"}, {Name: "owner", TargetPath: "/opt/example/c", State: "wrong_owner"}, {Name: "stale", TargetPath: "/opt/example/b", State: "stale_copy"}}
	for i := range want {
		if artifact.PrivilegedInstallRequired[i] != want[i] {
			t.Fatalf("privileged=%+v", artifact.PrivilegedInstallRequired)
		}
	}
	if err := ValidateShape(artifact); err != nil {
		t.Fatal(err)
	}
	input.Observations["stale"] = managedfiles.Observation{State: "indeterminate"}
	if _, err := Build(input); err == nil {
		t.Fatal("indeterminate copy was planned")
	}
}

func TestPlanWithoutCopiesKeepsItsCanonicalShape(t *testing.T) {
	artifact := Artifact{Actions: []Action{}}
	encoded, err := Digest(artifact)
	if err != nil {
		t.Fatal(err)
	}
	artifact.PrivilegedInstallRequired = []PrivilegedInstall{}
	if again, _ := Digest(artifact); again != encoded {
		t.Fatal("an empty privileged install list changed the plan digest")
	}
}
