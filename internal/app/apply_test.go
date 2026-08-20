package app

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hostctl/internal/contract"
	"hostctl/internal/schema"
	storageplan "hostctl/internal/storage/plan"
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

// TestStorageApplyWithoutDryRunRefusesAndPerformsNothing pins the refusal that
// keeps this milestone honest: apply never silently behaves as a dry run.
func TestStorageApplyWithoutDryRunRefusesAndPerformsNothing(t *testing.T) {
	fixture := newApplyFixture(t)
	planPath := fixture.freezePlan(t)

	before := appSnapshot(t, fixture.root)
	envelope, exit := fixture.app().Run(Request{Command: "storage.apply", ConfigPath: fixture.configDir, PlanPath: planPath})
	if exit != contract.ExitRefusal {
		t.Fatalf("exit=%d want %d envelope=%+v", exit, contract.ExitRefusal, envelope)
	}
	if envelope.OK || envelope.Result != nil {
		t.Fatalf("refusal carried ok=%v result=%+v", envelope.OK, envelope.Result)
	}
	if len(envelope.Errors) != 1 || envelope.Errors[0].Code != "apply_not_implemented" {
		t.Fatalf("errors=%+v", envelope.Errors)
	}
	// SPEC §8: the class is declared by the command shape. The caller asked for
	// the mutating command, and the envelope says so even though it refused.
	if envelope.SideEffectClass != "local_operational_write" {
		t.Fatalf("side_effect_class=%q", envelope.SideEffectClass)
	}
	if len(envelope.NextActions) != 1 || envelope.NextActions[0].Code != "next_storage_apply_dry_run" {
		t.Fatalf("next_actions=%+v", envelope.NextActions)
	}
	if after := appSnapshot(t, fixture.root); after != before {
		t.Fatalf("refusal mutated the tree\nbefore=%s\nafter=%s", before, after)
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
	if err := os.RemoveAll(filepath.Join(fixture.targets, "gone")); err != nil {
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
	if err := os.RemoveAll(blocked); err != nil {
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
		decisions[filepath.Base(filepath.Dir(action.Path))+"/"+filepath.Base(action.Path)] = action.Decision
		if strings.TrimSpace(action.Reason) == "" {
			t.Errorf("action %d carries no reason", action.Index)
		}
	}
	for key, want := range map[string]string{
		"keep/leaf":    "act",
		"targets/keep": "act",
		"targets/gone": "already_absent",
		"gone/leaf":    "already_absent",
		"swapped/leaf": "skip_gate",
		"blocked/leaf": "indeterminate",
		// The planned directory is now a symlink. apply never follows one, so
		// this is a gate skip rather than a deletion of whatever it points at.
		"targets/blocked": "skip_gate",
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
	if result.Summary.Indeterminate != 1 || result.Summary.SkipGate != 2 || result.Summary.AlreadyAbsent != 2 {
		t.Fatalf("summary=%+v", result.Summary)
	}
	if !result.Summary.WouldAct {
		t.Fatalf("summary=%+v", result.Summary)
	}
	if want := actOnlyBytes(t, result); result.Summary.WouldReclaimBytes != want {
		t.Fatalf("would_reclaim_bytes=%d want %d (act actions only)", result.Summary.WouldReclaimBytes, want)
	}
	if result.Journal.WouldAppend != true || result.Journal.Exists {
		t.Fatalf("journal=%+v", result.Journal)
	}
	if !result.Lock.WouldAcquire || result.Lock.State != "absent" {
		t.Fatalf("lock=%+v", result.Lock)
	}
	// The capability a mutating apply needs is unavailable in this milestone, and
	// the dry run says so rather than letting its own success imply otherwise.
	if len(envelope.Warnings) != 1 || envelope.Warnings[0].Code != "apply_capability_unavailable" {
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
	// Every blocker at once, not just the first one an operator would hit.
	for _, want := range []string{"class_lock_not_provisioned", "class_apply_unavailable"} {
		if !blockerListed(unprovisioned.Blockers, want) {
			t.Errorf("blockers did not name %s: %v", want, unprovisioned.Blockers)
		}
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

// actOnlyBytes recomputes the reclaim total the way the summary must: the
// planned size of the act actions, and nothing else.
func actOnlyBytes(t *testing.T, result applyResult) int64 {
	t.Helper()
	total := int64(0)
	for _, action := range result.Actions {
		if action.Decision != "act" {
			continue
		}
		info, err := os.Lstat(action.Path)
		if err != nil {
			t.Fatalf("act action %s could not be sized: %v", action.Path, err)
		}
		total += info.Size()
	}
	return total
}

func blockerListed(blockers []string, want string) bool {
	for _, blocker := range blockers {
		if blocker == want {
			return true
		}
	}
	return false
}
