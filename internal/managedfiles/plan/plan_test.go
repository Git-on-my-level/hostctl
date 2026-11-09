package plan

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"hostctl/internal/contract"
	"hostctl/internal/managedfiles"
	managedconfig "hostctl/internal/managedfiles/config"
)

func TestBuildBindsAbsentTargetAndDigest(t *testing.T) {
	parent := t.TempDir()
	sourceRoot := t.TempDir()
	source := filepath.Join(sourceRoot, "source")
	if err := os.WriteFile(source, []byte("document\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(parent, "target")
	host, configDigest := "linux:fixture", "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	sourcePath := "/config/host"
	prescription := &managedconfig.Config{References: map[string]managedconfig.Reference{"doc": {Name: "doc", Source: managedconfig.Source{Authority: "docs", Path: "source", SHA256: "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}, Target: managedconfig.Target{Path: target}}}, Authorities: map[string]managedconfig.Authority{"docs": {Root: sourceRoot}}}
	capabilities := contract.CapabilitySet{"x": {Status: "supported", Constraints: map[string]contract.Constraint{}}}
	artifact, err := Build(BuildInput{HostID: host, AdapterID: "managed-files/linux-posix", Now: time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC), Source: contract.Config{Source: &sourcePath, Digest: &configDigest}, Prescription: prescription, Capabilities: capabilities, Observations: map[string]managedfiles.Observation{"doc": {State: "absent", SourcePath: source, TargetPath: target}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(artifact.Actions) != 1 || artifact.Actions[0].Prior.State != "absent" || artifact.Digest == "" {
		t.Fatalf("artifact=%+v", artifact)
	}
	if got, err := Digest(artifact); err != nil || got != artifact.Digest {
		t.Fatalf("digest=%s err=%v want=%s", got, err, artifact.Digest)
	}
	artifact.Actions[0].TargetPath += "-tampered"
	if got, _ := Digest(artifact); got == artifact.Digest {
		t.Fatal("target tamper did not move digest")
	}
}

func TestBuildDefersCollisionAndPlansAbsentSibling(t *testing.T) {
	parent := t.TempDir()
	sourceRoot := t.TempDir()
	source := filepath.Join(sourceRoot, "source")
	if err := os.WriteFile(source, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	collisionTarget := filepath.Join(parent, "collision")
	collisionContent := []byte("unmanaged\n")
	if err := os.WriteFile(collisionTarget, collisionContent, 0o600); err != nil {
		t.Fatal(err)
	}
	absentTarget := filepath.Join(parent, "absent")
	host, digest, configPath := "linux:fixture", "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "/config/host"
	prescription := &managedconfig.Config{References: map[string]managedconfig.Reference{
		"collision": {Name: "collision", Source: managedconfig.Source{Authority: "docs", Path: "source", SHA256: digest}, Target: managedconfig.Target{Path: collisionTarget}},
		"absent":    {Name: "absent", Source: managedconfig.Source{Authority: "docs", Path: "source", SHA256: digest}, Target: managedconfig.Target{Path: absentTarget}},
	}, Authorities: map[string]managedconfig.Authority{"docs": {Root: sourceRoot}}}
	artifact, err := Build(BuildInput{HostID: host, AdapterID: "adapter", Now: time.Now(), Source: contract.Config{Source: &configPath, Digest: &digest}, Prescription: prescription, Capabilities: contract.CapabilitySet{"x": {Status: "supported", Constraints: map[string]contract.Constraint{}}}, Observations: map[string]managedfiles.Observation{
		"collision": {State: "collision", SourcePath: source, TargetPath: collisionTarget},
		"absent":    {State: "absent", SourcePath: source, TargetPath: absentTarget},
	}})
	if err != nil {
		t.Fatalf("collision refused safe sibling: %v", err)
	}
	if artifact.ReferenceCount != 2 || artifact.DeferredCount != 1 || len(artifact.Actions) != 1 || artifact.Actions[0].Name != "absent" || len(artifact.Refusals) != 1 {
		t.Fatalf("artifact=%+v", artifact)
	}
	refusal := artifact.Refusals[0]
	if refusal.Name != "collision" || refusal.TargetPath != collisionTarget || refusal.State != "collision" {
		t.Fatalf("refusal=%+v", refusal)
	}
	if err := ValidateShape(artifact); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(collisionTarget); err != nil || string(got) != string(collisionContent) {
		t.Fatalf("collision changed: content=%q err=%v", got, err)
	}
}

func TestBuildRefusesUnsafeParent(t *testing.T) {
	parent := t.TempDir()
	sourceRoot := t.TempDir()
	source := filepath.Join(sourceRoot, "source")
	if err := os.WriteFile(source, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(parent, "target")
	digest, configPath := "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "/config/host"
	prescription := &managedconfig.Config{References: map[string]managedconfig.Reference{"doc": {Name: "doc", Source: managedconfig.Source{Authority: "docs", Path: "source", SHA256: digest}, Target: managedconfig.Target{Path: target}}}, Authorities: map[string]managedconfig.Authority{"docs": {Root: sourceRoot}}}
	if err := os.Chmod(parent, 0o777); err != nil {
		t.Fatal(err)
	}
	_, err := Build(BuildInput{HostID: "linux:fixture", AdapterID: "adapter", Now: time.Now(), Source: contract.Config{Source: &configPath, Digest: &digest}, Prescription: prescription, Capabilities: contract.CapabilitySet{"x": {Status: "supported", Constraints: map[string]contract.Constraint{}}}, Observations: map[string]managedfiles.Observation{"doc": {State: "absent", SourcePath: source}}})
	if err == nil {
		t.Fatal("world-writable parent was planned")
	}
}

func TestBuildPlansWrongLinkWhenSiblingHasSourceDrift(t *testing.T) {
	parent := t.TempDir()
	if err := os.Chmod(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	sourceRoot := t.TempDir()
	source := filepath.Join(sourceRoot, "source")
	if err := os.WriteFile(source, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitTarget := filepath.Join(parent, "git")
	if err := os.Symlink("/old/git", gitTarget); err != nil {
		t.Fatal(err)
	}
	zshTarget := filepath.Join(parent, "zshrc")
	digest := "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	configPath := "/config/host"
	prescription := &managedconfig.Config{
		Authorities: map[string]managedconfig.Authority{"docs": {Root: sourceRoot}},
		References: map[string]managedconfig.Reference{
			"git":   {Name: "git", Source: managedconfig.Source{Authority: "docs", Path: "source", SHA256: digest}, Target: managedconfig.Target{Path: gitTarget}},
			"zshrc": {Name: "zshrc", Source: managedconfig.Source{Authority: "docs", Path: "source", SHA256: digest}, Target: managedconfig.Target{Path: zshTarget}},
		},
	}
	old := "/old/git"
	artifact, err := Build(BuildInput{
		HostID: "linux:fixture", AdapterID: "adapter", Now: time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC),
		Source:       contract.Config{Source: &configPath, Digest: &digest},
		Prescription: prescription,
		Capabilities: contract.CapabilitySet{"x": {Status: "supported", Constraints: map[string]contract.Constraint{}}},
		Observations: map[string]managedfiles.Observation{
			"git":   {State: "wrong_link", SourcePath: source, TargetPath: gitTarget, ObservedLink: &old},
			"zshrc": {State: "source_drift", SourcePath: source, TargetPath: zshTarget},
		},
	})
	if err != nil {
		t.Fatalf("sibling source_drift refused the plan: %v", err)
	}
	if artifact.DeferredCount != 1 || len(artifact.Actions) != 1 || artifact.Actions[0].Name != "git" {
		t.Fatalf("artifact=%+v", artifact)
	}
}
