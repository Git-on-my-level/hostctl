package eval

import (
	"context"
	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/judgment"
	"time"
)

func JudgmentProbe(class config.Class, now time.Time) judgment.Probe {
	j := class.Judgment
	if j == nil {
		return judgment.Probe{Code: "needs_judgment", Reason: "no judgment is prescribed"}
	}
	policy, err := judgment.Policy(j.PolicyRoot, j.Policy)
	if err != nil {
		return judgment.Probe{Code: "judgment_document_invalid", Reason: "the prescribed policy cannot be read within the config checkout"}
	}
	probe := judgment.ReadContract(j.Document, j.AuthorityID, judgment.Digest(policy), now, j.MaxAgeSeconds, PublisherContract(j))
	if ledger, err := judgment.ReadRefusals(); err != nil {
		probe.RefusalsUnreadable = err.Error()
	} else {
		probe.Refusals = ledger.Refusals
	}
	return probe
}

// PublisherContract is the publisher contract a class's judgment prescribes.
// No publisher block means the legacy omp adapter.
func PublisherContract(j *config.Judgment) judgment.Contract {
	if j == nil || j.Publisher == nil {
		return judgment.Contract{}
	}
	c := judgment.Contract{Adapter: j.Publisher.Adapter}
	if s := j.Publisher.Selector; s != nil {
		c.Selector = judgment.Selector{Family: s.Family, Model: s.Model, Harness: s.Harness, Version: s.Version}
	}
	return c
}

func judgmentGate(ctx context.Context, path string, p judgment.Probe) (bool, string) {
	answer := p.Evaluate(path)
	// A retained/uncertain diagnostic is evidence about a particular local
	// state too. Keeping it visible across batches must not describe new work
	// using an old classification. Missing/expired entries have no binding.
	var current judgment.Evidence
	if answer.StateDigest != "" {
		var err error
		current, err = judgment.Snapshot(ctx, path)
		if err != nil {
			return false, "judgment_state_changed: local evidence is unavailable"
		}
		if current.StateDigest != answer.StateDigest {
			return false, "judgment_state_changed: HEAD, status, local content, index, or candidate identity changed since judgment"
		}
	}
	if answer.Decision != "reclaim" {
		return false, "needs_judgment: " + answer.Code + ": " + answer.Reason
	}
	if p.RefusalsUnreadable != "" {
		return false, "removal_refusals_unreadable: " + p.RefusalsUnreadable
	}
	// Removal already failed on exactly this state; retrying it every run
	// would only repeat the failure. Changed trees and refusals older than
	// six hours can be tried again, with all removal gates still required.
	if p.RefusalActive(path, current.StateDigest) {
		r := p.Refusals[path]
		return false, "removal_refused:" + r.Code + ": removal failed at " + r.At + " and the tree has not changed since"
	}
	return true, ""
}
