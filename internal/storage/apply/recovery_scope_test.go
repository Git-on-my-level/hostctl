package apply

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hostctl/internal/config"
	"hostctl/internal/contract"
	"hostctl/internal/storage/eval"
	storageplan "hostctl/internal/storage/plan"
)

func recoveryPlan(t *testing.T) storageplan.Artifact {
	t.Helper()
	root := t.TempDir()
	whole := filepath.Join(root, "bundle-a", "worktree")
	artifactDir := filepath.Join(root, "bundle-b", "worktree", "node_modules")
	for _, dir := range []string{whole, artifactDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "f"), []byte("payload"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	class := config.Class{Eligibility: "auto", Handler: "worktree_reclaim"}
	storage := &config.Storage{Classes: map[string]config.Class{"trees": class}}
	storage.Plans.MaxAgeMinutes = 30
	storage.Automatic.MaxItems = 10
	storage.Automatic.MaxBytesGiB = 1
	sourcePath, sourceDigest := "/config", "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	artifact, err := storageplan.Build(storageplan.BuildInput{
		HostID: "darwin:LIVE", AdapterID: "storage/darwin-apfs", AdapterVersion: "2.1.0", HostctlVersion: "0.5.0",
		Now: time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC), Source: contract.Config{Source: &sourcePath, Digest: &sourceDigest},
		Storage: storage, Capabilities: contract.CapabilitySet{}, Pressure: &eval.PressureEvidence{Tier: eval.PressureTierNormal},
		Reports: map[string]eval.Report{"trees": {Name: "trees", State: "healthy"}},
		Recoveries: map[string][]storageplan.RecoveryTarget{"trees": {
			{Path: whole, Scope: storageplan.ScopeRecovery, Authorization: storageplan.RecoveryAuthorization{Class: "trees", Recovery: whole, Decision: "reclaim", DecidedBy: "actor_ext_d", DecidedAt: "2026-10-20T11:00:00Z", AskID: "event:1", StateDigest: "sha256:s"}},
			{Path: artifactDir, Scope: storageplan.ScopeRecoveryArtifact, Authorization: storageplan.RecoveryAuthorization{Class: "trees", Recovery: filepath.Dir(artifactDir), Decision: "strip", DecidedBy: "prescription:regenerable_names", DecidedAt: "2026-10-20T12:00:00Z", StateDigest: "sha256:t"}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return artifact
}

func TestRecoveryActionsProjectAndCarryTheirAuthorization(t *testing.T) {
	artifact := recoveryPlan(t)
	if len(artifact.Actions) != 2 || artifact.Actions[0].Scope != storageplan.ScopeRecovery || artifact.Actions[1].Scope != storageplan.ScopeRecoveryArtifact {
		t.Fatalf("actions = %+v", artifact.Actions)
	}
	for _, action := range artifact.Actions {
		if action.Path != action.CandidateRoot || action.Operation != "remove_directory" {
			t.Fatalf("recovery action is not a directory unit: %+v", action)
		}
		if messages := malformedAction(action); len(messages) != 0 {
			t.Fatalf("well-formed recovery action refused: %v", messages)
		}
		if !recoveryActionAuthorized(artifact.RecoveryAuthorizations, action) {
			t.Fatalf("action %s has no matching authorization", action.Path)
		}
	}
	if counts := artifact.ClassCounts["trees"]; counts.PlannedActions != 2 || counts.PlannedCandidates != 2 {
		t.Fatalf("class counts = %+v", counts)
	}
	if mismatches := actionProjectionMismatches(artifact); len(mismatches) != 0 {
		t.Fatalf("projection mismatches: %v", mismatches)
	}
	if len(artifact.RecoveryAuthorizations) != 2 {
		t.Fatalf("authorizations = %+v", artifact.RecoveryAuthorizations)
	}
}

func TestRecoveryActionWithoutItsAuthorizationIsRefused(t *testing.T) {
	artifact := recoveryPlan(t)
	stripped := artifact
	stripped.RecoveryAuthorizations = nil
	for _, action := range stripped.Actions {
		if recoveryActionAuthorized(stripped.RecoveryAuthorizations, action) {
			t.Fatalf("action %s authorised without a record", action.Path)
		}
	}
	// A strip record never authorises removing the whole recovery.
	wrong := []storageplan.RecoveryAuthorization{{Class: "trees", Recovery: artifact.Actions[0].Path, Decision: "strip", DecidedBy: "prescription:regenerable_names", StateDigest: "x"}}
	if recoveryActionAuthorized(wrong, artifact.Actions[0]) {
		t.Fatal("strip authorization admitted a whole-recovery removal")
	}
	// A recovery scope never stretches beyond its own directory.
	nested := artifact.Actions[0]
	nested.Path = filepath.Join(nested.Path, "child")
	if messages := malformedAction(nested); !strings.Contains(strings.Join(messages, ";"), "one whole directory removal") {
		t.Fatalf("nested recovery action accepted: %v", messages)
	}
}
