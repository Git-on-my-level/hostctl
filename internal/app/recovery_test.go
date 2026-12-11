package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
	"github.com/Git-on-my-level/hostctl/internal/storage/model"
	storageplan "github.com/Git-on-my-level/hostctl/internal/storage/plan"
	"github.com/Git-on-my-level/hostctl/internal/vcs"
	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
)

type recoveryFixture struct {
	salvage, recovery, document string
	class                       config.Class
}

func newAppRecovery(t *testing.T) recoveryFixture {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	run := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command(gittool.Path, append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=f", "GIT_AUTHOR_EMAIL=f@example.invalid", "GIT_COMMITTER_NAME=f", "GIT_COMMITTER_EMAIL=f@example.invalid")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	repo := filepath.Join(base, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	run(repo, "init", "-q", "-b", "main")
	for name, body := range map[string]string{".gitignore": "node_modules/\n", "package.json": "{}\n"} {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run(repo, "add", ".")
	run(repo, "commit", "-q", "-m", "base")
	lane := filepath.Join(base, "lane")
	run(repo, "worktree", "add", "-q", "-b", "lane/x", lane)
	head := run(lane, "rev-parse", "HEAD")
	if err := os.MkdirAll(filepath.Join(lane, "node_modules", "d"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lane, "node_modules", "d", "i.js"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	salvage := filepath.Join(base, "salvage")
	bundle := filepath.Join(salvage, "lane-x")
	if err := os.MkdirAll(bundle, 0o700); err != nil {
		t.Fatal(err)
	}
	empty := sha256.Sum256(nil)
	data, _ := json.Marshal(vcs.SalvageManifest{Schema: vcs.SalvageSchema, Worktree: lane, Branch: "lane/x", Head: head, CreatedAt: "2026-10-15T00:00:00Z", PatchSHA256: hex.EncodeToString(empty[:]), Untracked: []vcs.SalvageFile{}})
	if err := os.WriteFile(filepath.Join(bundle, "manifest.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundle, vcs.RetainedRecoveryMarker), []byte("hostctl-retained-worktree/1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec := filepath.Join(bundle, "worktree")
	run(repo, "worktree", "move", lane, rec)
	document := filepath.Join(base, "state", "recovery-review.json")
	class := config.Class{Handler: "worktree_reclaim", Destroy: &config.Destroy{Scope: "worktree", Salvage: "patch", SalvageRoot: salvage, RecoveryReview: &config.RecoveryReview{
		AuthorityID: "anx", Workspace: "omi", SubjectRef: "card:c", Document: document, RegenerableNames: []string{"node_modules"},
	}}}
	return recoveryFixture{salvage: salvage, recovery: rec, document: document, class: class}
}

func (f recoveryFixture) answer(t *testing.T, decision string, decidedAt time.Time) recovery.Item {
	t.Helper()
	live, err := recovery.Bind(context.Background(), f.recovery)
	if err != nil {
		t.Fatal(err)
	}
	item := recovery.Item{Recovery: f.recovery, Device: live.Device, Inode: live.Inode, StateDigest: live.StateDigest, Head: "h",
		AskID: "event:1", AskedBy: "agent_hostctl", AskedAt: decidedAt.Add(-time.Hour).Format(time.RFC3339Nano),
		Outcome: recovery.OutcomeAnswered, Decision: decision, DecidedBy: "actor_ext_david", DecidedAt: decidedAt.Format(time.RFC3339Nano)}
	if err := recovery.Write(f.document, recovery.Document{Schema: recovery.DocumentSchema, GeneratedAt: decidedAt.Format(time.RFC3339Nano), AuthorityID: "anx", Workspace: "omi", Items: []recovery.Item{item}}); err != nil {
		t.Fatal(err)
	}
	return item
}

type openHandleStorage struct {
	supportedApplyStorage
	busy string
}

func (s *openHandleStorage) ProbeOpenHandles(_ context.Context, path string, _ bool) model.ApplySafety {
	if path == s.busy {
		return model.ApplySafety{Code: "open_handle_present", Detail: "fixture holds " + path}
	}
	return model.ApplySafety{Safe: true}
}

func TestRecoveryTargetsStripWithoutAnswerAndReclaimOnlyWhenAuthorized(t *testing.T) {
	f := newAppRecovery(t)
	now := time.Now().UTC()
	storage := &config.Storage{Classes: map[string]config.Class{"trees": f.class}}

	targets, warnings := recoveryTargets(storage, now)
	if len(warnings) != 0 || len(targets["trees"]) != 1 || targets["trees"][0].Scope != storageplan.ScopeRecoveryArtifact || targets["trees"][0].Path != filepath.Join(f.recovery, "node_modules") {
		t.Fatalf("unanswered recovery targets = %+v warnings=%v", targets, warnings)
	}
	if auth := targets["trees"][0].Authorization; auth.Decision != recovery.DecisionStrip || auth.DecidedBy != recovery.PrescriptionDecider {
		t.Fatalf("strip authorization = %+v", auth)
	}

	f.answer(t, recovery.DecisionReclaim, now.Add(-time.Hour))
	targets, _ = recoveryTargets(storage, now)
	if len(targets["trees"]) != 1 || targets["trees"][0].Scope != storageplan.ScopeRecovery || targets["trees"][0].Authorization.DecidedBy != "actor_ext_david" {
		t.Fatalf("authorised recovery targets = %+v", targets)
	}

	// Keep, a stale answer, and a changed tree all fall back to stripping only.
	f.answer(t, recovery.DecisionKeep, now.Add(-time.Hour))
	if targets, _ = recoveryTargets(storage, now); targets["trees"][0].Scope != storageplan.ScopeRecoveryArtifact {
		t.Fatalf("keep planned a reclaim: %+v", targets)
	}
	f.answer(t, recovery.DecisionReclaim, now.Add(-48*time.Hour))
	if targets, _ = recoveryTargets(storage, now); targets["trees"][0].Scope != storageplan.ScopeRecoveryArtifact {
		t.Fatalf("stale answer planned a reclaim: %+v", targets)
	}
	f.answer(t, recovery.DecisionReclaim, now.Add(-time.Hour))
	if err := os.WriteFile(filepath.Join(f.recovery, "new.txt"), []byte("n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if targets, _ = recoveryTargets(storage, now); targets["trees"][0].Scope != storageplan.ScopeRecoveryArtifact {
		t.Fatalf("changed tree planned a reclaim: %+v", targets)
	}
}

func TestAuthoritySwitchDoesNotPlanOrApplyPriorReclaim(t *testing.T) {
	f := newAppRecovery(t)
	now := time.Now().UTC()
	item := f.answer(t, recovery.DecisionReclaim, now.Add(-time.Hour))
	whole := storageplan.Action{Class: "trees", Path: f.recovery, CandidateRoot: f.recovery, Scope: storageplan.ScopeRecovery}
	app := &App{Now: func() time.Time { return now }, Storage: &openHandleStorage{}}
	planAndApply := func(t *testing.T, class config.Class, decidedBy, askID string) {
		t.Helper()
		storage := &config.Storage{Classes: map[string]config.Class{"trees": class}}
		targets, warnings := recoveryTargets(storage, now)
		if len(warnings) != 0 || len(targets["trees"]) != 1 || targets["trees"][0].Scope != storageplan.ScopeRecoveryArtifact {
			t.Fatalf("prior reclaim was planned: targets=%+v warnings=%v", targets, warnings)
		}
		planned := storageplan.RecoveryAuthorization{Class: "trees", Recovery: f.recovery, Decision: recovery.DecisionReclaim, DecidedBy: decidedBy, DecidedAt: item.DecidedAt, AskID: askID, StateDigest: item.StateDigest}
		artifact := storageplan.Artifact{RecoveryAuthorizations: []storageplan.RecoveryAuthorization{planned}}
		if v := app.recoveryApplyVerdict(context.Background(), config.Source{Storage: storage}, artifact, whole); v.safe || !strings.Contains(v.reason, "different authority") {
			t.Fatalf("apply accepted a reclaim from another authority: %+v", v)
		}
	}

	switched := f.class
	destroy := *switched.Destroy
	review := *destroy.RecoveryReview
	review.AuthorityID = recovery.AuthorityExchange
	destroy.RecoveryReview = &review
	switched.Destroy = &destroy
	planAndApply(t, switched, item.DecidedBy, item.AskID)

	// A self-declared exchange answer must not authorise removal after the
	// prescription names anx, which records the responder itself.
	exchangeItem := item
	exchangeItem.AskID = "exchange:0123456789abcdef0123456789abcdef"
	exchangeItem.AskedBy = recovery.ExchangeAsker
	exchangeItem.DecidedBy = "operator"
	if err := recovery.Write(f.document, recovery.Document{Schema: recovery.DocumentSchema, GeneratedAt: now.Format(time.RFC3339Nano), AuthorityID: recovery.AuthorityExchange, Items: []recovery.Item{exchangeItem}}); err != nil {
		t.Fatal(err)
	}
	planAndApply(t, f.class, exchangeItem.DecidedBy, exchangeItem.AskID)
}

func TestRecoveryApplyVerdictRederivesEveryFact(t *testing.T) {
	f := newAppRecovery(t)
	now := time.Now().UTC()
	item := f.answer(t, recovery.DecisionReclaim, now.Add(-time.Hour))
	current := config.Source{Storage: &config.Storage{Classes: map[string]config.Class{"trees": f.class}}}
	planned := storageplan.RecoveryAuthorization{Class: "trees", Recovery: f.recovery, Decision: item.Decision, DecidedBy: item.DecidedBy, DecidedAt: item.DecidedAt, AskID: item.AskID, StateDigest: item.StateDigest}
	artifact := storageplan.Artifact{RecoveryAuthorizations: []storageplan.RecoveryAuthorization{planned}}
	whole := storageplan.Action{Class: "trees", Path: f.recovery, CandidateRoot: f.recovery, Scope: storageplan.ScopeRecovery}
	nm := filepath.Join(f.recovery, "node_modules")
	strip := storageplan.Action{Class: "trees", Path: nm, CandidateRoot: nm, Scope: storageplan.ScopeRecoveryArtifact}

	a := &App{Now: func() time.Time { return now }, Storage: &openHandleStorage{}}
	if v := a.recoveryApplyVerdict(context.Background(), current, artifact, whole); !v.safe {
		t.Fatalf("authorised reclaim refused: %s", v.reason)
	}
	if v := a.recoveryApplyVerdict(context.Background(), current, artifact, strip); !v.safe {
		t.Fatalf("artifact strip refused: %s", v.reason)
	}

	for name, tc := range map[string]struct {
		mutate func() (storageplan.Artifact, config.Source, *App)
		want   string
	}{
		"no adapter open-handle probe": {func() (storageplan.Artifact, config.Source, *App) {
			return artifact, current, &App{Now: a.Now, Storage: &supportedApplyStorage{}}
		}, "cannot probe open handles"},
		"open handle": {func() (storageplan.Artifact, config.Source, *App) {
			return artifact, current, &App{Now: a.Now, Storage: &openHandleStorage{busy: f.recovery}}
		}, "open_handle_present"},
		"plan built from another decision": {func() (storageplan.Artifact, config.Source, *App) {
			other := planned
			other.DecidedAt = now.Add(-2 * time.Hour).Format(time.RFC3339Nano)
			return storageplan.Artifact{RecoveryAuthorizations: []storageplan.RecoveryAuthorization{other}}, current, a
		}, "not the one this plan was built from"},
		"no plan authorization": {func() (storageplan.Artifact, config.Source, *App) {
			return storageplan.Artifact{}, current, a
		}, "no authorization"},
		"review removed from prescription": {func() (storageplan.Artifact, config.Source, *App) {
			class := f.class
			destroy := *class.Destroy
			destroy.RecoveryReview = nil
			class.Destroy = &destroy
			return artifact, config.Source{Storage: &config.Storage{Classes: map[string]config.Class{"trees": class}}}, a
		}, "no longer prescribes"},
		"answer expired by apply time": {func() (storageplan.Artifact, config.Source, *App) {
			return artifact, current, &App{Now: func() time.Time { return now.Add(48 * time.Hour) }, Storage: &openHandleStorage{}}
		}, "recovery_decision_expired"},
	} {
		t.Run(name, func(t *testing.T) {
			art, src, app := tc.mutate()
			if v := app.recoveryApplyVerdict(context.Background(), src, art, whole); v.safe || !strings.Contains(v.reason, tc.want) {
				t.Fatalf("verdict = %+v, want unsafe containing %q", v, tc.want)
			}
		})
	}

	t.Run("tree changed after planning", func(t *testing.T) {
		if err := os.WriteFile(filepath.Join(f.recovery, "late.txt"), []byte("l"), 0o644); err != nil {
			t.Fatal(err)
		}
		if v := a.recoveryApplyVerdict(context.Background(), current, artifact, whole); v.safe || !strings.Contains(v.reason, "recovery_state_changed") {
			t.Fatalf("verdict = %+v", v)
		}
	})
}

func TestRecoveryArtifactInheritsBundleMarker(t *testing.T) {
	f := newAppRecovery(t)
	f.class.ProtectMarkers = []string{"DISK_SPACE_KEEP"}
	storage := &config.Storage{Classes: map[string]config.Class{"trees": f.class}}
	now := time.Now()
	targets, _ := recoveryTargets(storage, now)
	if len(targets["trees"]) != 1 || targets["trees"][0].Scope != storageplan.ScopeRecoveryArtifact {
		t.Fatalf("unmarked recovery did not plan an artifact: %+v", targets)
	}
	target := targets["trees"][0]
	artifact := storageplan.Artifact{RecoveryAuthorizations: []storageplan.RecoveryAuthorization{target.Authorization}}
	action := storageplan.Action{Class: "trees", Path: target.Path, CandidateRoot: target.Path, Scope: target.Scope}
	a := &App{Now: func() time.Time { return now }, Storage: &openHandleStorage{}}
	if err := os.WriteFile(filepath.Join(filepath.Dir(f.recovery), "DISK_SPACE_KEEP"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if targets, _ := recoveryTargets(storage, now); len(targets["trees"]) != 0 {
		t.Fatalf("protected recovery artifact was planned: %+v", targets)
	}
	if v := a.recoveryApplyVerdict(context.Background(), config.Source{Storage: storage}, artifact, action); v.safe || !strings.Contains(v.reason, "protect_marker:DISK_SPACE_KEEP") {
		t.Fatalf("protected recovery artifact passed apply recheck: %+v", v)
	}
}

// recovery_review is valid only on a judged whole-worktree class, whose
// apply-time sync gate asks whether the target is itself a registered, judged
// worktree. An artifact inside a recovery never is, so every strip was
// skipped as worktree_not_registered. The claim is still asked; the worktree
// candidate gates are not, and recoveryApplyVerdict decides instead.
func TestRecoveryScopeSkipsWorktreeCandidateSyncGate(t *testing.T) {
	f := newAppRecovery(t)
	now := time.Now().UTC()
	class := f.class
	class.Judgment = &config.Judgment{}
	source := config.Source{Storage: &config.Storage{Classes: map[string]config.Class{"trees": class}}}
	nm := filepath.Join(f.recovery, "node_modules")

	if v := applyTimeClaimVerdict(source, "trees", nm, now); v.safe || !strings.Contains(v.reason, "worktree_not_registered") {
		t.Fatalf("worktree-scope verdict on a recovery artifact = %+v, want worktree_not_registered", v)
	}
	for _, scope := range []string{storageplan.ScopeRecoveryArtifact, storageplan.ScopeRecovery} {
		if v := applyTimeScopedClaimVerdict(source, "trees", nm, scope, now); !v.safe {
			t.Fatalf("%s verdict ran worktree candidate gates: %+v", scope, v)
		}
	}

	claimed := class
	claimed.ActiveClaim = &config.ActiveClaim{Document: filepath.Join(t.TempDir(), "absent-claims.json"), AuthorityID: "claims"}
	source = config.Source{Storage: &config.Storage{Classes: map[string]config.Class{"trees": claimed}}}
	if v := applyTimeScopedClaimVerdict(source, "trees", nm, storageplan.ScopeRecoveryArtifact, now); v.safe || !strings.HasPrefix(v.reason, "apply_time_") {
		t.Fatalf("an unreadable claims document must still refuse a recovery action: %+v", v)
	}
}

func TestRecoveryIsRegenerableMatchesListing(t *testing.T) {
	f := newAppRecovery(t)
	names := f.class.Destroy.RecoveryReview.RegenerableNames
	listed, err := recovery.Regenerable(context.Background(), f.recovery, names)
	if err != nil || len(listed) != 1 {
		t.Fatalf("listing = %v, %v", listed, err)
	}
	if ok, err := recovery.IsRegenerable(context.Background(), f.recovery, listed[0], names); !ok || err != nil {
		t.Fatalf("listed artifact not re-proved: %v %v", ok, err)
	}
	nested := filepath.Join(f.recovery, "node_modules", "d", "node_modules")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(f.recovery, "linked")
	if err := os.Symlink(filepath.Join(f.recovery, "node_modules"), link); err != nil {
		t.Fatal(err)
	}
	tracked := filepath.Join(f.recovery, "tracked", "node_modules")
	if err := os.MkdirAll(tracked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tracked, "keep"), []byte("k"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(gittool.Path, "-C", f.recovery, "add", "-f", "tracked/node_modules/keep").CombinedOutput(); err != nil {
		t.Fatalf("git add: %v\n%s", err, out)
	}
	for name, path := range map[string]string{
		"nested below a listed artifact": nested,
		"through a symlink":              filepath.Join(link, "d"),
		"not a prescribed name":          filepath.Join(f.recovery, "node_modules", "d"),
		"the recovery itself":            f.recovery,
		"outside the recovery":           filepath.Join(filepath.Dir(f.recovery), "node_modules"),
		"holds a tracked path":           tracked,
		"inside .git":                    filepath.Join(f.recovery, ".git", "node_modules"),
	} {
		if ok, _ := recovery.IsRegenerable(context.Background(), f.recovery, path, names); ok {
			t.Errorf("%s: re-proved as regenerable", name)
		}
	}
}

type recoveryJournalStorage struct{ autoReclaimStorage }

func (s *recoveryJournalStorage) ProbeOpenHandles(context.Context, string, bool) model.ApplySafety {
	return model.ApplySafety{Safe: true}
}

func TestRecoveryStripAppliedOutcomePreservesItsGateReason(t *testing.T) {
	f, a, _, cl, _ := appJudgmentFixture(t)
	rec := newAppRecovery(t)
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
	raw, err = json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, raw, 0644); err != nil {
		t.Fatal(err)
	}
	appInitGit(t, f.configDir)
	raw, err = os.ReadFile(cl.ActiveClaim.Document)
	if err != nil {
		t.Fatal(err)
	}
	var claims map[string]any
	if err := json.Unmarshal(raw, &claims); err != nil {
		t.Fatal(err)
	}
	claims["coverage_roots"] = []string{filepath.Join(f.root, "trees"), rec.salvage}
	raw, err = json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cl.ActiveClaim.Document, raw, 0600); err != nil {
		t.Fatal(err)
	}
	a.Storage = &recoveryJournalStorage{}
	provisionApplyLock(t)
	artifact := f.planWithApp(t, a)
	if len(artifact.Actions) != 1 || artifact.Actions[0].Scope != storageplan.ScopeRecoveryArtifact {
		t.Fatalf("plan=%+v", artifact)
	}
	path := artifact.Actions[0].Path
	env, exit := a.Run(Request{Command: "storage.apply", ConfigPath: f.configDir, PlanPath: writePlanFile(t, artifact)})
	if exit != contract.ExitOK {
		t.Fatalf("exit=%d env=%+v", exit, env)
	}
	result := mutatingResultOf(t, env)
	if result.Summary.Applied != 1 || !strings.HasPrefix(result.Actions[0].Reason, "recovery_artifact: ") {
		t.Fatal(result)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("strip not removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(rec.recovery, "package.json")); err != nil {
		t.Fatal("retained recovery damaged", err)
	}
	journalPath, err := lock.JournalPath("storage")
	if err != nil {
		t.Fatal(err)
	}
	raw, err = os.ReadFile(journalPath)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var record apply.Record
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal(err)
		}
		if record.Kind == apply.KindOutcome && record.Path == path && record.Result != nil && *record.Result == string(apply.ResultApplied) {
			found = true
			if !strings.HasPrefix(record.Detail, "recovery_artifact: ") {
				t.Fatal("journal lost recovery gate", record)
			}
		}
	}
	if !found {
		t.Fatal("no applied recovery outcome in journal")
	}
}

func TestRecoveryReviewLeavesMarkedRecoveryAndPriorAnswerUntouched(t *testing.T) {
	f := newAppRecovery(t)
	now := time.Now().UTC()
	prior := f.answer(t, recovery.DecisionReclaim, now.Add(-365*24*time.Hour))
	f.class.ProtectMarkers = []string{"DISK_SPACE_KEEP"}
	if err := os.WriteFile(filepath.Join(filepath.Dir(f.recovery), "DISK_SPACE_KEEP"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	storage := &config.Storage{Classes: map[string]config.Class{"trees": f.class}}
	app := &App{
		Now: func() time.Time { return now },
		RecoveryAuthority: func(config.RecoveryReview) recovery.Authority {
			return nil // Any attempt to read or file an ask fails this test.
		},
	}
	var result judgeResult
	var envelope contract.Envelope
	app.runRecoveryReviews(storage, []string{"trees"}, &result, &envelope)
	if len(result.RecoveryReviews) != 1 || result.RecoveryReviews[0].Protected != 1 || result.Limited {
		t.Fatalf("protected recovery review = %+v, warnings=%+v", result, envelope.Warnings)
	}
	doc, err := recovery.Read(f.document)
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Items) != 1 || doc.Items[0] != prior {
		t.Fatalf("prior decision changed: %+v", doc.Items)
	}
}

// A marker inside the recovery's tree, on a regenerable artifact, keeps that
// artifact alone, and the keep is counted and named rather than dropped.
func TestRecoveryArtifactMarkerIsReportedNotSilent(t *testing.T) {
	f := newAppRecovery(t)
	f.class.ProtectMarkers = []string{"KEEP"}
	if err := os.WriteFile(filepath.Join(f.recovery, "node_modules", "KEEP"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	storage := &config.Storage{Classes: map[string]config.Class{"trees": f.class}}
	targets, warnings := recoveryTargets(storage, time.Now())
	if len(targets["trees"]) != 0 {
		t.Fatalf("protected recovery artifact was planned: %+v", targets)
	}
	if len(warnings) != 1 || warnings[0].Code != "recovery_protected" || warnings[0].Details["recoveries"] != 0 || warnings[0].Details["artifacts"] != 1 {
		t.Fatalf("protected artifact was not accounted for: %+v", warnings)
	}
	if markers, _ := warnings[0].Details["markers"].([]string); len(markers) != 1 || markers[0] != "KEEP" {
		t.Fatalf("marker names = %#v", warnings[0].Details["markers"])
	}
}

// "Did not look" is not "looked and found a pin": a marker probe that fails
// plans nothing, files no ask, and is reported as incomplete work rather than
// as an intentional keep.
func TestRecoveryProtectionProbeFailureIsNotProtection(t *testing.T) {
	f := newAppRecovery(t)
	// A name longer than any filesystem allows makes every probe fail with
	// ENAMETOOLONG, on both platforms and regardless of privilege.
	f.class.ProtectMarkers = []string{strings.Repeat("k", 300)}
	storage := &config.Storage{Classes: map[string]config.Class{"trees": f.class}}
	targets, warnings := recoveryTargets(storage, time.Now())
	if len(targets["trees"]) != 0 {
		t.Fatalf("recovery with an unreadable protection state was planned: %+v", targets)
	}
	if len(warnings) != 1 || warnings[0].Code != "recovery_review_incomplete" || !strings.Contains(warnings[0].Details["reason"].(string), "protection could not be checked") {
		t.Fatalf("probe failure was not reported as incomplete planning: %+v", warnings)
	}

	now := time.Now().UTC()
	app := &App{
		Now: func() time.Time { return now },
		RecoveryAuthority: func(config.RecoveryReview) recovery.Authority {
			return nil // Any attempt to read or file an ask fails this test.
		},
	}
	var result judgeResult
	var envelope contract.Envelope
	app.runRecoveryReviews(storage, []string{"trees"}, &result, &envelope)
	if len(result.RecoveryReviews) != 1 {
		t.Fatalf("reviews = %+v", result.RecoveryReviews)
	}
	stats := result.RecoveryReviews[0].ReviewStats
	if stats.ProtectionErrors != 1 || stats.Protected != 0 || stats.Unbound != 0 || stats.Asked != 0 || !result.Limited {
		t.Fatalf("probe failure stats = %+v limited=%v", stats, result.Limited)
	}
	if len(envelope.Warnings) != 1 || envelope.Warnings[0].Code != "recovery_review_incomplete" || envelope.Warnings[0].Details["protection_errors"] != 1 {
		t.Fatalf("probe failure warning = %+v", envelope.Warnings)
	}
}

// With the exchange authority no review tool is involved: the judge run
// writes the ask to the prescribed directory, names the authority and its
// responder assurance, and an unanswered ask is pending rather than an error.
func TestRecoveryReviewThroughExchangeNeedsNoTool(t *testing.T) {
	f := newAppRecovery(t)
	if err := os.RemoveAll(filepath.Join(f.recovery, "node_modules")); err != nil {
		t.Fatal(err)
	}
	exchange := filepath.Join(t.TempDir(), "review-exchange")
	review := f.class.Destroy.RecoveryReview
	review.AuthorityID, review.Workspace, review.SubjectRef, review.ExchangeDir = recovery.AuthorityExchange, "", "", exchange
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	now := time.Now().UTC()
	app := &App{Now: func() time.Time { return now }}
	storage := &config.Storage{Classes: map[string]config.Class{"trees": f.class}}
	var result judgeResult
	var envelope contract.Envelope
	app.runRecoveryReviews(storage, []string{"trees"}, &result, &envelope)
	if len(result.RecoveryReviews) != 1 {
		t.Fatalf("reviews = %+v", result.RecoveryReviews)
	}
	out := result.RecoveryReviews[0]
	if out.Error != "" || out.Asked != 1 || out.FileErrors != 0 || !out.Written {
		t.Fatalf("exchange review = %+v warnings=%+v", out, envelope.Warnings)
	}
	if out.AuthorityID != recovery.AuthorityExchange || out.AuthorityAssurance != recovery.AssuranceFileOwner {
		t.Fatalf("authority not named with its assurance: %+v", out)
	}
	asks, err := recovery.ReadExchangeAsks(filepath.Join(exchange, recovery.ExchangeAsksFile))
	if err != nil || len(asks.Asks) != 1 || asks.Asks[0].Recovery != f.recovery {
		t.Fatalf("asks = %+v %v", asks, err)
	}

	result, envelope = judgeResult{}, contract.Envelope{}
	app.runRecoveryReviews(storage, []string{"trees"}, &result, &envelope)
	if out := result.RecoveryReviews[0]; out.Pending != 1 || out.ReadErrors != 0 || out.Asked != 0 {
		t.Fatalf("unanswered exchange ask = %+v", out)
	}
}

// A prescription naming anx on a host without anx still runs, decides
// nothing, and says which authority is missing and what to prescribe instead.
func TestRecoveryReviewNamesMissingANX(t *testing.T) {
	f := newAppRecovery(t)
	if err := os.RemoveAll(filepath.Join(f.recovery, "node_modules")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	now := time.Now().UTC()
	app := &App{Now: func() time.Time { return now }}
	storage := &config.Storage{Classes: map[string]config.Class{"trees": f.class}}
	var result judgeResult
	var envelope contract.Envelope
	app.runRecoveryReviews(storage, []string{"trees"}, &result, &envelope)
	if out := result.RecoveryReviews[0]; out.FileErrors != 1 || out.Asked != 0 || !result.Limited {
		t.Fatalf("missing anx review = %+v", out)
	}
	if len(envelope.Warnings) != 1 {
		t.Fatalf("warnings = %+v", envelope.Warnings)
	}
	reason, _ := envelope.Warnings[0].Details["authority_unavailable"].(string)
	if !strings.Contains(reason, "anx") || !strings.Contains(reason, "authority_id exchange") {
		t.Fatalf("missing anx not explained: %+v", envelope.Warnings[0])
	}
}
