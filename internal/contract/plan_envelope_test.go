package contract

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestUnwrapPlanEnvelope(t *testing.T) {
	now := time.Date(2026, 12, 28, 22, 0, 0, 0, time.UTC)
	payload := map[string]any{"schema_version": "1.0", "digest": "sha256:abc", "actions": []any{}}

	bare, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	got, err := UnwrapPlanEnvelope(bare, "managed-files.plan")
	if err != nil || string(got) != string(bare) {
		t.Fatalf("bare passthrough: got=%s err=%v", got, err)
	}

	env := NewEnvelope("managed-files.plan", now, Host{Basis: "probe"}, Config{State: "ready"})
	env.Result = payload
	for _, tc := range []struct {
		name string
		raw  []byte
	}{
		{"compact", mustMarshalCompact(t, env)},
		{"verbose", mustMarshalJSON(t, env)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			unwrapped, err := UnwrapPlanEnvelope(tc.raw, "managed-files.plan")
			if err != nil {
				t.Fatalf("unwrap failed: %v", err)
			}
			var decoded map[string]any
			if err := json.Unmarshal(unwrapped, &decoded); err != nil {
				t.Fatalf("unwrapped json invalid: %v", err)
			}
			if decoded["digest"] != "sha256:abc" {
				t.Fatalf("unexpected decoded payload: %+v", decoded)
			}
		})
	}

	// Partial managed-files.plan with managed_file_reference_refused and matching refusals is allowed.
	refusals := []any{map[string]any{"name": "x", "state": "collision"}}
	partial := NewEnvelope("managed-files.plan", now, Host{Basis: "probe"}, Config{State: "ready"})
	partial.OK = false
	partial.Errors = []Message{{
		Code:    "managed_file_reference_refused",
		Message: "deferred",
		Details: map[string]any{"refusal_count": 1, "references": refusals},
	}}
	partial.Result = map[string]any{"schema_version": "1.0", "digest": "sha256:abc", "refusals": refusals}
	if _, err := UnwrapPlanEnvelope(mustMarshalCompact(t, partial), "managed-files.plan"); err != nil {
		t.Fatalf("partial managed-files envelope rejected: %v", err)
	}

	// Partial managed-files.plan with mismatched refusal_count or references is rejected.
	mismatch := partial
	mismatch.Errors = []Message{{
		Code:    "managed_file_reference_refused",
		Message: "deferred",
		Details: map[string]any{"refusal_count": 2, "references": refusals},
	}}
	if _, err := UnwrapPlanEnvelope(mustMarshalCompact(t, mismatch), "managed-files.plan"); err == nil {
		t.Fatal("expected mismatched refusal_count to be rejected")
	}
	mismatchRefs := partial
	mismatchRefs.Errors = []Message{{
		Code:    "managed_file_reference_refused",
		Message: "deferred",
		Details: map[string]any{"refusal_count": 1, "references": []any{map[string]any{"name": "other", "state": "collision"}}},
	}}
	if _, err := UnwrapPlanEnvelope(mustMarshalCompact(t, mismatchRefs), "managed-files.plan"); err == nil {
		t.Fatal("expected mismatched references to be rejected")
	}

	// Unsuccessful envelopes with other errors or without refusals are rejected.
	failed := NewEnvelope("managed-files.plan", now, Host{Basis: "probe"}, Config{State: "ready"})
	failed.OK = false
	failed.Errors = []Message{{Code: "managed_file_plan_refused", Message: "nope"}}
	failed.Result = payload
	if _, err := UnwrapPlanEnvelope(mustMarshalCompact(t, failed), "managed-files.plan"); err == nil {
		t.Fatal("expected failed envelope to be rejected")
	}
	failedStorage := NewEnvelope("storage.plan", now, Host{Basis: "probe"}, Config{State: "ready"})
	failedStorage.OK = false
	failedStorage.Errors = []Message{{Code: "managed_file_reference_refused", Message: "wrong cmd"}}
	failedStorage.Result = map[string]any{"refusals": []any{map[string]any{"name": "x"}}}
	if _, err := UnwrapPlanEnvelope(mustMarshalCompact(t, failedStorage), "storage.plan"); err == nil {
		t.Fatal("expected failed storage envelope to be rejected")
	}

	// Non-JSON whitespace around an envelope is rejected (not stripped).
	if _, err := UnwrapPlanEnvelope(append([]byte{'\v'}, mustMarshalCompact(t, env)...), "managed-files.plan"); err == nil {
		t.Fatal("expected non-JSON whitespace to fail or not unwrap")
	}

	// Wrong command rejected.
	if _, err := UnwrapPlanEnvelope(mustMarshalCompact(t, env), "storage.plan"); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("expected command mismatch error, got %v", err)
	}

	// Unknown envelope field rejected.
	if _, err := UnwrapPlanEnvelope([]byte(`{"schema_version":"1.0","command":"managed-files.plan","ok":true,"result":{},"extra":1}`), "managed-files.plan"); err == nil {
		t.Fatal("expected unknown envelope field error")
	}

	// Null result rejected.
	if _, err := UnwrapPlanEnvelope([]byte(`{"schema_version":"1.0","command":"managed-files.plan","ok":true,"result":null}`), "managed-files.plan"); err == nil {
		t.Fatal("expected null result error")
	}

	// Duplicate keys rejected.
	if _, err := UnwrapPlanEnvelope([]byte(`{"schema_version":"1.0","command":"managed-files.plan","command":"managed-files.plan","ok":true,"result":{}}`), "managed-files.plan"); err == nil {
		t.Fatal("expected duplicate key error")
	}
}

func mustMarshalCompact(t *testing.T, env Envelope) []byte {
	t.Helper()
	b, err := MarshalCompact(env)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func mustMarshalJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
