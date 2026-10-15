package judgment

import (
	"context"
	"errors"
	"hostctl/internal/lock"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOMPProviderFixtures(t *testing.T) {
	original := time.Local
	time.Local = time.FixedZone("fixture-local", 7*60*60)
	t.Cleanup(func() { time.Local = original })
	for _, tc := range []struct{ name, code string }{
		{"rate-limit", "judgment_publisher_rate_limited"},
		{"provider-error", "judgment_publisher_unavailable"},
		{"completion", ""},
		{"substitution", "judgment_publisher_model_mismatch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("testdata", "omp", tc.name+".jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			_, _, err = parseStream(data)
			if got := parseFailureCode(err); got != tc.code {
				t.Fatalf("code=%s err=%v", got, err)
			}
			if tc.name == "rate-limit" {
				var provider *ProviderError
				if !errors.As(err, &provider) || provider.ResetAt != "2026-10-15T19:38:47+07:00" {
					t.Fatalf("error=%+v", err)
				}
			}
		})
	}
	for _, data := range [][]byte{nil, []byte(`{"type":"message_end","message":{"role":"assistant","provider":"zai","model":"glm-5.3-flash","stopReason":"length","content":[]}}`)} {
		_, _, err := parseStream(data)
		if parseFailureCode(err) != "judgment_publisher_unavailable" {
			t.Fatalf("missing completion is not substitution: %v", err)
		}
	}
}

func TestProviderErrorBoundedAndRedacted(t *testing.T) {
	e := providerError(`{"error":{"message":"Service failed token=fixture-value Authorization=fixture-auth ` + "https://" + "user:pass@example.invalid" + ` sk-fixture-key"},"request":{"api_key":"fixture-hidden"}}`)
	for _, secret := range []string{"fixture-value", "fixture-auth", "user:pass", "fixture-key", "fixture-hidden"} {
		if strings.Contains(e.Error(), secret) {
			t.Fatalf("exposed %s", secret)
		}
	}
	if len(providerError(strings.Repeat("x", 10000)).Message) > 1100 {
		t.Fatal("unbounded error")
	}
	e = providerError(`429 rate_limit_error reset at tomorrow`)
	if !e.RateLimited || e.ResetAt != "" || !strings.Contains(e.Message, "tomorrow") {
		t.Fatalf("unparseable reset lost: %+v", e)
	}
	e = providerError(`429 reset at 2026-10-15T19:38:47+07:00`)
	if e.ResetAt != "2026-10-15T19:38:47+07:00" {
		t.Fatal(e)
	}
}

func TestPublisherErrorIsNotRetriedAndPublishesHost(t *testing.T) {
	data, err := os.ReadFile("testdata/omp/rate-limit.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	host := Verdict{Path: "/host", Source: SourceHost, Decision: "retain", Reason: "local", RemoteEvidence: []string{}}
	d, code, err := Publish(context.Background(), filepath.Join(t.TempDir(), "judgment.json"), "test", []byte("policy"), []Evidence{{Path: "/model"}}, []Verdict{host}, nil, Publisher{}, "", time.Now(), func([]Evidence) []byte { calls++; return data })
	if calls != 1 || code != "judgment_publisher_rate_limited" || err == nil || len(d.Verdicts) != 1 || d.Verdicts[0].Source != SourceHost || d.ResetAt == "" {
		t.Fatalf("calls=%d doc=%+v code=%s err=%v", calls, d, code, err)
	}
}

func TestPublisherBackoffPersistenceAndExpiry(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	now := time.Date(2026, 10, 15, 10, 0, 0, 0, time.UTC)
	state, err := PublisherBackoff(now, &ProviderError{RateLimited: true, ResetAt: now.Add(3 * time.Hour).Format(time.RFC3339)})
	if err != nil || !state.Active(now) {
		t.Fatalf("%+v %v", state, err)
	}
	reread, err := PublisherBackoff(now, nil)
	if err != nil || state != reread || reread.Active(now.Add(3*time.Hour)) {
		t.Fatalf("%+v %v", reread, err)
	}
	// A second class with a shorter reset cannot clear a shared quota deadline.
	shorter, err := PublisherBackoff(now, &ProviderError{RateLimited: true, ResetAt: now.Add(time.Hour).Format(time.RFC3339)})
	if err != nil || shorter != state {
		t.Fatalf("%+v %v", shorter, err)
	}
	fallback, err := PublisherBackoff(now.Add(4*time.Hour), &ProviderError{RateLimited: true})
	if err != nil || fallback.ResetAt != now.Add(5*time.Hour).Format(time.RFC3339) {
		t.Fatalf("%+v %v", fallback, err)
	}
}

func TestPublishSkipsRateLimitedModelAndRecordsReceipt(t *testing.T) {
	host := Verdict{Path: "/host", Source: SourceHost, Decision: "retain", Reason: "local", RemoteEvidence: []string{}}
	d, code, err := Publish(context.Background(), filepath.Join(t.TempDir(), "judgment.json"), "test", []byte("policy"), []Evidence{{Path: "/model"}}, []Verdict{host}, nil, Publisher{}, "", time.Now(), func([]Evidence) []byte { t.Fatal("model invoked during backoff"); return nil }, PublishOptions{RateLimitResetAt: "2026-10-15T19:38:47+07:00"})
	if err == nil || code != "judgment_publisher_rate_limited" || d.SkippedRateLimited != 1 || d.ResetAt == "" || len(d.Verdicts) != 1 || d.ModelFailure != code {
		t.Fatalf("%+v %s %v", d, code, err)
	}
}

func TestRateLimitRecordedBeforeFailedPublication(t *testing.T) {
	data, err := os.ReadFile("testdata/omp/rate-limit.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	recorded := false
	_, code, err := publish(context.Background(), "unused", "test", []byte("policy"), []Evidence{{Path: "/model"}}, nil, nil, Publisher{}, "", time.Now(), func([]Evidence) []byte { return data }, func(string, Document) error {
		if !recorded {
			t.Fatal("quota state must be recorded before publication can fail")
		}
		return errors.New("fixture write failure")
	}, PublishOptions{OnRateLimit: func(*ProviderError) { recorded = true }})
	if !recorded || err == nil || code != "judgment_document_invalid" {
		t.Fatalf("recorded=%t code=%s err=%v", recorded, code, err)
	}
}

func TestReconciliationRetryPreservesProviderFailure(t *testing.T) {
	data, err := os.ReadFile("testdata/omp/rate-limit.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	_, _, code, err := judgeWithModel(context.Background(), []byte("policy"), []Evidence{{Path: "/model"}}, func([]Evidence) []byte {
		calls++
		if calls == 1 {
			return stream(t, "zai", "glm-5.3-flash", []Verdict{})
		}
		return data
	})
	if calls != 2 || code != "judgment_publisher_rate_limited" || err == nil {
		t.Fatalf("calls=%d code=%s err=%v", calls, code, err)
	}
}

func TestPublisherBackoffRejectsInvalidState(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	now := time.Now()
	if _, err := PublisherBackoff(now, &ProviderError{RateLimited: true}); err != nil {
		t.Fatal(err)
	}
	dir, err := lock.RuntimeDir()
	if err != nil {
		t.Fatal(err)
	}
	for _, data := range []string{`{"reset_at":"not a date"}`, `{}`, `{"reset_at":""}`} {
		if err := os.WriteFile(filepath.Join(dir, "judgment-publisher.json"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := PublisherBackoff(now, nil); err == nil {
			t.Fatal("invalid state authorized a model attempt")
		}
	}
}
