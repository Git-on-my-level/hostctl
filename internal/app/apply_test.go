package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/lock"
	"github.com/Git-on-my-level/hostctl/internal/schema"
	"github.com/Git-on-my-level/hostctl/internal/storage/apply"
	"github.com/Git-on-my-level/hostctl/internal/storage/linuxfs"
	"github.com/Git-on-my-level/hostctl/internal/storage/model"
	storageplan "github.com/Git-on-my-level/hostctl/internal/storage/plan"
)

// The dry run's whole promise is that it changes nothing, so every test here
// brackets the run with a snapshot of both the target tree and hostctl's own
// runtime area (HOME is redirected into the test's temp directory, so the lock
// inode and journal paths resolve inside the snapshot).

const applyDryRunSchemaID = "hostctl/storage-apply/1.0"

func TestParseStorageApplyGrammar(t *testing.T) {
	a := New()
	request, err := a.Parse([]string{"storage", "apply", "--plan", "/tmp/plan.json", "--dry-run"})
	if err != nil || request.Command != "storage.apply" || request.PlanPath != "/tmp/plan.json" || !request.DryRun {
		t.Fatalf("apply parse=%+v err=%v", request, err)
	}
	// SPEC §5: exactly one explicit plan reference. No plan, two plans, a digest
	// standing in for a path, or --dry-run on another command are all usage
	// failures, which emit no envelope at all.
	for _, argv := range [][]string{
		{"storage", "apply"},
		{"storage", "apply", "--dry-run"},
		{"storage", "apply", "--plan"},
		{"storage", "apply", "--plan", "/tmp/a.json", "--plan", "/tmp/b.json"},
		{"storage", "plan", "--dry-run"},
		{"storage", "plan", "--plan", "/tmp/plan.json"},
	} {
		if request, err := a.Parse(argv); err == nil {
			t.Errorf("Parse(%v) succeeded as %q", argv, request.Command)
		}
	}
	// The boolean --plan of config source is unaffected by apply's value form.
	if request, err := a.Parse([]string{"config", "source", "update", "--plan"}); err != nil || !request.Plan || request.PlanPath != "" {
		t.Fatalf("config source update --plan parse=%+v err=%v", request, err)
	}
	if request, err := a.Parse([]string{"storage", "apply", "--plan", "/tmp/plan.json", "--dry-run", "--class", "cache"}); err != nil || request.Class != "cache" {
		t.Fatalf("apply --class parse=%+v err=%v", request, err)
	}
}

// A mutator is unreachable when its adapter cannot make the class_apply
// assurance, regardless of other adapter capabilities.
func TestStorageApplyCapabilityRefusalPerformsNothing(t *testing.T) {
	fixture := newApplyFixture(t)
	app := fixture.app()
	app.Storage = &unavailableApplyStorage{}
	planPath := writePlanFile(t, fixture.planWithApp(t, app))

	before := appSnapshot(t, fixture.root)
	envelope, exit := app.Run(Request{Command: "storage.apply", ConfigPath: fixture.configDir, PlanPath: planPath})
	if exit != contract.ExitRefusal {
		t.Fatalf("exit=%d want %d envelope=%+v", exit, contract.ExitRefusal, envelope)
	}
	if envelope.OK || envelope.Result == nil {
		t.Fatalf("refusal carried ok=%v result=%+v", envelope.OK, envelope.Result)
	}
	if len(envelope.Errors) != 1 || envelope.Errors[0].Code != "apply_refused" {
		t.Fatalf("errors=%+v", envelope.Errors)
	}
	// SPEC §8: the class is declared by the command shape. The caller asked for
	// the mutating command, and the envelope says so even though it refused.
	if envelope.SideEffectClass != "local_operational_write" {
		t.Fatalf("side_effect_class=%q", envelope.SideEffectClass)
	}
	if len(envelope.NextActions) != 1 || envelope.NextActions[0].Code != "next_storage_plan" {
		t.Fatalf("next_actions=%+v", envelope.NextActions)
	}
	if after := appSnapshot(t, fixture.root); after != before {
		t.Fatalf("refusal mutated the tree\nbefore=%s\nafter=%s", before, after)
	}
}

func TestStoragePlanAndApplyUseTheSameCriticalPressureAgeSelection(t *testing.T) {
	fixture := newApplyFixture(t)
	configPath := filepath.Join(fixture.configDir, "storage", "ephemeral.yaml")
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	updated := strings.Replace(string(data), `"min_age_hours":0,"exclude_globs":[]`, `"min_age_hours":48,"critical_min_age_hours":1,"exclude_globs":[]`, 1)
	if updated == string(data) {
		t.Fatal("age policy fixture marker not found")
	}
	if err := os.WriteFile(configPath, []byte(updated), 0o600); err != nil {
		t.Fatal(err)
	}
	commitFixtureConfig(t, fixture.configDir)

	app := fixture.mutatingApp()
	storage := app.Storage.(*supportedApplyStorage)
	critical := int64(150 << 30)
	storage.freeByCall = []int64{critical, 500 << 30, 500 << 30}

	planned, exit := app.Run(Request{Command: "storage.plan", ConfigPath: fixture.configDir})
	if exit != contract.ExitOK {
		t.Fatalf("plan exit=%d envelope=%+v", exit, planned)
	}
	artifact, ok := planned.Result.(storageplan.Artifact)
	if !ok || artifact.Pressure == nil {
		t.Fatalf("plan result=%T pressure=%+v", planned.Result, artifact.Pressure)
	}
	if artifact.Pressure.Tier != "critical" || artifact.Pressure.FreeBytes != critical {
		t.Fatalf("pressure evidence=%+v", artifact.Pressure)
	}
	selection := artifact.AgeSelections["targets"]
	if selection.Source != "critical_pressure" || selection.IdleMinAgeHours != 48 || selection.SelectedMinAgeHours != 1 {
		t.Fatalf("age selection=%+v", selection)
	}
	planPath := writePlanFile(t, artifact)
	provisionApplyLock(t)

	applied, exit := app.Run(Request{Command: "storage.apply", ConfigPath: fixture.configDir, PlanPath: planPath})
	if exit != contract.ExitOK {
		t.Fatalf("apply exit=%d envelope=%+v", exit, applied)
	}
	result := mutatingResultOf(t, applied)
	if result.Summary.Applied == 0 || !result.Mutated {
		t.Fatalf("apply summary=%+v", result.Summary)
	}
	for _, name := range []string{"keep", "gone", "swapped", "blocked"} {
		if _, err := os.Lstat(filepath.Join(fixture.targets, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("planned candidate %s was not applied: %v", name, err)
		}
	}
}

func TestStorageApplyWholePlanRefusalsNeverReachRemove(t *testing.T) {
	tests := []struct {
		name     string
		prepare  func(*testing.T, *applyFixture, storageplan.Artifact) string
		wantExit int
	}{
		{"absent", func(t *testing.T, _ *applyFixture, _ storageplan.Artifact) string {
			return filepath.Join(t.TempDir(), "absent.json")
		}, contract.ExitConfig},
		{"malformed", func(t *testing.T, _ *applyFixture, _ storageplan.Artifact) string {
			p := filepath.Join(t.TempDir(), "plan.json")
			if err := os.WriteFile(p, []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
			return p
		}, contract.ExitConfig},
		{"wrong host", func(t *testing.T, _ *applyFixture, a storageplan.Artifact) string {
			a.HostID = "darwin:OTHER"
			redigestPlan(t, &a)
			return writePlanFile(t, a)
		}, contract.ExitRefusal},
		{"digest mismatch", func(t *testing.T, _ *applyFixture, a storageplan.Artifact) string {
			a.HostID = "darwin:TAMPERED"
			return writePlanFile(t, a)
		}, contract.ExitRefusal},
		{"expired", func(t *testing.T, f *applyFixture, a storageplan.Artifact) string {
			a.ExpiresAt = f.now.Add(-time.Second).Format(time.RFC3339)
			redigestPlan(t, &a)
			return writePlanFile(t, a)
		}, contract.ExitRefusal},
		{"future dated", func(t *testing.T, f *applyFixture, a storageplan.Artifact) string {
			a.CreatedAt = f.now.Add(10 * time.Minute).Format(time.RFC3339)
			a.ExpiresAt = f.now.Add(20 * time.Minute).Format(time.RFC3339)
			redigestPlan(t, &a)
			return writePlanFile(t, a)
		}, contract.ExitRefusal},
		{"truncated", func(t *testing.T, _ *applyFixture, a storageplan.Artifact) string {
			a.Limits.Truncated = true
			a.Limits.Reasons = []string{"max_action_items"}
			redigestPlan(t, &a)
			return writePlanFile(t, a)
		}, contract.ExitRefusal},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			fixture := newApplyFixture(t)
			app := fixture.mutatingApp()
			artifact := fixture.planWithApp(t, app)
			planPath := testCase.prepare(t, fixture, artifact)
			removed := 0
			app.ApplyRemove = func(path string) error { removed++; return os.Remove(path) }
			envelope, exit := app.Run(Request{Command: "storage.apply", ConfigPath: fixture.configDir, PlanPath: planPath})
			if exit != testCase.wantExit || removed != 0 {
				t.Fatalf("exit=%d removed=%d", exit, removed)
			}
			if testCase.name != "absent" && testCase.name != "malformed" {
				result := mutatingResultOf(t, envelope)
				if len(result.Actions) != len(artifact.Actions) {
					t.Fatalf("accounted actions=%d want %d", len(result.Actions), len(artifact.Actions))
				}
			}
		})
	}
}

func TestStorageApplyDirtyAndStaleConfigNeverReachRemove(t *testing.T) {
	for _, state := range []string{"dirty", "stale"} {
		t.Run(state, func(t *testing.T) {
			fixture := newApplyFixture(t)
			app := fixture.mutatingApp()
			planPath := writePlanFile(t, fixture.planWithApp(t, app))
			configPath := filepath.Join(fixture.configDir, "storage", "ephemeral.yaml")
			if state == "dirty" {
				file, err := os.OpenFile(configPath, os.O_APPEND|os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := file.WriteString("\n"); err != nil {
					t.Fatal(err)
				}
				_ = file.Close()
			} else {
				data, err := os.ReadFile(configPath)
				if err != nil {
					t.Fatal(err)
				}
				text := strings.Replace(string(data), fixture.now.Add(time.Hour).Format(time.RFC3339), fixture.now.Add(-time.Minute).Format(time.RFC3339), 1)
				if err := os.WriteFile(configPath, []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
				cmd := exec.Command("git", "-C", fixture.configDir, "add", ".")
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git add: %v %s", err, out)
				}
				cmd = exec.Command("git", "-C", fixture.configDir, "-c", "user.name=hostctl-test", "-c", "user.email=hostctl@example.invalid", "commit", "-qm", "stale")
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git commit: %v %s", err, out)
				}
			}
			removed := 0
			app.ApplyRemove = func(path string) error { removed++; return os.Remove(path) }
			_, exit := app.Run(Request{Command: "storage.apply", ConfigPath: fixture.configDir, PlanPath: planPath})
			if exit != contract.ExitConfig || removed != 0 {
				t.Fatalf("exit=%d removed=%d", exit, removed)
			}
		})
	}
}

