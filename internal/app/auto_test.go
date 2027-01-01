package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/boundedfs"
	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/lock"
	"github.com/Git-on-my-level/hostctl/internal/maintenance"
	"github.com/Git-on-my-level/hostctl/internal/schema"
	storageeval "github.com/Git-on-my-level/hostctl/internal/storage/eval"
	"github.com/Git-on-my-level/hostctl/internal/storage/model"
	storageplan "github.com/Git-on-my-level/hostctl/internal/storage/plan"
)

const autoResultID = "hostctl/storage-auto-result/1.0"

func TestParseStorageAutoGrammar(t *testing.T) {
	a := New()
	request, err := a.Parse([]string{"storage", "auto"})
	if err != nil || request.Command != "storage.auto" || request.PlanPath != "" || request.DryRun {
		t.Fatalf("auto parse=%+v err=%v", request, err)
	}
	if request, err := a.Parse([]string{"storage", "auto", "--class", "cache", "--config", "/tmp/cfg"}); err != nil || request.Class != "cache" || request.ConfigPath != "/tmp/cfg" {
		t.Fatalf("auto flags parse=%+v err=%v", request, err)
	}
	for _, argv := range [][]string{
		{"storage", "auto", "--plan", "/tmp/plan.json"},
		{"storage", "auto", "--dry-run"},
		{"storage", "status", "--class", "cache"},
	} {
		if request, err := a.Parse(argv); err == nil {
			t.Errorf("Parse(%v) succeeded as %q", argv, request.Command)
		}
	}
}

func TestStorageAutoIgnoresReviewClasses(t *testing.T) {
	fixture, reviewRoot := newMixedEligibilityFixture(t)
	app := fixture.mutatingApp()
	provisionApplyLock(t)
	beforeReview := appSnapshot(t, reviewRoot)

	envelope, exit := app.Run(Request{Command: "storage.auto", ConfigPath: fixture.configDir})
	if exit != contract.ExitOK {
		t.Fatalf("exit=%d envelope=%+v", exit, envelope)
	}
	result := autoResultOf(t, envelope)
	assertAutoResultMatchesSchema(t, result)
	if stringSliceContains(result.Plan.StorageClasses, "reviewed") {
		t.Fatalf("review class was planned unattended: %v", result.Plan.StorageClasses)
	}
	if !stringSliceContains(result.Plan.StorageClasses, "targets") {
		t.Fatalf("auto class missing from plan: %v", result.Plan.StorageClasses)
	}
	if after := appSnapshot(t, reviewRoot); after != beforeReview {
		t.Fatalf("review tree was mutated\nbefore=%s\nafter=%s", beforeReview, after)
	}
	for _, name := range []string{"keep", "gone", "swapped", "blocked"} {
		if _, err := os.Lstat(filepath.Join(fixture.targets, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("auto class candidate %s still present: %v", name, err)
		}
	}
}

func TestStorageAutoRefusesNamedReviewClass(t *testing.T) {
	fixture, reviewRoot := newMixedEligibilityFixture(t)
	app := fixture.mutatingApp()
	provisionApplyLock(t)
	beforeTargets := appSnapshot(t, fixture.targets)
	beforeReview := appSnapshot(t, reviewRoot)

	envelope, exit := app.Run(Request{Command: "storage.auto", ConfigPath: fixture.configDir, Class: "reviewed"})
	if exit != contract.ExitRefusal || envelope.OK {
		t.Fatalf("exit=%d envelope=%+v", exit, envelope)
	}
	if len(envelope.Errors) != 1 || envelope.Errors[0].Code != "auto_class_not_eligible" {
		t.Fatalf("errors=%+v", envelope.Errors)
	}
	if after := appSnapshot(t, fixture.targets); after != beforeTargets {
		t.Fatalf("named review class mutated auto targets")
	}
	if after := appSnapshot(t, reviewRoot); after != beforeReview {
		t.Fatalf("named review class mutated review targets")
	}
}

func TestWorktreeAutoMissingClaim(t *testing.T) {
	name, class := worktreeAutoMissingClaim(&config.Storage{Classes: map[string]config.Class{
		"trees": {Handler: "worktree_reclaim", Eligibility: "auto"},
	}})
	if name != "trees" || class.Handler != "worktree_reclaim" {
		t.Fatalf("missing claim not detected: name=%q class=%+v", name, class)
	}
	name, _ = worktreeAutoMissingClaim(&config.Storage{Classes: map[string]config.Class{
		"trees": {Handler: "worktree_reclaim", Eligibility: "auto", ActiveClaim: &config.ActiveClaim{Document: "/var/lib/claims.json"}},
		"trash": {Handler: "bounded_tree", Eligibility: "auto"},
	}})
	if name != "" {
		t.Fatalf("declared claim still refused: %q", name)
	}
}

func TestStorageAutoMakesBoundedProgressAcrossTruncatedPlans(t *testing.T) {
	fixture := newApplyFixture(t)
	rewriteAutomaticMaxItems(t, fixture, 3)
	rewriteCoverageForDrain(t, fixture)
	app := fixture.mutatingApp()
	provisionApplyLock(t)
	before := appSnapshot(t, fixture.targets)

	var previousBacklog int
	for run := 0; run < 8; run++ {
		envelope, exit := app.Run(Request{Command: "storage.auto", ConfigPath: fixture.configDir})
		if exit != contract.ExitOK {
			t.Fatalf("run %d exit=%d envelope=%+v", run, exit, envelope)
		}
		result := autoResultOf(t, envelope)
		assertAutoResultMatchesSchema(t, result)
		if run == 0 {
			if result.Plan.Batch == nil || !result.Plan.Batch.SourceProjectionTruncated {
				t.Fatalf("first run did not carry source truncation evidence: %+v", result.Plan.Batch)
			}
			if result.Plan.Limits.Truncated {
				t.Fatalf("an independently complete batch remained marked truncated: %+v", result.Plan.Limits)
			}
			if !envelope.Limits.Limited || envelope.Limits.Reason == nil || *envelope.Limits.Reason != "max_action_items" {
				t.Fatalf("top-level limits did not report the remaining backlog: %+v", envelope.Limits)
			}
			for name, progress := range result.Plan.Batch.Classes {
				if got := result.Eligibility[name].BlockingReasons["max_action_items"]; got != progress.DeferredCandidates {
					t.Fatalf("receipt lost budget deferrals for %s: got %d, want %d", name, got, progress.DeferredCandidates)
				}
			}
			previousBacklog = result.Plan.Batch.DeferredCandidates
		} else if result.Plan.Batch != nil {
			if result.Plan.Batch.DeferredCandidates >= previousBacklog {
				t.Fatalf("run %d backlog did not shrink: previous=%d current=%d", run, previousBacklog, result.Plan.Batch.DeferredCandidates)
			}
			previousBacklog = result.Plan.Batch.DeferredCandidates
		}
		if result.Summary.Applied == 0 && result.Plan.Batch != nil {
			t.Fatalf("run %d advertised a bounded batch but made no progress: %+v", run, result.Summary)
		}
		entries, err := os.ReadDir(fixture.targets)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) == 0 {
			break
		}
		if run == 7 {
			t.Fatalf("bounded auto did not drain the fixture; snapshot=%s", appSnapshot(t, fixture.targets))
		}
	}
	entries, err := os.ReadDir(fixture.targets)
	if err != nil {
		t.Fatal(err)
	}
	if after := appSnapshot(t, fixture.targets); after == before || len(entries) != 0 {
		t.Fatalf("bounded auto did not drain the tree\nbefore=%s\nafter=%s entries=%d", before, after, len(entries))
	}
}

