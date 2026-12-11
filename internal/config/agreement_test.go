package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/schema"
)

// hostctl has two authorities over a storage prescription: the hand-written Go
// validator in config.go (which produces ConfigDiagnostic codes) and the bundled
// normative JSON Schema storage-config/2.0. Nothing in the product wires them
// together, so they can drift. This corpus runs every fixture through both and
// asserts the accept/reject verdicts agree.
//
// Where they do not agree, the disagreement must be listed in knownDivergences
// with a reason. That map is the only way this test passes on a disagreement, so
// new drift fails loudly.

const storageConfigSchemaID = "hostctl/storage-config/2.0"

// knownDivergences names fixtures where the Go validator and storage-config/2.0
// reach different verdicts and the gap was NOT closed by editing the schema.
//
// direction "go-stricter": the Go validator rejects, the schema accepts, and the
// rule is not expressible in JSON Schema draft 2020-12 (cross-field ordering,
// cross-field reference, or path canonicalization). The schema is knowingly the
// weaker authority for these; anything that trusts the schema alone will admit
// documents hostctl rejects.
//
// direction "schema-stricter": the schema rejects, the Go validator ACCEPTS.
// These are the dangerous ones — hostctl will load and act on a prescription its
// own normative schema forbids. They are recorded, not papered over, and need
// human review.
var knownDivergences = map[string]string{
	"divergent-goal-below-target":                   "go-stricter: goal_free_gib >= target_free_gib compares two numeric properties; JSON Schema cannot compare instance values",
	"divergent-target-below-critical":               "go-stricter: Go compares target_free_gib with critical_free_gib; JSON Schema cannot compare two numeric property values",
	"divergent-generated-fixture-duplicate-path":    "go-stricter: uniqueness of one path member across proof objects with different hashes is not expressible in the supported JSON Schema vocabulary",
	"divergent-valid-until-before-reviewed-at":      "go-stricter: valid_until > reviewed_at is a cross-field ordering rule; JSON Schema cannot compare two instance values",
	"divergent-root-not-canonical":                  "go-stricter: filepath.Clean(path) == path is not expressible as an ECMA-262 pattern without negative lookahead",
	"divergent-marker-both-polarities":              "go-stricter: disjointness of protect_markers and disposable_markers compares two arrays against each other",
	"divergent-require-undefined-sentinel":          "go-stricter: require_sentinels entries must be keys of the sibling sentinels object; JSON Schema has no cross-member key reference",
	"divergent-artifact-name-without-parent-rule":   "go-stricter: every discovery.artifact_names entry must be a key of a required parent_has_file sentinel's parent_files_by_candidate, two levels away",
	"divergent-enclosing-artifact-unmapped":         "go-stricter: every discovery.artifact_names entry must be a key of a required enclosing_container_has_file sentinel's parent_files_by_candidate, two levels away",
	"divergent-artifact-container-overlap":          "go-stricter: a required enclosing_container_has_file sentinel's container_names must be disjoint from discovery.artifact_names",
	"divergent-parent-has-file-container-names":     "go-stricter: container_names is only valid on enclosing_container_has_file; JSON Schema cannot forbid a sibling property by sibling type without the unsupported not keyword",
	"divergent-git-object-garbage-entry-types":      "go-stricter: git_object_garbage requires the class's entry_types to be exactly [file]; JSON Schema cannot constrain a class member from a sentinel type nested in additionalProperties",
	"divergent-git-object-garbage-handler":          "go-stricter: git_object_garbage is only valid on bounded_tree with bounded discovery; JSON Schema cannot require a handler from a sentinel type nested in additionalProperties",
	"divergent-parent-has-dir-not-staged":           "go-stricter: parent_has_dir is only valid on staged_worktrees discovery; JSON Schema cannot require a handler mode from a sentinel type nested in additionalProperties",
	"divergent-parent-has-dir-unmapped":             "go-stricter: every discovery.artifact_names entry must be a key of a required parent_has_dir sentinel's parent_dirs_by_candidate, two levels away",
	"divergent-parent-has-dir-self-match":           "go-stricter: a parent_has_dir pattern must not match any candidate basename in the same mapping; JSON Schema cannot compare a pattern to its object key",
	"divergent-cross-class-identical-roots":         "go-stricter: equality and bounded path ancestry compare roots across two class object members, which JSON Schema cannot express",
	"divergent-cross-class-reachable-root":          "go-stricter: bounded path ancestry compares roots and depth windows across two class object members, which JSON Schema cannot express",
	"divergent-cross-class-parent-dir-root":         "go-stricter: a parent_has_dir class and another staged artifact class on one root are not a provable subtree partition even with mutual literal exclude_names; only a required enclosing_container_has_file class is, and JSON Schema cannot compare roots across class object members",
	"divergent-claims-publisher-authority-mismatch": "go-stricter: a class active_claim naming the claims_publisher document must name hostctl-processes; JSON Schema cannot compare a class member with a top-level member",
	"divergent-claims-publisher-foreign-document":   "go-stricter: a class naming hostctl-processes must read the claims_publisher document; JSON Schema cannot compare a class member with a top-level member",
	"divergent-claims-publisher-coverage-gap":       "go-stricter: class roots reading the publisher's document must lie under claims_publisher.coverage_roots, a cross-member path ancestry rule",
	"divergent-claims-publisher-ttl-below-refresh":  "go-stricter: ttl_seconds >= 2 x 60 x refresh_minutes compares two instance values",
	"divergent-cross-class-staged-artifact-overlap": "go-stricter: staged worktree artifact subtree partition compares required enclosing container_names and discovery.artifact_names against the other class root exclude_names, which JSON Schema cannot express across class object members",
}

type agreementCase struct {
	fixture string
	accept  bool
	code    string // expected ConfigDiagnostic code when the Go validator rejects
}

