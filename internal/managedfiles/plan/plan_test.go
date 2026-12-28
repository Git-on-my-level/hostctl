package plan

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/managedfiles"
	managedconfig "github.com/Git-on-my-level/hostctl/internal/managedfiles/config"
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
	// Read accepts both a bare artifact and a hostctl managed-files.plan CLI envelope.
	barePath := filepath.Join(t.TempDir(), "bare.json")
	bareBytes, err := json.Marshal(artifact)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(barePath, bareBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := Read(barePath); err != nil || got.Digest != artifact.Digest {
		t.Fatalf("Read(bare) digest=%s err=%v", got.Digest, err)
	}
	env := contract.NewEnvelope("managed-files.plan", time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC), contract.Host{ID: &host, Basis: "probe"}, contract.Config{State: "ready"})
	env.Result = artifact
	envBytes, err := contract.MarshalCompact(env)
	if err != nil {
		t.Fatal(err)
	}
	envPath := filepath.Join(t.TempDir(), "envelope.json")
	if err := os.WriteFile(envPath, envBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := Read(envPath); err != nil || got.Digest != artifact.Digest {
		t.Fatalf("Read(envelope) digest=%s err=%v", got.Digest, err)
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

func TestBuildDefersMissingParentAndPlansSibling(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	parent := filepath.Join(root, "unprovisioned")
	deferredTarget := filepath.Join(parent, "nested", "link")
	siblingTarget := filepath.Join(root, "sibling")
	configPath, digest := "/fixture/config", "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	input := BuildInput{
		HostID: "linux:fixture", AdapterID: "adapter", Now: time.Now(),
		Source:       contract.Config{Source: &configPath, Digest: &digest},
		Capabilities: contract.CapabilitySet{"x": {Status: "supported", Constraints: map[string]contract.Constraint{}}},
		Prescription: &managedconfig.Config{References: map[string]managedconfig.Reference{
			"deferred": {Name: "deferred", Source: managedconfig.Source{SHA256: digest}, Target: managedconfig.Target{Path: deferredTarget}},
			"sibling":  {Name: "sibling", Source: managedconfig.Source{SHA256: digest}, Target: managedconfig.Target{Path: siblingTarget}},
		}},
		Observations: map[string]managedfiles.Observation{
			"deferred": {State: "absent", SourcePath: source, TargetPath: deferredTarget, ParentPath: parent},
			"sibling":  {State: "absent", SourcePath: source, TargetPath: siblingTarget},
		},
	}
	artifact, err := Build(input)
	if err != nil {
		t.Fatal(err)
	}
	want := ReferenceRefusal{Name: "deferred", TargetPath: deferredTarget, State: "parent_missing", ParentPath: parent}
	if artifact.ReferenceCount != 2 || artifact.DeferredCount != 1 || len(artifact.Refusals) != 1 || artifact.Refusals[0] != want || len(artifact.Actions) != 1 || artifact.Actions[0].Name != "sibling" {
		t.Fatalf("artifact=%+v", artifact)
	}
	if err := ValidateShape(artifact); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Dir(deferredTarget), root, string(filepath.Separator)} {
		artifact.Refusals[0].ParentPath = path
		if err := ValidateShape(artifact); err != nil {
			t.Fatalf("rejected ancestor %q: %v", path, err)
		}
	}
	for _, path := range []string{"", "relative", root + "/../" + filepath.Base(root), parent + "-other", deferredTarget} {
		artifact.Refusals[0].ParentPath = path
		if err := ValidateShape(artifact); err == nil {
			t.Fatalf("accepted invalid missing parent %q", path)
		}
	}

	observation := input.Observations["deferred"]
	observation.ParentPath = ""
	input.Observations["deferred"] = observation
	artifact, err = Build(input)
	if err != nil {
		t.Fatal(err)
	}
	if got := artifact.Refusals[0].ParentPath; got != filepath.Dir(deferredTarget) {
		t.Fatalf("parent_path without observation evidence=%q, want %q", got, filepath.Dir(deferredTarget))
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

func TestBuildIndeterminateTargetParent(t *testing.T) {
	root := t.TempDir()
	loop := filepath.Join(root, "loop")
	if err := os.Symlink(loop, loop); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	groupWritable, worldWritable := t.TempDir(), t.TempDir()
	if err := os.Chmod(groupWritable, 0o720); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(worldWritable, 0o702); err != nil {
		t.Fatal(err)
	}
	wrongOwner := string(filepath.Separator)
	if os.Geteuid() == 0 {
		wrongOwner = t.TempDir()
		if err := os.Chown(wrongOwner, 1, -1); err != nil {
			t.Fatal(err)
		}
	}

	for _, test := range []struct {
		name       string
		parent     string
		refusePlan bool
		lookupErr  error
	}{
		{"inspection loop", filepath.Join(loop, "nested"), false, syscall.ELOOP},
		{"symlink parent", loop, true, nil},
		{"non-directory parent", file, true, nil},
		{"non-directory ancestor", filepath.Join(file, "nested"), true, syscall.ENOTDIR},
		{"wrong owner", wrongOwner, true, nil},
		{"group writable", groupWritable, true, nil},
		{"world writable", worldWritable, true, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := os.Lstat(test.parent); !errors.Is(err, test.lookupErr) {
				t.Fatalf("parent lstat: want %v, got %v", test.lookupErr, err)
			}
			target := filepath.Join(test.parent, "target")
			sibling := filepath.Join(root, "sibling")
			source := filepath.Join(root, "source")
			reason := managedfiles.TargetLstatFailed
			configPath, digest := "/fixture/config", "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
			artifact, err := Build(BuildInput{
				HostID: "linux:fixture", AdapterID: "adapter", Now: time.Now(),
				Source: contract.Config{Source: &configPath, Digest: &digest},
				Prescription: &managedconfig.Config{References: map[string]managedconfig.Reference{
					"deferred": {Name: "deferred", Target: managedconfig.Target{Path: target}},
					"sibling":  {Name: "sibling", Target: managedconfig.Target{Path: sibling}, Source: managedconfig.Source{SHA256: digest}},
				}},
				Observations: map[string]managedfiles.Observation{
					"deferred": {State: "indeterminate", SourcePath: source, TargetPath: target, IndeterminateBy: &reason},
					"sibling":  {State: "absent", SourcePath: source, TargetPath: sibling},
				},
			})
			if test.refusePlan {
				var unsafe *unsafeParentError
				if !errors.As(err, &unsafe) || artifact.Digest != "" {
					t.Fatalf("want unsafe-parent error without an artifact: artifact=%+v err=%v", artifact, err)
				}
				return
			}
			want := ReferenceRefusal{Name: "deferred", TargetPath: target, State: "indeterminate"}
			if err != nil || artifact.DeferredCount != 1 || len(artifact.Refusals) != 1 || artifact.Refusals[0] != want ||
				len(artifact.Actions) != 1 || artifact.Actions[0].Name != "sibling" {
				t.Fatalf("want one refusal and one sibling action: artifact=%+v err=%v", artifact, err)
			}
		})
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

// This pre-change artifact pins the canonical bytes of a plan without refusals.
func TestRefusalFreePlanDigestGolden(t *testing.T) {
	const fixture = `
{
  "actions": [
    {
      "desired_link_text": "/fixture/source",
      "name": "doc",
      "parent_identity": {
        "device": "1",
        "inode": "2",
        "mode": 2147484096,
        "uid": 123
      },
      "prior_target": {
        "identity": null,
        "link_text": null,
        "state": "absent"
      },
      "source_path": "/fixture/source",
      "source_sha256": "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc",
      "target_path": "/fixture/target"
    }
  ],
  "adapter_id": "adapter",
  "already_current_count": 0,
  "capability_digest": "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
  "class": "managed-files",
  "created_at": "2026-08-24T12:00:00Z",
  "deferred_count": 0,
  "digest": "",
  "expires_at": "2026-08-24T12:15:00Z",
  "host_id": "linux:fixture",
  "prescription": {
    "clean": null,
    "commit": null,
    "digest": "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
    "source": "/fixture/config"
  },
  "reference_count": 1,
  "schema_version": "1.0"
}
`
	var artifact Artifact
	if err := json.Unmarshal([]byte(fixture), &artifact); err != nil {
		t.Fatal(err)
	}
	got, err := Digest(artifact)
	if want := "sha256:35a8c4b5e5b0789dd289b4da2726297af3d17f9c6173695b6582b62ff364798d"; err != nil || got != want {
		t.Fatalf("digest=%s err=%v want=%s", got, err, want)
	}
}
