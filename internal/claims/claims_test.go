package claims

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

const (
	now       = "2026-08-21T12:00:00Z"
	authority = "supervisor"
)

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

// Ask fails closed on every shape that cannot be trusted, and each failure
// names its own code. A single "could not read it" code would tell an operator
// to do the wrong thing in four of these five cases.
func TestAskFailsClosedWithAttributedCodes(t *testing.T) {
	tests := []struct {
		name string
		body string
		// absent leaves no file at all.
		absent bool
		want   string
	}{
		{name: "missing document", absent: true, want: CodeAbsent},
		{name: "not json", body: `{`, want: CodeMalformed},
		{name: "wrong protocol", body: `{"protocol":"claims-v2","authority_id":"supervisor","generated_at":"` + now + `","ttl_seconds":60,"coverage_roots":[],"claims":[]}`, want: CodeMalformed},
		{name: "no authority", body: `{"protocol":"claims-v1","authority_id":"","generated_at":"` + now + `","ttl_seconds":60,"coverage_roots":[],"claims":[]}`, want: CodeMalformed},
		{name: "no ttl", body: `{"protocol":"claims-v1","authority_id":"supervisor","generated_at":"` + now + `","ttl_seconds":0,"coverage_roots":[],"claims":[]}`, want: CodeMalformed},
		{name: "ttl beyond the protocol maximum", body: `{"protocol":"claims-v1","authority_id":"supervisor","generated_at":"` + now + `","ttl_seconds":86400,"coverage_roots":[],"claims":[]}`, want: CodeMalformed},
		{name: "unparseable timestamp", body: `{"protocol":"claims-v1","authority_id":"supervisor","generated_at":"yesterday","ttl_seconds":60,"coverage_roots":[],"claims":[]}`, want: CodeMalformed},
		{name: "omitted generated_at", body: `{"protocol":"claims-v1","authority_id":"supervisor","ttl_seconds":60,"coverage_roots":[],"claims":[]}`, want: CodeMalformed},
		{name: "omitted coverage_roots", body: `{"protocol":"claims-v1","authority_id":"supervisor","generated_at":"` + now + `","ttl_seconds":60,"claims":[]}`, want: CodeMalformed},
		{name: "omitted claims", body: `{"protocol":"claims-v1","authority_id":"supervisor","generated_at":"` + now + `","ttl_seconds":60,"coverage_roots":[]}`, want: CodeMalformed},
		{name: "relative coverage root", body: `{"protocol":"claims-v1","authority_id":"supervisor","generated_at":"` + now + `","ttl_seconds":60,"coverage_roots":["work"],"claims":[]}`, want: CodeMalformed},
		{name: "relative claim path", body: `{"protocol":"claims-v1","authority_id":"supervisor","generated_at":"` + now + `","ttl_seconds":60,"coverage_roots":["/work"],"claims":[{"path":"rel","holder":"h","state":"running"}]}`, want: CodeMalformed},
		{name: "holderless claim", body: `{"protocol":"claims-v1","authority_id":"supervisor","generated_at":"` + now + `","ttl_seconds":60,"coverage_roots":["/work"],"claims":[{"path":"/work/x","holder":"","state":"running"}]}`, want: CodeMalformed},
		{name: "a different authority answered", body: `{"protocol":"claims-v1","authority_id":"someone-else","generated_at":"` + now + `","ttl_seconds":60,"coverage_roots":["/work"],"claims":[]}`, want: CodeAuthorityMismatch},
		{name: "expired", body: `{"protocol":"claims-v1","authority_id":"supervisor","generated_at":"2026-08-21T11:00:00Z","ttl_seconds":60,"coverage_roots":["/work"],"claims":[]}`, want: CodeStale},
		{name: "future dated beyond skew", body: `{"protocol":"claims-v1","authority_id":"supervisor","generated_at":"2026-08-21T12:30:00Z","ttl_seconds":60,"coverage_roots":["/work"],"claims":[]}`, want: CodeStale},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "absent.json")
			if !test.absent {
				path = write(t, test.body)
			}
			probe := Ask(path, authority, at(t, now))
			if probe.Answering {
				t.Fatal("a document that cannot be trusted was accepted")
			}
			if probe.Code != test.want {
				t.Fatalf("code = %q, want %q (reason %q)", probe.Code, test.want, probe.Reason)
			}
			if probe.Reason == "" {
				t.Fatal("a probe failure carried no reason")
			}
			// The details are what a caller acts on. An empty or
			// message-repeating details map is the defect class this project
			// has already paid for once.
			for _, key := range []string{"document", "authority_id"} {
				if _, ok := probe.Details[key]; !ok {
					t.Fatalf("details omit %q: %v", key, probe.Details)
				}
			}
			if len(probe.Details) < 3 {
				t.Fatalf("details carry nothing specific to this failure: %v", probe.Details)
			}
			// Every candidate is indeterminate, and the answer forwards the code.
			answer := probe.Evaluate("/work/anything")
			if answer.Verdict != Indeterminate || answer.Code != test.want {
				t.Fatalf("candidate verdict = %q code %q, want indeterminate %q", answer.Verdict, answer.Code, test.want)
			}
		})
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
			probe := Ask(write(t, test.body), authority, at(t, now))
			if !probe.Answering {
				t.Fatalf("a valid document did not answer: %s", probe.Reason)
			}
			got := probe.Evaluate(test.candidate)
			if got.Verdict != test.want {
				t.Fatalf("verdict = %q (%s), want %q", got.Verdict, got.Reason, test.want)
			}
			if got.Reason == "" {
				t.Fatal("a verdict carried no reason")
			}
			// An uncovered candidate is indeterminate without the authority
			// being broken, so it carries no probe-failure code.
			if got.Code != "" {
				t.Fatalf("a per-candidate verdict carried probe code %q", got.Code)
			}
			if test.want == Claimed && got.Holder == "" {
				t.Fatal("a claimed verdict named no holder")
			}
		})
	}
}