var agreementCorpus = []agreementCase{
	{fixture: "valid-claims-publisher", accept: true},
	{fixture: "invalid-claims-publisher-refresh-low", code: "config_value_out_of_range"},
	{fixture: "invalid-claims-publisher-roots-empty", code: "config_value_required"},
	{fixture: "invalid-claims-publisher-refresh-null", code: "config_type_invalid"},
	{fixture: "divergent-claims-publisher-authority-mismatch", code: "config_claims_publisher_mismatch"},
	{fixture: "divergent-claims-publisher-foreign-document", code: "config_claims_publisher_mismatch"},
	{fixture: "divergent-claims-publisher-coverage-gap", code: "config_claims_publisher_coverage_gap"},
	{fixture: "divergent-claims-publisher-ttl-below-refresh", code: "config_value_out_of_range"},
	{fixture: "valid-shared-discovery-readers", accept: true},
	{fixture: "invalid-shared-discovery-readers-zero", code: "config_value_out_of_range"},
	{fixture: "invalid-shared-discovery-readers-overflow", code: "config_value_out_of_range"},
	{fixture: "invalid-shared-discovery-readers-null", code: "config_type_invalid"},
	{fixture: "valid-goal-headroom", accept: true},
	{fixture: "divergent-goal-below-target", code: "config_value_out_of_range"},
	{fixture: "valid-target-headroom", accept: true},
	{fixture: "invalid-target-negative", code: "config_value_out_of_range"},
	{fixture: "invalid-target-overflow", code: "config_value_out_of_range"},
	{fixture: "divergent-target-below-critical", code: "config_value_out_of_range"},
	{fixture: "valid-generated-fixture-proof", accept: true},
	{fixture: "divergent-generated-fixture-duplicate-path", code: "config_value_invalid"},
	{fixture: "invalid-generated-fixture-handler", code: "config_value_invalid"},
	{fixture: "invalid-generated-fixture-max", code: "config_value_out_of_range"},
	{fixture: "invalid-generated-fixture-sha", code: "config_value_invalid"},
	{fixture: "invalid-generated-fixture-path", code: "config_value_invalid"},
	{fixture: "invalid-generated-fixture-empty", code: "config_value_out_of_range"},
	{fixture: "invalid-generated-fixture-null", code: "config_type_invalid"},
	{fixture: "invalid-generated-fixture-unknown", code: "config_unknown_field"},
	{fixture: "invalid-generated-fixture-missing-sha", code: "config_required_field_missing"},
	{fixture: "valid-judgment-valid", accept: true},
	{fixture: "invalid-judgment-unknown", code: "config_unknown_field"},
	{fixture: "invalid-judgment-max-zero", code: "config_value_out_of_range"},
	{fixture: "invalid-judgment-max-large", code: "config_value_out_of_range"},
	{fixture: "invalid-judgment-ttl-large", code: "config_value_out_of_range"},
	{fixture: "valid-judgment-run-timeout", accept: true},
	{fixture: "invalid-judgment-run-timeout-small", code: "config_value_out_of_range"},
	{fixture: "invalid-judgment-run-timeout-large", code: "config_value_out_of_range"},
	{fixture: "invalid-judgment-policy-escape", code: "config_value_invalid"},
	{fixture: "invalid-judgment-missing-policy", code: "config_required_field_missing"},
	{fixture: "invalid-judgment-wrong-handler", code: "config_value_invalid"},
	{fixture: "invalid-judgment-recursive-age", code: "config_value_invalid"},
	{fixture: "invalid-judgment-wrong-type", code: "config_type_invalid"},
	{fixture: "valid-judgment-publisher-agentctl", accept: true},
	{fixture: "valid-judgment-publisher-agentctl-model", accept: true},
	{fixture: "valid-judgment-publisher-omp", accept: true},
	{fixture: "valid-judgment-publisher-host", accept: true},
	{fixture: "invalid-judgment-publisher-host-selector", code: "config_value_invalid"},
	{fixture: "invalid-judgment-publisher-adapter", code: "config_value_invalid"},
	{fixture: "invalid-judgment-publisher-no-selector", code: "config_value_required"},
	{fixture: "invalid-judgment-publisher-empty-selector", code: "config_value_required"},
	{fixture: "invalid-judgment-publisher-omp-selector", code: "config_value_invalid"},
	{fixture: "invalid-judgment-publisher-unknown", code: "config_unknown_field"},
	{fixture: "invalid-judgment-publisher-token", code: "config_value_invalid"},
	{fixture: "invalid-judgment-publisher-missing-adapter"},
	{fixture: "valid-ignored-copies-of-primary", accept: true},
	{fixture: "invalid-ignored-copies-of-unknown", code: "config_value_invalid"},
	{fixture: "invalid-ignored-copies-of-artifacts-scope", code: "config_value_invalid"},
	{fixture: "valid-judged-salvage", accept: true},
	{fixture: "valid-ephemeral-reclaim", accept: true},
	{fixture: "invalid-salvage-root-missing", code: "config_value_invalid"},
	{fixture: "invalid-salvage-without-judgment", code: "config_value_invalid"},
	{fixture: "valid-worktree-reclaim-rules", accept: true},
	{fixture: "invalid-untracked-star", code: "config_value_invalid"},
	{fixture: "invalid-untracked-double-star", code: "config_value_invalid"},
	{fixture: "invalid-untracked-source-glob", code: "config_value_invalid"},
	{fixture: "invalid-untracked-directory-glob", code: "config_value_invalid"},
	{fixture: "invalid-salvage-age-without-salvage", code: "config_value_invalid"},
	{fixture: "invalid-merged-work-no-proof", code: "config_value_invalid"},
	{fixture: "valid-bounded-tree", accept: true},
	{fixture: "valid-worktree-artifacts", accept: true},
	{fixture: "valid-review-retention-exception", accept: true},
	{fixture: "valid-cross-class-depth-unreachable", accept: true},
	{fixture: "valid-cross-class-string-prefix-siblings", accept: true},
	{fixture: "valid-cross-class-exclude-globs", accept: true},
	{fixture: "valid-cross-class-exclude-markers", accept: true},
	{fixture: "valid-cross-class-staged-artifact-partition", accept: true},
	{fixture: "valid-same-class-overlapping-roots", accept: true},
	{fixture: "valid-entry-types-and-prune", accept: true},
	{fixture: "valid-enclosing-container", accept: true},
	{fixture: "valid-parent-has-dir", accept: true},
	{fixture: "valid-git-object-garbage", accept: true},
	{fixture: "valid-supervisor-user-default", accept: true},
	{fixture: "valid-supervisor-user-explicit", accept: true},
	{fixture: "valid-supervisor-system-scope", accept: true},
	{fixture: "valid-supervisor-no-previous-authority", accept: true},

	{fixture: "invalid-unknown-top-level-field", code: "config_unknown_field"},
	{fixture: "invalid-unknown-class-field", code: "config_unknown_field"},
	{fixture: "invalid-schema-version", code: "config_schema_version_invalid"},
	{fixture: "invalid-missing-required-headroom", code: "config_required_field_missing"},
	{fixture: "invalid-missing-required-class-description", code: "config_required_field_missing"},
	{fixture: "invalid-host-id-wrong-type", code: "config_type_invalid"},
	{fixture: "invalid-host-id-empty", code: "config_value_required"},
	{fixture: "invalid-roots-wrong-type", code: "config_roots_invalid"},
	{fixture: "invalid-name-glob-item-wrong-type", code: "config_type_invalid"},
	{fixture: "invalid-max-items-below-range", code: "config_value_out_of_range"},
	{fixture: "invalid-max-bytes-above-range", code: "config_value_out_of_range"},
	{fixture: "invalid-max-age-minutes-not-positive", code: "config_value_out_of_range"},
	{fixture: "invalid-headroom-negative", code: "config_value_out_of_range"},
	{fixture: "invalid-classes-empty", code: "config_classes_invalid"},
	{fixture: "invalid-roots-empty", code: "config_roots_invalid"},
	{fixture: "invalid-eligibility-value", code: "config_eligibility_invalid"},
	{fixture: "invalid-handler-value", code: "config_handler_invalid"},
	{fixture: "invalid-age-source-value", code: "config_age_source_invalid"},
	{fixture: "invalid-handler-discovery-mismatch", code: "config_handler_discovery_mismatch"},
	{fixture: "invalid-sub-action-type", code: "config_sub_action_type_invalid"},
	{fixture: "invalid-sub-action-empty-globs", code: "config_value_required"},
	{fixture: "invalid-sentinel-type", code: "config_sentinel_type_invalid"},
	{fixture: "invalid-root-not-absolute", code: "config_root_not_absolute"},
	{fixture: "invalid-root-negative-depth", code: "config_value_out_of_range"},
	{fixture: "invalid-protect-marker-unsafe-name", code: "config_name_invalid"},
	{fixture: "invalid-exclude-marker-unsafe-name", code: "config_name_invalid"},
	{fixture: "invalid-min-size-bytes-negative", code: "config_value_out_of_range"},
	{fixture: "invalid-entry-type-unknown", code: "config_entry_type_invalid"},
	{fixture: "invalid-entry-types-empty", code: "config_value_required"},
	{fixture: "invalid-matched-floor-zero", code: "config_matched_floor_invalid"},
	{fixture: "invalid-coverage-both-choices", code: "config_coverage_choice_invalid"},
	{fixture: "invalid-coverage-neither-choice", code: "config_coverage_choice_invalid"},
	{fixture: "invalid-no-match-expiry-not-timestamp", code: "config_no_match_expiry_invalid"},
	{fixture: "invalid-no-match-reason-empty", code: "config_value_required"},
	{fixture: "invalid-reviewed-at-not-timestamp", code: "config_time_invalid"},
	{fixture: "invalid-prune-at-artifact-match-false", code: "config_value_invalid"},
	{fixture: "invalid-worktree-marker-missing", code: "config_value_required"},
	{fixture: "invalid-artifact-names-empty", code: "config_value_required"},
	{fixture: "invalid-age-exclusions-without-recursive-excluding", code: "config_age_exclusions_invalid"},
	{fixture: "invalid-enclosing-container-names-missing", code: "config_container_names_missing"},
	{fixture: "invalid-parent-has-dir-pattern", code: "config_project_dir_pattern_invalid"},
	{fixture: "invalid-parent-has-dir-pattern-count", code: "config_value_out_of_range"},
	{fixture: "invalid-parent-has-dir-pattern-length", code: "config_project_dir_pattern_invalid"},
	{fixture: "invalid-parent-has-dir-old-schema", code: "config_sentinel_type_invalid"},
	{fixture: "invalid-parent-has-dir-pattern-separator", code: "config_project_dir_pattern_invalid"},
	{fixture: "invalid-parent-has-dir-pattern-dotdot", code: "config_project_dir_pattern_invalid"},
	{fixture: "invalid-parent-has-dir-pattern-absolute", code: "config_project_dir_pattern_invalid"},
	{fixture: "invalid-parent-has-dir-pattern-empty", code: "config_project_dir_pattern_invalid"},
	{fixture: "invalid-parent-has-dir-with-parent-files", code: "config_value_invalid"},
	{fixture: "valid-parent-has-dir-and-file", accept: true},
	{fixture: "divergent-cross-class-parent-dir-root", code: "config_cross_class_root_overlap"},
	{fixture: "invalid-git-object-garbage-old-schema", code: "config_sentinel_type_invalid"},
	{fixture: "invalid-git-object-garbage-parameters", code: "config_value_invalid"},
	{fixture: "invalid-supervisor-scope-unknown", code: "config_value_out_of_range"},
	{fixture: "invalid-supervisor-system-owner-missing", code: "config_value_required"},
	{fixture: "invalid-supervisor-system-owner-empty", code: "config_name_invalid"},
	{fixture: "invalid-supervisor-user-owner-present", code: "config_value_invalid"},
	{fixture: "invalid-supervisor-default-owner-present", code: "config_value_invalid"},
	{fixture: "invalid-supervisor-owner-root", code: "config_name_invalid"},
	{fixture: "invalid-supervisor-owner-numeric", code: "config_name_invalid"},
	{fixture: "invalid-supervisor-owner-malformed", code: "config_name_invalid"},
	{fixture: "invalid-supervisor-previous-authority-empty-unit", code: "config_value_required"},
	{fixture: "invalid-supervisor-previous-authority-all-empty", code: "config_value_required"},
	{fixture: "invalid-supervisor-previous-authority-relative-path", code: "config_previous_authority_path_not_absolute"},
	{fixture: "invalid-supervisor-previous-authority-missing-path", code: "config_required_field_missing"},

	{fixture: "divergent-valid-until-before-reviewed-at", code: "config_time_order_invalid"},
	{fixture: "divergent-root-not-canonical", code: "config_root_not_canonical"},
	{fixture: "divergent-marker-both-polarities", code: "config_marker_polarity_conflict"},
	{fixture: "divergent-require-undefined-sentinel", code: "config_sentinel_undefined"},
	{fixture: "divergent-artifact-name-without-parent-rule", code: "config_artifact_sentinel_unmapped"},
	{fixture: "divergent-cross-class-identical-roots", code: "config_cross_class_root_overlap"},
	{fixture: "divergent-cross-class-reachable-root", code: "config_cross_class_root_overlap"},
	{fixture: "divergent-cross-class-staged-artifact-overlap", code: "config_cross_class_root_overlap"},
	{fixture: "divergent-empty-candidate-parent-files", code: "config_candidate_mapping_empty"},
	{fixture: "divergent-enclosing-artifact-unmapped", code: "config_artifact_sentinel_unmapped"},
	{fixture: "divergent-artifact-container-overlap", code: "config_artifact_container_overlap"},
	{fixture: "divergent-parent-has-file-container-names", code: "config_value_invalid"},
	{fixture: "divergent-parent-has-dir-not-staged", code: "config_value_invalid"},
	{fixture: "divergent-git-object-garbage-entry-types", code: "config_value_invalid"},
	{fixture: "divergent-git-object-garbage-handler", code: "config_value_invalid"},
	{fixture: "divergent-parent-has-dir-unmapped", code: "config_artifact_sentinel_unmapped"},
	{fixture: "divergent-parent-has-dir-self-match", code: "config_project_dir_candidate_overlap"},
	// Formerly schema-stricter divergences, closed by adding the matching
	// fail-closed checks to validateStorage.
	{fixture: "divergent-duplicate-exact-pins", code: "config_value_invalid"},
	{fixture: "divergent-eligible-floor-zero", code: "config_value_out_of_range"},
}

