package judgment

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHostContractRunsNoModel(t *testing.T) {
	isolateLookup(t)
	c := Contract{Adapter: AdapterHost}
	if !c.HostOnly() || !c.Available() || c.Name() != AdapterHost {
		t.Fatalf("host contract: host_only=%v available=%v name=%q", c.HostOnly(), c.Available(), c.Name())
	}
	for _, p := range []Publisher{legacyPublisher, {Provider: "agentctl:h", Model: "m"}, HostPublisher} {
		if c.Accepts(p) {
			t.Fatalf("host contract accepted model identity %+v", p)
		}
	}
	_, _, code, err := judgeWithModel(context.Background(), c, []byte("policy"), []Evidence{{Path: "/w"}}, func([]Evidence) []byte {
		t.Fatal("host contract reached a publisher")
		return nil
	})
	if code != "judgment_publisher_unavailable" || err == nil {
		t.Fatalf("host contract model run = %q, %v", code, err)
	}
}

// An undecided candidate under a host contract is a host retain the reader
// accepts, bound to the observed state, never a reclaim.
func TestUndecidedByHostIsAReadableRetain(t *testing.T) {
	now := time.Now().UTC()
	digest := strings.Repeat("a", 64)
	path := filepath.Join(t.TempDir(), "judgment.json")
	policy := []byte("policy")
	host := UndecidedByHost([]Evidence{{Path: "/trees/task", StateDigest: digest}})
	d, code, err := Publish(context.Background(), path, "reclaim", policy, nil, host, nil, Publisher{}, "", now, nil, PublishOptions{Contract: Contract{Adapter: AdapterHost}})
	if err != nil || code != "" {
		t.Fatalf("publish: %q %v", code, err)
	}
	if d.Publisher != HostPublisher {
		t.Fatalf("publisher = %+v", d.Publisher)
	}
	p := ReadContract(path, "reclaim", Digest(policy), now, 0, Contract{Adapter: AdapterHost})
	if !p.Answering {
		t.Fatalf("reader refused host-only document: %s %s", p.Code, p.Reason)
	}
	got := p.Evaluate("/trees/task")
	if got.Decision != "retain" || got.StateDigest != digest {
		t.Fatalf("undecided candidate = %+v", got)
	}
}
