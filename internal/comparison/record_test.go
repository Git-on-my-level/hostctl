package comparison

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/schema"
)

// scriptedRunner replaces every command the recorder would run.
//
// No test in this package touches the real host: not hostctl, not a reaper, not
// a filesystem outside t.TempDir(). A harness that proves parity by running the
// thing it is testing proves nothing about the recording.
type scriptedRunner struct {
	t         *testing.T
	responses map[string][]CommandResult
	calls     []string
}

func (s *scriptedRunner) run(argv []string, _ time.Duration) CommandResult {
	key := strings.Join(argv, " ")
	s.calls = append(s.calls, key)
	queue, scripted := s.responses[key]
	if !scripted {
		// git is consulted for recipe provenance, not for evidence; a clean
		// tracked answer keeps the note deterministic.
		if filepath.Base(argv[0]) == "git" {
			return CommandResult{Argv: argv}
		}
		s.t.Errorf("unscripted command: %s", key)
		return CommandResult{Argv: argv, ExitCode: 127}
	}
	result := queue[0]
	if len(queue) > 1 {
		s.responses[key] = queue[1:]
	}
	result.Argv = argv
	return result
}

const testHostID = "darwin:00000000-0000-4000-8000-000000000042"

func okEnvelope(t *testing.T, result any) []byte {
	t.Helper()
	digest := "sha256:" + strings.Repeat("ab", 32)
	commit := "9f2c0b1d4e5a6b7c8d9e0f1a2b3c4d5e6f708192"
	source := "/config/hosts/m4-air"
	document := map[string]any{
		"schema_version": "1.0",
		"ok":             true,
		"host":           map[string]any{"id": testHostID},
		"config": map[string]any{
			"state": "ready", "source": source, "digest": digest, "commit": commit,
		},
		"result": result,
	}
	data, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func inventoryResult(freeBytes, totalBytes int64) map[string]any {
	return map[string]any{
		"adapter":     map[string]any{"id": "storage/darwin-apfs", "version": "2.1.0"},
		"observed_at": "2026-08-20T12:00:00Z",
		"capacity": map[string]any{
			"kind": "apfs_container", "reference": "disk3", "uuid": nil,
			"total_bytes": totalBytes, "free_bytes": freeBytes, "used_bytes": totalBytes - freeBytes,
			"allocation_unit_bytes": 4096, "backing_pool": nil, "evidence": []any{"statfs(2)"},
		},
		"devices": []any{map[string]any{"device_identifier": "disk3s1", "uuid": nil, "name": "Macintosh HD",
			"mount_point": "/", "filesystem_type": "apfs", "used_bytes": 1}},
	}
}

func matchedSetResult(class string, matched, eligible int, matchedPaths, eligiblePaths []string) map[string]any {
	return map[string]any{
		"matched_set": map[string]any{
			"classes": []any{
				map[string]any{"name": class, "matched_candidates": matched, "eligible_candidates": eligible, "paths": append([]string{}, matchedPaths...), "matched_paths": matchedPaths, "eligible_paths": eligiblePaths},
			},
		},
	}
}

func explicitCandidateSet(class string, matched, eligible int, matchedPaths, eligiblePaths []string) CandidateSet {
	return CandidateSet{
		Class: class, MatchedCount: matched, EligibleCount: eligible,
		MatchedPaths:  PathPopulation{Paths: matchedPaths, Complete: true},
		EligiblePaths: PathPopulation{Paths: eligiblePaths, Complete: true},
	}
}

// harness builds a complete, hermetic recorder: a fake hostctl binary file to
// digest, a recipe on disk, a temp directory to snapshot, and a scripted runner.
type harness struct {
	recorder *Recorder
	runner   *scriptedRunner
	root     string
}

func newHarness(t *testing.T, inventories [][]byte, planStdout []byte, incumbentStdout []byte, freeStdout []byte) *harness {
	t.Helper()
	root := t.TempDir()
	binaryPath := filepath.Join(root, "hostctl")
	if err := os.WriteFile(binaryPath, []byte("not a real binary, but a real digest\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	snapshotRoot := filepath.Join(root, "scratch")
	if err := os.MkdirAll(filepath.Join(snapshotRoot, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(snapshotRoot, "a.tmp"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	const class = "worktree-artifacts"
	document := baseRecipe()
	document["host_id"] = testHostID
	document["hostctl_binary"] = binaryPath
	document["evidence"] = []any{
		map[string]any{"kind": "filesystem_snapshot", "description": "the scratch root, one level deep",
			"path": snapshotRoot, "method": "listing_digest", "max_depth": 1},
		map[string]any{"kind": "process_snapshot", "description": "every running process",
			"method": "command", "argv": []any{"/bin/ps", "-Ao", "pid,comm"}},
	}
	recipePath := writeRecipe(t, document)
	recipe, err := LoadRecipe(recipePath, testParsers())
	if err != nil {
		t.Fatalf("test recipe is not loadable: %v", err)
	}

	versionStdout := okEnvelope(t, map[string]any{"version": "0.3.0-m1"})
	configPath := recipe.ConfigPath
	inventoryKey := strings.Join([]string{binaryPath, "storage", "inventory", "--config", configPath, "--verbose"}, " ")
	matchedKey := strings.Join([]string{binaryPath, "storage", "inventory", "--config", configPath, "--class", class, "--matched-set", "--verbose"}, " ")

	inventoryResults := make([]CommandResult, 0, len(inventories))
	for _, stdout := range inventories {
		inventoryResults = append(inventoryResults, CommandResult{Stdout: stdout})
	}

	runner := &scriptedRunner{t: t, responses: map[string][]CommandResult{
		strings.Join([]string{binaryPath, "version", "--verbose"}, " "): {{Stdout: versionStdout}},
		inventoryKey: inventoryResults,
		matchedKey:   {{Stdout: planStdout}, {Stdout: planStdout}},
		strings.Join(recipe.Classes[0].IncumbentArgv, " "): {{Stdout: incumbentStdout}},
		strings.Join(recipe.FreeSpace.IncumbentArgv, " "):  {{Stdout: freeStdout}},
		"/bin/ps -Ao pid,comm":                             {{Stdout: []byte("  PID COMM\n    1 /sbin/launchd\n")}},
	}}

	clock := time.Date(2026, 8, 20, 12, 0, 0, 0, time.UTC)
	recorder := &Recorder{
		Recipe: recipe,
		Now: func() time.Time {
			clock = clock.Add(time.Second)
			return clock
		},
		Run:    runner.run,
		RawDir: filepath.Join(root, "bundle.raw"),
		ParseIncumbent: func(parser, class string, stdout []byte) (CandidateSet, error) {
			var set CandidateSet
			if err := json.Unmarshal(stdout, &set); err != nil {
				return CandidateSet{}, err
			}
			return set, nil
		},
		ParseFreeBytes: func(stdout []byte) (int64, error) {
			var value int64
			err := json.Unmarshal(bytes.TrimSpace(stdout), &value)
			return value, err
		},
	}
	return &harness{recorder: recorder, runner: runner, root: root}
}

func incumbentJSON(t *testing.T, set CandidateSet) []byte {
	t.Helper()
	data, err := json.Marshal(set)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// validateBundle runs the bundled schema validator exactly as
// scripts/check-bundle does, including its fail-closed keyword survey.
func validateBundle(t *testing.T, data []byte) {
	t.Helper()
	validator, err := schema.NewValidator()
	if err != nil {
		t.Fatalf("load bundled schemas: %v", err)
	}
	if findings := validator.UnsupportedKeywords(); len(findings) != 0 {
		t.Fatalf("validator cannot assert every bundled keyword: %v", findings)
	}
	if violations := validator.ValidateJSON(BundleSchemaID, data); len(violations) != 0 {
		t.Fatalf("bundle does not conform to %s:\n  %s\n\nbundle:\n%s",
			BundleSchemaID, strings.Join(violations, "\n  "), data)
	}
}

// A comparison must preserve an unknown config validity without rejecting the
// evidence bundle itself. Unknown states still fail closed.
func TestBundleValidationConfigUnavailable(t *testing.T) {
	const class = "worktree-artifacts"
	inventory := okEnvelope(t, inventoryResult(500_000_000_000, 1_000_000_000_000))
	harness := newHarness(t,
		[][]byte{inventory, inventory},
		okEnvelope(t, matchedSetResult(class, 0, 0, []string{}, []string{})),
		incumbentJSON(t, explicitCandidateSet(class, 0, 0, []string{}, []string{})),
		[]byte("500000000000\n"),
	)
	var out bytes.Buffer
	bundle, err := harness.recorder.Record(&out)
	if err != nil {
		t.Fatal(err)
	}
	validateBundle(t, out.Bytes())
	bundle.Config.State = "unavailable"
	data, err := json.Marshal(bundle)
	if err != nil {
		t.Fatal(err)
	}
	validateBundle(t, data)

	bundle.Config.State = "unknown_state"
	data, err = json.Marshal(bundle)
	if err != nil {
		t.Fatal(err)
	}
	validator, err := schema.NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	if violations := validator.ValidateJSON(BundleSchemaID, data); len(violations) == 0 {
		t.Fatal("bundle validator accepted an undeclared config state")
	}
}

// TestRecordedBundleValidatesAgainstSchema is the load-bearing test: a bundle
// this harness records must be a bundle the normative schema accepts, or every
// acceptance claim built on it is unfounded.
func TestRecordedBundleValidatesAgainstSchema(t *testing.T) {
	const class = "worktree-artifacts"
	paths := []string{"/Volumes/scratch/tmp/a", "/Volumes/scratch/tmp/b"}
	inventory := okEnvelope(t, inventoryResult(500_000_000_000, 1_000_000_000_000))
	harness := newHarness(t,
		[][]byte{inventory, inventory},
		okEnvelope(t, matchedSetResult(class, 4, 2, []string{"/Volumes/scratch/tmp/a", "/Volumes/scratch/tmp/b", "/Volumes/scratch/tmp/c", "/Volumes/scratch/tmp/d"}, paths)),
		incumbentJSON(t, explicitCandidateSet(class, 4, 2, []string{"/Volumes/scratch/tmp/a", "/Volumes/scratch/tmp/b", "/Volumes/scratch/tmp/c", "/Volumes/scratch/tmp/d"}, paths)),
		[]byte("500000000000\n"),
	)

	var out bytes.Buffer
	bundle, err := harness.recorder.Record(&out)
	if err != nil {
		t.Fatalf("Record: %v", err)
	}
	if !bundle.Complete {
		t.Errorf("complete = false; notes: %v", bundle.Notes)
	}
	validateBundle(t, out.Bytes())

	indexed := byField(t, bundle.Comparison)
	for field, want := range map[string]Finding{
		class + ".candidate_set_stable":             FindingEqual,
		class + ".matched_count":                    FindingEqual,
		class + ".matched_paths":                    FindingEqual,
		class + ".eligible_count":                   FindingEqual,
		class + ".eligible_paths":                   FindingEqual,
		class + ".incumbent_eligible_paths_covered": FindingEqual,
		class + ".hostctl_only_eligible_paths":      FindingEqual,
		"free_bytes":                                FindingEqual,
	} {
		if indexed[field].Finding != want {
			t.Errorf("%s: finding = %q, want %q", field, indexed[field].Finding, want)
		}
	}

	// Identity must come from commands that ran, not from assumptions.
	if bundle.Hostctl.Version != "0.3.0-m1" {
		t.Errorf("hostctl.version = %q", bundle.Hostctl.Version)
	}
	if !strings.HasPrefix(bundle.Hostctl.BinaryDigest, "sha256:") {
		t.Errorf("hostctl.binary_digest = %q", bundle.Hostctl.BinaryDigest)
	}
	if bundle.Adapter.ID != "storage/darwin-apfs" || bundle.Adapter.Version != "2.1.0" {
		t.Errorf("adapter = %+v", bundle.Adapter)
	}
	if bundle.Config.State != "ready" || bundle.Config.Path != "/config/hosts/m4-air" {
		t.Errorf("config = %+v", bundle.Config)
	}

	// Plan A, the incumbent, and plan B, in that order, per class.
	planKey := ""
	for _, call := range harness.runner.calls {
		if strings.Contains(call, "storage inventory") && strings.Contains(call, "--matched-set") {
			planKey = call
		}
	}
	if planKey == "" {
		t.Fatal("storage inventory --matched-set was never run")
	}
	order := []int{}
	for index, call := range harness.runner.calls {
		if call == planKey || strings.Contains(call, "reap_worktree_artifacts.py") {
			order = append(order, index)
		}
	}
	if len(order) != 3 {
		t.Fatalf("expected plan A, incumbent, plan B; got %d calls in %v", len(order), harness.runner.calls)
	}
	if harness.runner.calls[order[0]] != planKey || harness.runner.calls[order[2]] != planKey {
		t.Errorf("the incumbent dry run is not bracketed by two plans: %v", harness.runner.calls)
	}

	// Every recorded digest must be re-derivable from the sidecar.
	for _, command := range bundle.Commands {
		for _, digest := range []string{command.StdoutDigest, command.StderrDigest} {
			name := filepath.Join(harness.recorder.RawDir, strings.TrimPrefix(digest, "sha256:"))
			if _, statErr := os.Stat(name); statErr != nil {
				t.Errorf("command %v: no sidecar file for %s", command.Argv, digest)
			}
		}
	}
	for _, item := range append(append([]EvidenceItem{}, bundle.Evidence.Before...), bundle.Evidence.After...) {
		name := filepath.Join(harness.recorder.RawDir, strings.TrimPrefix(item.Digest, "sha256:"))
		if _, statErr := os.Stat(name); statErr != nil {
			t.Errorf("evidence %q: no sidecar file for %s", item.Description, item.Digest)
		}
	}

	if len(bundle.Redactions) == 0 {
		t.Error("redactions is empty, but raw output was digested rather than embedded")
	}
	joined := strings.Join(bundle.Notes, "\n")
	if !strings.Contains(joined, harness.recorder.Recipe.SourceDigest) {
		t.Error("notes do not record the recipe digest, so the tolerance cannot be shown to predate the run")
	}
	if !strings.Contains(joined, "recipe git state") {
		t.Error("notes do not record whether the recipe was committed at record time")
	}
	if !strings.Contains(joined, "bundle.raw") {
		t.Error("notes do not name the raw sidecar directory")
	}
}

// TestRecordDiscardsAWindowWhoseStructuralDigestMoved holds PLAN.md M1's rule:
// the window is discarded rather than explained after the fact, and the bundle
// is still written because a discarded window is evidence.
func TestRecordDiscardsAWindowWhoseStructuralDigestMoved(t *testing.T) {
	const class = "worktree-artifacts"
	paths := []string{"/Volumes/scratch/tmp/a"}
	before := okEnvelope(t, inventoryResult(500_000_000_000, 1_000_000_000_000))
	after := okEnvelope(t, inventoryResult(500_000_000_000, 999_999_999_999)) // total_bytes is not declared volatile
	harness := newHarness(t,
		[][]byte{before, after},
		okEnvelope(t, matchedSetResult(class, 1, 1, paths, paths)),
		incumbentJSON(t, explicitCandidateSet(class, 1, 1, paths, paths)),
		[]byte("500000000000\n"),
	)

	var out bytes.Buffer
	bundle, err := harness.recorder.Record(&out)
	if err != ErrWindowDiscarded {
		t.Fatalf("err = %v, want ErrWindowDiscarded", err)
	}
	if bundle.Complete {
		t.Error("a discarded window produced complete = true")
	}
	if out.Len() == 0 {
		t.Fatal("no bundle was written; a discarded window is evidence, not nothing")
	}
	validateBundle(t, out.Bytes())
	if !strings.Contains(strings.Join(bundle.Notes, "\n"), "discarded") {
		t.Error("notes do not say the window was discarded")
	}
}

// TestRecordIgnoresDeclaredVolatilePointers proves the quiescence check is
// structural: the counters the recipe declared volatile may move without
// discarding the window.
func TestRecordIgnoresDeclaredVolatilePointers(t *testing.T) {
	const class = "worktree-artifacts"
	paths := []string{"/Volumes/scratch/tmp/a"}
	before := okEnvelope(t, inventoryResult(500_000_000_000, 1_000_000_000_000))
	after := okEnvelope(t, inventoryResult(499_000_000_000, 1_000_000_000_000))
	harness := newHarness(t,
		[][]byte{before, after},
		okEnvelope(t, matchedSetResult(class, 1, 1, paths, paths)),
		incumbentJSON(t, explicitCandidateSet(class, 1, 1, paths, paths)),
		[]byte("500000000000\n"),
	)

	var out bytes.Buffer
	bundle, err := harness.recorder.Record(&out)
	if err != nil {
		t.Fatalf("Record: %v", err)
	}
	if !bundle.Complete {
		t.Errorf("declared-volatile movement discarded the window; notes: %v", bundle.Notes)
	}
	validateBundle(t, out.Bytes())
}

// TestRecordRefusesTheWrongHost is fail-closed on the one field a reviewer
// cannot recover from being wrong.
func TestRecordRefusesTheWrongHost(t *testing.T) {
	const class = "worktree-artifacts"
	inventory := okEnvelope(t, inventoryResult(1, 2))
	harness := newHarness(t,
		[][]byte{inventory, inventory},
		okEnvelope(t, matchedSetResult(class, 0, 0, []string{}, []string{})),
		incumbentJSON(t, CandidateSet{Class: class}),
		[]byte("1\n"),
	)
	harness.recorder.Recipe.HostID = "darwin:some-other-machine"

	var out bytes.Buffer
	if _, err := harness.recorder.Record(&out); err == nil || !strings.Contains(err.Error(), "host id mismatch") {
		t.Fatalf("err = %v, want a host id mismatch refusal", err)
	}
}

// TestRecordMarksIncompleteWhenAnEvidenceItemCannotBeCaptured proves an
// uncapturable observation shrinks nothing: the item is still emitted, the
// failure is digested, and complete goes false.
func TestRecordMarksIncompleteWhenAnEvidenceItemCannotBeCaptured(t *testing.T) {
	const class = "worktree-artifacts"
	inventory := okEnvelope(t, inventoryResult(1, 2))
	harness := newHarness(t,
		[][]byte{inventory, inventory},
		okEnvelope(t, matchedSetResult(class, 0, 0, []string{}, []string{})),
		incumbentJSON(t, explicitCandidateSet(class, 0, 0, []string{}, []string{})),
		[]byte("1\n"),
	)
	harness.runner.responses["/bin/ps -Ao pid,comm"] = []CommandResult{{ExitCode: 1, Stderr: []byte("denied\n")}}

	var out bytes.Buffer
	bundle, err := harness.recorder.Record(&out)
	if err != nil {
		t.Fatalf("Record: %v", err)
	}
	if bundle.Complete {
		t.Error("a failed evidence capture left complete = true")
	}
	if len(bundle.Evidence.Before) != 2 || len(bundle.Evidence.After) != 2 {
		t.Errorf("evidence sets shrank to %d/%d items", len(bundle.Evidence.Before), len(bundle.Evidence.After))
	}
	if !strings.Contains(bundle.Evidence.Before[1].Description, "CAPTURE FAILED") {
		t.Errorf("failed capture is not marked: %q", bundle.Evidence.Before[1].Description)
	}
	validateBundle(t, out.Bytes())
}

func TestListingDigestIsStableAndDepthBounded(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "one", "two"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "one", "two", "deep.txt"), []byte("deep"), 0o644); err != nil {
		t.Fatal(err)
	}
	shallow, shallowDigest, err := Listing(root, 1)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(shallow), "deep.txt") {
		t.Error("a depth-1 listing reached depth 2")
	}
	again, againDigest, err := Listing(root, 1)
	if err != nil {
		t.Fatal(err)
	}
	if shallowDigest != againDigest || !bytes.Equal(shallow, again) {
		t.Error("the listing digest is not stable across two reads of an unchanged tree")
	}
	deep, deepDigest, err := Listing(root, 3)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(deep), "deep.txt") {
		t.Error("a depth-3 listing did not reach depth 2")
	}
	if deepDigest == shallowDigest {
		t.Error("listings of different depths produced the same digest")
	}
}

// TestHostctlBinaryDoesNotLinkTheHarness makes PLAN.md M1's "only the external
// harness writes comparison bundles or plan files" executable: the tool being
// compared must not be able to write its own comparison.
func TestHostctlBinaryDoesNotLinkTheHarness(t *testing.T) {
	goTool, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go is not on PATH")
	}
	// Dependency identity does not depend on VCS stamping. Disabling stamping
	// keeps this gate hermetic when CI copies a primary checkout into a container
	// whose uid differs from the archive owner; Git otherwise refuses the copied
	// repository as dubious before go list can report the dependency graph.
	// Derive both package paths from this package's own import path, so a
	// module rename cannot turn the comparison below into one that never
	// matches.
	harnessPackage := reflect.TypeOf(Bundle{}).PkgPath()
	module, found := strings.CutSuffix(harnessPackage, "/internal/comparison")
	if !found {
		t.Fatalf("harness package path %q does not end in /internal/comparison", harnessPackage)
	}
	binaryPackage := module + "/cmd/hostctl"
	output, err := exec.Command(goTool, "list", "-buildvcs=false", "-deps", binaryPackage).CombinedOutput()
	if err != nil {
		t.Fatalf("go list -deps %s: %v\n%s", binaryPackage, err, output)
	}
	sawModule := false
	for _, line := range strings.Split(string(output), "\n") {
		line = strings.TrimSpace(line)
		sawModule = sawModule || strings.HasPrefix(line, module+"/")
		if line == harnessPackage {
			t.Fatalf("%s links %s: the tool being compared can write its own comparison bundle", binaryPackage, harnessPackage)
		}
	}
	if !sawModule {
		t.Fatalf("go list -deps %s named no package of module %s; the dependency graph was not observed", binaryPackage, module)
	}
}

// newStatusHarness builds a hermetic recorder for a status-only recipe: no
// classes, no free_space, one whole-host comparison. It is the M0 shape, where
// the incumbent has no per-class dry run to be bracketed by a window.
func newStatusHarness(t *testing.T, statusStdout, incumbentStdout []byte) *harness {
	t.Helper()
	root := t.TempDir()
	binaryPath := filepath.Join(root, "hostctl")
	if err := os.WriteFile(binaryPath, []byte("not a real binary, but a real digest\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	snapshotRoot := filepath.Join(root, "scratch")
	if err := os.MkdirAll(snapshotRoot, 0o755); err != nil {
		t.Fatal(err)
	}

	document := statusOnlyRecipe()
	document["milestone"] = "M0"
	document["host_id"] = testHostID
	document["hostctl_binary"] = binaryPath
	document["evidence"] = []any{
		map[string]any{"kind": "filesystem_snapshot", "description": "the scratch root, one level deep",
			"path": snapshotRoot, "method": "listing_digest", "max_depth": 1},
	}
	recipe, err := LoadRecipe(writeRecipe(t, document), testParsers())
	if err != nil {
		t.Fatalf("status-only recipe is not loadable: %v", err)
	}

	inventory := okEnvelope(t, inventoryResult(500_000_000_000, 1_000_000_000_000))
	configPath := recipe.ConfigPath
	statusArgv := append(append([]string{binaryPath}, recipe.Status.HostctlCommand...), "--config", configPath, "--all", "--verbose")
	runner := &scriptedRunner{t: t, responses: map[string][]CommandResult{
		strings.Join([]string{binaryPath, "version", "--verbose"}, " "):                                      {{Stdout: okEnvelope(t, map[string]any{"version": "0.3.0-m0"})}},
		strings.Join([]string{binaryPath, "storage", "inventory", "--config", configPath, "--verbose"}, " "): {{Stdout: inventory}},
		strings.Join(statusArgv, " "):                  {{Stdout: statusStdout}},
		strings.Join(recipe.Status.IncumbentArgv, " "): {{Stdout: incumbentStdout}},
	}}

	clock := time.Date(2026, 8, 20, 12, 0, 0, 0, time.UTC)
	recorder := &Recorder{
		Recipe: recipe,
		Now: func() time.Time {
			clock = clock.Add(time.Second)
			return clock
		},
		Run:    runner.run,
		RawDir: filepath.Join(root, "bundle.raw"),
		ParseIncumbent: func(string, string, []byte) (CandidateSet, error) {
			t.Error("a status-only recipe ran a class parser")
			return CandidateSet{}, nil
		},
		ParseFreeBytes: func([]byte) (int64, error) {
			t.Error("a status-only recipe ran the free-space parser")
			return 0, nil
		},
	}
	return &harness{recorder: recorder, runner: runner, root: root}
}

func statusResult() map[string]any {
	return map[string]any{
		"capacity": map[string]any{
			"reference":         "disk3",
			"free_bytes":        500_000_000_000,
			"device_membership": []any{"disk3s1", "disk3s5"},
		},
		"growth": map[string]any{"bytes_per_hour": 2_147_483_648},
	}
}

// TestRecordStatusOnlyRun is the end-to-end M0 shape: a recipe with neither
// classes nor free_space still records a bundle the normative schema accepts,
// with both status commands in commands[] under the right actors.
func TestRecordStatusOnlyRun(t *testing.T) {
	incumbent, err := json.Marshal(map[string]any{
		"reference":           "disk3",
		"free_bytes":          500_000_000_001,
		"growth_gib_per_hour": 2,
		"volumes":             []any{"Macintosh HD", "Data"},
	})
	if err != nil {
		t.Fatal(err)
	}
	harness := newStatusHarness(t, okEnvelope(t, statusResult()), incumbent)

	var out bytes.Buffer
	bundle, err := harness.recorder.Record(&out)
	if err != nil {
		t.Fatalf("Record: %v", err)
	}
	if !bundle.Complete {
		t.Errorf("complete = false; notes: %v", bundle.Notes)
	}
	validateBundle(t, out.Bytes())

	indexed := byField(t, bundle.Comparison)
	for field, want := range map[string]Finding{
		"container_reference":     FindingEqual,
		"container_free_bytes":    FindingWithinTolerance,
		"growth_bytes_per_hour":   FindingEqual,
		"volume_membership_count": FindingEqual,
	} {
		if indexed[field].Finding != want {
			t.Errorf("%s: finding = %q, want %q (evidence: %s)", field, indexed[field].Finding, want, indexed[field].Evidence)
		}
	}
	if len(bundle.Comparison) != 4 {
		t.Errorf("comparison has %d entries, want exactly the 4 declared status fields", len(bundle.Comparison))
	}
	// A field nobody declared is not a field that could not be compared: a
	// recipe with no free_space step must emit no free-space entry at all.
	if _, present := indexed[freeBytesField]; present {
		t.Error("a recipe with no free_space step emitted a free_bytes entry")
	}
	for _, call := range harness.runner.calls {
		if strings.Contains(call, "cleanup_run_log.py") {
			t.Errorf("a free-space reporter ran for a recipe that declares none: %s", call)
		}
	}

	// Both status commands must be traceable to a command line in the bundle.
	byActor := map[Actor][]string{}
	for _, command := range bundle.Commands {
		byActor[command.Actor] = append(byActor[command.Actor], strings.Join(command.Argv, " "))
	}
	hostctlStatus := strings.Join(append(append([]string{harness.recorder.Recipe.HostctlBinary},
		harness.recorder.Recipe.Status.HostctlCommand...), "--config", harness.recorder.Recipe.ConfigPath, "--all", "--verbose"), " ")
	if !containsCommand(byActor[ActorHostctl], hostctlStatus) {
		t.Errorf("the hostctl status command is not in commands[] under actor hostctl: %v", byActor[ActorHostctl])
	}
	incumbentStatus := strings.Join(harness.recorder.Recipe.Status.IncumbentArgv, " ")
	if !containsCommand(byActor[ActorIncumbent], incumbentStatus) {
		t.Errorf("the incumbent status command is not in commands[] under actor incumbent: %v", byActor[ActorIncumbent])
	}
}

func containsCommand(commands []string, want string) bool {
	for _, command := range commands {
		if command == want {
			return true
		}
	}
	return false
}

// TestRecordStatusWithAnUnparsableIncumbent holds the fail-closed rule: a status
// reporter whose output is not JSON leaves every declared field recorded as
// unavailable, with the parse error as evidence, and blocks the bundle.
func TestRecordStatusWithAnUnparsableIncumbent(t *testing.T) {
	harness := newStatusHarness(t, okEnvelope(t, statusResult()), []byte("macctl: no container found\n"))

	var out bytes.Buffer
	bundle, err := harness.recorder.Record(&out)
	if err != nil {
		t.Fatalf("Record: %v", err)
	}
	if bundle.Complete {
		t.Error("an unreadable incumbent left complete = true")
	}
	validateBundle(t, out.Bytes())
	indexed := byField(t, bundle.Comparison)
	if len(indexed) != 4 {
		t.Fatalf("comparison has %d entries; every declared field must appear, since omission is not agreement", len(indexed))
	}
	for name, field := range indexed {
		if field.Finding != FindingUnavailableIncumbent {
			t.Errorf("%s: finding = %q, want unavailable_incumbent", name, field.Finding)
		}
	}
	if !strings.Contains(strings.Join(bundle.Notes, "\n"), "no readable document") {
		t.Errorf("notes do not say why the status comparison could not be made: %v", bundle.Notes)
	}
}