func TestGoValidatorAndStorageConfigSchemaAgree(t *testing.T) {
	validator, err := schema.NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	for _, testCase := range agreementCorpus {
		t.Run(testCase.fixture, func(t *testing.T) {
			data := readAgreementFixture(t, testCase.fixture)
			goDiagnostics := goVerdict(data)
			schemaViolations := validator.ValidateJSON(storageConfigSchemaID, data)
			goAccepts := len(goDiagnostics) == 0
			schemaAccepts := len(schemaViolations) == 0

			if goAccepts != testCase.accept {
				t.Fatalf("Go verdict accept=%v want=%v; diagnostics=%s", goAccepts, testCase.accept, formatDiagnostics(goDiagnostics))
			}
			if !testCase.accept && testCase.code != "" && !hasDiagnosticCode(goDiagnostics, testCase.code) {
				t.Fatalf("Go verdict is missing code %q; diagnostics=%s", testCase.code, formatDiagnostics(goDiagnostics))
			}

			reason, divergent := knownDivergences[testCase.fixture]
			switch {
			case goAccepts == schemaAccepts && divergent:
				t.Fatalf("stale knownDivergences entry: the authorities now agree (both %s) but the map still claims %q", verdictWord(goAccepts), reason)
			case goAccepts != schemaAccepts && !divergent:
				t.Fatalf("undeclared divergence: Go %s, storage-config/2.0 %s.\n  Go diagnostics: %s\n  schema violations: %s\nTighten the schema if it is the looser side, otherwise add a knownDivergences entry.",
					verdictWord(goAccepts), verdictWord(schemaAccepts), formatDiagnostics(goDiagnostics), strings.Join(schemaViolations, "; "))
			case goAccepts != schemaAccepts:
				t.Logf("known divergence (%s): Go %s, schema %s", reason, verdictWord(goAccepts), verdictWord(schemaAccepts))
			}
		})
	}
}

func TestParentDirCandidateCapRejectsBoth(t *testing.T) {
	var doc map[string]any
	if err := json.Unmarshal(readAgreementFixture(t, "valid-parent-has-dir"), &doc); err != nil {
		t.Fatal(err)
	}
	class := doc["classes"].(map[string]any)["xcode-products"].(map[string]any)
	dirs := class["sentinels"].(map[string]any)["project"].(map[string]any)["parent_dirs_by_candidate"].(map[string]any)
	rule := dirs["build"]
	for i := 0; i < maxProjectDirCandidates; i++ {
		dirs[fmt.Sprintf("c%02d", i)] = rule
	}
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if diagnostics := goVerdict(data); !hasDiagnosticCode(diagnostics, "config_value_out_of_range") {
		t.Fatalf("Go validator accepted %d project-dir candidates: %s", len(dirs), formatDiagnostics(diagnostics))
	}
	validator, err := schema.NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	if violations := validator.ValidateJSON(storageConfigSchemaID, data); len(violations) == 0 {
		t.Fatal("storage-config schema accepted a project-dir mapping over maxProperties")
	}
}

func TestCriticalAgeFloorNegativeIsRejectedByBothAuthorities(t *testing.T) {
	data := readAgreementFixture(t, "valid-bounded-tree")
	data = []byte(strings.Replace(string(data), `"critical_min_age_hours": 6`, `"critical_min_age_hours": -1`, 1))
	if diagnostics := goVerdict(data); !hasDiagnosticCode(diagnostics, "config_value_out_of_range") {
		t.Fatalf("Go validator accepted a negative critical age floor: %s", formatDiagnostics(diagnostics))
	}
	validator, err := schema.NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	if violations := validator.ValidateJSON(storageConfigSchemaID, data); len(violations) == 0 {
		t.Fatal("storage-config schema accepted a negative critical age floor")
	}
}

