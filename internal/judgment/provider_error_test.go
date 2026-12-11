package judgment

import (
	"context"
	"errors"
	"fmt"
	"github.com/Git-on-my-level/hostctl/internal/lock"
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
	// New provider evidence can shorten an incorrect earlier deadline.
	shorter, err := PublisherBackoff(now, &ProviderError{RateLimited: true, ResetAt: now.Add(time.Hour).Format(time.RFC3339)})
	if err != nil || shorter.ResetAt != now.Add(time.Hour).Format(time.RFC3339) {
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
	}, PublishOptions{OnRateLimit: func(*ProviderError) error { recorded = true; return nil }})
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
	_, _, code, err := judgeWithModel(context.Background(), Contract{}, []byte("policy"), []Evidence{{Path: "/model"}}, func([]Evidence) []byte {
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

func TestPublisherBackoffRecoversInvalidState(t *testing.T) {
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
	for _, data := range []string{`{"reset_at":"not a date"}`, `{}`, `{"reset_at":""}`, `{"reset_at":`} {
		if err := os.WriteFile(filepath.Join(dir, "judgment-publisher.json"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		state, err := PublisherBackoff(now, nil)
		if err != nil || !state.Recovered || state.ResetAt != now.Add(time.Hour).Format(time.RFC3339) {
			t.Fatalf("recovery=%+v err=%v", state, err)
		}
		reread, err := PublisherBackoff(now, nil)
		if err != nil || reread.Recovered || reread.ResetAt != state.ResetAt {
			t.Fatalf("recovery not durable: %+v %v", reread, err)
		}
	}
}

func TestBackoffBoundsClockStepsAndNewEvidence(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	now := time.Now().Truncate(time.Second)
	state, err := PublisherBackoff(now, &ProviderError{RateLimited: true, ResetAt: "9999-12-31T23:59:59Z"})
	if err != nil || state.ResetAt != now.Add(6*time.Hour).Format(time.RFC3339) {
		t.Fatalf("%+v %v", state, err)
	}
	earlier := now.Add(-24 * time.Hour)
	state, err = PublisherBackoff(earlier, nil)
	if err != nil || !state.Recovered || state.ResetAt != earlier.Add(6*time.Hour).Format(time.RFC3339) || state.Active(earlier.Add(6*time.Hour)) {
		t.Fatalf("clock step: %+v %v", state, err)
	}
	state, err = PublisherBackoff(earlier, &ProviderError{RateLimited: true, ResetAt: earlier.Add(5 * time.Hour).Format(time.RFC3339)})
	if err != nil || state.ResetAt != earlier.Add(5*time.Hour).Format(time.RFC3339) {
		t.Fatalf("new evidence: %+v %v", state, err)
	}
}

func TestPublisherFallbackSurvivesFailedResetWrite(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	now := time.Now().Truncate(time.Second)
	armed, allowed, err := BeginPublisherAttempt(now)
	if err != nil || !allowed || armed.AttemptID == "" {
		t.Fatalf("%+v %t %v", armed, allowed, err)
	}
	provider := &ProviderError{RateLimited: true, ResetAt: now.Add(5 * time.Hour).Format(time.RFC3339)}
	_, _, err = publisherBackoff(now, provider, false, "", func(string, any) error { return errors.New("write failed") })
	if err == nil {
		t.Fatal("write failure swallowed")
	}
	next, allowed, err := BeginPublisherAttempt(now.Add(20 * time.Minute))
	if err != nil || allowed || next.ResetAt != armed.ResetAt {
		t.Fatalf("next process bypassed sentinel: %+v %t %v", next, allowed, err)
	}
	if err := FinishPublisherAttempt(now, "stale-owner"); err != nil {
		t.Fatal(err)
	}
	next, err = PublisherBackoff(now, nil)
	if err != nil || next.AttemptID != armed.AttemptID {
		t.Fatal("foreign attempt cleared sentinel")
	}
	if err := FinishPublisherAttempt(now, armed.AttemptID); err != nil {
		t.Fatal(err)
	}
	next, allowed, err = BeginPublisherAttempt(now)
	if err != nil || !allowed {
		t.Fatalf("successful attempt could not clear own sentinel: %+v %t %v", next, allowed, err)
	}
	// A provider reset supersedes the token; finishing the old attempt cannot clear it.
	reset, err := PublisherBackoff(now, provider)
	if err != nil {
		t.Fatal(err)
	}
	if err := FinishPublisherAttempt(now, next.AttemptID); err != nil {
		t.Fatal(err)
	}
	next, err = PublisherBackoff(now, nil)
	if err != nil || next.ResetAt != reset.ResetAt {
		t.Fatalf("provider deadline cleared: %+v %v", next, err)
	}
}

func TestRateLimitCountsAbandonedBatchesAndPreservesCursor(t *testing.T) {
	data, err := os.ReadFile("testdata/omp/rate-limit.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	evidence := make([]Evidence, 20)
	for i := range evidence {
		evidence[i] = Evidence{Path: fmt.Sprintf("/model/%02d", i)}
	}
	host := Verdict{Path: "/host", Source: SourceHost, Decision: "retain", Reason: "local", RemoteEvidence: []string{}}
	for _, tc := range []struct {
		name       string
		skip       bool
		persistErr bool
	}{
		{name: "response"}, {name: "skip", skip: true}, {name: "failed persistence", persistErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			opts := PublishOptions{OnRateLimit: func(*ProviderError) error {
				if tc.persistErr {
					return errors.New("write failed")
				}
				return nil
			}}
			if tc.skip {
				opts.RateLimitResetAt = "2026-10-15T19:38:47+07:00"
			}
			d, code, err := Publish(context.Background(), filepath.Join(t.TempDir(), "judgment.json"), "test", []byte("policy"), evidence, []Verdict{host}, nil, Publisher{}, "/model/19", time.Now(), func([]Evidence) []byte { calls++; return data }, opts)
			wantSkipped, wantCalls := 16, 1
			if tc.skip {
				wantSkipped, wantCalls = 20, 0
			}
			if err == nil || d.LastPath != "" || d.SkippedRateLimited != wantSkipped || calls != wantCalls || len(d.Verdicts) != 1 || d.Verdicts[0].Source != SourceHost {
				t.Fatalf("doc=%+v code=%s calls=%d err=%v", d, code, calls, err)
			}
			if tc.persistErr {
				var failure *BackoffPersistenceFailure
				if code != "maintenance_state_unavailable" || !errors.As(err, &failure) {
					t.Fatalf("lost persistence error: %s %v", code, err)
				}
			}
		})
	}
}

func TestRateLimitAfterCompletedBatchKeepsOnlyCompletedCursor(t *testing.T) {
	data, err := os.ReadFile("testdata/omp/rate-limit.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	evidence := make([]Evidence, 20)
	for i := range evidence {
		evidence[i] = Evidence{Path: fmt.Sprintf("/model/%02d", i), StateDigest: Digest([]byte(fmt.Sprint(i)))}
	}
	calls := 0
	d, code, err := Publish(context.Background(), filepath.Join(t.TempDir(), "judgment.json"), "test", []byte("policy"), evidence, nil, nil, Publisher{}, "/model/19", time.Now(), func(batch []Evidence) []byte {
		calls++
		if calls > 1 {
			return data
		}
		var rows []Verdict
		for _, e := range batch {
			rows = append(rows, Verdict{Path: e.Path, StateDigest: e.StateDigest, Decision: "retain", Reason: "keep", RemoteEvidence: []string{}})
		}
		return stream(t, "zai", "glm-5.3-flash", rows)
	})
	if err == nil || code != "judgment_publisher_rate_limited" || calls != 2 || d.LastPath != "/model/03" || d.SkippedRateLimited != 12 || len(d.Verdicts) != 4 {
		t.Fatalf("calls=%d doc=%+v code=%s err=%v", calls, d, code, err)
	}
}

func TestSkippedLargeWindowDoesNotPublishPlannedCursor(t *testing.T) {
	evidence := make([]Evidence, 601)
	for i := range evidence {
		evidence[i].Path = fmt.Sprintf("/model/%04d", i)
	}
	d, _, err := Publish(context.Background(), filepath.Join(t.TempDir(), "judgment.json"), "test", []byte("policy"), evidence, nil, nil, Publisher{}, "/model/0600", time.Now(), func([]Evidence) []byte { t.Fatal("model invoked"); return nil }, PublishOptions{RateLimitResetAt: time.Now().Add(time.Hour).Format(time.RFC3339)})
	if err == nil || d.LastPath != "" || d.SkippedRateLimited != 601 {
		t.Fatalf("planned cursor escaped: %+v %v", d, err)
	}
}

func TestPublisherFallbackSurvivesContendedResetWrite(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	now := time.Now().Truncate(time.Second)
	armed, allowed, err := BeginPublisherAttempt(now)
	if err != nil || !allowed {
		t.Fatalf("%+v %t %v", armed, allowed, err)
	}
	held, err := lock.AcquireAdmission()
	if err != nil {
		t.Fatal(err)
	}
	_, err = PublisherBackoff(now, &ProviderError{RateLimited: true, ResetAt: now.Add(5 * time.Hour).Format(time.RFC3339)})
	closeErr := held.Close()
	if !errors.Is(err, lock.ErrAdmissionLockHeld) || closeErr != nil {
		t.Fatalf("contention=%v close=%v", err, closeErr)
	}
	next, allowed, err := BeginPublisherAttempt(now.Add(20 * time.Minute))
	if err != nil || allowed || next.ResetAt != armed.ResetAt {
		t.Fatalf("contended callback lost fallback: %+v %t %v", next, allowed, err)
	}
}
