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
	return []string{"tier1_worktree_artifacts", "tier3_scratch_tmp", "tier4_dev_bundles"}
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
	if recipe.FreeSpace.ToleranceBytes != 1073741824 {
		t.Errorf("tolerance_bytes = %d", recipe.FreeSpace.ToleranceBytes)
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
			name:    "empty class list",
			mutate:  func(r map[string]any) { r["classes"] = []any{} },
			wantSub: "classes is empty",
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

func TestLoadRecipeMissingFile(t *testing.T) {
	if _, err := LoadRecipe(filepath.Join(t.TempDir(), "absent.json"), testParsers()); err == nil {
		t.Fatal("a missing recipe was accepted")
	}
}

// TestCommittedRecipesLoad holds every recipe in docs/comparison/ to the
// loader.
//
// The recipes there are not examples; they are the ones real bundles were
// recorded from, and a recorded bundle's tolerances are only checkable against
// the recipe that produced it. A validation rule tightened later must therefore
// either keep accepting those recipes or be recognised as invalidating recorded
// evidence. Pointing this test at the real files rather than a testdata copy is
// deliberate: a template that drifts from the recipe actually in use teaches the
// wrong shape.
func TestCommittedRecipesLoad(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join("..", "..", "docs", "comparison", "*.recipe.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Fatal("no recipes in docs/comparison/; the harness has no recorded provenance to check")
	}
	for _, path := range paths {
		t.Run(filepath.Base(path), func(t *testing.T) {
			recipe, err := LoadRecipe(path, testParsers())
			if err != nil {
				t.Fatalf("committed recipe does not load: %v", err)
			}
			if len(recipe.Classes) == 0 {
				t.Error("recipe compares no class")
			}
		})
	}
}