func TestCrossClassOverlapDiagnosticNamesBothClaims(t *testing.T) {
	diagnostics := goVerdict(readAgreementFixture(t, "divergent-cross-class-reachable-root"))
	for _, item := range diagnostics {
		if item.Code != "config_cross_class_root_overlap" {
			continue
		}
		if item.Path != "/classes/logs/roots/0/path" {
			t.Fatalf("path=%q", item.Path)
		}
		for _, want := range []string{`"cache"`, `"logs"`, `"/var/tmp"`, `"/var/tmp/hostctl/logs"`} {
			if !strings.Contains(item.Message, want) {
				t.Fatalf("message %q does not name %s", item.Message, want)
			}
		}
		value, ok := item.Value.(map[string]any)
		if !ok {
			t.Fatalf("value=%#v", item.Value)
		}
		classes, classesOK := value["classes"].([]string)
		roots, rootsOK := value["roots"].([]string)
		if !classesOK || !rootsOK || len(classes) != 2 || len(roots) != 2 {
			t.Fatalf("value=%#v", item.Value)
		}
		return
	}
	t.Fatalf("missing overlap diagnostic: %s", formatDiagnostics(diagnostics))
}

// TestAgreementCorpusIsComplete keeps the fixture directory and the expectation
// table in lockstep, so a fixture cannot be added without a declared verdict.
func TestAgreementCorpusIsComplete(t *testing.T) {
	declared := map[string]bool{}
	for _, testCase := range agreementCorpus {
		if declared[testCase.fixture] {
			t.Fatalf("fixture %s is declared twice", testCase.fixture)
		}
		declared[testCase.fixture] = true
	}
	entries, err := filepath.Glob(filepath.Join("testdata", "agreement", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) == 0 {
		t.Fatal("no agreement fixtures found")
	}
	present := map[string]bool{}
	for _, entry := range entries {
		name := strings.TrimSuffix(filepath.Base(entry), ".json")
		present[name] = true
		if !declared[name] {
			t.Errorf("fixture %s has no entry in agreementCorpus", name)
		}
	}
	for name := range declared {
		if !present[name] {
			t.Errorf("agreementCorpus names fixture %s, which does not exist", name)
		}
	}
	for name := range knownDivergences {
		if !present[name] {
			t.Errorf("knownDivergences names fixture %s, which does not exist", name)
		}
	}
}

// TestKnownDivergencesAreDocumented keeps every divergence reason self-describing.
func TestKnownDivergencesAreDocumented(t *testing.T) {
	names := make([]string, 0, len(knownDivergences))
	for name := range knownDivergences {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		reason := knownDivergences[name]
		if !strings.HasPrefix(reason, "go-stricter: ") && !strings.HasPrefix(reason, "schema-stricter: ") {
			t.Errorf("divergence %s must state its direction as go-stricter or schema-stricter: %q", name, reason)
		}
		t.Logf("%s -> %s", name, reason)
	}
}

// goVerdict runs a prescription document through the same document-level
// validation Resolve applies to an explicit config directory: decodeStorage
// (parse, unknown-field and shape checks), then validateStorage (semantic
// checks), then validityDiagnostics (the prescription window). Resolve's
// remaining work -- symlink resolution, content digesting, Git identity, live
// host-id comparison, expiry against wall-clock now -- inspects the environment,
// not the document, and has no counterpart in storage-config/2.0.
func goVerdict(data []byte) []contract.ConfigDiagnostic {
	storage, diagnostics := decodeStorage(data)
	if len(diagnostics) == 0 {
		diagnostics = validateStorage(&storage)
	}
	if len(diagnostics) != 0 {
		return diagnostics
	}
	return validityDiagnostics(&storage)
}

func readAgreementFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "agreement", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func hasDiagnosticCode(diagnostics []contract.ConfigDiagnostic, code string) bool {
	for _, item := range diagnostics {
		if item.Code == code {
			return true
		}
	}
	return false
}

func formatDiagnostics(diagnostics []contract.ConfigDiagnostic) string {
	if len(diagnostics) == 0 {
		return "(none)"
	}
	parts := make([]string, 0, len(diagnostics))
	for _, item := range diagnostics {
		parts = append(parts, item.Code+"@"+item.Path)
	}
	return strings.Join(parts, ", ")
}

func verdictWord(accepts bool) string {
	if accepts {
		return "accepts"
	}
	return "rejects"
}

func TestEvaluationTimeoutAgreement(t *testing.T) {
	validator, err := schema.NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		value string
		valid bool
	}{{"1", true}, {"600", true}, {"900", true}, {"0", false}, {"901", false}, {"1.5", false}, {"null", false}} {
		t.Run(tc.value, func(t *testing.T) {
			data := readAgreementFixture(t, "valid-bounded-tree")
			data = []byte(strings.Replace(string(data), `"eligibility":`, fmt.Sprintf(`"evaluation_timeout_seconds":%s,"eligibility":`, tc.value), 1))
			ga := len(goVerdict(data)) == 0
			sa := len(validator.ValidateJSON(storageConfigSchemaID, data)) == 0
			if ga != tc.valid || sa != tc.valid {
				t.Fatalf("go=%v schema=%v want=%v", ga, sa, tc.valid)
			}
		})
	}
}

func TestSupervisorIntervalAgreement(t *testing.T) {
	validator, err := schema.NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		value string
		valid bool
	}{{"5", true}, {"60", true}, {"1440", true}, {"0", false}, {"1441", false}, {"1.5", false}, {"null", false}} {
		t.Run(tc.value, func(t *testing.T) {
			data := readAgreementFixture(t, "valid-bounded-tree")
			data = []byte(strings.Replace(string(data), `"classes":`, fmt.Sprintf(`"supervisor":{"schedule":{"hour":4,"minute":15,"interval_minutes":%s},"previous_authority":{"unit":"old","path":"/old"}},"classes":`, tc.value), 1))
			ga := len(goVerdict(data)) == 0
			sa := len(validator.ValidateJSON(storageConfigSchemaID, data)) == 0
			if ga != tc.valid || sa != tc.valid {
				t.Fatalf("go=%v schema=%v want=%v diagnostics=%v", ga, sa, tc.valid, goVerdict(data))
			}
		})
	}
}

func TestPlanningTimeoutAgreement(t *testing.T) {
	validator, err := schema.NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		value string
		valid bool
	}{{"1", true}, {"600", true}, {"900", true}, {"0", false}, {"901", false}, {"1.5", false}, {"null", false}} {
		t.Run(tc.value, func(t *testing.T) {
			data := readAgreementFixture(t, "valid-bounded-tree")
			data = []byte(strings.Replace(string(data), `"max_items":`, fmt.Sprintf(`"planning_timeout_seconds":%s,"max_items":`, tc.value), 1))
			ga := len(goVerdict(data)) == 0
			sa := len(validator.ValidateJSON(storageConfigSchemaID, data)) == 0
			if ga != tc.valid || sa != tc.valid {
				t.Fatalf("go=%v schema=%v want=%v", ga, sa, tc.valid)
			}
		})
	}
}

func TestAutomaticEvaluationBoundsAgreement(t *testing.T) {
	validator, err := schema.NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		member string
		value  string
		valid  bool
	}{
		{"evaluation_timeout_seconds", "1", true}, {"evaluation_timeout_seconds", "900", true}, {"evaluation_timeout_seconds", "2700", true},
		{"evaluation_timeout_seconds", "0", false}, {"evaluation_timeout_seconds", "2701", false}, {"evaluation_timeout_seconds", "1.5", false}, {"evaluation_timeout_seconds", "null", false},
		{"shared_discovery_readers", "1", true}, {"shared_discovery_readers", "4", true}, {"shared_discovery_readers", "16", true},
		{"shared_discovery_readers", "0", false}, {"shared_discovery_readers", "-1", false}, {"shared_discovery_readers", "17", false}, {"shared_discovery_readers", "1.5", false}, {"shared_discovery_readers", "null", false}, {"shared_discovery_readers", `"4"`, false},
		{"evaluation_workers", "1", true}, {"evaluation_workers", "8", true},
		{"evaluation_workers", "0", false}, {"evaluation_workers", "9", false}, {"evaluation_workers", "2.5", false}, {"evaluation_workers", "null", false},
	} {
		t.Run(tc.member+"="+tc.value, func(t *testing.T) {
			data := readAgreementFixture(t, "valid-bounded-tree")
			data = []byte(strings.Replace(string(data), `"max_items":`, fmt.Sprintf(`"%s":%s,"max_items":`, tc.member, tc.value), 1))
			ga := len(goVerdict(data)) == 0
			sa := len(validator.ValidateJSON(storageConfigSchemaID, data)) == 0
			if ga != tc.valid || sa != tc.valid {
				t.Fatalf("go=%v schema=%v want=%v", ga, sa, tc.valid)
			}
		})
	}
}

