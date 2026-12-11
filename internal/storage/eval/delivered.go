package eval

import (
	"context"
	"sync"

	"github.com/Git-on-my-level/hostctl/internal/judgment"
	"github.com/Git-on-my-level/hostctl/internal/vcs"
)

// deliveredProbe answers "is this head's work already in the default branch"
// for the sync gate, from live prescribed-remote evidence: containment,
// exact whole-tree equality, and optionally a merged GitHub pull request. It never
// fetches and never writes, so it is safe in read-only evaluation; the price
// is that proofs needing absent local objects answer "not delivered" and the
// candidate stays kept — fail closed, exactly like containment itself.
type deliveredProbe struct {
	remote string
	opts   judgment.CompletionOptions

	mu        sync.Mutex
	collector *judgment.Collector
}

func newDeliveredProbe(remote string, opts judgment.CompletionOptions) *deliveredProbe {
	return &deliveredProbe{remote: remote, opts: opts, collector: judgment.NewCollector()}
}

type deliveredAnswer struct {
	ok       bool
	citation string
	detail   string
}

func (d *deliveredProbe) check(ctx context.Context, path string) deliveredAnswer {
	if d == nil {
		return deliveredAnswer{}
	}
	d.mu.Lock()
	head, err := vcs.HeadCommitContext(ctx, path)
	if err != nil {
		d.mu.Unlock()
		return deliveredAnswer{detail: "; head unavailable: " + err.Error()}
	}
	completion := d.collector.Completion(ctx, path, d.remote, head, d.opts)
	d.mu.Unlock()
	if completion.Problem != "" {
		return deliveredAnswer{detail: "; delivered-work evidence incomplete: " + completion.Problem}
	}
	if completion.State != "concluded" {
		return deliveredAnswer{}
	}
	citation := completion.Reason
	if len(completion.Citations) > 0 {
		citation = completion.Citations[0]
	}
	return deliveredAnswer{ok: true, citation: citation}
}