func TestStorageAutoEmitsPlanArtifactAndOutcomes(t *testing.T) {
	fixture := newApplyFixture(t)
	app := fixture.mutatingApp()
	provisionApplyLock(t)

	envelope, exit := app.Run(Request{Command: "storage.auto", ConfigPath: fixture.configDir})
	if exit != contract.ExitOK {
		t.Fatalf("exit=%d envelope=%+v", exit, envelope)
	}
	result := autoResultOf(t, envelope)
	assertAutoResultMatchesSchema(t, result)
	if result.PlanOrigin != inProcessPlanOrigin || result.Plan.Digest == "" || len(result.Plan.Actions) == 0 {
		t.Fatalf("plan artifact missing: origin=%q digest=%q actions=%d", result.PlanOrigin, result.Plan.Digest, len(result.Plan.Actions))
	}
	if len(result.Actions) != len(result.Plan.Actions) {
		t.Fatalf("outcomes=%d plan actions=%d", len(result.Actions), len(result.Plan.Actions))
	}
	if result.Summary.Applied == 0 || !result.Mutated {
		t.Fatalf("expected a mutating run: %+v", result.Summary)
	}
	if envelope.SideEffectClass != "local_operational_write" {
		t.Fatalf("side_effect_class=%q", envelope.SideEffectClass)
	}
}

func TestStorageAutoDoesNotReadStdin(t *testing.T) {
	fixture := newApplyFixture(t)
	app := fixture.mutatingApp()
	provisionApplyLock(t)

	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	original := os.Stdin
	os.Stdin = reader
	defer func() {
		os.Stdin = original
		_ = reader.Close()
	}()

	envelope, exit := app.Run(Request{Command: "storage.auto", ConfigPath: fixture.configDir})
	if exit != contract.ExitOK {
		t.Fatalf("closed stdin made auto fail: exit=%d envelope=%+v", exit, envelope)
	}
}