func TestSupervisorResourcePriorityAgreement(t *testing.T) {
	validator, err := schema.NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		value string
		valid bool
	}{
		{`"background"`, true}, {`"normal"`, true}, {`""`, false}, {`"high"`, false}, {`null`, false}, {`1`, false}, {`true`, false},
	} {
		t.Run(tc.value, func(t *testing.T) {
			data := readAgreementFixture(t, "valid-bounded-tree")
			data = []byte(strings.Replace(string(data), `"classes":`, fmt.Sprintf(`"supervisor":{"resource_priority":%s,"schedule":{"hour":4,"minute":15},"previous_authority":{"unit":"old","path":"/old"}},"classes":`, tc.value), 1))
			ga := len(goVerdict(data)) == 0
			sa := len(validator.ValidateJSON(storageConfigSchemaID, data)) == 0
			if ga != tc.valid || sa != tc.valid {
				t.Fatalf("go=%v schema=%v want=%v diagnostics=%v", ga, sa, tc.valid, goVerdict(data))
			}
		})
	}
}

func TestSupervisorScopeAgreement(t *testing.T) {
	validator, err := schema.NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	base := `"supervisor":{"schedule":{"hour":4,"minute":15},"previous_authority":{"unit":"old","path":"/old"}},"classes":`
	for _, tc := range []struct {
		name  string
		patch string
		valid bool
	}{
		{name: "default-user", patch: base, valid: true},
		{name: "explicit-user", patch: `"supervisor":{"scope":"user","schedule":{"hour":4,"minute":15},"previous_authority":{"unit":"old","path":"/old"}},"classes":`, valid: true},
		{name: "system-owner", patch: `"supervisor":{"scope":"system","owner":"omibot","schedule":{"hour":4,"minute":15},"previous_authority":{"unit":"old","path":"/old"}},"classes":`, valid: true},
		{name: "unknown-scope", patch: `"supervisor":{"scope":"daemon","schedule":{"hour":4,"minute":15},"previous_authority":{"unit":"old","path":"/old"}},"classes":`, valid: false},
		{name: "system-missing-owner", patch: `"supervisor":{"scope":"system","schedule":{"hour":4,"minute":15},"previous_authority":{"unit":"old","path":"/old"}},"classes":`, valid: false},
		{name: "system-empty-owner", patch: `"supervisor":{"scope":"system","owner":"","schedule":{"hour":4,"minute":15},"previous_authority":{"unit":"old","path":"/old"}},"classes":`, valid: false},
		{name: "user-with-owner", patch: `"supervisor":{"scope":"user","owner":"omibot","schedule":{"hour":4,"minute":15},"previous_authority":{"unit":"old","path":"/old"}},"classes":`, valid: false},
		{name: "default-with-owner", patch: `"supervisor":{"owner":"omibot","schedule":{"hour":4,"minute":15},"previous_authority":{"unit":"old","path":"/old"}},"classes":`, valid: false},
		{name: "owner-root", patch: `"supervisor":{"scope":"system","owner":"root","schedule":{"hour":4,"minute":15},"previous_authority":{"unit":"old","path":"/old"}},"classes":`, valid: false},
		{name: "owner-numeric", patch: `"supervisor":{"scope":"system","owner":"501","schedule":{"hour":4,"minute":15},"previous_authority":{"unit":"old","path":"/old"}},"classes":`, valid: false},
		{name: "owner-injection", patch: `"supervisor":{"scope":"system","owner":"omibot;rm","schedule":{"hour":4,"minute":15},"previous_authority":{"unit":"old","path":"/old"}},"classes":`, valid: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := readAgreementFixture(t, "valid-bounded-tree")
			data = []byte(strings.Replace(string(data), `"classes":`, tc.patch, 1))
			ga := len(goVerdict(data)) == 0
			sa := len(validator.ValidateJSON(storageConfigSchemaID, data)) == 0
			if ga != tc.valid || sa != tc.valid {
				t.Fatalf("go=%v schema=%v want=%v diagnostics=%v schema=%v", ga, sa, tc.valid, goVerdict(data), validator.ValidateJSON(storageConfigSchemaID, data))
			}
		})
	}
}

func TestSupervisorUserPrescriptionRoundTripPreservesBytes(t *testing.T) {
	original := readAgreementFixture(t, "valid-supervisor-user-default")
	storage, diagnostics := decodeStorage(original)
	if len(diagnostics) != 0 {
		t.Fatalf("decode failed: %s", formatDiagnostics(diagnostics))
	}
	if storage.Supervisor == nil {
		t.Fatal("supervisor block missing")
	}
	if storage.Supervisor.Scope != nil || storage.Supervisor.Owner != nil {
		t.Fatalf("optional placement fields should stay absent: scope=%v owner=%v", storage.Supervisor.Scope, storage.Supervisor.Owner)
	}
	roundTrip, err := json.Marshal(storage)
	if err != nil {
		t.Fatal(err)
	}
	var generic map[string]any
	if err := json.Unmarshal(roundTrip, &generic); err != nil {
		t.Fatal(err)
	}
	supervisor, ok := generic["supervisor"].(map[string]any)
	if !ok {
		t.Fatal("round-trip supervisor missing")
	}
	if _, present := supervisor["scope"]; present {
		t.Fatalf("round-trip reintroduced scope: %v", supervisor)
	}
	if _, present := supervisor["owner"]; present {
		t.Fatalf("round-trip reintroduced owner: %v", supervisor)
	}
}

func TestUniqueWorkSalvageAgePresenceAgreement(t *testing.T) {
	validator, err := schema.NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name           string
		present        bool
		value          any
		withoutSalvage bool
		valid          bool
	}{
		{name: "omitted", valid: true},
		{name: "omitted_without_salvage", withoutSalvage: true, valid: true},
		{name: "explicit_zero", present: true, value: 0},
		{name: "explicit_zero_without_salvage", present: true, value: 0, withoutSalvage: true},
		{name: "explicit_null", present: true},
		{name: "positive", present: true, value: 1, valid: true},
		{name: "positive_without_salvage", present: true, value: 1, withoutSalvage: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var doc map[string]any
			if err := json.Unmarshal(readAgreementFixture(t, "valid-judged-salvage"), &doc); err != nil {
				t.Fatal(err)
			}
			for _, raw := range doc["classes"].(map[string]any) {
				destroy := raw.(map[string]any)["destroy"].(map[string]any)
				if tc.present {
					destroy["unique_work_salvage_after_hours"] = tc.value
				} else {
					delete(destroy, "unique_work_salvage_after_hours")
				}
				if tc.withoutSalvage {
					delete(destroy, "salvage")
					delete(destroy, "salvage_root")
				}
			}
			data, err := json.Marshal(doc)
			if err != nil {
				t.Fatal(err)
			}
			diagnostics := goVerdict(data)
			ga := len(diagnostics) == 0
			sa := len(validator.ValidateJSON(storageConfigSchemaID, data)) == 0
			if ga != tc.valid || sa != tc.valid {
				t.Fatalf("go=%v schema=%v want=%v diagnostics=%v", ga, sa, tc.valid, diagnostics)
			}
			if tc.present && tc.value == 0 && !hasDiagnosticCode(diagnostics, "config_value_out_of_range") {
				t.Fatalf("explicit zero not diagnosed: %v", diagnostics)
			}
		})
	}
}

