package schema

import (
	"encoding/json"
	"io/fs"
	"sort"
	"strings"
	"testing"
)

// TestValidatorCoversEveryBundledKeyword is the fail-closed guard. If a schema
// edit introduces a keyword the validator does not implement, this test names
// the keyword and the schema file rather than silently under-validating.
func TestValidatorCoversEveryBundledKeyword(t *testing.T) {
	v := newValidator(t)
	if findings := v.UnsupportedKeywords(); len(findings) != 0 {
		t.Fatalf("bundled schemas use keywords outside the validator's supported set:\n  %s\nsupported set: %s",
			strings.Join(findings, "\n  "), strings.Join(SupportedKeywords(), ", "))
	}
}

// TestEveryBundledSchemaLoads pins that the validator sees every bundled schema
// document, each with a unique $id, and that the document count matches the
// bundle.
func TestEveryBundledSchemaLoads(t *testing.T) {
	v := newValidator(t)
	paths, err := fs.Glob(bundled, "json/*.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(v.IDs()) != len(paths) {
		t.Fatalf("loaded %d schema documents, bundle has %d files", len(v.IDs()), len(paths))
	}
	for _, id := range v.IDs() {
		if v.File(id) == "" {
			t.Fatalf("schema $id %q has no backing file", id)
		}
	}
}

// TestBundledSchemaKeywordInventory records the keywords actually in use, so a
// reviewer can see the surface the validator has to cover.
func TestBundledSchemaKeywordInventory(t *testing.T) {
	supported := map[string]bool{}
	for _, keyword := range SupportedKeywords() {
		supported[keyword] = true
	}
	used := map[string]bool{}
	paths, err := fs.Glob(bundled, "json/*.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		data, err := bundled.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var doc any
		if err := json.Unmarshal(data, &doc); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		collectKeywords(doc, used)
	}
	inventory := make([]string, 0, len(used))
	for keyword := range used {
		inventory = append(inventory, keyword)
	}
	sort.Strings(inventory)
	t.Logf("keywords in use: %s", strings.Join(inventory, ", "))
	for _, keyword := range inventory {
		if !supported[keyword] {
			t.Errorf("keyword %q is used by a bundled schema but unsupported", keyword)
		}
	}
}

// collectKeywords over-approximates: it walks every object member name in the
// schema documents. Names that are not keywords (property names, $defs names,
// enum strings) are filtered by intersecting with the supported set in the
// caller, so this is only an informational inventory. The authoritative,
// structure-aware check is UnsupportedKeywords.
func collectKeywords(node any, into map[string]bool) {
	switch typed := node.(type) {
	case map[string]any:
		for name, child := range typed {
			if _, ok := keywordClass(name); ok {
				into[name] = true
			}
			collectKeywords(child, into)
		}
	case []any:
		for _, child := range typed {
			collectKeywords(child, into)
		}
	}
}

func TestValidatorAssertsCoreKeywords(t *testing.T) {
	v := newValidator(t)
	const id = "hostctl/storage-config/2.0"

	base := minimalStoragePrescription()
	if errs := v.Validate(id, base); len(errs) != 0 {
		t.Fatalf("minimal valid prescription rejected: %v", errs)
	}

	cases := []struct {
		name    string
		mutate  func(map[string]any)
		wantSub string
	}{
		{"unknown member", func(d map[string]any) { d["extra"] = true }, "unknown member"},
		{"schema version enum", func(d map[string]any) { d["schema_version"] = "1.0" }, "is not one of"},
		{"missing required", func(d map[string]any) { delete(d, "host_id") }, "missing required member"},
		{"wrong type", func(d map[string]any) { d["host_id"] = float64(3) }, "want string"},
		{"minLength", func(d map[string]any) { d["host_id"] = "" }, "minLength"},
		{"minimum", func(d map[string]any) {
			d["plans"] = map[string]any{"max_age_minutes": float64(0)}
		}, "below minimum"},
		{"maximum", func(d map[string]any) {
			d["automatic"] = map[string]any{"max_items": float64(1), "max_bytes_gib": float64(1e12)}
		}, "above maximum"},
		{"integer type", func(d map[string]any) {
			d["plans"] = map[string]any{"max_age_minutes": 1.5}
		}, "want integer"},
		{"minProperties", func(d map[string]any) { d["classes"] = map[string]any{} }, "minProperties"},
		{"format date-time", func(d map[string]any) { d["reviewed_at"] = "not a timestamp" }, "RFC 3339"},
		{"enum", func(d map[string]any) {
			class(d)["eligibility"] = "sometimes"
		}, "is not one of"},
		{"pattern", func(d map[string]any) {
			class(d)["roots"] = []any{map[string]any{"path": "relative/path", "max_depth": float64(1), "all_children": false, "exclude_names": []any{}}}
		}, "does not match pattern"},
		{"minItems", func(d map[string]any) { class(d)["roots"] = []any{} }, "minItems"},
		{"uniqueItems", func(d map[string]any) {
			class(d)["exact_pins"] = []any{"same", "same"}
		}, "not unique"},
		{"oneOf", func(d map[string]any) {
			class(d)["coverage"] = map[string]any{"min_discovered_items": float64(0)}
		}, "oneOf"},
		{"if/then", func(d map[string]any) {
			class(d)["handler"] = "worktree_artifacts"
		}, "constant"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			document := minimalStoragePrescription()
			testCase.mutate(document)
			errs := v.Validate(id, document)
			if len(errs) == 0 {
				t.Fatalf("mutation was accepted; expected a %q violation", testCase.wantSub)
			}
			if !strings.Contains(strings.Join(errs, "\n"), testCase.wantSub) {
				t.Fatalf("violations %v do not mention %q", errs, testCase.wantSub)
			}
		})
	}
}

