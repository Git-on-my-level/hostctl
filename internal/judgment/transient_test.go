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
	for _, problem := range []string{
		"local evidence unavailable: local status changed during capture",
		"local state binding unavailable",
		"repository identity unavailable",
		"origin identity unavailable",
		"origin fetch failed",
		"origin containment unavailable",
		"prescribed remote default branch evidence unavailable",
		"prescribed remote did not identify a live default branch",
		"live prescribed remote default branch ancestry unavailable",
		"live default branch tip-tree evidence unavailable: object missing",
		"prescribed remote identity unavailable",
		"prescribed remote pull request evidence unavailable: HTTP 503",
		"open pull request head ancestry unavailable",
		"merged pull request head advertisement unavailable",
		"prescribed remote fetch identity changed during evidence collection",
	} {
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

func TestUnknownBindingCannotInheritTransientCooldown(t *testing.T) {
	now := time.Now().UTC()
	known, changed := Digest([]byte("original tree")), Digest([]byte("replacement tree"))
	for _, test := range []struct {
		name, previous, current string
		wantCount               int
	}{
		{"both_unknown", "", "", 1},
		{"previous_unknown", "", known, 1},
		{"current_unknown", known, "", 1},
		{"replaced_binding", known, changed, 1},
		{"same_known_binding", known, known, 5},
	} {
		t.Run(test.name, func(t *testing.T) {
			previous := Verdict{Path: "/work/a", Decision: "uncertain", Reason: "host evidence incomplete: local evidence unavailable", Source: SourceHost, StateDigest: test.previous, TransientFailures: 4, RetryAfter: now.Add(4 * time.Minute).Format(time.RFC3339Nano)}
			current := previous
			current.StateDigest = test.current
			got := StampTransientRetry(current, previous, now)
			if got.TransientFailures != test.wantCount {
				t.Fatal("unproven binding inherited failure count", got)
			}
			if test.wantCount == 1 && (got.RetryAfter != "" || !RetryDue(got, now)) {
				t.Fatal("unknown or replaced binding inherited cooldown", got)
			}
			if test.wantCount > 1 && (got.RetryAfter == "" || RetryDue(got, now)) {
				t.Fatal("proven repeat lost backoff", got)
			}
		})
	}
}

func TestOnlyIncompleteHostEvidenceIsRetryable(t *testing.T) {
	for _, v := range []Verdict{
		{Decision: "uncertain", Source: SourceHost, Reason: "host evidence incomplete: prescribed remote name is unsupported"},
		{Decision: "uncertain", Source: SourceModel, Reason: "host evidence incomplete: origin fetch failed"},
		{Decision: "retain", Source: SourceHost, Reason: "host evidence incomplete: origin fetch failed"},
		{Decision: "uncertain", Source: SourceHost, Reason: "another diagnostic"},
	} {
		if TransientVerdict(v) {
			t.Fatal("non-transient verdict was retried", v)
		}
	}
}
