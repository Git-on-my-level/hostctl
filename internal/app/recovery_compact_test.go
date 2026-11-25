package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hostctl/internal/config"
	"hostctl/internal/recovery"
	storageplan "hostctl/internal/storage/plan"
)

// compactable turns the app fixture into a recovery salvage fully covers
// (clean tree, empty patch written) and prescribes compaction after a day.
func compactable(t *testing.T) (recoveryFixture, *config.Storage) {
	t.Helper()
	f := newAppRecovery(t)
	if err := os.WriteFile(filepath.Join(filepath.Dir(f.recovery), "tracked.patch"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	destroy := *f.class.Destroy
	review := *destroy.RecoveryReview
	review.CompactAfterHours = 24
	destroy.RecoveryReview = &review
	f.class.Destroy = &destroy
	return f, &config.Storage{Classes: map[string]config.Class{"trees": f.class}}
}

func TestRecoveryTargetsCompactProvablyCoveredRecovery(t *testing.T) {
	f, storage := compactable(t)
	now := time.Now().UTC()
	targets, warnings := recoveryTargets(storage, now)
	if len(warnings) != 0 || len(targets["trees"]) != 1 {
		t.Fatalf("targets = %+v warnings = %v", targets, warnings)
	}
	target := targets["trees"][0]
	if target.Scope != storageplan.ScopeRecovery || target.Path != f.recovery || target.Authorization.Decision != recovery.DecisionCompact || target.Authorization.DecidedBy != recovery.CompactDecider {
		t.Fatalf("compaction target = %+v", target)
	}

	// Content the bundle does not hold falls back to strip-and-ask.
	if err := os.WriteFile(filepath.Join(f.recovery, "new.txt"), []byte("n"), 0o644); err != nil {
		t.Fatal(err)
	}
	targets, _ = recoveryTargets(storage, now)
	if len(targets["trees"]) != 1 || targets["trees"][0].Scope != storageplan.ScopeRecoveryArtifact {
		t.Fatalf("uncovered recovery planned = %+v", targets)
	}

	// Without the prescription nothing is compacted.
	if err := os.Remove(filepath.Join(f.recovery, "new.txt")); err != nil {
		t.Fatal(err)
	}
	f.class.Destroy.RecoveryReview.CompactAfterHours = 0
	targets, _ = recoveryTargets(storage, now)
	if targets["trees"][0].Scope != storageplan.ScopeRecoveryArtifact {
		t.Fatalf("unprescribed compaction planned = %+v", targets)
	}
}

func TestRecoveryCompactVerdictAndDispatch(t *testing.T) {
	f, storage := compactable(t)
	now := time.Now().UTC()
	targets, _ := recoveryTargets(storage, now)
	planned := targets["trees"][0].Authorization
	artifact := storageplan.Artifact{RecoveryAuthorizations: []storageplan.RecoveryAuthorization{planned}}
	current := config.Source{Storage: storage}
	whole := storageplan.Action{Class: "trees", Path: f.recovery, CandidateRoot: f.recovery, Scope: storageplan.ScopeRecovery}
	a := &App{Now: func() time.Time { return now }, Storage: &openHandleStorage{}}

	v := a.recoveryApplyVerdict(context.Background(), current, artifact, whole)
	if !v.safe || !strings.HasPrefix(v.reason, "recovery_compacted:") {
		t.Fatalf("compaction verdict = %+v", v)
	}
	if policy, ok := plannedCompaction(current, artifact, whole); !ok || policy.CompactAfterHours != 24 || policy.Review == nil {
		t.Fatalf("dispatch did not select compaction: %+v %v", policy, ok)
	}

	for name, tc := range map[string]struct {
		mutate func() (storageplan.Artifact, config.Source, *App)
		want   string
	}{
		"open handle": {func() (storageplan.Artifact, config.Source, *App) {
			return artifact, current, &App{Now: a.Now, Storage: &openHandleStorage{busy: f.recovery}}
		}, "open_handle_present"},
		"prescription withdrawn": {func() (storageplan.Artifact, config.Source, *App) {
			class := f.class
			destroy := *class.Destroy
			review := *destroy.RecoveryReview
			review.CompactAfterHours = 0
			destroy.RecoveryReview = &review
			class.Destroy = &destroy
			return artifact, config.Source{Storage: &config.Storage{Classes: map[string]config.Class{"trees": class}}}, a
		}, "no longer prescribes compact_after_hours"},
		"not the prescription's decision": {func() (storageplan.Artifact, config.Source, *App) {
			other := planned
			other.DecidedBy = "actor_ext_someone"
			return storageplan.Artifact{RecoveryAuthorizations: []storageplan.RecoveryAuthorization{other}}, current, a
		}, "authorised by the prescription"},
		"state changed since plan": {func() (storageplan.Artifact, config.Source, *App) {
			other := planned
			other.StateDigest = "different"
			return storageplan.Artifact{RecoveryAuthorizations: []storageplan.RecoveryAuthorization{other}}, current, a
		}, "changed since the plan"},
	} {
		t.Run(name, func(t *testing.T) {
			art, src, app := tc.mutate()
			if v := app.recoveryApplyVerdict(context.Background(), src, art, whole); v.safe || !strings.Contains(v.reason, tc.want) {
				t.Fatalf("verdict = %+v, want unsafe containing %q", v, tc.want)
			}
		})
	}

	if err := recovery.Compact(context.Background(), f.recovery, f.class.Destroy.RecoveryReview.RegenerableNames, now, 24*time.Hour, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(f.recovery); !os.IsNotExist(err) {
		t.Fatalf("recovery still present after compaction: %v", err)
	}
}

// compactionOnly is compactable with recovery_compaction in place of
// recovery_review: no authority, no document, nothing asked.
func compactionOnly(t *testing.T) (recoveryFixture, *config.Storage) {
	t.Helper()
	f, _ := compactable(t)
	destroy := *f.class.Destroy
	destroy.RecoveryCompaction = &config.RecoveryCompaction{CompactAfterHours: 24, RegenerableNames: destroy.RecoveryReview.RegenerableNames}
	destroy.RecoveryReview = nil
	f.class.Destroy = &destroy
	return f, &config.Storage{Classes: map[string]config.Class{"trees": f.class}}
}

func TestRecoveryCompactionWithoutReview(t *testing.T) {
	f, storage := compactionOnly(t)
	now := time.Now().UTC()
	targets, warnings := recoveryTargets(storage, now)
	if len(warnings) != 0 || len(targets["trees"]) != 1 {
		t.Fatalf("targets = %+v warnings = %v", targets, warnings)
	}
	target := targets["trees"][0]
	if target.Scope != storageplan.ScopeRecovery || target.Path != f.recovery || target.Authorization.Decision != recovery.DecisionCompact || target.Authorization.DecidedBy != recovery.CompactDecider {
		t.Fatalf("compaction target = %+v", target)
	}

	artifact := storageplan.Artifact{RecoveryAuthorizations: []storageplan.RecoveryAuthorization{target.Authorization}}
	current := config.Source{Storage: storage}
	whole := storageplan.Action{Class: "trees", Path: f.recovery, CandidateRoot: f.recovery, Scope: storageplan.ScopeRecovery}
	a := &App{Now: func() time.Time { return now }, Storage: &openHandleStorage{}}
	if v := a.recoveryApplyVerdict(context.Background(), current, artifact, whole); !v.safe || !strings.HasPrefix(v.reason, "recovery_compacted:") {
		t.Fatalf("compaction verdict = %+v", v)
	}
	if policy, ok := plannedCompaction(current, artifact, whole); !ok || policy.CompactAfterHours != 24 || policy.Review != nil {
		t.Fatalf("dispatch did not select review-free compaction: %+v %v", policy, ok)
	}

	// A reclaim decision cannot stand in for a missing review.
	reclaim := target.Authorization
	reclaim.Decision = recovery.DecisionReclaim
	reclaim.DecidedBy = "actor_ext_someone"
	if v := a.recoveryApplyVerdict(context.Background(), current, storageplan.Artifact{RecoveryAuthorizations: []storageplan.RecoveryAuthorization{reclaim}}, whole); v.safe || !strings.Contains(v.reason, "needs a prescribed recovery review") {
		t.Fatalf("reclaim without review verdict = %+v", v)
	}

	// Withdrawing the block withdraws the authority.
	class := f.class
	destroy := *class.Destroy
	destroy.RecoveryCompaction = nil
	class.Destroy = &destroy
	withdrawn := config.Source{Storage: &config.Storage{Classes: map[string]config.Class{"trees": class}}}
	if v := a.recoveryApplyVerdict(context.Background(), withdrawn, artifact, whole); v.safe || !strings.Contains(v.reason, "no longer prescribes recovery review or compaction") {
		t.Fatalf("withdrawn verdict = %+v", v)
	}

	// Content the bundle does not hold is stripped, never asked about, and
	// the tree is kept.
	if err := os.WriteFile(filepath.Join(f.recovery, "new.txt"), []byte("n"), 0o644); err != nil {
		t.Fatal(err)
	}
	targets, warnings = recoveryTargets(storage, now)
	if len(warnings) != 0 || len(targets["trees"]) != 1 || targets["trees"][0].Scope != storageplan.ScopeRecoveryArtifact || targets["trees"][0].Authorization.Decision != recovery.DecisionStrip {
		t.Fatalf("uncovered recovery planned = %+v warnings = %v", targets, warnings)
	}
	if err := os.Remove(filepath.Join(f.recovery, "new.txt")); err != nil {
		t.Fatal(err)
	}

	if err := recovery.Compact(context.Background(), f.recovery, f.class.Destroy.RecoveryCompaction.RegenerableNames, now, 24*time.Hour, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(f.recovery); !os.IsNotExist(err) {
		t.Fatalf("recovery still present after compaction: %v", err)
	}
}
