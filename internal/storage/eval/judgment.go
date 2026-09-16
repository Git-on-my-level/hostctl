package eval

import (
	"context"
	"hostctl/internal/config"
	"hostctl/internal/judgment"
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
	return judgment.Read(j.Document, j.AuthorityID, judgment.Digest(policy), now, j.MaxAgeSeconds)
}
func judgmentGate(ctx context.Context, path string, p judgment.Probe) (bool, string) {
	answer := p.Evaluate(path)
	if answer.Decision != "reclaim" {
		return false, "needs_judgment:" + answer.Code + ":" + answer.Reason
	}
	current, err := judgment.Snapshot(ctx, path)
	if err != nil {
		return false, "judgment_state_changed: local evidence is unavailable"
	}
	if current.StateDigest != answer.StateDigest {
		return false, "judgment_state_changed: HEAD, status, or candidate identity changed since judgment"
	}
	return true, ""
}