func TestStorageAutoIneffectiveReclaim(t *testing.T) {
	fixture := newApplyFixture(t)
	low := int64(1)
	app := fixture.mutatingApp()
	app.Storage.(*supportedApplyStorage).freeBytes = &low
	provisionApplyLock(t)

	envelope, exit := app.Run(Request{Command: "storage.auto", ConfigPath: fixture.configDir})
	if exit != contract.ExitPartial || len(envelope.Errors) != 1 || envelope.Errors[0].Code != "ineffective_reclaim" {
		t.Fatalf("exit=%d envelope=%+v", exit, envelope)
	}
	result := autoResultOf(t, envelope)
	if result.Effectiveness.Effective {
		t.Fatalf("effectiveness=%+v", result.Effectiveness)
	}
}

func TestStorageAutoCapabilityUnavailableRefusesWithEvidence(t *testing.T) {
	fixture := newApplyFixture(t)
	app := fixture.mutatingApp()
	app.Storage = &unavailableApplyStorage{}
	provisionApplyLock(t)
	before := appSnapshot(t, fixture.targets)

	envelope, exit := app.Run(Request{Command: "storage.auto", ConfigPath: fixture.configDir})
	if exit != contract.ExitRefusal {
		t.Fatalf("exit=%d envelope=%+v", exit, envelope)
	}
	if len(envelope.Errors) != 1 || envelope.Errors[0].Code != "apply_refused" {
		t.Fatalf("errors=%+v", envelope.Errors)
	}
	if envelope.Errors[0].Details["capability"] == nil {
		t.Fatalf("capability evidence missing from errors: %+v", envelope.Errors[0].Details)
	}
	result := autoResultOf(t, envelope)
	assertAutoResultMatchesSchema(t, result)
	if result.CapabilityEvidence.Name != "class_apply" || result.CapabilityEvidence.Status == "supported" || result.CapabilityEvidence.Executable {
		t.Fatalf("capability_evidence=%+v", result.CapabilityEvidence)
	}
	if result.Mutated {
		t.Fatal("unavailable capability mutated the host")
	}
	if after := appSnapshot(t, fixture.root); strings.Contains(after, ".plist") || strings.Contains(after, ".service") {
		t.Fatalf("auto wrote a supervisor unit:\n%s", after)
	}
	if after := appSnapshot(t, fixture.targets); after != before {
		t.Fatalf("capability refusal mutated targets")
	}
}

func TestStorageAutoHoldsLockDuringPlanning(t *testing.T) {
	fixture := newApplyFixture(t)
	app := fixture.mutatingApp()
	provisionApplyLock(t)
	storage := &lockHeldDuringObserveStorage{supportedApplyStorage: app.Storage.(*supportedApplyStorage)}
	app.Storage = storage

	envelope, exit := app.Run(Request{Command: "storage.auto", ConfigPath: fixture.configDir})
	if exit != contract.ExitOK {
		t.Fatalf("exit=%d envelope=%+v", exit, envelope)
	}
	if !storage.heldDuringObserve {
		t.Fatal("exclusive class lock was not held while auto planned")
	}
}

func TestStorageAutoDoesNotWriteSupervisorUnits(t *testing.T) {
	fixture := newApplyFixture(t)
	app := fixture.mutatingApp()
	provisionApplyLock(t)
	home := filepath.Join(fixture.root, "home")
	before := appSnapshot(t, home)

	if _, exit := app.Run(Request{Command: "storage.auto", ConfigPath: fixture.configDir}); exit != contract.ExitOK {
		t.Fatalf("exit=%d", exit)
	}
	after := appSnapshot(t, home)
	if strings.Contains(after, ".plist") || strings.Contains(after, ".service") || strings.Contains(after, "LaunchAgents") {
		t.Fatalf("auto wrote a supervisor unit\nbefore=%s\nafter=%s", before, after)
	}
}

