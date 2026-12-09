package comparison

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// testParsers stands in for incumbent.Parsers(). The registry is passed into
// LoadRecipe rather than imported, so these tests do not depend on the incumbent
// package's contents.
func testParsers() []string {
	return []string{"git_count_objects_garbage", "tier1_worktree_artifacts", "tier2_worktrees", "tier3_scratch_tmp", "tier4_dev_bundles"}
}

// baseRecipe is a valid recipe as a decoded document, so a test can invalidate
// exactly one thing and assert the loader refuses it.
func baseRecipe() map[string]any {
	return map[string]any{
		"schema_version": "1.0",
		"milestone":      "M1",
		"host_id":        "darwin:584C39C3-B791-5F16-BA64-6DA142294194",
		"host_nick":      "m4-air",
		"hostctl_binary": "./hostctl",
		"config_path":    "/Users/operator/hostctl-config/hosts/m4-air",
		"quiescence": map[string]any{
			"basis":             "container identity, device membership, and thresholds are structural; only the byte counters move within a window whose TMPDIR is under test",
			"volatile_pointers": []any{"/capacity/free_bytes", "/capacity/used_bytes"},
		},
		"free_space": map[string]any{
			"incumbent_argv":  []any{"/usr/bin/python3", "/Users/operator/.hermes/scripts/cleanup_run_log.py", "free", "/Volumes/scratch"},
			"tolerance_bytes": 1073741824,
			"tolerance_basis": "the largest allocation delta measured across ten idle windows, rounded up to 1 GiB, fixed before this run",
		},
		"classes": []any{
			map[string]any{
				"class":                     "worktree-artifacts",
				"parser":                    "tier1_worktree_artifacts",
				"incumbent_argv":            []any{"/usr/bin/python3", "/Users/operator/.hermes/reap_worktree_artifacts.py", "--stats"},
				"incumbent_timeout_seconds": 900,
			},
		},
		"evidence": []any{
			map[string]any{
				"kind":        "filesystem_snapshot",
				"description": "the scratch tmp root, one level deep",
				"path":        "/Volumes/scratch/tmp",
				"method":      "listing_digest",
				"max_depth":   1,
			},
			map[string]any{
				"kind":        "process_snapshot",
				"description": "every running process",
				"method":      "command",
				"argv":        []any{"/bin/ps", "-Ao", "pid,comm"},
			},
		},
	}
}

// statusSection is a valid status step, in the same decoded-document form as
// baseRecipe, so a test can break exactly one rule in it.
func statusSection() map[string]any {
	return map[string]any{
		"hostctl_command":           []any{"storage", "status"},
		"incumbent_argv":            []any{"/Users/operator/.local/bin/macctl", "cleanup", "status", "--json"},
		"incumbent_timeout_seconds": 120,
		"fields": []any{
			map[string]any{
				"field":             "container_reference",
				"kind":              "exact",
				"hostctl_pointer":   "/capacity/reference",
				"incumbent_pointer": "/reference",
			},
			map[string]any{
				"field":             "container_free_bytes",
				"kind":              "numeric",
				"hostctl_pointer":   "/capacity/free_bytes",
				"incumbent_pointer": "/free_bytes",
				"tolerance":         1073741824,
				"tolerance_basis":   "one GiB, the largest allocation delta measured across ten idle windows before this recipe was committed",
			},
			map[string]any{
				"field":                 "growth_bytes_per_hour",
				"kind":                  "numeric",
				"hostctl_pointer":       "/growth/bytes_per_hour",
				"incumbent_pointer":     "/growth_gib_per_hour",
				"incumbent_scale":       1073741824,
				"incumbent_scale_basis": "macctl reports GiB per hour; this converts to bytes per hour",
				"tolerance":             10737418240,
				"tolerance_basis":       "ten GiB per hour, the resolution the two estimators are expected to agree to",
			},
			map[string]any{
				"field":             "volume_membership_count",
				"kind":              "count",
				"hostctl_pointer":   "/capacity/device_membership",
				"incumbent_pointer": "/volumes",
			},
		},
	}
}

