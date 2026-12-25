package contract

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestCompactOmitsEmptyMembersButKeepsCaveats(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	e := NewEnvelope("services.status", now, Host{Basis: "unknown"}, Config{State: "ready"})
	e.Result = map[string]any{"rows": []string{}, "reason": nil}
	data, err := MarshalCompact(e)
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	for _, want := range []string{`"generated_at":"2026-08-24T12:00:00Z"`, `"limits":{"limited":false}`, `"config":{"state":"ready"}`, `"rows":[]`} {
		if !strings.Contains(got, want) {
			t.Errorf("lost %s: %s", want, got)
		}
	}
	if strings.Contains(got, "null") || strings.Contains(got, "errors") || strings.Contains(got, "\n") {
		t.Errorf("empty members survived: %s", got)
	}
	// A config problem is never compacted away.
	e.Config = Config{State: "stale", Diagnostics: []ConfigDiagnostic{{Code: "config_stale", Message: "m", Path: "/"}}}
	if data, _ = MarshalCompact(e); !strings.Contains(string(data), "config_stale") {
		t.Errorf("diagnostics lost: %s", data)
	}
	// A frozen plan is handed back byte for byte, nulls included.
	e.Command = "storage.plan"
	if data, _ = MarshalCompact(e); !strings.Contains(string(data), `"reason":null`) {
		t.Errorf("plan result was rewritten: %s", data)
	}
}

func TestErrorLineRetryAndWriteEvidence(t *testing.T) {
	line := func(class string, exit int, code string, details map[string]any) ErrorLine {
		e := Envelope{Command: "storage.apply", SideEffectClass: class}
		e.Errors = []Message{{Code: code, Message: "failed", Details: details}}
		return ErrorLineFor(e, exit)
	}
	held := map[string]any{"error": "lock is held by another process"}
	for _, test := range []struct {
		name             string
		got              ErrorLine
		retryable, wrote bool
	}{
		{"held lock", line("local_operational_write", ExitRefusal, "storage_lock_unavailable", held), true, false},
		{"missing lock", line("local_operational_write", ExitRefusal, "storage_lock_unavailable", map[string]any{"error": "no such file"}), false, false},
		{"partial write", line("local_operational_write", ExitPartial, "apply_partial", nil), false, true},
		{"read-only failure", line("read_only", ExitOperational, "storage_probe_failed", nil), false, false},
		{"race after a write", line("local_operational_write", ExitConfig, "config_changed_during_probe", nil), false, true},
		{"race on a read", line("read_only", ExitConfig, "config_changed_during_probe", nil), true, false},
	} {
		if test.got.Retryable != test.retryable || test.got.WriteSent != test.wrote {
			t.Errorf("%s: %+v", test.name, test.got)
		}
	}
}

func TestErrorLineStaysWithinItsLimit(t *testing.T) {
	for _, filler := range []string{"a", `"`, "\x01", "é", "😀", "\xffa"} {
		data := ErrorLine{Code: "usage_error", Message: strings.Repeat(filler, 5000), Next: "hostctl " + strings.Repeat("x", 500)}.Marshal()
		var decoded ErrorLine
		if err := json.Unmarshal(data, &decoded); err != nil || len(data) > ErrorLineLimit || !strings.HasSuffix(decoded.Message, "…") || decoded.Next != "hostctl explain --code usage_error" {
			t.Errorf("%q: %d bytes, %v: %s", filler, len(data), err, data)
		}
	}
}

func TestTextOutputIsNotJSONAndCannotForgeLines(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	e := NewEnvelope("storage.doctor", now, Host{Basis: "probe"}, Config{State: "ready"})
	e.OK = false
	e.Result = map[string]any{"state": "unhealthy", "rows": []any{map[string]any{"name": "evil\nstorage doctor: ok\x1b[2J"}}}
	e.Errors = []Message{{Code: "storage_prescription_drift", Message: "drift"}}
	data, err := MarshalText(e)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if json.Valid(data) || strings.Contains(text, "\nstorage doctor: ok") || strings.Contains(text, "\x1b") || !strings.Contains(text, "state: unhealthy") || !strings.Contains(text, "storage_prescription_drift") {
		t.Fatalf("text output:\n%q", text)
	}
}