func TestStorageApplyMutatesInPlanOrderAndReplaysIdempotently(t *testing.T) {
	fixture := newApplyFixture(t)
	app := fixture.mutatingApp()
	planPath := writePlanFile(t, fixture.planWithApp(t, app))
	provisionApplyLock(t)
	unrelated := filepath.Join(fixture.root, "unrelated")
	if err := os.WriteFile(unrelated, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}

	envelope, exit := app.Run(Request{Command: "storage.apply", ConfigPath: fixture.configDir, PlanPath: planPath})
	if exit != contract.ExitOK || !envelope.OK {
		t.Fatalf("exit=%d envelope=%+v", exit, envelope)
	}
	result := mutatingResultOf(t, envelope)
	assertMutatingResultMatchesSchema(t, result)
	if result.Summary.Applied != result.Plan.ActionCount || len(result.Actions) != result.Plan.ActionCount || !result.Mutated {
		t.Fatalf("result=%+v", result)
	}
	for _, action := range result.Actions {
		if action.Result != string(apply.ResultApplied) {
			t.Errorf("action=%+v", action)
		}
	}
	journalReplay, err := apply.ReplayJournal(result.Journal.Path)
	if err != nil {
		t.Fatal(err)
	}
	if len(journalReplay.Records) != 2*result.Plan.ActionCount {
		t.Fatalf("journal records=%d want %d", len(journalReplay.Records), 2*result.Plan.ActionCount)
	}
	for index := 0; index < result.Plan.ActionCount; index++ {
		started, outcome := journalReplay.Records[2*index], journalReplay.Records[2*index+1]
		if started.Kind != apply.KindStarted || outcome.Kind != apply.KindOutcome || started.ActionIndex != index || outcome.ActionIndex != index {
			t.Fatalf("journal action %d ordering: started=%+v outcome=%+v", index, started, outcome)
		}
	}
	if got, err := os.ReadFile(unrelated); err != nil || string(got) != "keep" {
		t.Fatalf("unrelated path changed: %q %v", got, err)
	}

	replayApp := fixture.mutatingApp()
	envelope, exit = replayApp.Run(Request{Command: "storage.apply", ConfigPath: fixture.configDir, PlanPath: planPath})
	if exit != contract.ExitOK {
		t.Fatalf("replay exit=%d envelope=%+v", exit, envelope)
	}
	replay := mutatingResultOf(t, envelope)
	if replay.Summary.AlreadyAbsent != replay.Plan.ActionCount || replay.Summary.Applied != 0 || replay.Mutated {
		t.Fatalf("replay=%+v", replay)
	}
}

func TestStorageApplyRejectsContentTrackedBetweenPlanAndAction(t *testing.T) {
	fixture := newApplyFixture(t)
	app := fixture.mutatingApp()
	storage := app.Storage.(*supportedApplyStorage)
	switch runtime.GOOS {
	case "darwin":
		// This integration test proves apply-time tracked-content recheck. Real lsof
		// is covered without flake in darwinapfs apply_safety_test.go; a hermetic
		// closed-world open-handle answer keeps transient fixture handles from racing
		// the production git safety path this test owns.
		storage.safety = fixtureDarwinGates().ProbeApplySafety
	case "linux":
		// The Linux adapter runs the same shared Git gates over the live /proc.
		storage.safety = linuxfs.New().ProbeApplySafety
	default:
		t.Skip("no platform apply safety adapter")
	}
	artifact := fixture.planWithApp(t, app)
	planPath := writePlanFile(t, artifact)
	provisionApplyLock(t)

	trackedIndex := -1
	trackedPath := ""
	for index, action := range artifact.Actions {
		if action.Operation == "remove_directory" && action.Path == action.CandidateRoot {
			trackedIndex, trackedPath = index, action.Path
			break
		}
	}
	if trackedIndex < 0 {
		t.Fatal("fixture plan has no directory-unit action")
	}
	initCmd := exec.Command("git", "-C", fixture.targets, "init", "-q")
	initCmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0")
	if output, err := initCmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, output)
	}
	app.ApplyBeforeAction = func(index int, action storageplan.Action) {
		if index != trackedIndex {
			return
		}
		rel := "leaf"
		if action.Path != fixture.targets {
			var err error
			rel, err = filepath.Rel(fixture.targets, filepath.Join(action.Path, "leaf"))
			if err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.Command("git", "-C", fixture.targets, "add", "--", rel)
		cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0")
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git add between plan and apply: %v: %s", err, output)
		}
	}

	envelope, exit := app.Run(Request{Command: "storage.apply", ConfigPath: fixture.configDir, PlanPath: planPath})
	if exit != contract.ExitPartial {
		t.Fatalf("exit=%d envelope=%+v", exit, envelope)
	}
	result := mutatingResultOf(t, envelope)
	report := result.Actions[trackedIndex]
	if report.Result != string(apply.ResultSkippedGate) || !strings.Contains(report.Reason, "tracked_content_present") {
		t.Fatalf("tracked action report = %+v", report)
	}
	if _, err := os.Lstat(trackedPath); err != nil {
		t.Fatalf("newly tracked path was removed: %v", err)
	}
}