func TestStorageAutoContinuesWhenOneAutoClassHasAMissingRoot(t *testing.T) {
	fixture := newApplyFixture(t)
	missingRoot := filepath.Join(fixture.root, "missing-root-never-created")
	healthy := classJSON(t, fixture.targets, "auto", 4)
	broken := classJSON(t, missingRoot, "auto", 1)
	writeCommittedStorageConfig(t, fixture, 500, fmt.Sprintf(`"targets":%s,"broken-roots":%s`, healthy, broken))
	app := fixture.mutatingApp()
	provisionApplyLock(t)
	beforeMissing, err := os.Lstat(missingRoot)
	if err == nil {
		t.Fatalf("fixture mkdir'd the missing root: %+v", beforeMissing)
	}

	envelope, exit := app.Run(Request{Command: "storage.auto", ConfigPath: fixture.configDir})
	if exit != contract.ExitPartial || envelope.OK {
		t.Fatalf("missing-root class aborted the tick or reported complete success: exit=%d ok=%v envelope=%+v", exit, envelope.OK, envelope)
	}
	if !envelopeNamesClass(envelope, "broken-roots") {
		t.Fatalf("envelope did not name the failed class: errors=%+v", envelope.Errors)
	}
	result := autoResultOf(t, envelope)
	assertAutoResultMatchesSchema(t, result)
	if stringSliceContains(result.Plan.StorageClasses, "broken-roots") {
		t.Fatalf("unplannable class was planned: %v", result.Plan.StorageClasses)
	}
	if !stringSliceContains(result.Plan.StorageClasses, "targets") {
		t.Fatalf("healthy class missing from plan: %v", result.Plan.StorageClasses)
	}
	if result.Summary.Applied == 0 {
		t.Fatalf("healthy class was not applied: %+v", result.Summary)
	}
	if result.Maintenance == nil || result.Maintenance.Last.BacklogKnown {
		t.Fatalf("subset plan claimed whole-host backlog coverage: %+v", result.Maintenance)
	}
	store, err := maintenance.DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	persisted, err := store.Read()
	if err != nil || persisted.Last.BacklogKnown {
		t.Fatalf("persisted incomplete coverage as known: %+v, %v", persisted, err)
	}
	for _, name := range []string{"keep", "gone", "swapped", "blocked"} {
		if _, err := os.Lstat(filepath.Join(fixture.targets, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("healthy class candidate %s still present: %v", name, err)
		}
	}
	if _, err := os.Lstat(missingRoot); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("auto created the missing root: %v", err)
	}

	named := fixture.mutatingApp()
	namedEnvelope, namedExit := named.Run(Request{Command: "storage.auto", ConfigPath: fixture.configDir, Class: "broken-roots"})
	if namedExit != contract.ExitRefusal || namedEnvelope.OK {
		t.Fatalf("named missing-root class: exit=%d envelope=%+v", namedExit, namedEnvelope)
	}
}

func envelopeNamesClass(envelope contract.Envelope, class string) bool {
	for _, message := range envelope.Errors {
		if message.Code != "storage_class_not_plannable" {
			continue
		}
		if message.Details["class"] == class {
			return true
		}
	}
	return false
}

func TestStorageAutoNoEligibleClasses(t *testing.T) {
	fixture := newApplyFixture(t)
	rewriteClassEligibility(t, fixture, "targets", "review")
	app := fixture.mutatingApp()
	provisionApplyLock(t)
	before := appSnapshot(t, fixture.targets)

	envelope, exit := app.Run(Request{Command: "storage.auto", ConfigPath: fixture.configDir})
	if exit != contract.ExitRefusal || len(envelope.Errors) != 1 || envelope.Errors[0].Code != "auto_no_eligible_classes" {
		t.Fatalf("exit=%d envelope=%+v", exit, envelope)
	}
	if after := appSnapshot(t, fixture.targets); after != before {
		t.Fatalf("no-eligible auto mutated the tree")
	}
}

func autoResultOf(t *testing.T, envelope contract.Envelope) autoResult {
	t.Helper()
	result, ok := envelope.Result.(autoResult)
	if !ok {
		t.Fatalf("result is %T", envelope.Result)
	}
	return result
}

func assertAutoResultMatchesSchema(t *testing.T, result autoResult) {
	t.Helper()
	validator, err := schema.NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if findings := validator.ValidateJSON(autoResultID, data); len(findings) != 0 {
		t.Fatalf("auto result violates schema: %s\n%s", strings.Join(findings, "\n"), data)
	}
}

type lockHeldDuringObserveStorage struct {
	*supportedApplyStorage
	heldDuringObserve bool
}

func (s *lockHeldDuringObserveStorage) Observe() (model.Observation, error) {
	_, err := lock.AcquireExclusive("storage")
	s.heldDuringObserve = errors.Is(err, lock.ErrLockHeld)
	return s.supportedApplyStorage.Observe()
}