// statusOnlyRecipe drops both the classes and the free_space steps, which is
// the shape a host whose incumbent has no per-class dry run and no free-space
// primitive of its own can offer.
func statusOnlyRecipe() map[string]any {
	document := baseRecipe()
	delete(document, "classes")
	delete(document, "free_space")
	document["status"] = statusSection()
	return document
}

// mutateStatusField returns a mutation that edits one field of the status step.
func mutateStatusField(index int, edit func(map[string]any)) func(map[string]any) {
	return func(document map[string]any) {
		fields := document["status"].(map[string]any)["fields"].([]any)
		edit(fields[index].(map[string]any))
	}
}

func writeRecipe(t *testing.T, document map[string]any) string {
	t.Helper()
	data, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "recipe.json")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadRecipeAcceptsAValidRecipe(t *testing.T) {
	path := writeRecipe(t, baseRecipe())
	recipe, err := LoadRecipe(path, testParsers())
	if err != nil {
		t.Fatalf("valid recipe rejected: %v", err)
	}
	if !strings.HasPrefix(recipe.SourceDigest, "sha256:") {
		t.Errorf("SourceDigest = %q, want a sha256 digest", recipe.SourceDigest)
	}
	if !filepath.IsAbs(recipe.SourcePath) {
		t.Errorf("SourcePath = %q, want an absolute path", recipe.SourcePath)
	}
	if recipe.FreeSpace == nil || recipe.FreeSpace.ToleranceBytes != 1073741824 {
		t.Errorf("free_space = %+v", recipe.FreeSpace)
	}
	if recipe.Status != nil {
		t.Error("a recipe with no status section loaded with one")
	}
}

// TestLoadRecipeAcceptsAStatusOnlyRecipe is the M0 shape: an incumbent with no
// per-class dry run and no free-space primitive of its own still has a whole-host
// description to be held to.
func TestLoadRecipeAcceptsAStatusOnlyRecipe(t *testing.T) {
	recipe, err := LoadRecipe(writeRecipe(t, statusOnlyRecipe()), testParsers())
	if err != nil {
		t.Fatalf("status-only recipe rejected: %v", err)
	}
	if len(recipe.Classes) != 0 || recipe.FreeSpace != nil {
		t.Errorf("classes = %d, free_space = %+v; both were absent from the document", len(recipe.Classes), recipe.FreeSpace)
	}
	if recipe.Status == nil {
		t.Fatal("status section did not load")
	}
	if len(recipe.Status.Fields) != 4 {
		t.Fatalf("status.fields = %d, want 4", len(recipe.Status.Fields))
	}
	growth := recipe.Status.Fields[2]
	if growth.ScaleValue() != 1073741824 {
		t.Errorf("incumbent_scale = %v", growth.ScaleValue())
	}
	if growth.ToleranceValue() != 10737418240 {
		t.Errorf("tolerance = %v", growth.ToleranceValue())
	}
	// A field with neither declared must not inherit a scale of zero, which
	// would compare hostctl's reading against nothing.
	if reference := recipe.Status.Fields[0]; reference.ScaleValue() != 1 || reference.ToleranceValue() != 0 {
		t.Errorf("undeclared scale/tolerance = %v/%v, want 1/0", reference.ScaleValue(), reference.ToleranceValue())
	}
}

// TestLoadRecipeAcceptsARecipeWithNoFreeSpaceStep holds the rule that free_space
// is a property of the incumbent, not of the harness: an incumbent with no
// free-space primitive is not required to pretend it has one.
func TestLoadRecipeAcceptsARecipeWithNoFreeSpaceStep(t *testing.T) {
	document := baseRecipe()
	delete(document, "free_space")
	recipe, err := LoadRecipe(writeRecipe(t, document), testParsers())
	if err != nil {
		t.Fatalf("class-only recipe rejected: %v", err)
	}
	if recipe.FreeSpace != nil {
		t.Error("a recipe with no free_space section loaded with one")
	}
}