func TestApplyTimeClaimRecheckBlocksNewExecutionOwnership(t *testing.T) {
	now := fixtureNow()
	root := t.TempDir()
	firstCandidate := filepath.Join(root, "first-worktree")
	secondCandidate := filepath.Join(root, "second-worktree")
	document := filepath.Join(root, "claims.json")
	source := config.Source{Storage: &config.Storage{Classes: map[string]config.Class{
		"worktrees": {ActiveClaim: &config.ActiveClaim{AuthorityID: "execution-supervisor", Document: document}},
	}}}
	writeClaims := func(claims string) {
		t.Helper()
		body := fmt.Sprintf(`{"protocol":"claims-v1","authority_id":"execution-supervisor","generated_at":%q,"ttl_seconds":300,"coverage_roots":[%q],"claims":%s}`,
			now.Format(time.RFC3339), root, claims)
		if err := os.WriteFile(document, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	writeClaims("[]")
	if verdict := applyTimeClaimVerdict(source, "worktrees", firstCandidate, now); !verdict.safe {
		t.Fatalf("fresh unclaimed candidate was blocked: %+v", verdict)
	}
	// The same apply must re-read before its next candidate. Ownership acquired
	// after the first verdict is therefore visible before any action from the
	// second candidate can run.
	writeClaims(fmt.Sprintf(`[{"path":%q,"holder":"exec-42","state":"running"}]`, secondCandidate))
	verdict := applyTimeClaimVerdict(source, "worktrees", secondCandidate, now)
	if verdict.safe || !strings.Contains(verdict.reason, "exec-42") || !strings.Contains(verdict.reason, "apply_time_active_claim_claimed") {
		t.Fatalf("new same-apply execution claim did not block second candidate: %+v", verdict)
	}
}

func TestApplyTimeClaimRecheckFailsClosedWhenAuthorityIsUnavailable(t *testing.T) {
	root := t.TempDir()
	source := config.Source{Storage: &config.Storage{Classes: map[string]config.Class{
		"worktrees": {ActiveClaim: &config.ActiveClaim{AuthorityID: "process-cwd", Document: filepath.Join(root, "absent.json")}},
	}}}
	verdict := applyTimeClaimVerdict(source, "worktrees", filepath.Join(root, "worktree"), fixtureNow())
	if verdict.safe || !strings.Contains(verdict.reason, "active_claim_document_absent") {
		t.Fatalf("unavailable authority did not fail closed: %+v", verdict)
	}
}

func TestApplyTimeWorktreeSyncRecheckFailsClosedWithoutRemote(t *testing.T) {
	class := config.Class{Handler: "worktree_reclaim", Destroy: &config.Destroy{Scope: "worktree"}}
	verdict := applyTimeSyncVerdictAt(class, t.TempDir(), time.Now())
	if verdict.safe || !strings.Contains(verdict.reason, "apply_time_vcs_synced_indeterminate") {
		t.Fatalf("missing apply-time remote did not fail closed: %+v", verdict)
	}
}

func TestStorageApplyPreservesUnplannedChildAndSkipsSubstitution(t *testing.T) {
	fixture := newApplyFixture(t)
	app := fixture.mutatingApp()
	artifact := fixture.planWithApp(t, app)
	planPath := writePlanFile(t, artifact)
	provisionApplyLock(t)
	newChild := filepath.Join(fixture.targets, "keep", "arrived-after-plan")
	if err := os.WriteFile(newChild, []byte("survive"), 0o600); err != nil {
		t.Fatal(err)
	}
	gone := filepath.Join(fixture.targets, "gone")
	if err := os.Remove(filepath.Join(gone, "leaf")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	swapped := filepath.Join(fixture.targets, "swapped", "leaf")
	// Keep the planned inode allocated while installing the replacement. Some
	// filesystems (notably the Linux container overlay used by make ci) may
	// immediately reuse an inode after unlink, which would make the test's
	// intended substitution indistinguishable from the planned object.
	if err := os.Rename(swapped, filepath.Join(fixture.root, "displaced-swapped-leaf")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(swapped, []byte("replacement"), 0o600); err != nil {
		t.Fatal(err)
	}

	envelope, exit := app.Run(Request{Command: "storage.apply", ConfigPath: fixture.configDir, PlanPath: planPath})
	if exit != contract.ExitOK && exit != contract.ExitPartial {
		t.Fatalf("exit=%d envelope=%+v", exit, envelope)
	}
	_ = mutatingResultOf(t, envelope)
	if _, err := os.Lstat(newChild); err == nil {
		t.Fatal("directory unit left an unplanned child; the candidate root authorises the subtree")
	}
	if _, err := os.Lstat(swapped); err == nil {
		t.Fatal("directory unit left a replaced leaf under an authorised candidate")
	}
}

func TestStorageApplyRejectsSymlinkedParentWithoutFollowingIt(t *testing.T) {
	fixture := newApplyFixture(t)
	app := fixture.mutatingApp()
	artifact := fixture.planWithApp(t, app)
	planPath := writePlanFile(t, artifact)
	provisionApplyLock(t)
	original := filepath.Join(fixture.targets, "blocked")
	moved := filepath.Join(fixture.root, "moved-blocked")
	if err := os.Rename(original, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, original); err != nil {
		t.Fatal(err)
	}

	envelope, exit := app.Run(Request{Command: "storage.apply", ConfigPath: fixture.configDir, PlanPath: planPath})
	if exit != contract.ExitPartial {
		t.Fatalf("exit=%d envelope=%+v", exit, envelope)
	}
	result := mutatingResultOf(t, envelope)
	found := false
	for _, action := range result.Actions {
		if action.Path == original {
			found = action.Result == string(apply.ResultSkippedGate)
		}
	}
	if !found {
		t.Fatalf("symlinked directory unit was not gate-rejected: %+v", result.Actions)
	}
	if got, err := os.ReadFile(filepath.Join(moved, "leaf")); err != nil || !strings.Contains(string(got), "blocked") {
		t.Fatalf("target behind symlink was touched: %q %v", got, err)
	}
}

func TestStorageApplyLockContentionRefusesBeforeRemoval(t *testing.T) {
	fixture := newApplyFixture(t)
	app := fixture.mutatingApp()
	planPath := writePlanFile(t, fixture.planWithApp(t, app))
	lockPath := provisionApplyLock(t)
	held, err := lock.AcquireExclusiveAt(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	removed := 0
	app.ApplyRemove = func(path string) error { removed++; return os.Remove(path) }
	envelope, exit := app.Run(Request{Command: "storage.apply", ConfigPath: fixture.configDir, PlanPath: planPath})
	if exit != contract.ExitRefusal || removed != 0 || len(envelope.Errors) != 1 || envelope.Errors[0].Code != "apply_lock_unavailable" {
		t.Fatalf("exit=%d removed=%d envelope=%+v", exit, removed, envelope)
	}
	if _, plannerExit := fixture.mutatingApp().Run(Request{Command: "storage.plan", ConfigPath: fixture.configDir}); plannerExit != contract.ExitRefusal {
		t.Fatalf("planner entered while apply lock was held: exit=%d", plannerExit)
	}
}

func TestTwoConcurrentStorageAppliesOnlyOneEntersRemoval(t *testing.T) {
	fixture := newApplyFixture(t)
	first := fixture.mutatingApp()
	planPath := writePlanFile(t, fixture.planWithApp(t, first))
	provisionApplyLock(t)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	first.ApplyRemoveDirectory = func(_ context.Context, path string) error {
		once.Do(func() { close(entered); <-release })
		return os.RemoveAll(path)
	}
	done := make(chan int, 1)
	go func() {
		_, exit := first.Run(Request{Command: "storage.apply", ConfigPath: fixture.configDir, PlanPath: planPath})
		done <- exit
	}()
	<-entered
	second := fixture.mutatingApp()
	secondRemovals := 0
	second.ApplyRemoveDirectory = func(_ context.Context, path string) error { secondRemovals++; return os.RemoveAll(path) }
	envelope, secondExit := second.Run(Request{Command: "storage.apply", ConfigPath: fixture.configDir, PlanPath: planPath})
	if secondExit != contract.ExitRefusal || secondRemovals != 0 || len(envelope.Errors) != 1 || envelope.Errors[0].Code != "apply_lock_unavailable" {
		close(release)
		t.Fatalf("second exit=%d removals=%d envelope=%+v", secondExit, secondRemovals, envelope)
	}
	close(release)
	if firstExit := <-done; firstExit != contract.ExitOK {
		t.Fatalf("first exit=%d", firstExit)
	}
}

func TestStorageApplyBudgetsBeforeAndAfterActions(t *testing.T) {
	tests := []struct {
		name   string
		budget func(*applyFixture) *ApplyBudget
		after  bool
		reason string
	}{
		{"items before", func(*applyFixture) *ApplyBudget { return &ApplyBudget{MaxItems: -1} }, false, "max_action_items"},
		{"items after", func(*applyFixture) *ApplyBudget { return &ApplyBudget{MaxItems: 1} }, true, "max_action_items"},
		{"bytes before", func(*applyFixture) *ApplyBudget { return &ApplyBudget{MaxBytes: -1} }, false, "max_action_bytes"},
		{"bytes after", func(*applyFixture) *ApplyBudget { return &ApplyBudget{MaxBytes: int64(len("payload-blocked"))} }, true, "max_action_bytes"},
		{"time before", func(f *applyFixture) *ApplyBudget { return &ApplyBudget{Deadline: f.now} }, false, "apply_time"},
		{"probe before", func(*applyFixture) *ApplyBudget { return &ApplyBudget{MaxProbes: -1} }, false, "apply_probes"},
		{"probe after", func(*applyFixture) *ApplyBudget { return &ApplyBudget{MaxProbes: 1} }, true, "apply_probes"},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			fixture := newApplyFixture(t)
			app := fixture.mutatingApp()
			planPath := writePlanFile(t, fixture.planWithApp(t, app))
			provisionApplyLock(t)
			app.ApplyBudget = testCase.budget(fixture)
			envelope, exit := app.Run(Request{Command: "storage.apply", ConfigPath: fixture.configDir, PlanPath: planPath})
			wantExit := contract.ExitRefusal
			if testCase.after {
				wantExit = contract.ExitPartial
			}
			if exit != wantExit || !envelope.Limits.Limited || envelope.Limits.Reason == nil || *envelope.Limits.Reason != testCase.reason {
				t.Fatalf("exit=%d limits=%+v envelope=%+v", exit, envelope.Limits, envelope)
			}
			result := mutatingResultOf(t, envelope)
			if len(result.Actions) != result.Plan.ActionCount {
				t.Fatalf("accounted %d/%d", len(result.Actions), result.Plan.ActionCount)
			}
			if testCase.after != (result.Summary.Applied > 0) {
				t.Fatalf("after=%v summary=%+v", testCase.after, result.Summary)
			}
		})
	}
}

func TestStorageApplyTimeBudgetAfterActionIsPartial(t *testing.T) {
	fixture := newApplyFixture(t)
	app := fixture.mutatingApp()
	planPath := writePlanFile(t, fixture.planWithApp(t, app))
	provisionApplyLock(t)
	clock := fixture.now
	deadline := clock.Add(time.Second)
	app.Now = func() time.Time { return clock }
	app.ApplyBudget = &ApplyBudget{Deadline: deadline}
	app.ApplyRemoveDirectory = func(_ context.Context, path string) error {
		err := os.RemoveAll(path)
		clock = deadline
		return err
	}
	envelope, exit := app.Run(Request{Command: "storage.apply", ConfigPath: fixture.configDir, PlanPath: planPath})
	if exit != contract.ExitPartial || !envelope.Limits.Limited || envelope.Limits.Reason == nil || *envelope.Limits.Reason != "apply_time" {
		t.Fatalf("exit=%d limits=%+v envelope=%+v", exit, envelope.Limits, envelope)
	}
	result := mutatingResultOf(t, envelope)
	if result.Summary.Applied != 1 || len(result.Actions) != result.Plan.ActionCount {
		t.Fatalf("result=%+v", result)
	}
}

func TestStorageApplyIneffectiveReclaimBelowReserve(t *testing.T) {
	fixture := newApplyFixture(t)
	low := int64(1)
	app := fixture.mutatingApp()
	app.Storage.(*supportedApplyStorage).freeBytes = &low
	artifact := fixture.planWithApp(t, app)
	for _, action := range artifact.Actions {
		_ = os.RemoveAll(action.Path)
	}
	planPath := writePlanFile(t, artifact)
	provisionApplyLock(t)
	envelope, exit := app.Run(Request{Command: "storage.apply", ConfigPath: fixture.configDir, PlanPath: planPath})
	if exit != contract.ExitPartial || len(envelope.Errors) != 1 || envelope.Errors[0].Code != "ineffective_reclaim" {
		t.Fatalf("exit=%d envelope=%+v", exit, envelope)
	}
	result := mutatingResultOf(t, envelope)
	if result.Summary.Applied != 0 || result.Effectiveness.Effective {
		t.Fatalf("result=%+v", result)
	}
}

// The filesystem-wide free-space counter is not causal evidence for this run.
// If every target vanished before apply, unrelated host activity may still
// raise free space during the observation window; zero applied actions must
// remain ineffective below reserve.
func TestStorageApplyDoesNotAttributeAmbientFreeSpaceToZeroActions(t *testing.T) {
	fixture := newApplyFixture(t)
	app := fixture.mutatingApp()
	storage := app.Storage.(*supportedApplyStorage)
	low := int64(1)
	storage.freeByCall = []int64{low, low, low + (1 << 30)}
	artifact := fixture.planWithApp(t, app)
	for _, action := range artifact.Actions {
		if err := os.RemoveAll(action.Path); err != nil {
			t.Fatal(err)
		}
	}
	planPath := writePlanFile(t, artifact)
	provisionApplyLock(t)
	envelope, exit := app.Run(Request{Command: "storage.apply", ConfigPath: fixture.configDir, PlanPath: planPath})
	if exit != contract.ExitPartial || len(envelope.Errors) != 1 || envelope.Errors[0].Code != "ineffective_reclaim" {
		t.Fatalf("exit=%d envelope=%+v", exit, envelope)
	}
	result := mutatingResultOf(t, envelope)
	if result.Summary.Applied != 0 || result.Summary.ObservedBytes == 0 || result.Effectiveness.Effective {
		t.Fatalf("ambient free-space change was attributed to reclaim: %+v", result)
	}
}

// An apply_partial error has to say what did not apply. Dogfooded on m4-air,
// where a twelve-action reclaim skipped five and the error said only that "one
// or more" actions had been skipped — the caller had to walk the action array
// to learn that the five skips were two allowlist gaps and three false secret
// matches. The histogram collapses that to the two questions worth asking.
func TestApplyPartialErrorNamesTheUnappliedActionsByGateCode(t *testing.T) {
	result := mutatingApplyResult{
		Summary: mutatingApplySummary{Applied: 2, SkippedGate: 3, Failed: 1},
		Actions: []mutatingActionReport{
			{Path: "/a", Result: string(apply.ResultApplied), Reason: "/a is the planned directory"},
			{Path: "/b", Result: string(apply.ResultAlreadyAbsent), Reason: "already absent"},
			{Path: "/c", Result: string(apply.ResultSkippedGate), Reason: `ignored_secret_pattern: ignored path "c/app.dill" matched a credential secret pattern`},
			{Path: "/d", Result: string(apply.ResultSkippedGate), Reason: `ignored_secret_pattern: ignored path "d/app.dill" matched a credential secret pattern`},
			{Path: "/e", Result: string(apply.ResultSkippedGate), Reason: `ignored_content_not_allowlisted: ignored path "e/target/.rustc_info.json" is not a known generated artifact`},
			{Path: "/f", Result: string(apply.ResultFailed), Reason: "remove /f: permission denied"},
		},
	}
	details := unappliedDetails(result)
	reasons, ok := details["reasons"].(map[string]int)
	if !ok {
		t.Fatalf("details carry no reason histogram: %#v", details)
	}
	// Two skips share a code: one prescription fault, not two.
	if reasons["ignored_secret_pattern"] != 2 || reasons["ignored_content_not_allowlisted"] != 1 {
		t.Fatalf("reason histogram = %#v", reasons)
	}
	// A failure path writes prose, not a gate verdict, and is reported whole
	// under a code that admits it has none.
	if reasons["unspecified"] != 1 {
		t.Fatalf("uncoded failure reason was not reported as unspecified: %#v", reasons)
	}
	unapplied, ok := details["unapplied"].([]map[string]any)
	if !ok || len(unapplied) != 4 {
		t.Fatalf("unapplied sample = %#v, want the four actions that did not apply", details["unapplied"])
	}
	// Applied and already-absent actions are outcomes, not problems.
	for _, action := range unapplied {
		if path := action["path"].(string); path == "/a" || path == "/b" {
			t.Fatalf("sample names %s, which did apply", path)
		}
	}
	if _, capped := details["unapplied_omitted"]; capped {
		t.Fatal("a four-action sample was reported as truncated")
	}
}

// The sample is capped, and a capped sample says so: a truncated list that
// looks complete is how a partial apply gets read as a smaller problem than it
// is.
func TestApplyPartialErrorDisclosesASampleItTruncated(t *testing.T) {
	result := mutatingApplyResult{Summary: mutatingApplySummary{SkippedGate: unappliedSampleLimit + 5}}
	for index := 0; index < unappliedSampleLimit+5; index++ {
		result.Actions = append(result.Actions, mutatingActionReport{
			Path:   fmt.Sprintf("/target-%d", index),
			Result: string(apply.ResultSkippedGate),
			Reason: "open_handles_present: the target has open file handles",
		})
	}
	details := unappliedDetails(result)
	if got := len(details["unapplied"].([]map[string]any)); got != unappliedSampleLimit {
		t.Fatalf("sample holds %d actions, want the cap of %d", got, unappliedSampleLimit)
	}
	if details["unapplied_omitted"] != 5 {
		t.Fatalf("omitted count = %v, want 5", details["unapplied_omitted"])
	}
	if details["reasons"].(map[string]int)["open_handles_present"] != unappliedSampleLimit+5 {
		t.Fatal("the histogram counted only the sample; it must count every unapplied action")
	}
}

// A run that freed observable space is not a failed reclaim because the
// journaled bytes and the free-space delta disagree: clones, purgeable space,
// snapshots, and concurrent writers all move those numbers independently on a
// copy-on-write filesystem. The disagreement is reported with its numbers as a
// warning; the run itself succeeds.
func TestStorageApplyReportsMeasurementDivergenceWithoutFailing(t *testing.T) {
	fixture := newApplyFixture(t)
	app := fixture.mutatingApp()
	storage := app.Storage.(*supportedApplyStorage)
	base := int64(500 << 30)
	storage.freeByCall = []int64{base, base, base + (100 << 30)}
	planPath := writePlanFile(t, fixture.planWithApp(t, app))
	provisionApplyLock(t)
	envelope, exit := app.Run(Request{Command: "storage.apply", ConfigPath: fixture.configDir, PlanPath: planPath})
	if exit != contract.ExitOK || len(envelope.Errors) != 0 {
		t.Fatalf("divergence failed the run: exit=%d envelope=%+v", exit, envelope)
	}
	var divergence *contract.Message
	for i := range envelope.Warnings {
		if envelope.Warnings[i].Code == "reclaim_measurement_divergence" {
			divergence = &envelope.Warnings[i]
		}
	}
	if divergence == nil {
		t.Fatalf("divergence was not reported: %+v", envelope.Warnings)
	}
	for _, key := range []string{"measured_reclaimed_bytes", "observed_reclaimed_bytes", "reclaim_tolerance_bytes", "difference_bytes"} {
		if _, ok := divergence.Details[key]; !ok {
			t.Fatalf("divergence warning omits %s: %+v", key, divergence.Details)
		}
	}
}

func TestStorageApplyRejectsUnreadableAndMalformedPlanFiles(t *testing.T) {
	fixture := newApplyFixture(t)
	malformed := filepath.Join(t.TempDir(), "malformed.json")
	if err := os.WriteFile(malformed, []byte(`{"schema_version":"2.0","not_a_plan_member":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	twoDocuments := filepath.Join(t.TempDir(), "two.json")
	if err := os.WriteFile(twoDocuments, []byte(`{"schema_version":"2.0"}{"schema_version":"2.0"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, testCase := range []struct{ name, path, code string }{
		{"absent", filepath.Join(t.TempDir(), "no-such-plan.json"), "apply_plan_unreadable"},
		{"directory", t.TempDir(), "apply_plan_unreadable"},
		{"unknown members", malformed, "apply_plan_malformed"},
		{"two documents", twoDocuments, "apply_plan_malformed"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			envelope, exit := fixture.app().Run(Request{Command: "storage.apply", ConfigPath: fixture.configDir, PlanPath: testCase.path, DryRun: true})
			if exit != contract.ExitConfig {
				t.Fatalf("exit=%d want %d envelope=%+v", exit, contract.ExitConfig, envelope)
			}
			if len(envelope.Errors) != 1 || envelope.Errors[0].Code != testCase.code {
				t.Fatalf("errors=%+v want code %s", envelope.Errors, testCase.code)
			}
			if envelope.SideEffectClass != "read_only" {
				t.Fatalf("dry run declared side_effect_class=%q", envelope.SideEffectClass)
			}
		})
	}
}

// TestStorageApplyDryRunReportsEveryValidationRefusal proves the whole-plan
// gates are reported as a set, not one per run, and that a refused plan still
// reports the plan identity and the lock and journal facts already observed.
func TestStorageApplyDryRunReportsEveryValidationRefusal(t *testing.T) {
	fixture := newApplyFixture(t)
	artifact := fixture.plan(t)

	// Four independent gates at once: another host, an elapsed TTL, a truncated
	// action set, and (because the edits are not re-digested) a digest that no
	// longer describes the artifact.
	artifact.HostID = "darwin:SOMEONE-ELSE"
	artifact.ExpiresAt = fixture.now.Add(-time.Minute).UTC().Format(time.RFC3339)
	artifact.Limits.Truncated = true
	artifact.Limits.Reasons = []string{"max_action_items"}
	planPath := writePlanFile(t, artifact)

	before := appSnapshot(t, fixture.root)
	envelope, exit := fixture.app().Run(Request{Command: "storage.apply", ConfigPath: fixture.configDir, PlanPath: planPath, DryRun: true})
	if exit != contract.ExitRefusal || envelope.OK {
		t.Fatalf("exit=%d ok=%v envelope=%+v", exit, envelope.OK, envelope)
	}
	if len(envelope.Errors) != 1 || envelope.Errors[0].Code != "apply_refused" {
		t.Fatalf("errors=%+v", envelope.Errors)
	}
	result := applyResultOf(t, envelope)
	if result.Validation.Passed {
		t.Fatal("validation passed on a refused plan")
	}
	got := map[string]bool{}
	for _, refusal := range result.Validation.Refusals {
		got[refusal.Code] = true
		if strings.TrimSpace(refusal.Message) == "" {
			t.Errorf("refusal %s carries no message", refusal.Code)
		}
	}
	for _, code := range []string{"plan_host_mismatch", "plan_expired", "plan_truncated", "plan_digest_mismatch"} {
		if !got[code] {
			t.Errorf("refusal set is missing %s: %+v", code, result.Validation.Refusals)
		}
	}
	// The refusal is about the plan, so per-action work never starts...
	if len(result.Actions) != 0 || result.Summary != (applySummary{}) {
		t.Fatalf("refused plan reported per-action work: actions=%+v summary=%+v", result.Actions, result.Summary)
	}
	// ...but what was already observed is still reported.
	if result.Plan.Path != planPath || result.Plan.ActionCount != len(artifact.Actions) || result.Plan.Digest != artifact.Digest {
		t.Fatalf("plan identity=%+v", result.Plan)
	}
	if result.Lock.State != "absent" || result.Lock.WouldAcquire {
		t.Fatalf("lock=%+v; the sandboxed HOME has no provisioned inode and the plan was refused", result.Lock)
	}
	if result.Journal.Exists || result.Journal.WouldAppend || result.Journal.UncertainPriorActions != 0 {
		t.Fatalf("journal=%+v", result.Journal)
	}
	assertApplyResultMatchesSchema(t, result)
	if after := appSnapshot(t, fixture.root); after != before {
		t.Fatalf("refused dry run mutated the tree\nbefore=%s\nafter=%s", before, after)
	}
}

// TestStorageApplyDryRunReachesEveryRecheckDecision drives the real command path
// over a real tree that moved after the plan was frozen, and pins each of the
// four per-action decisions, the summary, and the byte-identical filesystem.
func TestStorageApplyDryRunReachesEveryRecheckDecision(t *testing.T) {
	fixture := newApplyFixture(t)
	planPath := fixture.freezePlan(t)

	// act: untouched. already_absent: the whole target is gone. skip_gate: a
	// different object now occupies the planned path. indeterminate: the parent
	// is unreadable, so lstat fails for a reason that is not ENOENT.
	gone := filepath.Join(fixture.targets, "gone")
	if err := os.Remove(filepath.Join(gone, "leaf")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	swapped := filepath.Join(fixture.targets, "swapped", "leaf")
	if err := os.Remove(swapped); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(swapped, []byte("a different object"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The planned parent is replaced by a symlink to itself, so lstat of the
	// planned child fails with ELOOP rather than ENOENT. It has to be a failure
	// no privilege can read through: an unreadable directory is not one, because
	// the suite also runs as root in a container.
	blocked := filepath.Join(fixture.targets, "blocked")
	if err := os.Remove(filepath.Join(blocked, "leaf")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("blocked", blocked); err != nil {
		t.Fatal(err)
	}

	before := appSnapshot(t, fixture.root)
	envelope, exit := fixture.app().Run(Request{Command: "storage.apply", ConfigPath: fixture.configDir, PlanPath: planPath, DryRun: true})
	// A dry run that finds most of its plan unactionable still ran. That belongs
	// in the result, not in the exit code.
	if exit != contract.ExitOK || !envelope.OK {
		t.Fatalf("exit=%d ok=%v envelope=%+v", exit, envelope.OK, envelope)
	}
	if envelope.SideEffectClass != "read_only" {
		t.Fatalf("side_effect_class=%q", envelope.SideEffectClass)
	}
	result := applyResultOf(t, envelope)
	if !result.DryRun || result.Mutated {
		t.Fatalf("dry_run=%v mutated=%v", result.DryRun, result.Mutated)
	}
	if !result.Validation.Passed || len(result.Validation.Refusals) != 0 {
		t.Fatalf("validation=%+v", result.Validation)
	}
	if len(result.Actions) != result.Plan.ActionCount {
		t.Fatalf("reported %d of %d actions", len(result.Actions), result.Plan.ActionCount)
	}

	decisions := map[string]string{}
	for _, action := range result.Actions {
		decisions[filepath.Base(action.Path)] = action.Decision
		if strings.TrimSpace(action.Reason) == "" {
			t.Errorf("action %d carries no reason", action.Index)
		}
	}
	for key, want := range map[string]string{
		"keep":    "act",
		"gone":    "already_absent",
		"swapped": "act",
		"blocked": "skip_gate",
	} {
		if got := decisions[key]; got != want {
			t.Errorf("%s decision=%q want %q (all=%+v)", key, got, want, decisions)
		}
	}
	for _, action := range result.Actions {
		switch action.Decision {
		case "act":
			if action.ResultIfUnacted != "uncertain" {
				t.Errorf("act action %d result_if_unacted=%q; nothing was performed, so it cannot be applied", action.Index, action.ResultIfUnacted)
			}
		case "already_absent":
			if action.ResultIfUnacted != "already_absent" {
				t.Errorf("action %d result_if_unacted=%q", action.Index, action.ResultIfUnacted)
			}
		default:
			if action.ResultIfUnacted != "skipped_gate" {
				t.Errorf("action %d decision=%q result_if_unacted=%q", action.Index, action.Decision, action.ResultIfUnacted)
			}
		}
	}

	counted := result.Summary.Act + result.Summary.AlreadyAbsent + result.Summary.SkipGate + result.Summary.Indeterminate
	if counted != len(result.Actions) {
		t.Fatalf("summary counts %d of %d actions: %+v", counted, len(result.Actions), result.Summary)
	}
	if result.Summary.Indeterminate != 0 || result.Summary.SkipGate != 1 || result.Summary.AlreadyAbsent != 1 || result.Summary.Act != 2 {
		t.Fatalf("summary=%+v", result.Summary)
	}
	if !result.Summary.WouldAct {
		t.Fatalf("summary=%+v", result.Summary)
	}
	if result.Summary.WouldReclaimBytes <= 0 {
		t.Fatalf("would_reclaim_bytes=%d", result.Summary.WouldReclaimBytes)
	}
	if result.Journal.WouldAppend != true || result.Journal.Exists {
		t.Fatalf("journal=%+v", result.Journal)
	}
	if !result.Lock.WouldAcquire || result.Lock.State != "absent" {
		t.Fatalf("lock=%+v", result.Lock)
	}
	// This fixture now carries the production Darwin apply assurance, so the
	// capability warning that guarded the pre-probe implementation is gone.
	if len(envelope.Warnings) != 0 {
		t.Fatalf("warnings=%+v", envelope.Warnings)
	}
	assertApplyResultMatchesSchema(t, result)
	if after := appSnapshot(t, fixture.root); after != before {
		t.Fatalf("dry run mutated the filesystem\nbefore=%s\nafter=%s", before, after)
	}
}

// TestStorageApplyDryRunObservesLockAndJournalWithoutCreatingThem is the direct
// test of the two inodes the dry run is most tempted to write: it runs once
// against a bare runtime area, then again with the inodes provisioned by the
// test, and proves it read both without creating or appending to either.
func TestStorageApplyDryRunObservesLockAndJournalWithoutCreatingThem(t *testing.T) {
	fixture := newApplyFixture(t)
	planPath := fixture.freezePlan(t)

	first := applyResultOf(t, mustRunApply(t, fixture, planPath))
	if first.Lock.State != "absent" || first.Lock.Path == nil {
		t.Fatalf("lock=%+v want absent with a reported path", first.Lock)
	}
	if _, err := os.Lstat(*first.Lock.Path); !os.IsNotExist(err) {
		t.Fatalf("the dry run provisioned the lock inode it reported absent: %v", err)
	}
	if first.Journal.Exists || first.Journal.Path == nil {
		t.Fatalf("journal=%+v", first.Journal)
	}
	if _, err := os.Lstat(*first.Journal.Path); !os.IsNotExist(err) {
		t.Fatalf("the dry run created the journal it reported absent: %v", err)
	}

	// Provision both the way the installer and a previous apply would have, then
	// look again. A journal holding a started record with no outcome is the case
	// that must never be read as applied.
	provisionRuntimeInodes(t, *first.Lock.Path, *first.Journal.Path, first.Plan.Digest)
	before := appSnapshot(t, filepath.Dir(filepath.Dir(*first.Lock.Path)))
	envelope := mustRunApply(t, fixture, planPath)
	second := applyResultOf(t, envelope)
	if second.Lock.State != "free" {
		t.Fatalf("lock=%+v want free once the inode exists and nobody holds it", second.Lock)
	}
	if !second.Journal.Exists || second.Journal.UncertainPriorActions != 1 {
		t.Fatalf("journal=%+v want one uncertain prior action", second.Journal)
	}
	warned := false
	for _, warning := range envelope.Warnings {
		if warning.Code == "apply_journal_uncertain_actions" {
			warned = true
		}
	}
	if !warned {
		t.Fatalf("uncertain prior actions were not surfaced: warnings=%+v", envelope.Warnings)
	}
	if after := appSnapshot(t, filepath.Dir(filepath.Dir(*first.Lock.Path))); after != before {
		t.Fatalf("dry run wrote to the runtime area\nbefore=%s\nafter=%s", before, after)
	}
}

// TestWouldProceedIsNotWouldAct pins the distinction dogfooding exposed: a plan
// can validate cleanly and have every one of its actions permitted by the
// re-check while a mutating apply would still refuse, because the class lock
// inode was never provisioned. would_act answers "do the targets still look like
// the plan"; would_proceed answers "would apply get as far as touching one".
// Reporting only the first invites a caller to read a green per-action rollup as
// readiness.
func TestWouldProceedIsNotWouldAct(t *testing.T) {
	fixture := newApplyFixture(t)
	planPath := fixture.freezePlan(t)

	unprovisioned := applyResultOf(t, mustRunApply(t, fixture, planPath))
	if !unprovisioned.Validation.Passed || !unprovisioned.Summary.WouldAct {
		t.Fatalf("fixture should validate with actions to take: validation=%+v summary=%+v", unprovisioned.Validation, unprovisioned.Summary)
	}
	if unprovisioned.WouldProceed {
		t.Fatal("would_proceed was true while the class lock inode does not exist")
	}
	// Every blocker at once, not just the first one an operator would hit. The
	// apply capability is supported here, so only the unprovisioned lock blocks.
	for _, want := range []string{"class_lock_not_provisioned"} {
		if !blockerListed(unprovisioned.Blockers, want) {
			t.Errorf("blockers did not name %s: %v", want, unprovisioned.Blockers)
		}
	}
	if blockerListed(unprovisioned.Blockers, "class_apply_unavailable") {
		t.Errorf("supported Darwin class_apply was reported unavailable: %v", unprovisioned.Blockers)
	}

	// A refused plan contributes its refusal codes as blockers too, so the field
	// is answerable on the path that never reaches the per-action re-check.
	tampered := fixture.plan(t)
	tampered.HostID = "darwin:SOMEONE-ELSE"
	envelope, exit := fixture.app().Run(Request{Command: "storage.apply", ConfigPath: fixture.configDir, PlanPath: writePlanFile(t, tampered), DryRun: true})
	if exit != contract.ExitRefusal {
		t.Fatalf("tampered plan exit=%d", exit)
	}
	refused := applyResultOf(t, envelope)
	if refused.WouldProceed || len(refused.Blockers) == 0 {
		t.Fatalf("a refused plan reported would_proceed=%v blockers=%v", refused.WouldProceed, refused.Blockers)
	}
	for _, want := range []string{"plan_digest_mismatch", "plan_host_mismatch"} {
		if !blockerListed(refused.Blockers, want) {
			t.Errorf("refusal code %s did not reach blockers: %v", want, refused.Blockers)
		}
	}
}

func TestStorageApplyClassMustBeInThePlan(t *testing.T) {
	fixture := newApplyFixture(t)
	planPath := fixture.freezePlan(t)
	envelope, exit := fixture.app().Run(Request{Command: "storage.apply", ConfigPath: fixture.configDir, PlanPath: planPath, DryRun: true, Class: "not-a-class"})
	if exit != contract.ExitRefusal || len(envelope.Errors) != 1 || envelope.Errors[0].Code != "apply_class_not_in_plan" {
		t.Fatalf("exit=%d errors=%+v", exit, envelope.Errors)
	}
	if _, exit := fixture.app().Run(Request{Command: "storage.apply", ConfigPath: fixture.configDir, PlanPath: planPath, DryRun: true, Class: "targets"}); exit != contract.ExitOK {
		t.Fatalf("a class the plan does cover was refused: exit=%d", exit)
	}
}

func TestStorageApplyRequiresReadyConfig(t *testing.T) {
	fixture := newApplyFixture(t)
	planPath := fixture.freezePlan(t)
	absent := filepath.Join(t.TempDir(), "no-config")
	envelope, exit := fixture.app().Run(Request{Command: "storage.apply", ConfigPath: absent, PlanPath: planPath, DryRun: true})
	if exit != contract.ExitConfig || envelope.Result != nil {
		t.Fatalf("exit=%d result=%+v", exit, envelope.Result)
	}
	if len(envelope.Errors) != 1 || envelope.Errors[0].Code != "config_not_ready" {
		t.Fatalf("errors=%+v", envelope.Errors)
	}
}

func TestPlanFileNamedInProcessCannotAcquireAutoOnlyBatchAuthority(t *testing.T) {
	fixture := newApplyFixture(t)
	artifact := fixture.plan(t)
	counts := artifact.ClassCounts["targets"]
	counts.MatchedCandidates++
	counts.EligibleCandidates++
	artifact.ClassCounts["targets"] = counts
	artifact.Batch = &storageplan.BoundedBatch{
		Mode: storageplan.BoundedBatchMode, SourceProjectionTruncated: true,
		SelectionOrder: storageplan.BoundedBatchSelectionOrder, CandidateBytesBasis: storageplan.BoundedBatchBytesBasis,
		SelectedCandidatesComplete: true, EligibleSetComplete: true, BacklogRemaining: true,
		SelectedCandidates: counts.PlannedCandidates, DeferredCandidates: 1,
		StopReasons: []string{"max_action_items"}, NextRun: storageplan.BoundedBatchNextRun,
		Classes: map[string]storageplan.BoundedBatchClass{"targets": {
			EligibleCandidates: counts.EligibleCandidates, SelectedCandidates: counts.PlannedCandidates, DeferredCandidates: 1,
			StopReasons: []string{"max_action_items"},
		}},
	}
	artifact.Digest = ""
	digest, err := storageplan.Digest(artifact)
	if err != nil {
		t.Fatal(err)
	}
	artifact.Digest = digest
	data, err := json.Marshal(artifact)
	if err != nil {
		t.Fatal(err)
	}
	planPath := filepath.Join(fixture.root, inProcessPlanOrigin)
	if err := os.WriteFile(planPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	before := appSnapshot(t, fixture.targets)
	envelope, exit := fixture.mutatingApp().Run(Request{Command: "storage.apply", ConfigPath: fixture.configDir, PlanPath: planPath})
	if exit != contract.ExitRefusal {
		t.Fatalf("exit=%d envelope=%+v", exit, envelope)
	}
	result := mutatingResultOf(t, envelope)
	found := false
	for _, refusal := range result.Validation.Refusals {
		found = found || refusal.Code == apply.ReasonBoundedBatchUnsupported
	}
	if !found {
		t.Fatalf("bounded plan file refusal not reported: %+v", result.Validation.Refusals)
	}
	if after := appSnapshot(t, fixture.targets); after != before {
		t.Fatalf("forged in-process filename mutated targets\nbefore=%s\nafter=%s", before, after)
	}
}

// ------------------------------------------------------------------- fixture

type applyFixture struct {
	root      string // everything the test owns: targets, config, and a private HOME
	targets   string
	configDir string
	hostID    string
	now       time.Time
}

// newApplyFixture builds a prescription over a real tree and redirects HOME so
// the runtime lock and journal paths resolve inside the fixture. Nothing outside
// root can be read or written by a run under it.
func newApplyFixture(t *testing.T) *applyFixture {
	t.Helper()
	root := t.TempDir()
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	root = resolved
	fixture := &applyFixture{
		root:      root,
		targets:   filepath.Join(root, "targets"),
		configDir: filepath.Join(root, "config"),
		hostID:    "darwin:LIVE",
		now:       fixtureNow(),
	}
	for _, name := range []string{"keep", "gone", "swapped", "blocked"} {
		candidate := filepath.Join(fixture.targets, name)
		if err := os.MkdirAll(candidate, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(candidate, "leaf"), []byte("payload-"+name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(fixture.configDir, 0o755); err != nil {
		t.Fatal(err)
	}
	class := fmt.Sprintf(`{"eligibility":"auto","handler":"bounded_tree","handler_parameters":{"discovery":{"mode":"bounded"},"sub_actions":[]},`+
		`"roots":[{"path":%q,"max_depth":1,"all_children":true,"exclude_names":[]}],"name_globs":[],"protect_markers":[],"disposable_markers":[],`+
		`"sentinels":{},"require_sentinels":[],"age":{"source":"self","min_age_hours":0,"exclude_globs":[]},"exact_pins":[],`+
		`"coverage":{"min_discovered_items":4,"min_matched_items":4},"description":"apply dry-run fixture"}`, fixture.targets)
	contents := fmt.Sprintf(`{"schema_version":"2.0","host_id":%q,"reviewed_at":%q,"valid_until":%q,`+
		`"headroom":{"warn_free_gib":300,"critical_free_gib":150,"protected_reserve_gib":150,"growth_warn_gib_per_hour":100},`+
		`"plans":{"max_age_minutes":30},"automatic":{"max_items":500,"max_bytes_gib":200},"classes":{"targets":%s}}`,
		fixture.hostID, fixture.now.Add(-time.Hour).Format(time.RFC3339), fixture.now.Add(time.Hour).Format(time.RFC3339), class)
	appWriteConfig(t, fixture.configDir, contents)
	appInitGit(t, fixture.configDir)
	// A private HOME keeps the runtime lock and journal paths inside the fixture,
	// which is what lets the no-mutation assertions cover them at all.
	t.Setenv("HOME", filepath.Join(root, "home"))
	if err := os.MkdirAll(filepath.Join(root, "home"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "home", ".local", "state"))
	return fixture
}

func (f *applyFixture) app() *App {
	return &App{
		Now:     func() time.Time { return f.now },
		Sleep:   func(time.Duration) {},
		Storage: &fakeStorage{},
		Host: func() contract.Host {
			id, evidence := f.hostID, "fixture"
			return contract.Host{ID: &id, Basis: "probe", Evidence: &evidence}
		},
	}
}

type supportedApplyStorage struct {
	fakeStorage
	freeBytes  *int64
	freeByCall []int64
	safety     func(string) model.ApplySafety
}

type unavailableApplyStorage struct{ fakeStorage }

func (s *unavailableApplyStorage) Capabilities(o *model.Observation, err error, now time.Time) contract.CapabilitySet {
	set := s.fakeStorage.Capabilities(o, err, now)
	unknown := contract.Constraint{Value: nil, Basis: "unknown", Evidence: nil, EvidenceKind: "unknown"}
	evidence := "test-class-apply-unavailable@1"
	set["class_apply"] = contract.Capability{Status: "unavailable", Executable: false, ProbedAt: now.UTC().Format(time.RFC3339), ValidUntil: now.Add(30 * time.Second).UTC().Format(time.RFC3339), ProbeState: "failed", Constraints: map[string]contract.Constraint{
		"open_handle_probe": unknown, "tracked_content_probe": unknown, "ignored_content_probe": unknown,
		"availability_reason": {Value: "fixture_unavailable", Basis: "implementation", Evidence: &evidence, EvidenceKind: "guarantee"},
	}}
	return set
}

func (s *supportedApplyStorage) ProbeApplySafety(path string) model.ApplySafety {
	if s.safety != nil {
		return s.safety(path)
	}
	return model.ApplySafety{Safe: true, Code: "apply_safety_complete", Detail: "closed-world test adapter completed every probe"}
}

func (s *supportedApplyStorage) Observe() (model.Observation, error) {
	call := s.fakeStorage.calls
	o, err := s.fakeStorage.Observe()
	if s.freeBytes != nil {
		o.FreeBytes = *s.freeBytes
		o.UsedBytes = o.TotalBytes - o.FreeBytes
	} else if call < len(s.freeByCall) {
		o.FreeBytes = s.freeByCall[call]
		o.UsedBytes = o.TotalBytes - o.FreeBytes
	}
	return o, err
}

func (s *supportedApplyStorage) Capabilities(o *model.Observation, err error, now time.Time) contract.CapabilitySet {
	set := s.fakeStorage.Capabilities(o, err, now)
	evidence := func(value any, id string) contract.Constraint {
		return contract.Constraint{Value: value, Basis: "implementation", Evidence: &id, EvidenceKind: "guarantee"}
	}
	set["class_apply"] = contract.Capability{Status: "supported", Executable: true, ProbedAt: now.UTC().Format(time.RFC3339), ValidUntil: now.Add(30 * time.Second).UTC().Format(time.RFC3339), ProbeState: "complete", Constraints: map[string]contract.Constraint{
		"target_identity":        evidence("lstat_device_inode", "test-lstat-identity@1"),
		"filesystem_boundary":    evidence("lstat_device", "test-filesystem-boundary@1"),
		"open_handle_probe":      evidence("fixture_closed_world", "test-open-handle@1"),
		"tracked_content_probe":  evidence("fixture_closed_world", "test-tracked-content@1"),
		"ignored_content_probe":  evidence("fixture_closed_world", "test-ignored-content@1"),
		"reclaim_recoverability": evidence("unlink_no_rollback", "test-unlink@1"),
		"lock_coverage":          evidence("class_readers_and_mutator", "test-class-lock@1"),
	}}
	return set
}

func (f *applyFixture) mutatingApp() *App {
	return &App{Now: func() time.Time { return f.now }, Sleep: func(time.Duration) {}, Storage: &supportedApplyStorage{}, Host: func() contract.Host {
		id, evidence := f.hostID, "fixture"
		return contract.Host{ID: &id, Basis: "probe", Evidence: &evidence}
	}}
}

func (f *applyFixture) planWithApp(t *testing.T, app *App) storageplan.Artifact {
	t.Helper()
	envelope, exit := app.Run(Request{Command: "storage.plan", ConfigPath: f.configDir})
	if exit != contract.ExitOK {
		t.Fatalf("storage plan exit=%d envelope=%+v", exit, envelope)
	}
	artifact, ok := envelope.Result.(storageplan.Artifact)
	if !ok || len(artifact.Actions) == 0 {
		t.Fatalf("plan=%T %+v", envelope.Result, envelope.Result)
	}
	return artifact
}

func provisionApplyLock(t *testing.T) string {
	t.Helper()
	path, err := lock.LockPath("storage")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func mutatingResultOf(t *testing.T, envelope contract.Envelope) mutatingApplyResult {
	t.Helper()
	result, ok := envelope.Result.(mutatingApplyResult)
	if !ok {
		t.Fatalf("result is %T", envelope.Result)
	}
	return result
}

func assertMutatingResultMatchesSchema(t *testing.T, result mutatingApplyResult) {
	t.Helper()
	validator, err := schema.NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if findings := validator.ValidateJSON("hostctl/storage-apply-result/1.0", data); len(findings) != 0 {
		t.Fatalf("mutating result violates schema: %s\n%s", strings.Join(findings, "\n"), data)
	}
}

// plan freezes a real plan through the real `storage plan` path, which is the
// only way to get an artifact whose digest, capability digest and prescription
// binding all agree with what apply re-probes.
func (f *applyFixture) plan(t *testing.T) storageplan.Artifact {
	t.Helper()
	envelope, exit := f.app().Run(Request{Command: "storage.plan", ConfigPath: f.configDir})
	if exit != contract.ExitOK {
		t.Fatalf("storage plan exit=%d envelope=%+v", exit, envelope)
	}
	artifact, ok := envelope.Result.(storageplan.Artifact)
	if !ok {
		t.Fatalf("storage plan result is %T", envelope.Result)
	}
	if len(artifact.Actions) == 0 {
		t.Fatal("fixture plan carries no actions")
	}
	return artifact
}

func (f *applyFixture) freezePlan(t *testing.T) string {
	t.Helper()
	return writePlanFile(t, f.plan(t))
}

// writePlanFile saves the artifact the way a caller would: the plan command's
// result, verbatim. Only the harness ever writes a plan file (PLAN.md M1).
func writePlanFile(t *testing.T, artifact storageplan.Artifact) string {
	t.Helper()
	data, err := json.Marshal(artifact)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "plan.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func redigestPlan(t *testing.T, artifact *storageplan.Artifact) {
	t.Helper()
	digest, err := storageplan.Digest(*artifact)
	if err != nil {
		t.Fatal(err)
	}
	artifact.Digest = digest
}

func mustRunApply(t *testing.T, fixture *applyFixture, planPath string) contract.Envelope {
	t.Helper()
	envelope, exit := fixture.app().Run(Request{Command: "storage.apply", ConfigPath: fixture.configDir, PlanPath: planPath, DryRun: true})
	if exit != contract.ExitOK {
		t.Fatalf("dry run exit=%d envelope=%+v", exit, envelope)
	}
	return envelope
}

func applyResultOf(t *testing.T, envelope contract.Envelope) applyResult {
	t.Helper()
	result, ok := envelope.Result.(applyResult)
	if !ok {
		t.Fatalf("result is %T, not an apply dry-run result", envelope.Result)
	}
	return result
}

// assertApplyResultMatchesSchema holds the result to the bundled schema that
// declares it, so the schema and the struct cannot drift apart.
func assertApplyResultMatchesSchema(t *testing.T, result applyResult) {
	t.Helper()
	validator, err := schema.NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if findings := validator.ValidateJSON(applyDryRunSchemaID, data); len(findings) != 0 {
		t.Fatalf("dry-run result violates %s:\n  %s\n  %s", applyDryRunSchemaID, strings.Join(findings, "\n  "), data)
	}
}

// provisionRuntimeInodes creates the lock inode the installer owns and a journal
// holding one started record with no outcome. Test code writes these; the
// command under test must only read them.
func provisionRuntimeInodes(t *testing.T, lockPath, journalPath, planDigest string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lockPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(journalPath), 0o700); err != nil {
		t.Fatal(err)
	}
	record := fmt.Sprintf(`{"action_digest":"sha256:%s","action_index":0,"detail":"","kind":"started","measured_bytes":0,"path":"/tmp/whatever","plan_digest":%q,"recorded_at":"2026-08-20T00:00:00Z","result":null,"schema_version":"1.0"}`,
		strings.Repeat("a", 64), planDigest)
	if err := os.WriteFile(journalPath, []byte(record+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func blockerListed(blockers []string, want string) bool {
	for _, blocker := range blockers {
		if blocker == want {
			return true
		}
	}
	return false
}

// TestStorageApplyGatesWholeCandidateRegardlessOfEntryOrder pins the defect the
// first real mutating dogfood found: the safety gate was evaluated per action,
// so removing one entry could invalidate the verdict for another entry of the
// same candidate. A plan containing both a .gitignore and a credential it makes
// ignored could remove the .gitignore first, after which the credential was no
// longer ignored, no longer inspected, and simply an untracked file.
//
// In that dogfood the credential survived only because its basename sorted
// before .gitignore. This test therefore runs both orderings, so it cannot pass
// by the same luck.
func TestStorageApplyGatesWholeCandidateRegardlessOfEntryOrder(t *testing.T) {
	for _, credential := range []string{".env", ".zz-env"} {
		t.Run(credential, func(t *testing.T) {
			fixture := newApplyFixture(t)
			guarded := filepath.Join(fixture.targets, "keep")
			if err := os.WriteFile(filepath.Join(guarded, ".gitignore"), []byte(credential+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(guarded, credential), []byte("AKIAIOSFODNN7EXAMPLE"), 0o600); err != nil {
				t.Fatal(err)
			}

			app := fixture.mutatingApp()
			storage, ok := app.Storage.(*supportedApplyStorage)
			if !ok {
				t.Fatalf("fixture storage is %T", app.Storage)
			}
			// Deliberately state-dependent: it answers from what is on disk right
			// now. Under per-action gating, removing .gitignore first flips this
			// to safe for the credential. Under candidate-atomic gating the
			// verdict is taken once, before anything in the candidate is touched.
			probed := map[string]int{}
			storage.safety = func(path string) model.ApplySafety {
				probed[path]++
				ignore := filepath.Join(path, ".gitignore")
				if _, err := os.Lstat(ignore); err != nil {
					return model.ApplySafety{Safe: true, Code: "apply_safety_complete", Detail: "no ignore rules apply to this target"}
				}
				if _, err := os.Lstat(filepath.Join(path, credential)); err == nil {
					return model.ApplySafety{Safe: false, Code: "ignored_secret_pattern", Detail: "an ignored path under this target holds a credential"}
				}
				return model.ApplySafety{Safe: true, Code: "apply_safety_complete", Detail: "no credential-shaped ignored content"}
			}

			planPath := writePlanFile(t, fixture.planWithApp(t, app))
			provisionApplyLock(t)
			removed := []string{}
			app.ApplyRemoveDirectory = func(_ context.Context, path string) error {
				removed = append(removed, path)
				return os.RemoveAll(path)
			}
			envelope, _ := app.Run(Request{Command: "storage.apply", ConfigPath: fixture.configDir, PlanPath: planPath})

			// The credential and the rule that hides it must both survive, and
			// nothing else inside that candidate may have been removed either:
			// the candidate is refused whole or not at all.
			for _, name := range []string{credential, ".gitignore", "leaf"} {
				if _, err := os.Lstat(filepath.Join(guarded, name)); err != nil {
					t.Fatalf("%s was removed from a gate-refused candidate: %v", name, err)
				}
			}
			for _, path := range removed {
				if strings.HasPrefix(path, guarded) {
					t.Fatalf("a refused candidate had %q removed; removals were %v", path, removed)
				}
			}
			// The gate is consulted once for the candidate, not once per entry.
			if probed[guarded] != 1 {
				t.Fatalf("safety gate ran %d times for the candidate, want exactly 1 (probes: %v)", probed[guarded], probed)
			}
			// Every action of the refused candidate is still accounted for, and
			// each names the gate that refused it.
			result, ok := envelope.Result.(mutatingApplyResult)
			if !ok {
				t.Fatalf("result=%T", envelope.Result)
			}
			skipped := 0
			for _, action := range result.Actions {
				if !strings.HasPrefix(action.Path, guarded) {
					continue
				}
				if action.Result != string(apply.ResultSkippedGate) || !strings.Contains(action.Reason, "ignored_secret_pattern") {
					t.Fatalf("action %q result=%q reason=%q", action.Path, action.Result, action.Reason)
				}
				skipped++
			}
			if skipped != 1 {
				t.Fatalf("accounted for %d actions of the refused candidate, want 1", skipped)
			}
			// Other candidates are unaffected: a refusal is scoped to its own
			// candidate, not to the run.
			if len(removed) == 0 {
				t.Fatalf("no other candidate was applied, so the test proves nothing about scoping")
			}
		})
	}
}

// TestStorageApplyRotatesTheJournalForANewPlan pins the second defect the first
// real mutating dogfood found. The journal was append-only and bound to one
// plan digest, so the second apply on a host refused with apply_journal_failed
// until a human deleted a file. An unattended verb built on that succeeds
// exactly once and then fails on every tick, silently, forever.
func TestStorageApplyRotatesTheJournalForANewPlan(t *testing.T) {
	fixture := newApplyFixture(t)
	provisionApplyLock(t)

	first := fixture.mutatingApp()
	first.ApplyRemoveDirectory = func(_ context.Context, path string) error { return os.RemoveAll(path) }
	firstPlan := writePlanFile(t, fixture.planWithApp(t, first))
	envelope, exit := first.Run(Request{Command: "storage.apply", ConfigPath: fixture.configDir, PlanPath: firstPlan})
	if exit != contract.ExitOK {
		t.Fatalf("first apply exit=%d envelope=%+v", exit, envelope)
	}

	// A second, genuinely different plan: new candidates, so a new digest.
	// Four, because the class declares a discovery floor of four: the point of
	// the test is the journal, not a coverage refusal.
	for _, name := range []string{"second-a", "second-b", "second-c", "second-d"} {
		candidate := filepath.Join(fixture.targets, name)
		if err := os.MkdirAll(candidate, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(candidate, "leaf"), []byte("payload-"+name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	second := fixture.mutatingApp()
	removed := 0
	second.ApplyRemoveDirectory = func(_ context.Context, path string) error { removed++; return os.RemoveAll(path) }
	secondArtifact := fixture.planWithApp(t, second)
	secondEnvelope, secondExit := second.Run(Request{Command: "storage.apply", ConfigPath: fixture.configDir, PlanPath: writePlanFile(t, secondArtifact)})

	if secondExit != contract.ExitOK {
		t.Fatalf("the second apply on this host refused: exit=%d errors=%+v", secondExit, secondEnvelope.Errors)
	}
	if removed == 0 {
		t.Fatal("the second apply removed nothing, so it proves nothing about rotation")
	}
	result, ok := secondEnvelope.Result.(mutatingApplyResult)
	if !ok {
		t.Fatalf("result=%T", secondEnvelope.Result)
	}
	if !result.Journal.Rotated {
		t.Fatalf("journal was not rotated for a new plan: %+v", result.Journal)
	}
	// Exactly one previous journal is retained, and it is the one the first
	// plan wrote: the retained copy exists for crash recovery, not as an archive.
	if _, err := os.Lstat(result.Journal.RetainedPath); err != nil {
		t.Fatalf("previous journal was not retained: %v", err)
	}
	replay, err := apply.ReplayJournal(result.Journal.RetainedPath)
	if err != nil {
		t.Fatalf("retained journal is unreadable: %v", err)
	}
	if replay.PlanDigest == secondArtifact.Digest {
		t.Fatal("the retained journal names the current plan, so the wrong file was retained")
	}
	rotatedWarning := false
	for _, warning := range secondEnvelope.Warnings {
		if warning.Code == "apply_journal_rotated" {
			rotatedWarning = true
		}
	}
	if !rotatedWarning {
		t.Fatalf("rotation was not reported: %+v", secondEnvelope.Warnings)
	}

	// A third plan rotates again and still retains exactly one previous.
	for _, name := range []string{"third-a", "third-b", "third-c", "third-d"} {
		candidate := filepath.Join(fixture.targets, name)
		if err := os.MkdirAll(candidate, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(candidate, "leaf"), []byte("payload-"+name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	third := fixture.mutatingApp()
	third.ApplyRemoveDirectory = func(_ context.Context, path string) error { return os.RemoveAll(path) }
	thirdEnvelope, thirdExit := third.Run(Request{Command: "storage.apply", ConfigPath: fixture.configDir, PlanPath: writePlanFile(t, fixture.planWithApp(t, third))})
	if thirdExit != contract.ExitOK {
		t.Fatalf("the third apply refused: exit=%d errors=%+v", thirdExit, thirdEnvelope.Errors)
	}
	journalDir := filepath.Dir(result.Journal.Path)
	entries, err := os.ReadDir(journalDir)
	if err != nil {
		t.Fatal(err)
	}
	previous := 0
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".previous") {
			previous++
		}
	}
	if previous != 1 {
		t.Fatalf("journal directory holds %d retained journals, want exactly 1: %v", previous, entries)
	}
}

func TestDirectoryUnitApplyWorktreeProbesUseBoundedContext(t *testing.T) {
	source, err := os.ReadFile("apply.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(source)
	for _, leftover := range []string{"vcs.IsLinkedWorktree(action.Path)", "vcs.IsRegisteredLinked(action.Path)", "vcs.IsLinkedWorktreeContext(operationContext, action.Path)", "vcs.IsRegisteredLinkedContext(operationContext, action.Path)"} {
		if strings.Contains(text, leftover) {
			t.Fatalf("directory-unit apply still probes worktrees on an unbounded or shared operation context: %s", leftover)
		}
	}
	for _, required := range []string{"vcs.IsLinkedWorktreeContext(probeCtx, action.Path)", "vcs.IsRegisteredLinkedContext(probeCtx, action.Path)"} {
		if !strings.Contains(text, required) {
			t.Fatalf("directory-unit apply must probe worktrees under a distinct probe window: missing %s", required)
		}
	}
}

func TestApplyStageTimeoutDirectoryUsesRemainingParentCap(t *testing.T) {
	remaining := 90 * time.Second
	if got := applyStageTimeout(false, remaining); got != applyPointOperationTimeout {
		t.Fatalf("ordinary timeout=%s want %s", got, applyPointOperationTimeout)
	}
	if got := applyStageTimeout(true, remaining); got != remaining {
		t.Fatalf("directory timeout=%s want remaining %s", got, remaining)
	}
	if got := applyStageTimeout(true, 5*time.Second); got != 5*time.Second {
		t.Fatalf("directory must still cap at remaining overall, got %s", got)
	}
	if got := applyStageTimeout(false, 5*time.Second); got != 5*time.Second {
		t.Fatalf("ordinary remaining below the 30s cap must stay remaining, got %s", got)
	}
	if got := applyStageTimeout(true, 0); got != 0 {
		t.Fatalf("expired remaining must be zero, got %s", got)
	}
}

func TestStorageApplyMeasurementDeadlineDoesNotStartMutation(t *testing.T) {
	fixture := newDirectoryUnitApplyFixture(t)
	app := fixture.mutatingApp()
	artifact := fixture.planWithApp(t, app)
	if len(artifact.Actions) != 1 || artifact.Actions[0].Operation != "remove_directory" || artifact.Actions[0].Path != artifact.Actions[0].CandidateRoot {
		t.Fatalf("fixture must plan one directory unit, got %+v", artifact.Actions)
	}
	planPath := writePlanFile(t, artifact)
	provisionApplyLock(t)
	clock := fixture.now
	deadline := clock.Add(time.Minute)
	app.Now = func() time.Time { return clock }
	app.ApplyBudget = &ApplyBudget{Deadline: deadline}
	removed := 0
	app.ApplyMeasure = func(ctx context.Context, path string, info os.FileInfo, directoryUnit bool) (int64, error) {
		if !directoryUnit {
			t.Fatal("measurement must see a directory unit")
		}
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("measure context must inherit a parent deadline")
		}
		clock = deadline
		return 42, nil
	}
	app.ApplyRemoveDirectory = func(ctx context.Context, path string) error {
		removed++
		return nil
	}
	envelope, exit := app.Run(Request{Command: "storage.apply", ConfigPath: fixture.configDir, PlanPath: planPath})
	if removed != 0 {
		t.Fatalf("measurement exhaustion started %d removals", removed)
	}
	if _, err := os.Lstat(artifact.Actions[0].Path); err != nil {
		t.Fatalf("target was mutated after measurement exhausted the deadline: %v", err)
	}
	if exit != contract.ExitPartial || len(envelope.Errors) != 1 || envelope.Errors[0].Code != applyOperationTimeoutCode {
		t.Fatalf("exit=%d errors=%+v", exit, envelope.Errors)
	}
	result := mutatingResultOf(t, envelope)
	if result.Summary.Applied != 0 || result.Summary.Failed != 0 || result.Summary.SkippedGate != 1 || result.Summary.MeasuredBytes != 0 {
		t.Fatalf("summary=%+v", result.Summary)
	}
	if len(result.Actions) != 1 {
		t.Fatalf("actions=%+v", result.Actions)
	}
	code, _ := splitActionReason(result.Actions[0].Reason)
	if result.Actions[0].Result != string(apply.ResultSkippedGate) || code != applyOperationTimeoutCode {
		t.Fatalf("action=%+v", result.Actions[0])
	}
}

func TestStorageApplyDirectoryAndPointTimeoutsPropagateParentDeadline(t *testing.T) {
	t.Run("directory", func(t *testing.T) {
		fixture := newDirectoryUnitApplyFixture(t)
		app := fixture.mutatingApp()
		artifact := fixture.planWithApp(t, app)
		planPath := writePlanFile(t, artifact)
		provisionApplyLock(t)
		overall := 90 * time.Second
		app.ApplyBudget = &ApplyBudget{Deadline: fixture.now.Add(overall)}
		var measureRemaining, removeRemaining time.Duration
		app.ApplyMeasure = func(ctx context.Context, path string, info os.FileInfo, directoryUnit bool) (int64, error) {
			if !directoryUnit {
				t.Fatal("directory plan measured as a point target")
			}
			deadline, ok := ctx.Deadline()
			if !ok {
				t.Fatal("measure context missing deadline")
			}
			measureRemaining = time.Until(deadline)
			return 20, nil
		}
		app.ApplyRemoveDirectory = func(ctx context.Context, path string) error {
			deadline, ok := ctx.Deadline()
			if !ok {
				t.Fatal("remove context missing deadline")
			}
			removeRemaining = time.Until(deadline)
			return os.RemoveAll(path)
		}
		envelope, exit := app.Run(Request{Command: "storage.apply", ConfigPath: fixture.configDir, PlanPath: planPath})
		if exit != contract.ExitOK {
			t.Fatalf("exit=%d envelope=%+v", exit, envelope)
		}
		if measureRemaining < overall-5*time.Second || measureRemaining > overall+time.Second {
			t.Fatalf("directory measure window %s want ~%s from parent", measureRemaining, overall)
		}
		if removeRemaining < overall-5*time.Second || removeRemaining > overall+time.Second {
			t.Fatalf("directory remove window %s want ~%s from parent, distinct from the 30s point cap", removeRemaining, overall)
		}
		result := mutatingResultOf(t, envelope)
		if result.Summary.Applied != 1 || result.Summary.MeasuredBytes != 20 {
			t.Fatalf("summary=%+v", result.Summary)
		}
	})
	t.Run("ordinary", func(t *testing.T) {
		fixture := newApplyFixture(t)
		app := fixture.mutatingApp()
		planPath := writePlanFile(t, fixture.planWithApp(t, app))
		provisionApplyLock(t)
		overall := 90 * time.Second
		app.ApplyBudget = &ApplyBudget{Deadline: fixture.now.Add(overall)}
		var pointRemaining time.Duration
		app.ApplyMeasure = func(ctx context.Context, path string, info os.FileInfo, directoryUnit bool) (int64, error) {
			if !directoryUnit {
				t.Fatal("bounded_tree plan measured as a point target")
			}
			deadline, ok := ctx.Deadline()
			if !ok {
				t.Fatal("point measure context missing deadline")
			}
			remaining := time.Until(deadline)
			if pointRemaining == 0 || remaining < pointRemaining {
				pointRemaining = remaining
			}
			return measureReclaimable(ctx, path, info, true)
		}
		app.ApplyRemoveDirectory = func(ctx context.Context, path string) error { return os.RemoveAll(path) }
		envelope, exit := app.Run(Request{Command: "storage.apply", ConfigPath: fixture.configDir, PlanPath: planPath})
		if exit != contract.ExitOK {
			t.Fatalf("exit=%d envelope=%+v", exit, envelope)
		}
		if pointRemaining < overall-5*time.Second || pointRemaining > overall+time.Second {
			t.Fatalf("directory-unit window %s want ~%s from parent", pointRemaining, overall)
		}
	})
}

func TestStorageApplyDirectoryRemovalTimeoutIsFailedNotReclaimed(t *testing.T) {
	fixture := newDirectoryUnitApplyFixture(t)
	app := fixture.mutatingApp()
	artifact := fixture.planWithApp(t, app)
	planPath := writePlanFile(t, artifact)
	provisionApplyLock(t)
	app.ApplyMeasure = func(ctx context.Context, path string, info os.FileInfo, directoryUnit bool) (int64, error) {
		return 99, nil
	}
	app.ApplyRemoveDirectory = func(ctx context.Context, path string) error {
		return context.DeadlineExceeded
	}
	envelope, exit := app.Run(Request{Command: "storage.apply", ConfigPath: fixture.configDir, PlanPath: planPath})
	if exit != contract.ExitPartial || len(envelope.Errors) != 1 || envelope.Errors[0].Code != applyOperationTimeoutCode {
		t.Fatalf("exit=%d errors=%+v", exit, envelope.Errors)
	}
	result := mutatingResultOf(t, envelope)
	if result.Summary.Applied != 0 || result.Summary.Failed != 1 || result.Summary.MeasuredBytes != 0 {
		t.Fatalf("timed-out removal must not claim planned bytes: %+v", result.Summary)
	}
	code, _ := splitActionReason(result.Actions[0].Reason)
	if result.Actions[0].Result != string(apply.ResultFailed) || code != applyOperationTimeoutCode {
		t.Fatalf("action=%+v", result.Actions[0])
	}
	if _, err := os.Lstat(artifact.Actions[0].Path); err != nil {
		t.Fatalf("injection must not mutate the target: %v", err)
	}
}

func newDirectoryUnitApplyFixture(t *testing.T) *applyFixture {
	t.Helper()
	root := t.TempDir()
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	root = resolved
	fixture := &applyFixture{
		root:      root,
		targets:   filepath.Join(root, "targets"),
		configDir: filepath.Join(root, "config"),
		hostID:    "darwin:LIVE",
		now:       fixtureNow(),
	}
	venv := filepath.Join(fixture.targets, "venv")
	if err := os.MkdirAll(filepath.Join(venv, "lib"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(venv, "lib", "mod.py"), []byte("xxxxxxxxxxxxxxxxxxxx"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(fixture.configDir, 0o755); err != nil {
		t.Fatal(err)
	}
	class := fmt.Sprintf(`{"eligibility":"auto","handler":"bounded_tree","handler_parameters":{"discovery":{"mode":"bounded"},"sub_actions":[]},`+
		`"roots":[{"path":%q,"max_depth":1,"all_children":true,"exclude_names":[]}],"name_globs":[],"protect_markers":[],"disposable_markers":[],`+
		`"sentinels":{},"require_sentinels":[],"age":{"source":"self","min_age_hours":0,"exclude_globs":[]},"exact_pins":[],`+
		`"coverage":{"min_discovered_items":1,"min_matched_items":1},"description":"directory-unit apply fixture"}`, fixture.targets)
	contents := fmt.Sprintf(`{"schema_version":"2.0","host_id":%q,"reviewed_at":%q,"valid_until":%q,`+
		`"headroom":{"warn_free_gib":300,"critical_free_gib":150,"protected_reserve_gib":150,"growth_warn_gib_per_hour":100},`+
		`"plans":{"max_age_minutes":30},"automatic":{"max_items":1,"max_bytes_gib":200},"classes":{"targets":%s}}`,
		fixture.hostID, fixture.now.Add(-time.Hour).Format(time.RFC3339), fixture.now.Add(time.Hour).Format(time.RFC3339), class)
	appWriteConfig(t, fixture.configDir, contents)
	appInitGit(t, fixture.configDir)
	t.Setenv("HOME", filepath.Join(root, "home"))
	if err := os.MkdirAll(filepath.Join(root, "home"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "home", ".local", "state"))
	return fixture
}

func TestReclaimableBytesCountsDirectoryTree(t *testing.T) {
	root := t.TempDir()
	nested := filepath.Join(root, "lib")
	if err := os.Mkdir(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nested, "mod.py"), []byte("xxxxxxxxxxxxxxxxxxxx"), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(root)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := measureReclaimable(context.Background(), root, info, false); err != nil || got != info.Size() {
		t.Fatalf("file-unit should journal inode size, got %d err=%v want %d", got, err, info.Size())
	}
	if got, err := measureReclaimable(context.Background(), root, info, true); err != nil || got != 20 {
		t.Fatalf("directory-unit should journal file bytes, got %d err=%v", got, err)
	}
}

func TestStorageApplyRechecksDirectoryIdentityAfterMeasurement(t *testing.T) {
	fixture := newDirectoryUnitApplyFixture(t)
	app := fixture.mutatingApp()
	artifact := fixture.planWithApp(t, app)
	planPath := writePlanFile(t, artifact)
	provisionApplyLock(t)
	target := artifact.Actions[0].Path
	app.ApplyMeasure = func(ctx context.Context, path string, info os.FileInfo, directoryUnit bool) (int64, error) {
		if err := os.Rename(path, path+"-original"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, "new-work"), []byte("preserve"), 0600); err != nil {
			t.Fatal(err)
		}
		return 20, nil
	}
	removed := 0
	app.ApplyRemoveDirectory = func(ctx context.Context, path string) error { removed++; return os.RemoveAll(path) }
	envelope, exit := app.Run(Request{Command: "storage.apply", ConfigPath: fixture.configDir, PlanPath: planPath})
	if removed != 0 || exit != contract.ExitPartial {
		t.Fatalf("removed=%d exit=%d envelope=%+v", removed, exit, envelope)
	}
	data, err := os.ReadFile(filepath.Join(target, "new-work"))
	if err != nil || string(data) != "preserve" {
		t.Fatalf("replacement mutated: data=%q err=%v", data, err)
	}
	result := mutatingResultOf(t, envelope)
	if result.Summary.MeasuredBytes != 0 || result.Summary.SkippedGate != 1 {
		t.Fatalf("summary=%+v", result.Summary)
	}
}

func TestMeasureReclaimableSkipsEmptyDirectory(t *testing.T) {
	empty := t.TempDir()
	info, err := os.Lstat(empty)
	if err != nil {
		t.Fatal(err)
	}
	n, err := measureReclaimable(context.Background(), empty, info, true)
	if err != nil || n != 0 {
		t.Fatalf("empty measure n=%d err=%v", n, err)
	}
}

// A claims document that is stale when a candidate is checked is re-read for a
// bounded time. Fresh evidence decides; still-stale evidence refuses as before.
func TestApplyTimeClaimWaitsBoundedForAFreshDocument(t *testing.T) {
	start := fixtureNow()
	root := t.TempDir()
	candidate := filepath.Join(root, "worktree")
	document := filepath.Join(root, "claims.json")
	source := config.Source{Storage: &config.Storage{Classes: map[string]config.Class{
		"worktrees": {ActiveClaim: &config.ActiveClaim{AuthorityID: "process-cwd", Document: document}},
	}}}
	writeClaims := func(generated time.Time, claims string) {
		t.Helper()
		body := fmt.Sprintf(`{"protocol":"claims-v1","authority_id":"process-cwd","generated_at":%q,"ttl_seconds":180,"coverage_roots":[%q],"claims":%s}`, generated.Format(time.RFC3339), root, claims)
		if err := os.WriteFile(document, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	clock := start
	app := &App{Now: func() time.Time { return clock }, ClaimFreshWait: 30 * time.Second}
	deadline := start.Add(time.Hour)

	// The publisher catches up during the wait: fresh and unclaimed admits.
	writeClaims(start.Add(-10*time.Minute), "[]")
	sleeps := 0
	app.Sleep = func(d time.Duration) {
		sleeps++
		clock = clock.Add(d)
		if sleeps == 2 {
			writeClaims(clock, "[]")
		}
	}
	if v := app.applyTimeClaimVerdictAwaitingFresh(source, "worktrees", candidate, "", deadline); !v.safe || sleeps != 2 {
		t.Fatalf("fresh document after waiting = %+v after %d polls", v, sleeps)
	}

	// Fresh evidence that claims the candidate still refuses.
	writeClaims(clock.Add(-10*time.Minute), "[]")
	sleeps = 0
	app.Sleep = func(d time.Duration) {
		sleeps++
		clock = clock.Add(d)
		writeClaims(clock, fmt.Sprintf(`[{"path":%q,"holder":"agent","state":"working"}]`, candidate))
	}
	if v := app.applyTimeClaimVerdictAwaitingFresh(source, "worktrees", candidate, "", deadline); v.safe || !strings.Contains(v.reason, "apply_time_active_claim_claimed") {
		t.Fatalf("a claim that appeared during the wait was ignored: %+v", v)
	}

	// A publisher that never catches up is refused at the bound, and says so.
	writeClaims(clock.Add(-10*time.Minute), "[]")
	sleeps = 0
	app.Sleep = func(d time.Duration) { sleeps++; clock = clock.Add(d) }
	v := app.applyTimeClaimVerdictAwaitingFresh(source, "worktrees", candidate, "", deadline)
	if v.safe || !strings.Contains(v.reason, "active_claim_document_stale") || !strings.Contains(v.reason, "waiting 30s") || sleeps != 6 {
		t.Fatalf("still-stale document = %+v after %d polls", v, sleeps)
	}

	// The wait never runs past the apply deadline.
	sleeps = 0
	if v := app.applyTimeClaimVerdictAwaitingFresh(source, "worktrees", candidate, "", clock.Add(7*time.Second)); v.safe || sleeps != 1 {
		t.Fatalf("wait exceeded the apply deadline: %+v after %d polls", v, sleeps)
	}
}

func TestSplitJudgmentActionReason(t *testing.T) {
	for _, tc := range []struct{ reason, code string }{
		{"needs_judgment: judgment_candidate_missing: no exact candidate", "judgment_candidate_missing"},
		{"needs_judgment: judgment_verdict_expired: expired", "judgment_verdict_expired"},
		{"final worktree gates refused; worktree kept: needs_judgment: judgment_verdict_expired: expired; recovery salvage bundle: /saved", "judgment_verdict_expired"},
		{"needs_judgment:needs_judgment:the verdict for this candidate has expired", "needs_judgment"},
		{"needs_judgment:judgment_uncertain:diagnostic: open_handle_present: probe", "needs_judgment"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			details := unappliedDetails(mutatingApplyResult{Actions: []mutatingActionReport{{Result: string(apply.ResultSkippedGate), Reason: tc.reason}}})
			if got := details["reasons"].(map[string]int); got[tc.code] != 1 || got["unspecified"] != 0 {
				t.Fatalf("reason histogram=%v", got)
			}
		})
	}
}

func TestJudgmentDiagnosticCannotBecomeASafetyOnlySkip(t *testing.T) {
	result := mutatingApplyResult{Summary: mutatingApplySummary{SkippedGate: 1}, Actions: []mutatingActionReport{{Result: string(apply.ResultSkippedGate), Reason: "needs_judgment:open_handle_present: untrusted diagnostic"}}}
	if safetySkipsOnly(result) {
		t.Fatal("judgment refusal was relabelled as a harmless probe skip")
	}
}

func TestStorageApplyHonorsLateWorktreeKeepMarkerWithRetention(t *testing.T) {
	fixture := newApplyFixture(t)
	worktree := filepath.Join(fixture.targets, "keep")
	appInitGit(t, worktree)
	target := filepath.Join(worktree, "build")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "payload"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	class := fmt.Sprintf(`{"eligibility":"auto","handler":"worktree_artifacts","handler_parameters":{"discovery":{"mode":"staged_worktrees","worktree_marker":".git","worktree_max_depth":1,"artifact_names":["build"],"artifact_max_depth":1,"prune_at_artifact_match":true},"sub_actions":[]},"roots":[{"path":%q,"max_depth":1,"all_children":false,"exclude_names":[]}],"name_globs":[],"disposable_markers":[],"sentinels":{},"require_sentinels":[],"exact_pins":[],"age":{"source":"self","min_age_hours":0},"retention":{"keep_most_recent":0,"size_floor_mib":0,"below_floor_min_age_hours":0},"protect_markers":["DISK_SPACE_KEEP"],"coverage":{"min_discovered_items":1,"min_matched_items":1},"description":"worktree keep marker fixture"}`, fixture.targets)
	cfg := fmt.Sprintf(`{"schema_version":"2.0","host_id":%q,"reviewed_at":%q,"valid_until":%q,"headroom":{"warn_free_gib":300,"critical_free_gib":150,"protected_reserve_gib":150,"growth_warn_gib_per_hour":100},"plans":{"max_age_minutes":30},"automatic":{"max_items":1,"max_bytes_gib":200},"classes":{"targets":%s}}`, fixture.hostID, fixture.now.Add(-time.Hour).Format(time.RFC3339), fixture.now.Add(time.Hour).Format(time.RFC3339), class)
	appWriteConfig(t, fixture.configDir, cfg)
	appInitGit(t, fixture.configDir)
	app := fixture.mutatingApp()
	artifact := fixture.planWithApp(t, app)
	if len(artifact.Actions) != 1 || artifact.Actions[0].Path != target {
		t.Fatalf("unexpected plan actions: %+v", artifact.Actions)
	}
	planPath := writePlanFile(t, artifact)
	provisionApplyLock(t)
	if err := os.WriteFile(filepath.Join(worktree, "DISK_SPACE_KEEP"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	app.ApplyRemoveDirectory = func(context.Context, string) error {
		t.Fatal("apply attempted removal after the enclosing worktree was protected")
		return nil
	}
	envelope, exit := app.Run(Request{Command: "storage.apply", ConfigPath: fixture.configDir, PlanPath: planPath})
	result := mutatingResultOf(t, envelope)
	if exit != contract.ExitPartial || result.Summary.SkippedGate != 1 || len(result.Actions) != 1 || result.Actions[0].Reason != "protect_marker:DISK_SPACE_KEEP" {
		t.Fatalf("exit=%d result=%+v", exit, result)
	}
	if _, err := os.Stat(filepath.Join(target, "payload")); err != nil {
		t.Fatal(err)
	}
}

func TestPrepareJournalForPlanRefusesSymlinkedPrevious(t *testing.T) {
	dir := t.TempDir()
	journalPath := filepath.Join(dir, "storage.journal")
	j, err := apply.OpenJournal(journalPath)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := apply.StartedRecord("sha256:"+strings.Repeat("a", 64), 0, storageplan.Action{Path: "/tmp/x", Operation: "remove_file"}, time.Date(2026, 9, 8, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if err := j.Append(rec); err != nil {
		t.Fatal(err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(dir, "victim")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, journalPath+".previous"); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareJournalForPlan(journalPath, "sha256:"+strings.Repeat("b", 64)); err == nil {
		t.Fatal("prepareJournalForPlan overwrote symlinked .previous journal")
	}
	if got, err := os.ReadFile(victim); err != nil || string(got) != "keep" {
		t.Fatalf("victim disturbed: %q %v", got, err)
	}
}
