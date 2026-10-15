package app

import (
	"context"
	"strings"
	"testing"

	"hostctl/internal/judgment"
)

func TestJudgeKeepsCompletedHostProofsAfterCancellationHoles(t *testing.T) {
	proof := judgment.Evidence{Path: "/completed", StateDigest: strings.Repeat("a", 64), Completion: "concluded", Status: "## topic", RemoteEvidence: []string{"origin contains HEAD"}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	out := judgeEvidenceWindow(ctx, []judgment.Evidence{{}, proof}, judgment.HostPolicy{}, 1)
	if len(out.Host) != 1 || out.Host[0].Decision != "reclaim" || out.Missing != 1 || out.FirstDeferred != 0 || out.Visited != 2 {
		t.Fatalf("lost completion or skipped hole: %+v", out)
	}
}
func TestJudgeModelLimitCannotCapDeterministicHostProofs(t *testing.T) {
	proof := judgment.Evidence{Path: "/delivered", StateDigest: strings.Repeat("a", 64), Completion: "concluded", Status: "## topic", RemoteEvidence: []string{"origin contains HEAD"}}
	another := proof
	another.Path = "/merged-exact-head"
	uncertain := proof
	uncertain.Path = "/ambiguous"
	uncertain.Status = "## topic\n M tracked.txt"
	later := uncertain
	later.Path = "/later"
	out := judgeEvidenceWindow(context.Background(), []judgment.Evidence{proof, another, uncertain, later}, judgment.HostPolicy{}, 1)
	if len(out.Host) != 2 || len(out.Model) != 1 || out.ModelDeferred != 1 || out.FirstDeferred != 3 {
		t.Fatalf("model budget gated host proof: %+v", out)
	}
}