// TestLoadRecipeFailsClosed asserts every refusal the loader owes the run. Each
// case breaks exactly one thing in an otherwise valid recipe, because a loader
// that only rejects wholly malformed input is not fail-closed.
func TestLoadRecipeFailsClosed(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(map[string]any)
		wantSub string
	}{
		{
			name:    "unknown schema version",
			mutate:  func(r map[string]any) { r["schema_version"] = "2.0" },
			wantSub: "schema_version",
		},
		{
			name:    "unknown member",
			mutate:  func(r map[string]any) { r["tolerance_bytes_v2"] = 1 },
			wantSub: "unknown field",
		},
		{
			name:    "empty milestone",
			mutate:  func(r map[string]any) { r["milestone"] = "" },
			wantSub: "milestone",
		},
		{
			name:    "empty host id",
			mutate:  func(r map[string]any) { r["host_id"] = "" },
			wantSub: "host_id",
		},
		{
			name:    "relative config path",
			mutate:  func(r map[string]any) { r["config_path"] = "hosts/m4-air" },
			wantSub: "not absolute",
		},
		{
			name: "missing quiescence basis",
			mutate: func(r map[string]any) {
				r["quiescence"].(map[string]any)["basis"] = "   "
			},
			wantSub: "quiescence.basis",
		},
		{
			name: "volatile pointer that is not a JSON pointer",
			mutate: func(r map[string]any) {
				r["quiescence"].(map[string]any)["volatile_pointers"] = []any{"capacity.free_bytes"}
			},
			wantSub: "RFC 6901",
		},
		{
			name: "missing tolerance basis",
			mutate: func(r map[string]any) {
				r["free_space"].(map[string]any)["tolerance_basis"] = ""
			},
			wantSub: "tolerance_basis",
		},
		{
			name: "negative tolerance",
			mutate: func(r map[string]any) {
				r["free_space"].(map[string]any)["tolerance_bytes"] = -1
			},
			wantSub: "negative",
		},
		{
			name: "relative free-space program",
			mutate: func(r map[string]any) {
				r["free_space"].(map[string]any)["incumbent_argv"] = []any{"python3", "free"}
			},
			wantSub: "not an absolute path",
		},
		{
			name: "nothing to compare",
			mutate: func(r map[string]any) {
				r["classes"] = []any{}
				delete(r, "free_space")
			},
			wantSub: "a run that compares nothing is not evidence",
		},
		{
			name: "unknown parser id",
			mutate: func(r map[string]any) {
				r["classes"].([]any)[0].(map[string]any)["parser"] = "tier9_imaginary"
			},
			wantSub: "unknown parser",
		},
		{
			name: "duplicate class",
			mutate: func(r map[string]any) {
				first := r["classes"].([]any)[0]
				r["classes"] = []any{first, first}
			},
			wantSub: "appears twice",
		},
		{
			name: "relative incumbent program",
			mutate: func(r map[string]any) {
				r["classes"].([]any)[0].(map[string]any)["incumbent_argv"] = []any{"reap.py", "--stats"}
			},
			wantSub: "not an absolute path",
		},
		{
			name: "no incumbent timeout",
			mutate: func(r map[string]any) {
				r["classes"].([]any)[0].(map[string]any)["incumbent_timeout_seconds"] = 0
			},
			wantSub: "incumbent_timeout_seconds",
		},
		{
			name:    "empty evidence list",
			mutate:  func(r map[string]any) { r["evidence"] = []any{} },
			wantSub: "evidence is empty",
		},
		{
			name: "unknown evidence kind",
			mutate: func(r map[string]any) {
				r["evidence"].([]any)[0].(map[string]any)["kind"] = "vibes"
			},
			wantSub: "unknown kind",
		},
		{
			name: "unknown evidence method",
			mutate: func(r map[string]any) {
				r["evidence"].([]any)[0].(map[string]any)["method"] = "eyeball"
			},
			wantSub: "unknown method",
		},
		{
			name: "unknown evidence capture",
			mutate: func(r map[string]any) {
				r["evidence"].([]any)[0].(map[string]any)["capture"] = "whenever"
			},
			wantSub: "capture",
		},
		{
			name: "no before evidence",
			mutate: func(r map[string]any) {
				for _, item := range r["evidence"].([]any) {
					item.(map[string]any)["capture"] = "after"
				}
			},
			wantSub: "no before observation",
		},
		{
			name: "relative evidence path",
			mutate: func(r map[string]any) {
				r["evidence"].([]any)[0].(map[string]any)["path"] = "tmp"
			},
			wantSub: "not absolute",
		},
		{
			name: "listing evidence with argv",
			mutate: func(r map[string]any) {
				r["evidence"].([]any)[0].(map[string]any)["argv"] = []any{"/bin/ls"}
			},
			wantSub: "does not take argv",
		},
		{
			name: "command evidence with a relative program",
			mutate: func(r map[string]any) {
				r["evidence"].([]any)[1].(map[string]any)["argv"] = []any{"ps", "-Ao", "pid,comm"}
			},
			wantSub: "not an absolute path",
		},
		{
			name: "evidence with no description",
			mutate: func(r map[string]any) {
				r["evidence"].([]any)[1].(map[string]any)["description"] = ""
			},
			wantSub: "description",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			document := baseRecipe()
			test.mutate(document)
			_, err := LoadRecipe(writeRecipe(t, document), testParsers())
			if err == nil {
				t.Fatalf("recipe was accepted; expected a refusal mentioning %q", test.wantSub)
			}
			if !strings.Contains(err.Error(), test.wantSub) {
				t.Errorf("error %q does not mention %q", err, test.wantSub)
			}
		})
	}
}

