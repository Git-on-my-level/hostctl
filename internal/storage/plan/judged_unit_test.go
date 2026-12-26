package plan

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/storage/eval"
	"github.com/Git-on-my-level/hostctl/internal/vcs"
	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
)

func TestJudgedWorktreeIsOneRootActionWithConservativeAdministrativeCharge(t *testing.T) {
	root := t.TempDir()
	main, tree := filepath.Join(root, "main"), filepath.Join(root, "tree")
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command(gittool.Path, args...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, output)
		}
	}
	run("init", "-q", main)
	if err := os.WriteFile(filepath.Join(main, "source"), []byte("base\n"), 0600); err != nil {
		t.Fatal(err)
	}
	run("-C", main, "add", "source")
	run("-C", main, "commit", "-qm", "base")
	run("-C", main, "worktree", "add", "-qb", "task", tree)
	admin, err := vcs.AdminDirContext(context.Background(), tree)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 64; i++ {
		if err := os.WriteFile(filepath.Join(admin, fmt.Sprintf("fixture-%03d", i)), []byte(strings.Repeat("x", 1024)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	class := config.Class{Eligibility: "auto", Handler: "worktree_reclaim", Destroy: &config.Destroy{Scope: "worktree"}, Judgment: &config.Judgment{AuthorityID: "fixture", Document: filepath.Join(root, "verdict.json"), Policy: "policy.md"}, Age: config.AgePolicy{Source: "self"}}
	storage := &config.Storage{Classes: map[string]config.Class{"trees": class}}
	storage.Plans.MaxAgeMinutes, storage.Automatic.MaxItems, storage.Automatic.MaxBytesGiB = 30, 1, 1
	sourcePath, sourceDigest := "/config", "sha256:"+strings.Repeat("a", 64)
	input := BuildInput{HostID: "darwin:LIVE", AdapterID: "storage/darwin-apfs", AdapterVersion: "2.1.0", HostctlVersion: "0.5.0", Now: time.Now(), Source: contract.Config{Source: &sourcePath, Digest: &sourceDigest}, Storage: storage, Capabilities: contract.CapabilitySet{}, Reports: map[string]eval.Report{"trees": {MatchedCandidates: 1, EligibleCandidates: 1, Candidates: []eval.Candidate{{Path: tree}}}}}
	artifact, err := Build(input)
	if err != nil {
		t.Fatal(err)
	}
	if artifact.Limits.Truncated || len(artifact.Actions) != 1 || artifact.ClassCounts["trees"].PlannedCandidates != 1 {
		t.Fatalf("administrative entries consumed the single candidate budget: %+v", artifact)
	}
	action := artifact.Actions[0]
	if action.Path != tree || action.CandidateRoot != tree || action.Operation != "remove_directory" || action.Scope != "" || action.ExpectedAdministrativeRoot != admin {
		t.Fatalf("root/native registration binding lost: %+v", action)
	}
	if action.Metadata.SizeBytes < 64*1024 || artifact.Limits.PlannedActionBytes != action.Metadata.SizeBytes {
		t.Fatalf("administrative bytes disappeared from the budget: %+v", artifact.Limits)
	}
	storage.Automatic.MaxBytesGiB = float64(action.Metadata.SizeBytes-1) / (1 << 30)
	tooSmall, err := Build(input)
	if err != nil {
		t.Fatal(err)
	}
	if !tooSmall.Limits.Truncated || len(tooSmall.Actions) != 0 {
		t.Fatalf("root-only representation bypassed byte ceiling: %+v", tooSmall)
	}
	storage.Automatic.MaxBytesGiB, storage.Automatic.MaxItems = 1, 1000
	class.Judgment = nil
	storage.Classes["trees"] = class
	legacy, err := Build(input)
	if err != nil {
		t.Fatal(err)
	}
	if len(legacy.Actions) < 64 || legacy.Actions[len(legacy.Actions)-1].Path != admin || legacy.Actions[0].ExpectedAdministrativeRoot != "" {
		t.Fatalf("nonjudged administrative plan changed: %+v", legacy.Actions)
	}
	if legacy.Limits.PlannedActionBytes != artifact.Limits.PlannedActionBytes {
		t.Fatalf("root-only byte charge changed: judged=%d legacy=%d", artifact.Limits.PlannedActionBytes, legacy.Limits.PlannedActionBytes)
	}
}
