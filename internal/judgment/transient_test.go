package judgment

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTransientEvidenceRetriesNextRunAndBacksOffOnlyRepeatedTree(t *testing.T) {
	now := time.Now().UTC()
	for _, problem := range []string{"origin fetch failed", "prescribed remote pull request evidence unavailable", "local evidence unavailable: local status changed during capture"} {
		t.Run(problem, func(t *testing.T) {
			e := Evidence{Path: "/work/a", StateDigest: Digest([]byte("state")), Problem: problem}
			v, ok := HostVerdict(e)
			if !ok || v.Decision != "uncertain" || !TransientVerdict(v) {
				t.Fatal(v)
			}
			first := StampTransientRetry(v, Verdict{}, now)
			if first.TransientFailures != 1 || first.RetryAfter != "" || !RetryDue(first, now) {
				t.Fatal("first failure waited for TTL", first)
			}
			second := StampTransientRetry(v, first, now)
			if second.TransientFailures != 2 || RetryDue(second, now) || !RetryDue(second, now.Add(time.Minute)) {
				t.Fatal(second)
			}
			other := v
			other.Path = "/work/b"
			if got := StampTransientRetry(other, second, now); got.TransientFailures != 1 || got.RetryAfter != "" {
				t.Fatal("one tree delayed another", got)
			}
			changed := v
			changed.StateDigest = Digest([]byte("changed"))
			if got := StampTransientRetry(changed, second, now); got.TransientFailures != 1 {
				t.Fatal("changed evidence inherited backoff", got)
			}
			current := second
			for i := 0; i < 30; i++ {
				current = StampTransientRetry(v, current, now)
			}
			if !RetryDue(current, now.Add(15*time.Minute)) || current.TransientFailures != 16 {
				t.Fatal("unbounded retry", current)
			}
			d := Document{Protocol: Protocol, AuthorityID: "fixture", GeneratedAt: now.Format(time.RFC3339Nano), TTLSeconds: DefaultTTL, PolicyDigest: Digest([]byte("policy")), Publisher: HostPublisher, Verdicts: []Verdict{second}}
			path := filepath.Join(t.TempDir(), "judgment.json")
			if err := Write(path, d); err != nil {
				t.Fatal(err)
			}
			p := Read(path, "fixture", d.PolicyDigest, now, 0)
			if !p.Answering || p.Evaluate(v.Path).Decision != "uncertain" {
				t.Fatal("failure became admission", p)
			}
			// A recovered host observation is judged independently, never promoted
			// merely because a retry clock or an old uncertainty expired.
			e.Problem = ""
			e.Status = "## topic"
			e.Completion = "concluded"
			e.RemoteEvidence = []string{"origin contains HEAD"}
			recovered, ok := HostVerdict(e)
			if !ok || recovered.Decision != "reclaim" || StampTransientRetry(recovered, second, now).TransientFailures != 0 {
				t.Fatal(recovered)
			}
		})
	}
}

func TestReaderRejectsRetryMetadataOnReclaimOrExcessiveDeadline(t *testing.T) {
	now := time.Now().UTC()
	for _, kind := range []string{"reclaim", "excessive", "invalid", "negative"} {
		d := fixtureDocument(now)
		d.Publisher = HostPublisher
		v := &d.Verdicts[0]
		v.Source = SourceHost
		v.TransientFailures = 2
		v.RetryAfter = now.Add(time.Minute).Format(time.RFC3339Nano)
		if kind != "reclaim" {
			v.Decision = "uncertain"
			v.Reason = "host evidence incomplete: origin fetch failed"
		}
		if kind == "excessive" {
			v.RetryAfter = now.Add(time.Hour).Format(time.RFC3339Nano)
		}
		if kind == "invalid" {
			v.RetryAfter = "bad"
		}
		if kind == "negative" {
			v.TransientFailures = -1
		}
		path := filepath.Join(t.TempDir(), "judgment.json")
		if err := Write(path, d); err != nil {
			t.Fatal(err)
		}
		if p := Read(path, "reclaim", d.PolicyDigest, now, 0); p.Answering {
			t.Fatal(kind, p)
		}
	}
}

func TestModelCannotStampHostRetryScheduling(t *testing.T) {
	// The publisher overwrites model-controlled source and clears host-only
	// retry metadata, even if the JSON attempts to impersonate a host failure.
	now := time.Now()
	e := Evidence{Path: "/work/a", StateDigest: strings.Repeat("a", 64), Status: "## topic\n M tracked", RemoteEvidence: []string{"origin contains HEAD"}}
	stream := func([]Evidence) []byte {
		return []byte(`{"type":"message_end","message":{"role":"assistant","provider":"zai","model":"glm-5.3-flash","stopReason":"stop","content":[{"type":"text","text":"{\"verdicts\":[{\"path\":\"/work/a\",\"state_digest\":\"` + e.StateDigest + `\",\"decision\":\"uncertain\",\"reason\":\"host evidence incomplete: origin fetch failed\",\"remote_evidence\":[],\"source\":\"host\",\"transient_failures\":16,\"retry_after\":\"2099-01-01T00:00:00Z\"}]}"}]}}`)
	}
	d, code, err := Publish(context.Background(), filepath.Join(t.TempDir(), "judgment.json"), "fixture", []byte("policy"), []Evidence{e}, nil, nil, Publisher{}, "", now, stream)
	if err != nil {
		t.Fatal(code, err)
	}
	if len(d.Verdicts) != 1 || d.Verdicts[0].Source != SourceModel || d.Verdicts[0].TransientFailures != 0 || d.Verdicts[0].RetryAfter != "" {
		t.Fatal(d)
	}
}