// TestLoadRecipeFailsClosedOnTheStatusStep is the status step's half of the
// loader's obligations. Every rule here is checked before the run because the
// status step's inputs are a live host reading: a recipe found unusable
// afterwards has already spent the window it was meant to describe.
func TestLoadRecipeFailsClosedOnTheStatusStep(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(map[string]any)
		wantSub string
	}{
		{
			name: "no hostctl command",
			mutate: func(r map[string]any) {
				r["status"].(map[string]any)["hostctl_command"] = []any{}
			},
			wantSub: "status.hostctl_command is empty",
		},
		{
			name: "empty hostctl command token",
			mutate: func(r map[string]any) {
				r["status"].(map[string]any)["hostctl_command"] = []any{"storage", "  "}
			},
			wantSub: "hostctl_command[1] is empty",
		},
		{
			name: "hostctl command is a program path",
			mutate: func(r map[string]any) {
				r["status"].(map[string]any)["hostctl_command"] = []any{"/usr/local/bin/hostctl", "storage", "status"}
			},
			wantSub: "is an absolute path",
		},
		{
			name: "hostctl command starts with a flag",
			mutate: func(r map[string]any) {
				r["status"].(map[string]any)["hostctl_command"] = []any{"--json", "storage", "status"}
			},
			wantSub: "is a flag, not a subcommand",
		},
		{
			name: "relative incumbent program",
			mutate: func(r map[string]any) {
				r["status"].(map[string]any)["incumbent_argv"] = []any{"macctl", "cleanup", "status", "--json"}
			},
			wantSub: "not an absolute path",
		},
		{
			name: "no incumbent argv",
			mutate: func(r map[string]any) {
				r["status"].(map[string]any)["incumbent_argv"] = []any{}
			},
			wantSub: "status.incumbent_argv is empty",
		},
		{
			name: "no fields",
			mutate: func(r map[string]any) {
				r["status"].(map[string]any)["fields"] = []any{}
			},
			wantSub: "status.fields is empty",
		},
		{
			name:    "empty field name",
			mutate:  mutateStatusField(0, func(f map[string]any) { f["field"] = " " }),
			wantSub: "field is empty",
		},
		{
			name: "duplicate field name",
			mutate: func(r map[string]any) {
				fields := r["status"].(map[string]any)["fields"].([]any)
				r["status"].(map[string]any)["fields"] = []any{fields[0], fields[0]}
			},
			wantSub: "appears twice",
		},
		{
			name:    "unknown kind",
			mutate:  mutateStatusField(0, func(f map[string]any) { f["kind"] = "roughly" }),
			wantSub: "unknown kind",
		},
		{
			name:    "missing hostctl pointer",
			mutate:  mutateStatusField(0, func(f map[string]any) { f["hostctl_pointer"] = "" }),
			wantSub: "hostctl_pointer is empty",
		},
		{
			name:    "hostctl pointer is not a pointer",
			mutate:  mutateStatusField(0, func(f map[string]any) { f["hostctl_pointer"] = "capacity.reference" }),
			wantSub: "RFC 6901",
		},
		{
			name:    "incumbent pointer is not a pointer",
			mutate:  mutateStatusField(0, func(f map[string]any) { f["incumbent_pointer"] = "reference" }),
			wantSub: "RFC 6901",
		},
		{
			name:    "wildcard pointer",
			mutate:  mutateStatusField(3, func(f map[string]any) { f["hostctl_pointer"] = "/devices/*/used_bytes" }),
			wantSub: "wildcard",
		},
		{
			name: "tolerance on a non-numeric field",
			mutate: mutateStatusField(0, func(f map[string]any) {
				f["tolerance"] = 1
				f["tolerance_basis"] = "one what?"
			}),
			wantSub: "tolerance is only meaningful",
		},
		{
			name:    "negative tolerance",
			mutate:  mutateStatusField(1, func(f map[string]any) { f["tolerance"] = -1 }),
			wantSub: "negative",
		},
		{
			name:    "tolerance with no basis",
			mutate:  mutateStatusField(1, func(f map[string]any) { f["tolerance_basis"] = "  " }),
			wantSub: "tolerance_basis is empty",
		},
		{
			name: "basis for a tolerance that was never declared",
			mutate: mutateStatusField(0, func(f map[string]any) {
				f["tolerance_basis"] = "a basis for nothing"
			}),
			wantSub: "states a basis for no tolerance",
		},
		{
			name: "scale on a non-numeric field",
			mutate: mutateStatusField(3, func(f map[string]any) {
				f["incumbent_scale"] = 1024
				f["incumbent_scale_basis"] = "counts do not have units"
			}),
			wantSub: "incumbent_scale is only meaningful",
		},
		{
			name:    "zero scale",
			mutate:  mutateStatusField(2, func(f map[string]any) { f["incumbent_scale"] = 0 }),
			wantSub: "zero",
		},
		{
			name:    "scale with no basis",
			mutate:  mutateStatusField(2, func(f map[string]any) { f["incumbent_scale_basis"] = "" }),
			wantSub: "incumbent_scale_basis is empty",
		},
		{
			name: "basis for a scale that was never declared",
			mutate: mutateStatusField(1, func(f map[string]any) {
				f["incumbent_scale_basis"] = "a basis for nothing"
			}),
			wantSub: "states a basis for no scale",
		},
		{
			name: "status field colliding with the free_space entry",
			mutate: func(r map[string]any) {
				r["free_space"] = baseRecipe()["free_space"]
				fields := r["status"].(map[string]any)["fields"].([]any)
				fields[1].(map[string]any)["field"] = "free_bytes"
			},
			wantSub: "already emitted by the free_space step",
		},
		{
			name: "status field colliding with a class entry",
			mutate: func(r map[string]any) {
				r["classes"] = baseRecipe()["classes"]
				fields := r["status"].(map[string]any)["fields"].([]any)
				fields[0].(map[string]any)["field"] = "worktree-artifacts.matched_count"
			},
			wantSub: "already emitted by class worktree-artifacts",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			document := statusOnlyRecipe()
			test.mutate(document)
			_, err := LoadRecipe(writeRecipe(t, document), testParsers())
			if err == nil {
				t.Fatalf("recipe was accepted; expected a refusal mentioning %q", test.wantSub)
			}
			if !strings.Contains(err.Error(), test.wantSub) {
				t.Errorf("error %q does not mention %q", err, test.wantSub)
			}
		})
	}
}