func TestYAMLUniqueWorkSalvageAgeZeroDiagnostic(t *testing.T) {
	// Exercise the real YAML decoder's integer representation. Other missing
	// fields are irrelevant to this exact field-presence diagnostic.
	_, diagnostics := decodeStorage([]byte("classes:\n  review:\n    destroy:\n      unique_work_salvage_after_hours: 0\n"))
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == "config_value_out_of_range" && diagnostic.Path == "/classes/review/destroy/unique_work_salvage_after_hours" {
			return
		}
	}
	t.Fatalf("YAML explicit zero lacks its range diagnostic: %v", diagnostics)
}

func TestIgnoredSalvageConfigAgreement(t *testing.T) {
	validator, err := schema.NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name      string
		enabled   any
		cap       any
		noSalvage bool
		valid     bool
	}{
		{name: "default", enabled: true, valid: true},
		{name: "bounded", enabled: true, cap: 268435456, valid: true},
		{name: "disabled", enabled: false, valid: true},
		{name: "zero", enabled: true, cap: 0},
		{name: "negative", enabled: true, cap: -1},
		{name: "oversized", enabled: true, cap: 1073741825},
		{name: "fraction", enabled: true, cap: 1.5},
		{name: "string", enabled: true, cap: "256"},
		{name: "bad-bool", enabled: "true"},
		{name: "cap-without-enabled", enabled: false, cap: 100},
		{name: "no-bundle", enabled: true, noSalvage: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var doc map[string]any
			if err := json.Unmarshal(readAgreementFixture(t, "valid-judged-salvage"), &doc); err != nil {
				t.Fatal(err)
			}
			for _, raw := range doc["classes"].(map[string]any) {
				d := raw.(map[string]any)["destroy"].(map[string]any)
				d["salvage_ignored"] = tc.enabled
				if tc.cap != nil {
					d["salvage_ignored_max_bytes"] = tc.cap
				}
				if tc.noSalvage {
					delete(d, "salvage")
					delete(d, "salvage_root")
				}
			}
			data, _ := json.Marshal(doc)
			diagnostics := goVerdict(data)
			ga := len(diagnostics) == 0
			sa := len(validator.ValidateJSON(storageConfigSchemaID, data)) == 0
			if ga != tc.valid || sa != tc.valid {
				t.Fatalf("go=%v schema=%v want=%v diagnostics=%v", ga, sa, tc.valid, diagnostics)
			}
		})
	}
}

func TestIgnoredDisposalConfigAgreement(t *testing.T) {
	validator, err := schema.NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name              string
		option, lifecycle any
		scope             string
		valid             bool
	}{
		{"omitted", nil, nil, "", true},
		{"ephemeral", "credentials_and_symlinks", "ephemeral", "", true},
		{"durable", "credentials_and_symlinks", "durable", "", false},
		{"unspecified", "credentials_and_symlinks", nil, "", false},
		{"unknown-option", "discard", "ephemeral", "", false},
		{"mixed-roots", "credentials_and_symlinks", "ephemeral", "", false},
		{"empty-lifecycle", "credentials_and_symlinks", "", "", false},
		{"empty-option", "", "ephemeral", "", false},
		{"wrong-type", true, "ephemeral", "", false},
		{"bad-lifecycle", "credentials_and_symlinks", "scratch", "", false},
		{"artifacts", "credentials_and_symlinks", "ephemeral", "artifacts", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var doc map[string]any
			if err := json.Unmarshal(readAgreementFixture(t, "valid-judged-salvage"), &doc); err != nil {
				t.Fatal(err)
			}
			for _, raw := range doc["classes"].(map[string]any) {
				cl := raw.(map[string]any)
				d := cl["destroy"].(map[string]any)
				if tc.option != nil {
					d["ignored_disposal"] = tc.option
				}
				if tc.scope != "" {
					d["scope"] = tc.scope
				}
				for _, r := range cl["roots"].([]any) {
					if tc.lifecycle != nil {
						r.(map[string]any)["lifecycle"] = tc.lifecycle
					}
				}
			}
			if tc.name == "mixed-roots" {
				for _, raw := range doc["classes"].(map[string]any) {
					cl := raw.(map[string]any)
					roots := cl["roots"].([]any)
					copyRoot := map[string]any{}
					for k, v := range roots[0].(map[string]any) {
						copyRoot[k] = v
					}
					copyRoot["path"] = copyRoot["path"].(string) + "-durable"
					copyRoot["lifecycle"] = "durable"
					cl["roots"] = append(roots, copyRoot)
				}
			}
			data, _ := json.Marshal(doc)
			gd := goVerdict(data)
			sd := validator.ValidateJSON(storageConfigSchemaID, data)
			if (len(gd) == 0) != tc.valid || (len(sd) == 0) != tc.valid {
				t.Fatalf("want valid=%v go=%v schema=%v", tc.valid, gd, sd)
			}
		})
	}
}

func TestCleanupGoalConfigAgreement(t *testing.T) {
	v, err := schema.NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		value any
		valid bool
	}{
		{"equal", 500, true}, {"higher", 931, true}, {"fractional", 931.5, true},
		{"negative", -1, false}, {"overflow", 8388608, false}, {"null", nil, false}, {"string", "931", false}, {"bool", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var doc map[string]any
			if err := json.Unmarshal(readAgreementFixture(t, "valid-target-headroom"), &doc); err != nil {
				t.Fatal(err)
			}
			doc["headroom"].(map[string]any)["goal_free_gib"] = tc.value
			b, _ := json.Marshal(doc)
			gd, sd := goVerdict(b), v.ValidateJSON(storageConfigSchemaID, b)
			if (len(gd) == 0) != tc.valid || (len(sd) == 0) != tc.valid {
				t.Fatalf("valid=%v go=%v schema=%v", tc.valid, gd, sd)
			}
		})
	}
	var s Storage
	s.Headroom.TargetFreeGiB = 500
	if s.CleanupGoalFreeGiB() != 500 {
		t.Fatal("absent goal did not default to target")
	}
	zero := float64(0)
	s.Headroom.GoalFreeGiB = &zero
	found := false
	for _, d := range validateStorage(&s) {
		if d.Path == "/headroom/goal_free_gib" {
			found = true
		}
	}
	if !found {
		t.Fatal("explicit zero goal accepted below positive target")
	}
	s.Headroom.TargetFreeGiB = 0
	if s.CleanupGoalFreeGiB() != 0 {
		t.Fatal("zero goal did not preserve disabled cadence")
	}

}

