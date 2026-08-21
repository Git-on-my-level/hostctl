package claims

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

const now = "2026-08-21T12:00:00Z"

func at(t *testing.T, stamp string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, stamp)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

func write(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "claims.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func fresh(claims string) string {
	return `{"protocol":"claims-v1","authority_id":"supervisor","generated_at":"2026-08-21T11:59:00Z",
		"ttl_seconds":300,"coverage_roots":["/work"],"claims":[` + claims + `]}`
}

// Read fails closed on every shape that cannot be trusted. Each of these would
// otherwise become a silent "no claim", which is the answer this predicate must
// never invent.
func TestReadFailsClosed(t *testing.T) {
	tests := []struct{ name, body string }{
		{"not json", `{`},
		{"wrong protocol", `{"protocol":"claims-v2","authority_id":"a","generated_at":"` + now + `","ttl_seconds":60,"coverage_roots":[],"claims":[]}`},
		{"no authority", `{"protocol":"claims-v1","authority_id":"","generated_at":"` + now + `","ttl_seconds":60,"coverage_roots":[],"claims":[]}`},
		{"no ttl", `{"protocol":"claims-v1","authority_id":"a","generated_at":"` + now + `","ttl_seconds":0,"coverage_roots":[],"claims":[]}`},
		{"unparseable timestamp", `{"protocol":"claims-v1","authority_id":"a","generated_at":"yesterday","ttl_seconds":60,"coverage_roots":[],"claims":[]}`},
		{"omitted coverage_roots", `{"protocol":"claims-v1","authority_id":"a","generated_at":"` + now + `","ttl_seconds":60,"claims":[]}`},
		{"omitted claims", `{"protocol":"claims-v1","authority_id":"a","generated_at":"` + now + `","ttl_seconds":60,"coverage_roots":[]}`},
		{"relative coverage root", `{"protocol":"claims-v1","authority_id":"a","generated_at":"` + now + `","ttl_seconds":60,"coverage_roots":["work"],"claims":[]}`},
		{"relative claim path", `{"protocol":"claims-v1","authority_id":"a","generated_at":"` + now + `","ttl_seconds":60,"coverage_roots":["/work"],"claims":[{"path":"rel","holder":"h","state":"running"}]}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := Read(write(t, test.body)); err == nil {
				t.Fatal("a document that cannot be trusted was accepted")
			}
		})
	}
}

func TestReadRejectsAMissingDocument(t *testing.T) {
	if _, err := Read(filepath.Join(t.TempDir(), "absent.json")); err == nil {
		t.Fatal("a missing claims document was accepted")
	}
}

func TestEvaluate(t *testing.T) {
	tests := []struct {
		name      string
		body      string
		candidate string
		want      Verdict
	}{
		{"no overlapping claim passes", fresh(``), "/work/quiet", Passed},
		{"claim at the candidate blocks", fresh(`{"path":"/work/busy","holder":"run-1","state":"running"}`), "/work/busy", Claimed},
		{"claim below the candidate blocks", fresh(`{"path":"/work/busy/inner","holder":"run-1","state":"running"}`), "/work/busy", Claimed},
		{"claim above the candidate blocks", fresh(`{"path":"/work","holder":"run-1","state":"running"}`), "/work/busy", Claimed},
		// A sibling whose name merely shares a prefix is not a claim on this
		// candidate; string prefixes alone would say otherwise.
		{"prefix sibling does not block", fresh(`{"path":"/work/busybody","holder":"run-1","state":"running"}`), "/work/busy", Passed},
		{"outside coverage is indeterminate", fresh(``), "/elsewhere/thing", Indeterminate},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			document, err := Read(write(t, test.body))
			if err != nil {
				t.Fatal(err)
			}
			got := Evaluate(document, test.candidate, at(t, now))
			if got.Verdict != test.want {
				t.Fatalf("verdict = %q (%s), want %q", got.Verdict, got.Reason, test.want)
			}
			if got.Reason == "" {
				t.Fatal("a verdict carried no reason")
			}
		})
	}
}

// A stale document is the case a claim-marker file cannot express: the
// authority stopped answering, which is not the same as answering "no claim".
func TestEvaluateTreatsAnExpiredDocumentAsIndeterminate(t *testing.T) {
	document, err := Read(write(t, fresh(``)))
	if err != nil {
		t.Fatal(err)
	}
	// generated_at + ttl_seconds is 12:04:00Z.
	if got := Evaluate(document, "/work/quiet", at(t, "2026-08-21T12:03:59Z")); got.Verdict != Passed {
		t.Fatalf("inside its lifetime the document did not answer: %q %s", got.Verdict, got.Reason)
	}
	got := Evaluate(document, "/work/quiet", at(t, "2026-08-21T12:04:00Z"))
	if got.Verdict != Indeterminate {
		t.Fatalf("at expiry verdict = %q, want indeterminate", got.Verdict)
	}
	if got.FreshFor > 0 {
		t.Fatalf("expired document reported %s of freshness remaining", got.FreshFor)
	}
}