func TestLoadRecipeMissingFile(t *testing.T) {
	if _, err := LoadRecipe(filepath.Join(t.TempDir(), "absent.json"), testParsers()); err == nil {
		t.Fatal("a missing recipe was accepted")
	}
}

// TestCommittedRecipesLoad holds every committed recipe to the loader: the
// worked example under docs/comparison/ and the synthetic fixtures under
// testdata/recipes/.
//
// Real-host recipes live in each host owner's private config repository, next
// to the bundles recorded from them, and are re-checked there. The fixtures
// here carry the shapes those recipes use -- every registered incumbent
// parser, a free-space tolerance, every status field kind including a scaled
// numeric, every evidence kind, and after-only evidence -- with role paths
// instead of real ones. A validation rule tightened later must therefore
// either keep accepting them or be recognised as invalidating recorded
// evidence, which is what this test is for.
func TestCommittedRecipesLoad(t *testing.T) {
	var paths []string
	for _, pattern := range []string{
		filepath.Join("..", "..", "docs", "comparison", "*.recipe.json"),
		filepath.Join("testdata", "recipes", "*.recipe.json"),
	} {
		matched, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		if len(matched) == 0 {
			t.Fatalf("no recipes match %s; the loader has no committed shape to check", pattern)
		}
		paths = append(paths, matched...)
	}
	seenParsers := map[string]bool{}
	seenFieldKinds := map[StatusFieldKind]bool{}
	seenEvidenceKinds := map[EvidenceKind]bool{}
	afterOnly, freeSpace := false, false
	for _, path := range paths {
		t.Run(filepath.Base(path), func(t *testing.T) {
			recipe, err := LoadRecipe(path, testParsers())
			if err != nil {
				t.Fatalf("committed recipe does not load: %v", err)
			}
			if len(recipe.Classes) == 0 && recipe.Status == nil && recipe.FreeSpace == nil {
				t.Error("recipe compares nothing")
			}
			for _, class := range recipe.Classes {
				seenParsers[class.Parser] = true
			}
			if recipe.Status != nil {
				for _, field := range recipe.Status.Fields {
					seenFieldKinds[field.Kind] = true
				}
			}
			for _, item := range recipe.Evidence {
				seenEvidenceKinds[item.Kind] = true
				afterOnly = afterOnly || item.Capture == EvidenceCaptureAfter
			}
			freeSpace = freeSpace || recipe.FreeSpace != nil
		})
	}
	for _, parser := range testParsers() {
		if !seenParsers[parser] {
			t.Errorf("no committed recipe uses incumbent parser %q", parser)
		}
	}
	for _, kind := range StatusFieldKinds() {
		if !seenFieldKinds[kind] {
			t.Errorf("no committed recipe uses status field kind %q", kind)
		}
	}
	for _, kind := range []EvidenceKind{EvidenceFilesystemSnapshot, EvidenceProcessSnapshot, EvidenceFreeSpace, EvidenceLaunchdDomain, EvidenceCommandOutput} {
		if !seenEvidenceKinds[kind] {
			t.Errorf("no committed recipe uses evidence kind %q", kind)
		}
	}
	if !afterOnly {
		t.Error("no committed recipe uses after-only evidence")
	}
	if !freeSpace {
		t.Error("no committed recipe compares free space")
	}
}
