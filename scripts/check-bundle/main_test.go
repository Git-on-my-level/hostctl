package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func validBundle(t *testing.T) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "bundle-valid.json"))
	if err != nil {
		t.Fatal(err)
	}
	var bundle map[string]any
	if err := json.Unmarshal(data, &bundle); err != nil {
		t.Fatal(err)
	}
	return bundle
}

func writeBundle(t *testing.T, bundle any) string {
	t.Helper()
	data, err := json.Marshal(bundle)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "bundle.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestValidBundleConforms proves the reference bundle is genuinely acceptable,
// without which every rejection case below could pass for the wrong reason.
func TestValidBundleConforms(t *testing.T) {
	violations, err := CheckBundle(filepath.Join("testdata", "bundle-valid.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(violations) != 0 {
		t.Fatalf("the reference bundle does not conform: %v", violations)
	}
}

// TestBundleRejectionTable is the point of having a schema at all: the failure
// modes PLAN.md's preamble names -- a missing field, an unstated tolerance, an
// omission passed off as agreement, an unreadable timestamp -- have to be
// mechanically detectable, or "agrees" stays a matter of opinion.
func TestBundleRejectionTable(t *testing.T) {
	cases := map[string]struct {
		mutate func(map[string]any)
		expect string
	}{
		"missing host id": {
			func(b map[string]any) { delete(b, "host_id") },
			"host_id",
		},
		"missing redaction statement": {
			// A bundle that simply omits the member is exactly the "redacted or
			// missing fields without saying so" case the preamble forbids.
			func(b map[string]any) { delete(b, "redactions") },
			"redactions",
		},
		"missing completeness claim": {
			func(b map[string]any) { delete(b, "complete") },
			"complete",
		},
		"no commands recorded": {
			func(b map[string]any) { b["commands"] = []any{} },
			"minItems",
		},
		"command without an exit code": {
			func(b map[string]any) {
				command := b["commands"].([]any)[0].(map[string]any)
				delete(command, "exit_code")
			},
			"exit_code",
		},
		"command without raw output digests": {
			func(b map[string]any) {
				command := b["commands"].([]any)[0].(map[string]any)
				delete(command, "stdout_digest")
			},
			"stdout_digest",
		},
		"output digest is not a sha256": {
			func(b map[string]any) {
				command := b["commands"].([]any)[0].(map[string]any)
				command["stdout_digest"] = "deadbeef"
			},
			"pattern",
		},
		"unknown actor": {
			func(b map[string]any) {
				command := b["commands"].([]any)[0].(map[string]any)
				command["actor"] = "some-other-tool"
			},
			"actor",
		},
		"tolerance claimed without stating it": {
			func(b map[string]any) {
				entry := b["comparison"].([]any)[1].(map[string]any)
				delete(entry, "tolerance")
			},
			"tolerance",
		},
		"tolerance not fixed before the run": {
			func(b map[string]any) {
				entry := b["comparison"].([]any)[1].(map[string]any)
				entry["tolerance"].(map[string]any)["fixed_before_run"] = false
			},
			"fixed_before_run",
		},
		"invented finding code": {
			func(b map[string]any) {
				entry := b["comparison"].([]any)[0].(map[string]any)
				entry["finding"] = "close enough"
			},
			"finding",
		},
		"comparison entry without evidence": {
			func(b map[string]any) {
				entry := b["comparison"].([]any)[0].(map[string]any)
				delete(entry, "evidence")
			},
			"evidence",
		},
		"no before evidence": {
			func(b map[string]any) {
				b["evidence"].(map[string]any)["before"] = []any{}
			},
			"minItems",
		},
		"no after evidence": {
			func(b map[string]any) { delete(b["evidence"].(map[string]any), "after") },
			"after",
		},
		"local interval timestamp": {
			func(b map[string]any) {
				b["interval"].(map[string]any)["started_at"] = "2026-08-19T14:00:00+02:00"
			},
			"pattern",
		},
		"unparseable timestamp": {
			func(b map[string]any) {
				b["interval"].(map[string]any)["ended_at"] = "whenever"
			},
			"ended_at",
		},
		"unknown config state": {
			func(b map[string]any) {
				b["config"].(map[string]any)["state"] = "probably fine"
			},
			"state",
		},
		"config content digest missing": {
			func(b map[string]any) { delete(b["config"].(map[string]any), "content_digest") },
			"content_digest",
		},
		"hostctl binary not identified": {
			func(b map[string]any) { delete(b["hostctl"].(map[string]any), "binary_digest") },
			"binary_digest",
		},
		"unknown top-level member": {
			func(b map[string]any) { b["conclusion"] = "looks good to me" },
			"conclusion",
		},
		"wrong schema version": {
			func(b map[string]any) { b["schema_version"] = "2.0" },
			"schema_version",
		},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			bundle := validBundle(t)
			testCase.mutate(bundle)
			violations, err := CheckBundle(writeBundle(t, bundle))
			if err != nil {
				t.Fatal(err)
			}
			if len(violations) == 0 {
				t.Fatal("a non-conforming bundle was accepted")
			}
			if !strings.Contains(strings.Join(violations, "\n"), testCase.expect) {
				t.Fatalf("violations %v do not mention %q", violations, testCase.expect)
			}
		})
	}
}

// TestCheckBundleSeparatesUnreadableFromInvalid: a harness has to distinguish
// "this run does not qualify" from "the checker could not run".
func TestCheckBundleSeparatesUnreadableFromInvalid(t *testing.T) {
	if _, err := CheckBundle(filepath.Join(t.TempDir(), "absent.json")); err == nil {
		t.Fatal("a missing bundle was not an error")
	}
	path := filepath.Join(t.TempDir(), "garbled.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	violations, err := CheckBundle(path)
	if err != nil {
		t.Fatalf("unparseable JSON should be a violation, not a harness error: %v", err)
	}
	if len(violations) == 0 {
		t.Fatal("unparseable JSON was accepted as a bundle")
	}
}