func TestRecoveryReviewConfigAgreement(t *testing.T) {
	validator, err := schema.NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	valid := func() map[string]any {
		return map[string]any{
			"authority_id": "anx", "workspace": "omi", "subject_ref": "card:retained-worktrees",
			"document": "/var/tmp/hostctl/recovery-review.json", "regenerable_names": []any{"node_modules", ".venv"},
		}
	}
	asExchange := func(r map[string]any) {
		delete(r, "workspace")
		delete(r, "subject_ref")
		r["authority_id"], r["exchange_dir"] = "exchange", "/var/tmp/hostctl/review-exchange"
	}
	names := make([]any, 33)
	for i := range names {
		names[i] = fmt.Sprintf("n%d", i)
	}
	for _, tc := range []struct {
		name           string
		mutate         func(map[string]any)
		withoutSalvage bool
		valid          bool
	}{
		{name: "minimal", mutate: func(map[string]any) {}, valid: true},
		{name: "bounds", mutate: func(r map[string]any) { r["max_items"] = 20; r["decision_max_age_hours"] = 168 }, valid: true},
		{name: "unknown_member", mutate: func(r map[string]any) { r["auto_reclaim"] = true }},
		{name: "unshipped_authority", mutate: func(r map[string]any) { r["authority_id"] = "slack" }},
		{name: "missing_workspace", mutate: func(r map[string]any) { delete(r, "workspace") }},
		{name: "dot_workspace", mutate: func(r map[string]any) { r["workspace"] = ".." }},
		{name: "subject_not_card", mutate: func(r map[string]any) { r["subject_ref"] = "thread:x" }},
		{name: "relative_document", mutate: func(r map[string]any) { r["document"] = "review.json" }},
		{name: "empty_names", mutate: func(r map[string]any) { r["regenerable_names"] = []any{} }},
		{name: "dot_name", mutate: func(r map[string]any) { r["regenerable_names"] = []any{"."} }},
		{name: "path_name", mutate: func(r map[string]any) { r["regenerable_names"] = []any{"a/b"} }},
		{name: "duplicate_names", mutate: func(r map[string]any) { r["regenerable_names"] = []any{"build", "build"} }},
		{name: "too_many_names", mutate: func(r map[string]any) { r["regenerable_names"] = names }},
		{name: "zero_items", mutate: func(r map[string]any) { r["max_items"] = 0 }},
		{name: "too_many_items", mutate: func(r map[string]any) { r["max_items"] = 21 }},
		{name: "zero_age", mutate: func(r map[string]any) { r["decision_max_age_hours"] = 0 }},
		{name: "long_age", mutate: func(r map[string]any) { r["decision_max_age_hours"] = 169 }},
		{name: "without_salvage", mutate: func(map[string]any) {}, withoutSalvage: true},
		{name: "compact_bounds", mutate: func(r map[string]any) { r["compact_after_hours"] = 8760 }, valid: true},
		{name: "compact_zero", mutate: func(r map[string]any) { r["compact_after_hours"] = 0 }},
		{name: "compact_long", mutate: func(r map[string]any) { r["compact_after_hours"] = 8761 }},
		{name: "unshipped_authority", mutate: func(r map[string]any) { r["authority_id"] = "other" }},
		{name: "anx_with_exchange_dir", mutate: func(r map[string]any) { r["exchange_dir"] = "/var/tmp/hostctl/review-exchange" }},
		{name: "exchange", mutate: asExchange, valid: true},
		{name: "exchange_without_dir", mutate: func(r map[string]any) { asExchange(r); delete(r, "exchange_dir") }},
		{name: "exchange_relative_dir", mutate: func(r map[string]any) { asExchange(r); r["exchange_dir"] = "review-exchange" }},
		{name: "exchange_trailing_slash_dir", mutate: func(r map[string]any) { asExchange(r); r["exchange_dir"] = "/var/tmp/x/" }},
		{name: "exchange_dotdot_dir", mutate: func(r map[string]any) { asExchange(r); r["exchange_dir"] = "/var/tmp/../x" }},
		{name: "exchange_root_dir", mutate: func(r map[string]any) { asExchange(r); r["exchange_dir"] = "/" }},
		{name: "exchange_with_workspace", mutate: func(r map[string]any) { asExchange(r); r["workspace"] = "omi" }},
		{name: "exchange_with_subject", mutate: func(r map[string]any) { asExchange(r); r["subject_ref"] = "card:c" }},
		{name: "exchange_bounds", mutate: func(r map[string]any) { asExchange(r); r["max_items"] = 20; r["compact_after_hours"] = 24 }, valid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var doc map[string]any
			if err := json.Unmarshal(readAgreementFixture(t, "valid-judged-salvage"), &doc); err != nil {
				t.Fatal(err)
			}
			for _, raw := range doc["classes"].(map[string]any) {
				destroy := raw.(map[string]any)["destroy"].(map[string]any)
				review := valid()
				tc.mutate(review)
				destroy["recovery_review"] = review
				if tc.withoutSalvage {
					delete(destroy, "salvage")
					delete(destroy, "salvage_root")
				}
			}
			data, err := json.Marshal(doc)
			if err != nil {
				t.Fatal(err)
			}
			diagnostics := goVerdict(data)
			ga := len(diagnostics) == 0
			sa := len(validator.ValidateJSON(storageConfigSchemaID, data)) == 0
			if ga != tc.valid || sa != tc.valid {
				t.Fatalf("go=%v schema=%v want=%v diagnostics=%v", ga, sa, tc.valid, diagnostics)
			}
		})
	}
}

// recovery_compaction is the review-free form of compact_after_hours: Go and
// the schema agree on its members, bounds, salvage requirement and its
// exclusion of recovery_review.
func TestRecoveryCompactionConfigAgreement(t *testing.T) {
	validator, err := schema.NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	valid := func() map[string]any {
		return map[string]any{"compact_after_hours": 6, "regenerable_names": []any{"node_modules", ".venv"}}
	}
	names := make([]any, 33)
	for i := range names {
		names[i] = fmt.Sprintf("n%d", i)
	}
	for _, tc := range []struct {
		name           string
		mutate         func(map[string]any)
		withoutSalvage bool
		withReview     bool
		valid          bool
	}{
		{name: "minimal", mutate: func(map[string]any) {}, valid: true},
		{name: "bounds", mutate: func(r map[string]any) { r["compact_after_hours"] = 8760 }, valid: true},
		{name: "unknown_member", mutate: func(r map[string]any) { r["document"] = "/var/tmp/x.json" }},
		{name: "missing_hours", mutate: func(r map[string]any) { delete(r, "compact_after_hours") }},
		{name: "zero_hours", mutate: func(r map[string]any) { r["compact_after_hours"] = 0 }},
		{name: "long_hours", mutate: func(r map[string]any) { r["compact_after_hours"] = 8761 }},
		{name: "missing_names", mutate: func(r map[string]any) { delete(r, "regenerable_names") }},
		{name: "empty_names", mutate: func(r map[string]any) { r["regenerable_names"] = []any{} }},
		{name: "dot_name", mutate: func(r map[string]any) { r["regenerable_names"] = []any{".."} }},
		{name: "path_name", mutate: func(r map[string]any) { r["regenerable_names"] = []any{"a/b"} }},
		{name: "duplicate_names", mutate: func(r map[string]any) { r["regenerable_names"] = []any{"build", "build"} }},
		{name: "too_many_names", mutate: func(r map[string]any) { r["regenerable_names"] = names }},
		{name: "without_salvage", mutate: func(map[string]any) {}, withoutSalvage: true},
		{name: "with_review", mutate: func(map[string]any) {}, withReview: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var doc map[string]any
			if err := json.Unmarshal(readAgreementFixture(t, "valid-judged-salvage"), &doc); err != nil {
				t.Fatal(err)
			}
			for _, raw := range doc["classes"].(map[string]any) {
				destroy := raw.(map[string]any)["destroy"].(map[string]any)
				compaction := valid()
				tc.mutate(compaction)
				destroy["recovery_compaction"] = compaction
				if tc.withReview {
					destroy["recovery_review"] = map[string]any{
						"authority_id": "anx", "workspace": "omi", "subject_ref": "card:retained-worktrees",
						"document": "/var/tmp/hostctl/recovery-review.json", "regenerable_names": []any{"node_modules"},
					}
				}
				if tc.withoutSalvage {
					delete(destroy, "salvage")
					delete(destroy, "salvage_root")
				}
			}
			data, err := json.Marshal(doc)
			if err != nil {
				t.Fatal(err)
			}
			diagnostics := goVerdict(data)
			ga := len(diagnostics) == 0
			sa := len(validator.ValidateJSON(storageConfigSchemaID, data)) == 0
			if ga != tc.valid || sa != tc.valid {
				t.Fatalf("go=%v schema=%v want=%v diagnostics=%v", ga, sa, tc.valid, diagnostics)
			}
		})
	}
}

// pin_retention is valid only on a whole-worktree reclaim class; both the
// schema and Go refuse it on an artifacts class.
func TestPinRetentionRefusedOnArtifactsClass(t *testing.T) {
	validator, err := schema.NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	base := readAgreementFixture(t, "valid-worktree-artifacts")
	if d, s := goVerdict(base), validator.ValidateJSON(storageConfigSchemaID, base); len(d) != 0 || len(s) != 0 {
		t.Fatalf("baseline fixture invalid: go=%v schema=%v", d, s)
	}
	var doc map[string]any
	if err := json.Unmarshal(base, &doc); err != nil {
		t.Fatal(err)
	}
	added := 0
	for _, raw := range doc["classes"].(map[string]any) {
		class := raw.(map[string]any)
		destroy, ok := class["destroy"].(map[string]any)
		if !ok {
			destroy = map[string]any{"scope": "artifacts"}
			class["destroy"] = destroy
		}
		destroy["pin_retention"] = map[string]any{"repositories": []any{"/repo/.git"}}
		added++
	}
	if added == 0 {
		t.Fatal("fixture has no class")
	}
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if len(goVerdict(data)) == 0 {
		t.Fatal("go accepted pin_retention on an artifacts class")
	}
	if len(validator.ValidateJSON(storageConfigSchemaID, data)) == 0 {
		t.Fatal("schema accepted pin_retention on an artifacts class")
	}
}

