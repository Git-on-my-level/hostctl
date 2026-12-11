package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/lock"
	"github.com/Git-on-my-level/hostctl/internal/recovery"
	"github.com/Git-on-my-level/hostctl/internal/storage/apply"
	storageplan "github.com/Git-on-my-level/hostctl/internal/storage/plan"
	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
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

	if err := recovery.Compact(context.Background(), f.recovery, f.class.Destroy.RecoveryReview.RegenerableNames, now, 24*time.Hour, false, nil); err != nil {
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
	if len(warnings) != 1 || warnings[0].Code != "recovery_compaction_incomplete" || len(targets["trees"]) != 1 || targets["trees"][0].Scope != storageplan.ScopeRecoveryArtifact || targets["trees"][0].Authorization.Decision != recovery.DecisionStrip {
		t.Fatalf("uncovered recovery planned = %+v warnings = %v", targets, warnings)
	}
	if err := os.Remove(filepath.Join(f.recovery, "new.txt")); err != nil {
		t.Fatal(err)
	}

	if err := recovery.Compact(context.Background(), f.recovery, f.class.Destroy.RecoveryCompaction.RegenerableNames, now, 24*time.Hour, false, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(f.recovery); !os.IsNotExist(err) {
		t.Fatalf("recovery still present after compaction: %v", err)
	}
}

func TestRecoveryBundleMarkerBlocksCompactionAfterPlanning(t *testing.T) {
	f, storage := compactionOnly(t)
	class := storage.Classes["trees"]
	class.ProtectMarkers = []string{"DISK_SPACE_KEEP"}
	storage.Classes["trees"] = class
	now := time.Now()
	targets, _ := recoveryTargets(storage, now)
	if len(targets["trees"]) != 1 || targets["trees"][0].Authorization.Decision != recovery.DecisionCompact {
		t.Fatalf("unmarked recovery did not plan compaction: %+v", targets)
	}
	target := targets["trees"][0]
	artifact := storageplan.Artifact{RecoveryAuthorizations: []storageplan.RecoveryAuthorization{target.Authorization}}
	action := storageplan.Action{Class: "trees", Path: target.Path, CandidateRoot: target.Path, Scope: target.Scope}
	a := &App{Now: func() time.Time { return now }, Storage: &openHandleStorage{}}
	if err := os.WriteFile(filepath.Join(filepath.Dir(f.recovery), "DISK_SPACE_KEEP"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	targets, warnings := recoveryTargets(storage, now)
	if len(targets["trees"]) != 0 || len(warnings) != 1 || warnings[0].Code != "recovery_protected" || warnings[0].Details["recoveries"] != 1 {
		t.Fatalf("protected recovery: targets=%+v warnings=%+v", targets, warnings)
	}
	if markers, _ := warnings[0].Details["markers"].([]string); len(markers) != 1 || markers[0] != "DISK_SPACE_KEEP" {
		t.Fatalf("protected recovery warning does not name its marker: %+v", warnings[0].Details)
	}
	if verdict := a.recoveryApplyVerdict(context.Background(), config.Source{Storage: storage}, artifact, action); verdict.safe || !strings.Contains(verdict.reason, "protect_marker:DISK_SPACE_KEEP") {
		t.Fatalf("protected recovery passed apply recheck: %+v", verdict)
	}
	if err := a.compactionQuiescent(context.Background(), class, nil)(f.recovery); err == nil || !strings.Contains(err.Error(), "protect_marker:DISK_SPACE_KEEP") {
		t.Fatalf("protected recovery passed the final compaction callback: %v", err)
	}
}

// A compaction-only class surfaces every recovery its proof refuses, ignores
// any review document left over from an earlier recovery_review, and is never
// judged.
func TestRecoveryCompactionSurfacesUnprovenAndIgnoresReviews(t *testing.T) {
	f, storage := compactionOnly(t)
	now := time.Now().UTC()
	// A reclaim answer from a former review must not authorise anything.
	f.answer(t, recovery.DecisionReclaim, now.Add(-time.Hour))
	if err := os.WriteFile(filepath.Join(f.recovery, "new.txt"), []byte("n"), 0o644); err != nil {
		t.Fatal(err)
	}
	targets, warnings := recoveryTargets(storage, now)
	for _, target := range targets["trees"] {
		if target.Scope == storageplan.ScopeRecovery {
			t.Fatalf("whole recovery planned without proof or review: %+v", target)
		}
	}
	if len(warnings) != 1 || warnings[0].Code != "recovery_compaction_incomplete" {
		t.Fatalf("warnings = %+v", warnings)
	}
	details := warnings[0].Details
	samples, _ := details["samples"].([]map[string]string)
	if details["unproven"] != 1 || len(samples) != 1 || samples[0]["recovery"] != f.recovery || samples[0]["reason"] == "" {
		t.Fatalf("warning details = %+v", warnings[0].Details)
	}

	before, err := os.ReadFile(f.document)
	if err != nil {
		t.Fatal(err)
	}
	a := &App{Now: func() time.Time { return now }}
	result := &judgeResult{}
	envelope := &contract.Envelope{}
	a.runRecoveryReviews(storage, []string{"trees"}, result, envelope)
	if len(result.RecoveryReviews) != 0 || len(envelope.Warnings) != 0 {
		t.Fatalf("judge acted on a compaction-only class: %+v %+v", result.RecoveryReviews, envelope.Warnings)
	}
	after, err := os.ReadFile(f.document)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("review document changed: %v", err)
	}
}

// storage.apply runs a planned review-free compaction end to end: the tree
// goes, the bundle and its marker stay, and plan, result and journal carry
// recovery_compacted.
func TestRecoveryCompactionAppliedEndToEnd(t *testing.T) {
	f, a, _, cl, _ := appJudgmentFixture(t)
	rec, _ := compactionOnly(t)
	cl.Destroy = rec.class.Destroy
	cl.ExactPins = []string{"task"} // This fixture's ordinary worktree stays retained.
	file := filepath.Join(f.configDir, "storage", "ephemeral.yaml")
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	cfg["classes"] = map[string]config.Class{"targets": cl}
	if raw, err = json.Marshal(cfg); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, raw, 0644); err != nil {
		t.Fatal(err)
	}
	appInitGit(t, f.configDir)
	if raw, err = os.ReadFile(cl.ActiveClaim.Document); err != nil {
		t.Fatal(err)
	}
	var claims map[string]any
	if err := json.Unmarshal(raw, &claims); err != nil {
		t.Fatal(err)
	}
	claims["coverage_roots"] = []string{filepath.Join(f.root, "trees"), rec.salvage}
	if raw, err = json.Marshal(claims); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cl.ActiveClaim.Document, raw, 0600); err != nil {
		t.Fatal(err)
	}
	a.Storage = &recoveryJournalStorage{}
	provisionApplyLock(t)
	artifact := f.planWithApp(t, a)
	if len(artifact.Actions) != 1 || artifact.Actions[0].Scope != storageplan.ScopeRecovery || artifact.Actions[0].Path != rec.recovery {
		t.Fatalf("plan=%+v", artifact)
	}
	env, exit := a.Run(Request{Command: "storage.apply", ConfigPath: f.configDir, PlanPath: writePlanFile(t, artifact)})
	if exit != contract.ExitOK {
		t.Fatalf("exit=%d env=%+v", exit, env)
	}
	result := mutatingResultOf(t, env)
	if result.Summary.Applied != 1 || !strings.HasPrefix(result.Actions[0].Reason, "recovery_compacted: ") {
		t.Fatal(result)
	}
	if _, err := os.Lstat(rec.recovery); !os.IsNotExist(err) {
		t.Fatalf("recovery tree not removed: %v", err)
	}
	bundle := filepath.Dir(rec.recovery)
	for _, kept := range []string{".hostctl-retained-worktree", "manifest.json", "tracked.patch"} {
		if _, err := os.Stat(filepath.Join(bundle, kept)); err != nil {
			t.Fatalf("bundle lost %s: %v", kept, err)
		}
	}
	journalPath, err := lock.JournalPath("storage")
	if err != nil {
		t.Fatal(err)
	}
	if raw, err = os.ReadFile(journalPath); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var record apply.Record
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal(err)
		}
		if record.Kind == apply.KindOutcome && record.Path == rec.recovery && record.Result != nil && *record.Result == string(apply.ResultApplied) {
			found = strings.HasPrefix(record.Detail, "recovery_compacted: ")
		}
	}
	if !found {
		t.Fatal("no applied recovery_compacted outcome in journal")
	}
}