func newMixedEligibilityFixture(t *testing.T) (*applyFixture, string) {
	t.Helper()
	fixture := newApplyFixture(t)
	reviewRoot := filepath.Join(fixture.root, "review-targets")
	if err := os.MkdirAll(filepath.Join(reviewRoot, "keep-review"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(reviewRoot, "keep-review", "leaf"), []byte("review-payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	autoClass := classJSON(t, fixture.targets, "auto", 4)
	reviewClass := classJSON(t, reviewRoot, "review", 1)
	writeCommittedStorageConfig(t, fixture, 500, fmt.Sprintf(`"targets":%s,"reviewed":%s`, autoClass, reviewClass))
	return fixture, reviewRoot
}

func classJSON(t *testing.T, root, eligibility string, coverage int) string {
	t.Helper()
	return fmt.Sprintf(`{"eligibility":%q,"handler":"bounded_tree","handler_parameters":{"discovery":{"mode":"bounded"},"sub_actions":[]},`+
		`"roots":[{"path":%q,"max_depth":1,"all_children":true,"exclude_names":[]}],"name_globs":[],"protect_markers":[],"disposable_markers":[],`+
		`"sentinels":{},"require_sentinels":[],"age":{"source":"self","min_age_hours":0,"exclude_globs":[]},"exact_pins":[],`+
		`"coverage":{"min_discovered_items":%d,"min_matched_items":%d},"description":%q}`, eligibility, root, coverage, coverage, eligibility+" fixture")
}

func writeCommittedStorageConfig(t *testing.T, fixture *applyFixture, maxItems int, classes string) {
	t.Helper()
	contents := fmt.Sprintf(`{"schema_version":"2.0","host_id":%q,"reviewed_at":%q,"valid_until":%q,`+
		`"headroom":{"warn_free_gib":300,"critical_free_gib":150,"protected_reserve_gib":150,"growth_warn_gib_per_hour":100},`+
		`"plans":{"max_age_minutes":30},"automatic":{"max_items":%d,"max_bytes_gib":200},"classes":{%s}}`,
		fixture.hostID, fixture.now.Add(-time.Hour).Format(time.RFC3339), fixture.now.Add(time.Hour).Format(time.RFC3339), maxItems, classes)
	appWriteConfig(t, fixture.configDir, contents)
	commitFixtureConfig(t, fixture.configDir)
}

func rewriteAutomaticMaxItems(t *testing.T, fixture *applyFixture, maxItems int) {
	t.Helper()
	writeCommittedStorageConfig(t, fixture, maxItems, fmt.Sprintf(`"targets":%s`, classJSON(t, fixture.targets, "auto", 4)))
}

func rewriteCoverageForDrain(t *testing.T, fixture *applyFixture) {
	t.Helper()
	path := filepath.Join(fixture.configDir, "storage", "ephemeral.yaml")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	from := `"coverage":{"min_discovered_items":4,"min_matched_items":4}`
	to := `"coverage":{"min_discovered_items":0,"allow_no_matches":{"reason":"bounded progress drain fixture","expires_at":"2099-01-01T00:00:00Z"}}`
	updated := strings.Replace(string(data), from, to, 1)
	if updated == string(data) {
		t.Fatalf("coverage fixture marker not found in %s", path)
	}
	if err := os.WriteFile(path, []byte(updated), 0o600); err != nil {
		t.Fatal(err)
	}
	commitFixtureConfig(t, fixture.configDir)
}

func rewriteClassEligibility(t *testing.T, fixture *applyFixture, name, eligibility string) {
	t.Helper()
	writeCommittedStorageConfig(t, fixture, 500, fmt.Sprintf(`%q:%s`, name, classJSON(t, fixture.targets, eligibility, 4)))
}

func commitFixtureConfig(t *testing.T, root string) {
	t.Helper()
	for _, args := range [][]string{{"add", "."}, {"-c", "user.name=hostctl-test", "-c", "user.email=hostctl@example.invalid", "commit", "-qm", "auto fixture"}} {
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
}

func TestScopedAutoReleasesLockWithoutClaimingScheduledSuccess(t *testing.T) {
	fixture, _ := newMixedEligibilityFixture(t)
	a := fixture.mutatingApp()
	provisionApplyLock(t)
	envelope, exit := a.Run(Request{Command: "storage.auto", ConfigPath: fixture.configDir, Class: "targets"})
	if exit != contract.ExitOK {
		t.Fatal(exit, envelope.Errors)
	}
	if autoResultOf(t, envelope).Lock.Acquired {
		t.Fatal("reported a retained lock after scoped auto returned")
	}
	held, err := lock.AcquireExclusive("storage")
	if err != nil {
		t.Fatal("scoped run retained lock", err)
	}
	held.Close()
	store, err := maintenance.DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Read(); !os.IsNotExist(err) {
		t.Fatal("scoped run created whole-host freshness", err)
	}
}

func TestPlanningUsesCompleteSuppliedEvaluationWithoutRediscovery(t *testing.T) {
	fixture, _ := newMixedEligibilityFixture(t)
	source := config.Resolve(fixture.configDir, &fixture.hostID, fixture.now)
	storage, err := scopedStorage(source.Storage, "targets")
	if err != nil {
		t.Fatal(err)
	}
	reports := evaluateClassesContext(context.Background(), storage, fixture.now, nil)
	before := reports["targets"].MatchedCandidates
	late := filepath.Join(fixture.targets, "late-candidate")
	if err := os.Mkdir(late, 0700); err != nil {
		t.Fatal(err)
	}
	input := storageplan.BuildInput{HostID: fixture.hostID, AdapterID: "storage/darwin-apfs", AdapterVersion: "0.1.0", HostctlVersion: Version, Now: fixture.now, Source: source.Identity, Storage: storage, Reports: reports}
	frozen := projectStoragePlan(input, nil)
	if frozen.Err != nil || !frozen.Available || frozen.Reports["targets"].MatchedCandidates != before {
		t.Fatalf("frozen projection: %+v", frozen)
	}
	input.Reports = nil
	fresh := projectStoragePlan(input, nil)
	if fresh.Reports["targets"].MatchedCandidates != before+1 {
		t.Fatalf("fixture did not distinguish rediscovery: %+v", fresh.Reports)
	}
	input.Reports = map[string]storageeval.Report{}
	if missing := projectStoragePlan(input, nil); missing.Err == nil || missing.Available {
		t.Fatalf("missing report accepted: %+v", missing)
	}
	input.Reports = map[string]storageeval.Report{"targets": {Name: "different-class", State: "healthy"}}
	if mismatched := projectStoragePlan(input, nil); mismatched.Err == nil || mismatched.Available {
		t.Fatalf("mismatched report accepted: %+v", mismatched)
	}
}

func TestStorageAutoEstimatedMeasurementsMatchSchemaAndDiscloseSummaryBasis(t *testing.T) {
	for _, observed := range []int64{0, 8 << 20} {
		t.Run(fmt.Sprint(observed), func(t *testing.T) {
			fixture, _ := newMixedEligibilityFixture(t)
			app := fixture.mutatingApp()
			provisionApplyLock(t)
			for _, name := range []string{"keep", "gone", "swapped", "blocked"} {
				for _, file := range []string{"leaf", "second"} {
					if err := os.WriteFile(filepath.Join(fixture.targets, name, file), []byte(strings.Repeat("x", 1<<20)), 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			free := int64(500 << 30)
			app.Storage.(*supportedApplyStorage).freeBytes = &free
			calls := 0
			app.ApplyMeasure = func(ctx context.Context, path string, _ os.FileInfo, unit bool) (int64, error) {
				if !unit {
					t.Fatal("expected directory-unit accounting")
				}
				calls++
				if calls == 4 {
					free += observed
				}
				// Exercise mixed complete counts and real typed overflow, rather than
				// constructing an estimated result after the fact.
				bound := 1
				if calls%2 == 0 {
					bound = 10
				}
				return boundedfs.Measure(ctx, path, bound)
			}
			envelope, exit := app.Run(Request{Command: "storage.auto", ConfigPath: fixture.configDir})
			if exit != contract.ExitOK {
				t.Fatalf("exit=%d envelope=%+v", exit, envelope)
			}
			result := autoResultOf(t, envelope)
			assertAutoResultMatchesSchema(t, result)
			if result.Summary.Applied != 4 || result.Summary.EstimatedMeasurements != 2 || result.Summary.MeasuredBytes != 6<<20 {
				t.Fatalf("summary lost lower-bound basis: %+v", result.Summary)
			}
			estimated := 0
			for _, action := range result.Actions {
				if action.MeasurementEstimated {
					estimated++
				}
			}
			if estimated != result.Summary.EstimatedMeasurements {
				t.Fatalf("action/summary disagreement: %+v", result)
			}
			warnings := 0
			for _, warning := range envelope.Warnings {
				if warning.Code != "reclaim_measurement_divergence" {
					continue
				}
				warnings++
				if !strings.Contains(warning.Message, "estimated lower bound") || warning.Details["estimated_measurements"] != 2 {
					t.Fatalf("warning presented estimate as complete: %+v", warning)
				}
			}
			if (observed == 0 && warnings != 1) || (observed > 0 && warnings != 0) {
				t.Fatalf("lower-bound divergence warnings=%d observed=%d", warnings, observed)
			}
		})
	}
}

func TestStorageAutoMeasurementOverflowDefersOnlyOversizedSibling(t *testing.T) {
	fixture, _ := newMixedEligibilityFixture(t)
	app := fixture.mutatingApp()
	provisionApplyLock(t)
	oversized := filepath.Join(fixture.targets, "keep")
	for _, name := range []string{"extra-one", "extra-two"} {
		if err := os.WriteFile(filepath.Join(oversized, name), []byte("kept"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	// Lower only accounting's bound. Discovery, admission and final safety
	// gates remain real and unchanged; three other siblings fit completely.
	app.PlanMeasure = func(ctx context.Context, path string) (int64, error) {
		return boundedfs.Measure(ctx, path, 2)
	}
	for run, wantApplied := range []int{3, 0} {
		if run == 1 {
			// The blocked candidate remains, and a newly eligible sibling must still
			// be reclaimable on the next run rather than starving behind it.
			normal := filepath.Join(fixture.targets, "new-sibling")
			if err := os.Mkdir(normal, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(normal, "leaf"), []byte("new"), 0600); err != nil {
				t.Fatal(err)
			}
			rewriteCoverageForDrain(t, fixture)
			wantApplied = 1
		}
		envelope, exit := app.Run(Request{Command: "storage.auto", ConfigPath: fixture.configDir, Class: "targets"})
		if exit != contract.ExitOK || !envelope.OK {
			t.Fatalf("run %d blocked siblings: exit=%d envelope=%+v", run, exit, envelope)
		}
		result := autoResultOf(t, envelope)
		assertAutoResultMatchesSchema(t, result)
		reason := storageplan.CandidateMeasurementOverflow
		if result.Summary.Applied != wantApplied || result.Plan.Batch == nil || result.Plan.Batch.DeferredCandidates != 1 || !stringSliceContains(result.Plan.Batch.StopReasons, reason) {
			t.Fatalf("run %d lost progress/deferral: %+v", run, result)
		}
		if result.Plan.ClassCounts["targets"].DeferredReasons[reason] != 1 {
			t.Fatalf("missing blocker count: %+v", result.Plan.ClassCounts)
		}
		if envelope.Limits.Reason == nil || !strings.Contains(*envelope.Limits.Reason, reason) {
			t.Fatalf("missing envelope limit: %+v", envelope.Limits)
		}
		if result.Maintenance == nil || result.Maintenance.Last.Details == nil || result.Maintenance.Last.Details.GateReasons[reason] != 1 || result.Maintenance.Last.Details.Skipped != 1 {
			t.Fatalf("receipt lost overflow blocker: %+v", result.Maintenance)
		}
		if result.Maintenance.Last.Assess().Retention != "budget_deferred" {
			t.Fatalf("overflow misclassified: %+v", result.Maintenance.Last.Assess())
		}
		for _, action := range result.Actions {
			if action.Path == oversized {
				t.Fatal("incompletely sized tree reached apply")
			}
		}
		if b, err := os.ReadFile(filepath.Join(oversized, "extra-one")); err != nil || string(b) != "kept" {
			t.Fatalf("overflow candidate changed: %q %v", b, err)
		}
		for _, name := range []string{"gone", "swapped", "blocked", "new-sibling"} {
			if _, err := os.Stat(filepath.Join(fixture.targets, name)); !os.IsNotExist(err) {
				t.Fatalf("normal sibling %s remains: %v", name, err)
			}
		}
	}
}

func TestStorageAutoStickyExclusionsRestoreFreshness(t *testing.T) {
	f := newApplyFixture(t)
	a := f.mutatingApp()
	provisionApplyLock(t)
	for _, name := range []string{"keep", "gone", "swapped", "blocked"} {
		path := filepath.Join(f.targets, name)
		if err := os.RemoveAll(path); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("payload"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(f.targets, os.ModeSticky|0777); err != nil {
		t.Fatal(err)
	}
	store, err := maintenance.DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	held, err := lock.AcquireExclusive("storage")
	if err != nil {
		t.Fatal(err)
	}
	before := f.now.Add(-time.Hour)
	if err := store.Begin(held, "previous", "digest", before); err != nil {
		t.Fatal(err)
	}
	previous, err := store.Finish(held, "previous", maintenance.Completion{ExitCode: contract.ExitOperational}, before)
	held.Close()
	if err != nil || previous.ConsecutiveFailures != 1 {
		t.Fatal(previous, err)
	}
	a.planEffectiveUID = func() int { return os.Geteuid() + 1 }
	request := Request{Command: "storage.auto", ConfigPath: f.configDir}
	envelope, exit := a.Run(request)
	if exit != contract.ExitOK {
		t.Fatal(exit, envelope.Errors)
	}
	result := autoResultOf(t, envelope)
	assertAutoResultMatchesSchema(t, result)
	counts := result.Plan.ClassCounts["targets"]
	if item := result.Eligibility["targets"]; item.Eligible != 0 || item.BlockingReasons["sticky_directory_ownership"] != 4 {
		t.Fatalf("eligibility=%+v", item)
	}
	if counts.AdmissionRejections["sticky_directory_ownership"] != 4 || counts.EligibleCandidates != 0 || len(result.Plan.Actions) != 0 || len(result.Actions) != 0 {
		t.Fatalf("counts=%+v actions=%+v", counts, result.Actions)
	}
	state, err := store.Read()
	if err != nil || state.LastSuccessAt != f.now.UTC().Format(time.RFC3339Nano) || state.ConsecutiveFailures != 0 {
		t.Fatal(state, err)
	}
}

func TestStorageAutoUnexpectedUnlinkFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory write permissions")
	}
	f := newApplyFixture(t)
	a := f.mutatingApp()
	provisionApplyLock(t)
	path := filepath.Join(f.targets, "blocked")
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("payload"), 0600); err != nil {
		t.Fatal(err)
	}
	a.ApplyRemove = func(path string) error {
		if err := os.Chmod(f.targets, 0555); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(f.targets, 0755)
		return os.Remove(path)
	}
	envelope, exit := a.Run(Request{Command: "storage.auto", ConfigPath: f.configDir})
	if exit != contract.ExitPartial {
		t.Fatal(exit, envelope.Errors)
	}
	result := autoResultOf(t, envelope)
	for _, action := range result.Actions {
		if action.Path == path && action.Result == "failed" && result.Summary.Failed == 1 {
			return
		}
	}
	t.Fatal(result.Actions)
}

func TestStickyAdmissionEnforcesEligibleFloor(t *testing.T) {
	f := newApplyFixture(t)
	a := f.mutatingApp()
	provisionApplyLock(t)
	a.planEffectiveUID = func() int { return os.Geteuid() + 1 }
	if err := os.Chmod(f.targets, os.ModeSticky|0777); err != nil {
		t.Fatal(err)
	}
	class := strings.Replace(classJSON(t, f.targets, "auto", 4), `"coverage":{`, `"coverage":{"min_eligible_items":1,`, 1)
	writeCommittedStorageConfig(t, f, 500, `"targets":`+class)
	for _, command := range []string{"storage.plan", "storage.auto"} {
		envelope, exit := a.Run(Request{Command: command, ConfigPath: f.configDir})
		if exit != contract.ExitRefusal || len(envelope.Errors) != 1 || envelope.Errors[0].Code != "storage_class_not_plannable" {
			t.Fatalf("%s exit=%d errors=%+v", command, exit, envelope.Errors)
		}
		report := envelope.Errors[0].Details["report"].(storageeval.Report)
		if report.State != "drift" || report.EligibleCandidates != 0 || report.AdmissionRejections["sticky_directory_ownership"] != 4 {
			t.Fatalf("%s report=%+v", command, report)
		}
		floors := 0
		for _, assertion := range report.Assertions {
			if assertion.Name == "min_eligible_items" {
				floors++
				if assertion.Status != "failed" || assertion.Actual != 0 || assertion.Expected != 1 {
					t.Fatal(assertion)
				}
			}
		}
		if floors != 1 {
			t.Fatal(report.Assertions)
		}
	}
}

func TestStorageAutoDrainsOversizedFlatRoot(t *testing.T) {
	if testing.Short() {
		t.Skip("creates 100001 directory entries")
	}
	fixture := newApplyFixture(t)
	// All but four entries are out of scope. Whatever the directory order,
	// at least three candidates fit before the one-entry lookahead.
	for i := 0; i < boundedfs.MaxEntries-3; i++ {
		if err := os.WriteFile(filepath.Join(fixture.targets, fmt.Sprintf("other-%d", i)), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	class := strings.Replace(classJSON(t, fixture.targets, "auto", 1), `"exclude_names":[]`, `"exclude_names":[],"exclude_globs":["other-*"]`, 1)
	app := fixture.mutatingApp()
	provisionApplyLock(t)
	req := Request{Command: "storage.auto", ConfigPath: fixture.configDir}
	recursive := strings.Replace(class, `"max_depth":1`, `"max_depth":2`, 1)
	writeCommittedStorageConfig(t, fixture, 500, fmt.Sprintf(`"targets":%s`, recursive))
	if e, exit := app.Run(req); exit != contract.ExitRefusal || len(e.Errors) == 0 || e.Errors[0].Code != "storage_class_not_plannable" {
		t.Fatalf("recursive overflow: exit=%d errors=%v", exit, e.Errors)
	}
	writeCommittedStorageConfig(t, fixture, 500, fmt.Sprintf(`"targets":%s`, class))
	e, exit := app.Run(req)
	if exit != contract.ExitOK {
		t.Fatalf("flat overflow: exit=%d errors=%v", exit, e.Errors)
	}
	result := autoResultOf(t, e)
	assertAutoResultMatchesSchema(t, result)
	root := result.Eligibility["targets"].Roots[0]
	if !e.Limits.Limited || root.DiscoveryComplete || root.Budget == nil || result.Maintenance == nil || !result.Maintenance.Last.BacklogRemaining || result.Summary.Applied < 3 {
		t.Fatalf("missing progress or backlog: root=%+v applied=%d limits=%+v", root, result.Summary.Applied, e.Limits)
	}
	entries, err := os.ReadDir(fixture.targets)
	if err != nil || len(entries) >= boundedfs.MaxEntries || len(entries) < boundedfs.MaxEntries-3 {
		t.Fatalf("after batch: %d entries, err=%v", len(entries), err)
	}
}