func TestPinRetentionConfigAgreement(t *testing.T) {
	validator, err := schema.NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		value map[string]any
		valid bool
	}{
		{name: "minimal", value: map[string]any{"repositories": []any{"/repo/.git"}}, valid: true},
		{name: "full", value: map[string]any{"repositories": []any{"/repo/.git", "/other/.git"}, "remote": "upstream", "max_age_hours": 2160}, valid: true},
		{name: "bounds", value: map[string]any{"repositories": []any{"/repo/.git"}, "max_age_hours": 87600}, valid: true},
		{name: "no_repositories", value: map[string]any{"repositories": []any{}}},
		{name: "relative_repository", value: map[string]any{"repositories": []any{"repo/.git"}}},
		{name: "dotdot_repository", value: map[string]any{"repositories": []any{"/repo/../other/.git"}}},
		{name: "dot_repository", value: map[string]any{"repositories": []any{"/repo/./.git"}}},
		{name: "trailing_slash_repository", value: map[string]any{"repositories": []any{"/repo/.git/"}}},
		{name: "double_slash_repository", value: map[string]any{"repositories": []any{"/repo//.git"}}},
		{name: "duplicate_repository", value: map[string]any{"repositories": []any{"/repo/.git", "/repo/.git"}}},
		{name: "bad_remote", value: map[string]any{"repositories": []any{"/repo/.git"}, "remote": "a/b"}},
		{name: "short_age", value: map[string]any{"repositories": []any{"/repo/.git"}, "max_age_hours": 167}},
		{name: "long_age", value: map[string]any{"repositories": []any{"/repo/.git"}, "max_age_hours": 87601}},
		{name: "unknown_member", value: map[string]any{"repositories": []any{"/repo/.git"}, "all": true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var doc map[string]any
			if err := json.Unmarshal(readAgreementFixture(t, "valid-judged-salvage"), &doc); err != nil {
				t.Fatal(err)
			}
			for _, raw := range doc["classes"].(map[string]any) {
				raw.(map[string]any)["destroy"].(map[string]any)["pin_retention"] = tc.value
			}
			data, err := json.Marshal(doc)
			if err != nil {
				t.Fatal(err)
			}
			diagnostics := goVerdict(data)
			ga := len(diagnostics) == 0
			sa := len(validator.ValidateJSON(storageConfigSchemaID, data)) == 0
			if ga != tc.valid || sa != tc.valid {
				t.Fatalf("go=%v schema=%v want=%v diagnostics=%v", ga, sa, tc.valid, diagnostics)
			}
		})
	}
}

// The document must sit outside the salvage root it reviews. JSON Schema
// cannot compare two members, so this one rule is Go-only.
func TestRecoveryReviewDocumentOutsideSalvageRoot(t *testing.T) {
	var doc map[string]any
	if err := json.Unmarshal(readAgreementFixture(t, "valid-judged-salvage"), &doc); err != nil {
		t.Fatal(err)
	}
	for _, raw := range doc["classes"].(map[string]any) {
		destroy := raw.(map[string]any)["destroy"].(map[string]any)
		destroy["recovery_review"] = map[string]any{
			"authority_id": "anx", "workspace": "omi", "subject_ref": "card:c",
			"document": destroy["salvage_root"].(string) + "/review.json", "regenerable_names": []any{"node_modules"},
		}
	}
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if !hasDiagnosticCode(goVerdict(data), "config_value_invalid") {
		t.Fatal("review document inside the salvage root was accepted")
	}
}

// A prescription that does not name parent_has_dir must encode exactly as it
// did before the member existed: its sentinels feed the class selector digest
// and plan bindings, so an empty parent_dirs_by_candidate key appearing here
// would move every recorded digest.
func TestSentinelsWithoutParentHasDirEncodeUnchanged(t *testing.T) {
	var storage Storage
	if err := json.Unmarshal(readAgreementFixture(t, "valid-worktree-artifacts"), &storage); err != nil {
		t.Fatal(err)
	}
	var classNames []string
	for name := range storage.Classes {
		classNames = append(classNames, name)
	}
	sort.Strings(classNames)
	var encoded []string
	for _, name := range classNames {
		data, err := json.Marshal(storage.Classes[name].Sentinels)
		if err != nil {
			t.Fatal(err)
		}
		encoded = append(encoded, name+"="+string(data))
	}
	got := strings.Join(encoded, "\n")
	const want = `worktree-artifacts={"ignored":{"type":"git_ignored"},"parents":{"type":"parent_has_file","parent_files_by_candidate":{".build":{"all_of":[],"any_of":["Package.swift"]},"node_modules":{"all_of":[],"any_of":["package.json"]}}}}`
	if got != want {
		t.Fatalf("sentinel encoding without parent_has_dir moved:\n got %s\nwant %s", got, want)
	}
}

// The exchange directory is written by deciders: hostctl's own review record
// must not live there, and neither may it sit inside the salvage root it
// reviews. JSON Schema cannot compare two members, so these are Go-only.
func TestRecoveryReviewExchangeDirectoryPlacement(t *testing.T) {
	for name, place := range map[string]func(destroy map[string]any) (string, string){
		"document_inside_exchange": func(map[string]any) (string, string) {
			return "/var/tmp/review-exchange", "/var/tmp/review-exchange/review.json"
		},
		"document_is_exchange": func(map[string]any) (string, string) {
			return "/var/tmp/review-exchange", "/var/tmp/review-exchange"
		},
		"exchange_inside_salvage": func(destroy map[string]any) (string, string) {
			return destroy["salvage_root"].(string) + "/exchange", "/var/tmp/review.json"
		},
	} {
		t.Run(name, func(t *testing.T) {
			var doc map[string]any
			if err := json.Unmarshal(readAgreementFixture(t, "valid-judged-salvage"), &doc); err != nil {
				t.Fatal(err)
			}
			for _, raw := range doc["classes"].(map[string]any) {
				destroy := raw.(map[string]any)["destroy"].(map[string]any)
				dir, document := place(destroy)
				destroy["recovery_review"] = map[string]any{"authority_id": "exchange", "exchange_dir": dir, "document": document, "regenerable_names": []any{"node_modules"}}
			}
			data, err := json.Marshal(doc)
			if err != nil {
				t.Fatal(err)
			}
			if !hasDiagnosticCode(goVerdict(data), "config_value_invalid") {
				t.Fatal("misplaced exchange was accepted")
			}
		})
	}
}

// An absent previous authority must stay absent through a decode and encode:
// re-emitting it as an empty object would turn a valid prescription invalid.
func TestSupervisorWithoutPreviousAuthorityRoundTripsAbsent(t *testing.T) {
	storage, diagnostics := decodeStorage(readAgreementFixture(t, "valid-supervisor-no-previous-authority"))
	if len(diagnostics) != 0 {
		t.Fatalf("decode failed: %s", formatDiagnostics(diagnostics))
	}
	if storage.Supervisor == nil || storage.Supervisor.PreviousAuthority != (PreviousAuthority{}) {
		t.Fatalf("supervisor = %+v, want a schedule and no previous authority", storage.Supervisor)
	}
	roundTrip, err := json.Marshal(storage)
	if err != nil {
		t.Fatal(err)
	}
	var generic map[string]any
	if err := json.Unmarshal(roundTrip, &generic); err != nil {
		t.Fatal(err)
	}
	if _, present := generic["supervisor"].(map[string]any)["previous_authority"]; present {
		t.Fatalf("round-trip introduced previous_authority: %s", roundTrip)
	}
	if _, diagnostics := decodeStorage(roundTrip); len(diagnostics) != 0 {
		t.Fatalf("round-trip no longer validates: %s", formatDiagnostics(diagnostics))
	}
}