// A stale document is the case a claim-marker file cannot express: the
// authority stopped answering, which is not the same as answering "no claim".
func TestFreshnessBoundary(t *testing.T) {
	path := write(t, fresh(``))
	// generated_at + ttl_seconds is 12:04:00Z.
	inside := Ask(path, authority, at(t, "2026-08-21T12:03:59Z"))
	if !inside.Answering {
		t.Fatalf("inside its lifetime the document did not answer: %s", inside.Reason)
	}
	if inside.FreshFor != time.Second {
		t.Fatalf("fresh_for = %s, want 1s", inside.FreshFor)
	}
	expired := Ask(path, authority, at(t, "2026-08-21T12:04:00Z"))
	if expired.Answering || expired.Code != CodeStale {
		t.Fatalf("at expiry probe answered=%v code=%q", expired.Answering, expired.Code)
	}
	if expired.Details["stale_by_seconds"] != int64(0) {
		t.Fatalf("stale_by_seconds = %v, want 0", expired.Details["stale_by_seconds"])
	}
}

// A document dated slightly ahead of this host is ordinary clock drift between
// two machines' idea of now, not evidence of anything wrong.
func TestSmallFutureSkewIsTolerated(t *testing.T) {
	body := `{"protocol":"claims-v1","authority_id":"supervisor","generated_at":"2026-08-21T12:01:00Z","ttl_seconds":300,"coverage_roots":["/work"],"claims":[]}`
	probe := Ask(write(t, body), authority, at(t, now))
	if !probe.Answering {
		t.Fatalf("a document one minute ahead was rejected: %s", probe.Reason)
	}
}

func TestClaimsReadRejectsUnprotectedDocument(t *testing.T) {
	path := filepath.Join(t.TempDir(), "claims.json")
	if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := readDocument(path); err == nil {
		t.Fatal("read claims with unprotected permissions")
	}
}