// A compaction-only class also names malformed bundles, which nothing else
// would surface.
func TestRecoveryCompactionReportsMalformedBundles(t *testing.T) {
	f, storage := compactionOnly(t)
	bad := filepath.Join(f.salvage, "broken-bundle")
	if err := os.MkdirAll(filepath.Join(bad, "worktree"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bad, ".hostctl-retained-worktree"), []byte("not the marker"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, warnings := recoveryTargets(storage, time.Now().UTC())
	if len(warnings) != 1 || warnings[0].Code != "recovery_compaction_incomplete" || !strings.Contains(fmt.Sprint(warnings[0].Details["reason"]), "1 malformed salvage bundles") {
		t.Fatalf("warnings = %+v", warnings)
	}
}

// The warning's count is complete while its samples stop at five, and a
// recovery that is merely too new is counted apart and warns nothing alone.
func TestRecoveryCompactionWarningBoundsAndTooNew(t *testing.T) {
	f, storage := compactionOnly(t)
	now := time.Now().UTC()

	f.class.Destroy.RecoveryCompaction.CompactAfterHours = 8760
	if _, warnings := recoveryTargets(storage, now); len(warnings) != 0 {
		t.Fatalf("a recovery that is only too new warned: %+v", warnings)
	}
	f.class.Destroy.RecoveryCompaction.CompactAfterHours = 24

	if err := os.WriteFile(filepath.Join(f.recovery, "new.txt"), []byte("n"), 0o644); err != nil {
		t.Fatal(err)
	}
	bundle := filepath.Dir(f.recovery)
	for i := 0; i < 5; i++ {
		clone := filepath.Join(f.salvage, fmt.Sprintf("copy-%d", i))
		if out, err := exec.Command("/bin/cp", "-R", bundle, clone).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	_, warnings := recoveryTargets(storage, now)
	if len(warnings) != 1 || warnings[0].Code != "recovery_compaction_incomplete" {
		t.Fatalf("warnings = %+v", warnings)
	}
	samples, _ := warnings[0].Details["samples"].([]map[string]string)
	if warnings[0].Details["unproven"] != 6 || len(samples) != maxUnprovenSamples || warnings[0].Details["too_new"] != 0 {
		t.Fatalf("details = %+v", warnings[0].Details)
	}
}

func TestRecoveryCompactionDisposableIgnoredPlansAndRemovesTree(t *testing.T) {
	f, storage := compactionOnly(t)
	now := time.Now().UTC()
	admin, err := exec.Command(gittool.Path, "-C", f.recovery, "rev-parse", "--git-common-dir").Output()
	if err != nil {
		t.Fatal(err)
	}
	exclude := filepath.Join(strings.TrimSpace(string(admin)), "info", "exclude")
	if err := os.WriteFile(exclude, []byte("*.tsbuildinfo\n*.log\n.agent-brief/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"tsconfig.tsbuildinfo", "firestore-debug.log", ".agent-brief/session/.gitignore"} {
		path := filepath.Join(f.recovery, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("disposable"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	targets, _ := recoveryTargets(storage, now)
	for _, target := range targets["trees"] {
		if target.Scope == storageplan.ScopeRecovery {
			t.Fatal("strict compaction planned a whole recovery with uncovered ignored content")
		}
	}
	f.class.Destroy.RecoveryCompaction.DisposableIgnored = true
	targets, warnings := recoveryTargets(storage, now)
	if len(warnings) != 0 || len(targets["trees"]) != 1 || targets["trees"][0].Scope != storageplan.ScopeRecovery {
		t.Fatalf("targets=%+v warnings=%+v", targets, warnings)
	}
	whole := storageplan.Action{Class: "trees", Path: f.recovery, CandidateRoot: f.recovery, Scope: storageplan.ScopeRecovery}
	artifact := storageplan.Artifact{RecoveryAuthorizations: []storageplan.RecoveryAuthorization{targets["trees"][0].Authorization}}
	source := config.Source{Storage: storage}
	a := &App{Now: func() time.Time { return now }, Storage: &openHandleStorage{}}
	if verdict := a.recoveryApplyVerdict(context.Background(), source, artifact, whole); !verdict.safe {
		t.Fatalf("apply rejected disposable ignored data: %+v", verdict)
	}
	policy, ok := plannedCompaction(source, artifact, whole)
	if !ok || !policy.DisposableIgnored {
		t.Fatalf("apply lost the disposable ignored policy: %+v, %t", policy, ok)
	}
	if err := recovery.Compact(context.Background(), f.recovery, policy.RegenerableNames, now, 24*time.Hour, policy.DisposableIgnored, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(f.recovery); !os.IsNotExist(err) {
		t.Fatalf("disposable ignored files kept the tree: %v", err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(f.recovery), "tracked.patch")); err != nil {
		t.Fatalf("compaction lost tracked.patch: %v", err)
	}
}

// pinnedCompactable is a compactable recovery whose class names a keep marker.
func pinnedCompactable(t *testing.T) (recoveryFixture, *config.Storage, config.Class) {
	t.Helper()
	f, storage := compactionOnly(t)
	class := storage.Classes["trees"]
	class.ProtectMarkers = []string{"DISK_SPACE_KEEP"}
	storage.Classes["trees"] = class
	return f, storage, class
}

// Compaction deletes every regenerable artifact with the tree, so a pin on any
// one of them withholds compaction exactly as it withholds that artifact's
// strip; unpinned siblings are still stripped and the keep is reported.
func TestRecoveryArtifactMarkerWithholdsCompactionAtPlanning(t *testing.T) {
	f, storage, _ := pinnedCompactable(t)
	sibling := filepath.Join(f.recovery, "pkg", "node_modules")
	if err := os.MkdirAll(sibling, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sibling, "y.js"), []byte("y"), 0o644); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if targets, _ := recoveryTargets(storage, now); len(targets["trees"]) != 1 || targets["trees"][0].Authorization.Decision != recovery.DecisionCompact {
		t.Fatalf("unpinned recovery did not plan compaction: %+v", targets)
	}
	if err := os.WriteFile(filepath.Join(f.recovery, "node_modules", "DISK_SPACE_KEEP"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	targets, warnings := recoveryTargets(storage, now)
	if len(targets["trees"]) != 1 || targets["trees"][0].Scope != storageplan.ScopeRecoveryArtifact || targets["trees"][0].Path != sibling || targets["trees"][0].Authorization.Decision != recovery.DecisionStrip {
		t.Fatalf("pinned artifact did not withhold compaction or the sibling strip was lost: %+v", targets)
	}
	if len(warnings) != 1 || warnings[0].Code != "recovery_protected" || warnings[0].Details["artifacts"] != 1 || warnings[0].Details["compaction_withheld"] != 1 || warnings[0].Details["recoveries"] != 0 {
		t.Fatalf("withheld compaction was not reported: %+v", warnings)
	}
	if markers, _ := warnings[0].Details["markers"].([]string); len(markers) != 1 || markers[0] != "DISK_SPACE_KEEP" {
		t.Fatalf("marker names = %#v", warnings[0].Details["markers"])
	}
}

// An artifact probe that fails is neither a pin nor a clearance: the
// recovery is left wholly unplanned and the gap is reported.
func TestRecoveryArtifactProbeFailureLeavesCompactableRecoveryUnplanned(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission bits do not deny root")
	}
	f, storage, _ := pinnedCompactable(t)
	artifact := filepath.Join(f.recovery, "node_modules")
	// Without search permission the marker inside cannot be looked up.
	if err := os.Chmod(artifact, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(artifact, 0o755) })
	targets, warnings := recoveryTargets(storage, time.Now())
	if len(targets["trees"]) != 0 {
		t.Fatalf("recovery with an unprobed artifact was planned: %+v", targets)
	}
	if len(warnings) != 1 || warnings[0].Code != "recovery_compaction_incomplete" || !strings.Contains(warnings[0].Details["reason"].(string), "recovery artifact protection could not be checked for "+artifact) {
		t.Fatalf("probe failure was not reported as incomplete planning: %+v", warnings)
	}
}

// A marker written on an artifact after planning refuses the compaction at
// apply and leaves the recovery in place.
func TestRecoveryArtifactMarkerRefusesPlannedCompaction(t *testing.T) {
	f, storage, _ := pinnedCompactable(t)
	now := time.Now()
	targets, _ := recoveryTargets(storage, now)
	if len(targets["trees"]) != 1 || targets["trees"][0].Authorization.Decision != recovery.DecisionCompact {
		t.Fatalf("unpinned recovery did not plan compaction: %+v", targets)
	}
	target := targets["trees"][0]
	artifact := storageplan.Artifact{RecoveryAuthorizations: []storageplan.RecoveryAuthorization{target.Authorization}}
	action := storageplan.Action{Class: "trees", Path: target.Path, CandidateRoot: target.Path, Scope: target.Scope}
	a := &App{Now: func() time.Time { return now }, Storage: &openHandleStorage{}}
	current := config.Source{Storage: storage}
	if v := a.recoveryApplyVerdict(context.Background(), current, artifact, action); !v.safe {
		t.Fatalf("unpinned compaction refused: %+v", v)
	}
	if err := os.WriteFile(filepath.Join(f.recovery, "node_modules", "DISK_SPACE_KEEP"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if v := a.recoveryApplyVerdict(context.Background(), current, artifact, action); v.safe || !strings.Contains(v.reason, "protect_marker:DISK_SPACE_KEEP") {
		t.Fatalf("pinned artifact passed the compaction recheck: %+v", v)
	}
	if _, err := os.Stat(filepath.Join(f.recovery, "node_modules", "d", "i.js")); err != nil {
		t.Fatal(err)
	}
}

// The final pre-removal check probes the artifacts at their quarantined
// paths; a pin there refuses and the tree is moved back intact.
func TestRecoveryArtifactMarkerRefusesQuarantinedCompaction(t *testing.T) {
	f, _, class := pinnedCompactable(t)
	names := class.Destroy.RecoveryCompaction.RegenerableNames
	now := time.Now()
	if err := os.WriteFile(filepath.Join(f.recovery, "node_modules", "DISK_SPACE_KEEP"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	a := &App{Now: func() time.Time { return now }, Storage: &openHandleStorage{}}
	var probed []string
	check := a.compactionQuiescent(context.Background(), class, names)
	err := recovery.Compact(context.Background(), f.recovery, names, now, 24*time.Hour, false, func(path string) error {
		probed = append(probed, path)
		return check(path)
	})
	if err == nil || !strings.Contains(err.Error(), "protect_marker:DISK_SPACE_KEEP") {
		t.Fatalf("pinned quarantined artifact did not refuse compaction: %v", err)
	}
	if len(probed) != 1 || filepath.Base(probed[0]) != recovery.CompactingName {
		t.Fatalf("final check did not run on the quarantined tree: %v", probed)
	}
	if _, err := os.Stat(filepath.Join(f.recovery, "node_modules", "d", "i.js")); err != nil {
		t.Fatalf("refused compaction did not move the tree back: %v", err)
	}
	if _, err := os.Lstat(probed[0]); !os.IsNotExist(err) {
		t.Fatalf("quarantine left behind: %v", err)
	}
}

// A pin found on one artifact is reported even when a sibling's probe fails:
// the recovery stays unplanned, the failure is a planning gap, and the known
// keep still names its marker.
func TestRecoveryArtifactPinSurvivesSiblingProbeFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission bits do not deny root")
	}
	f, storage, _ := pinnedCompactable(t)
	if err := os.WriteFile(filepath.Join(f.recovery, "node_modules", "DISK_SPACE_KEEP"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	sibling := filepath.Join(f.recovery, "pkg", "node_modules")
	if err := os.MkdirAll(sibling, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sibling, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(sibling, 0o755) })
	targets, warnings := recoveryTargets(storage, time.Now())
	if len(targets["trees"]) != 0 {
		t.Fatalf("recovery with an unprobed artifact was planned: %+v", targets)
	}
	var incomplete, protected *contract.Message
	for i := range warnings {
		switch warnings[i].Code {
		case "recovery_compaction_incomplete":
			incomplete = &warnings[i]
		case "recovery_protected":
			protected = &warnings[i]
		}
	}
	if incomplete == nil || !strings.Contains(incomplete.Details["reason"].(string), "recovery artifact protection could not be checked for "+sibling) {
		t.Fatalf("sibling probe failure was not reported: %+v", warnings)
	}
	if protected == nil || protected.Details["artifacts"] != 1 || protected.Details["compaction_withheld"] != 1 {
		t.Fatalf("found pin was not reported: %+v", warnings)
	}
	if markers, _ := protected.Details["markers"].([]string); len(markers) != 1 || markers[0] != "DISK_SPACE_KEEP" {
		t.Fatalf("marker names = %#v", protected.Details["markers"])
	}
}