func TestManagedFilesPlanRefusalSchema(t *testing.T) {
	v := newValidator(t)
	var document map[string]any
	data := []byte(`{"schema_version":"1.0","host_id":"darwin:TEST","class":"managed-files","adapter_id":"test","created_at":"2026-08-24T12:00:00Z","expires_at":"2026-08-24T12:15:00Z","prescription":{"source":"/config/host","digest":"sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","commit":null,"clean":null},"capability_digest":"sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","reference_count":1,"already_current_count":0,"deferred_count":1,"actions":[],"refusals":[{"name":"doc","target_path":"/target/doc","state":"collision"}],"digest":"sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`)
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	const id = "hostctl/managed-files-plan/1.0"
	if errs := v.Validate(id, document); len(errs) != 0 {
		t.Fatalf("valid per-reference refusal rejected: %v", errs)
	}
	refusal := document["refusals"].([]any)[0].(map[string]any)
	refusal["state"] = "absent"
	if errs := v.Validate(id, document); len(errs) == 0 {
		t.Fatal("refusal with an actionable state was accepted")
	}
}

func TestValidatorFailsClosedOnUnknownKeyword(t *testing.T) {
	v := &Validator{
		docs:  map[string]map[string]any{"test": {"$id": "test", "patternProperties": map[string]any{}}},
		files: map[string]string{"test": "test.schema.json"},
	}
	if findings := v.UnsupportedKeywords(); len(findings) != 1 || !strings.Contains(findings[0], "patternProperties") {
		t.Fatalf("survey did not name the unsupported keyword: %v", findings)
	}
	if errs := v.Validate("test", map[string]any{}); len(errs) != 1 || !strings.Contains(errs[0], "patternProperties") {
		t.Fatalf("validation did not fail closed on the unsupported keyword: %v", errs)
	}
}

func TestValidatorResolvesCrossFileRefs(t *testing.T) {
	v := newValidator(t)
	// envelope.schema.json refs hostctl/config-source/1.0 by $id; context.schema.json
	// refs hostctl/config-source-status/1.0. A broken cross-file ref shows up as a
	// survey finding, which TestValidatorCoversEveryBundledKeyword already fails on;
	// this asserts the resolution actually changes root documents.
	root := v.docs["hostctl/envelope/1.0"]
	refRoot, refSchema, err := v.resolve(root, "hostctl/config-source/1.0")
	if err != nil {
		t.Fatal(err)
	}
	if refRoot["$id"] != "hostctl/config-source/1.0" || refSchema == nil {
		t.Fatalf("cross-file ref did not rebase the root document: %v", refRoot["$id"])
	}
}

func newValidator(t *testing.T) *Validator {
	t.Helper()
	v, err := NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func class(document map[string]any) map[string]any {
	return document["classes"].(map[string]any)["cache"].(map[string]any)
}

// minimalStoragePrescription is the smallest document storage-config/2.0 accepts.
func minimalStoragePrescription() map[string]any {
	return map[string]any{
		"schema_version": "2.0",
		"host_id":        "darwin:TEST",
		"reviewed_at":    "2026-08-01T00:00:00Z",
		"valid_until":    "2027-08-01T00:00:00Z",
		"headroom": map[string]any{
			"warn_free_gib": float64(10), "critical_free_gib": float64(5),
			"protected_reserve_gib": float64(5), "growth_warn_gib_per_hour": float64(1),
		},
		"plans":     map[string]any{"max_age_minutes": float64(30)},
		"automatic": map[string]any{"max_items": float64(500), "max_bytes_gib": float64(200)},
		"classes": map[string]any{
			"cache": map[string]any{
				"eligibility": "auto",
				"handler":     "bounded_tree",
				"handler_parameters": map[string]any{
					"discovery":   map[string]any{"mode": "bounded"},
					"sub_actions": []any{},
				},
				"roots": []any{map[string]any{
					"path": "/tmp/cache", "max_depth": float64(2),
					"all_children": false, "exclude_names": []any{},
				}},
				"name_globs": []any{}, "protect_markers": []any{}, "disposable_markers": []any{},
				"sentinels": map[string]any{}, "require_sentinels": []any{},
				"age":         map[string]any{"source": "self", "min_age_hours": float64(0), "exclude_globs": []any{}},
				"exact_pins":  []any{},
				"coverage":    map[string]any{"min_discovered_items": float64(1), "min_matched_items": float64(1)},
				"description": "minimal bounded-tree class",
			},
		},
	}
}
