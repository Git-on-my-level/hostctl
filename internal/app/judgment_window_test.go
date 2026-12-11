package app

import (
	"context"
	"fmt"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Git-on-my-level/hostctl/internal/judgment"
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

func TestJudgeDiscoversPinnedCandidatesBeyondEvidencePassCeiling(t *testing.T) {
	f, a, path, _, _ := appJudgmentFixture(t)
	root := filepath.Dir(path)
	for i := 0; i < judgeHostPassCeiling+1; i++ {
		dir := filepath.Join(root, fmt.Sprintf("capped-%04d", i))
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{".git", "DISK_SPACE_KEEP"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte("test marker"), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	env, exit := a.Run(Request{Command: "storage.judge", ConfigPath: f.configDir})
	result, ok := env.Result.(judgeResult)
	if exit != contract.ExitOK || !ok || result.Limited || env.Limits.Limited || len(result.Classes) != 1 || result.Classes[0].Limited || result.Classes[0].Matched != judgeHostPassCeiling+2 {
		t.Fatal("discovery silently omitted matched pinned candidates", exit, env)
	}
}
