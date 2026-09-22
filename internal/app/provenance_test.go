package app

import (
	"os"
	"path/filepath"
	"testing"
)

func TestArtifactHashAndExplicitLimit(t *testing.T) {
	p := filepath.Join(t.TempDir(), "artifact")
	if err := os.WriteFile(p, []byte("abc"), 0600); err != nil {
		t.Fatal(err)
	}
	digest, _ := hashArtifact(p)
	if digest == nil || *digest != "sha256:ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatal(digest)
	}
	if err := os.Truncate(p, artifactHashLimit+1); err != nil {
		t.Fatal(err)
	}
	digest, constraint := hashArtifact(p)
	if digest != nil || constraint != "artifact_exceeds_64_mib_hash_budget" {
		t.Fatal(digest, constraint)
	}
}

func TestReleaseRevisionDoesNotInspectCheckout(t *testing.T) {
	oldRevision, oldModified := BuildRevision, BuildModified
	t.Cleanup(func() { BuildRevision, BuildModified = oldRevision, oldModified })
	BuildRevision, BuildModified = "0123456789abcdef", "false"
	got := provenance()
	if got.Revision == nil || *got.Revision != BuildRevision || got.Modified == nil || *got.Modified || got.Source != "release_linker" {
		t.Fatalf("%+v", got)
	}
}
