package eval

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
)

func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command(testGitBinary(), args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=hostctl", "GIT_AUTHOR_EMAIL=hostctl@example.invalid", "GIT_COMMITTER_NAME=hostctl", "GIT_COMMITTER_EMAIL=hostctl@example.invalid")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func worktreeClass(t *testing.T, trees string, matched int) config.Class {
	t.Helper()
	class := basicClass(trees)
	class.Handler = "worktree_reclaim"
	class.Destroy = &config.Destroy{Scope: "worktree"}
	class.VcsSynced = &config.VcsSynced{Remote: "origin"}
	class.HandlerParameters.Discovery = config.Discovery{Mode: "linked_worktrees", WorktreeMaxDepth: 1}
	class.Coverage = config.Coverage{MinDiscoveredItems: matched, MinMatchedItems: matched}
	return class
}

// A worktree whose only untracked content is a configured known artifact is
// not kept forever by it; one real untracked file still is, and without the
// allowlist nothing changes.
func TestIgnorableUntrackedAllowlistAdmitsArtifactOnlyTrees(t *testing.T) {
	root := t.TempDir()
	origin := filepath.Join(root, "origin.git")
	main := filepath.Join(root, "main")
	gitRun(t, root, "init", "-q", "--bare", "-b", "main", origin)
	gitRun(t, root, "clone", "-q", origin, main)
	gitRun(t, main, "commit", "--allow-empty", "-qm", "one")
	gitRun(t, main, "push", "-q", "origin", "main")

	trees := filepath.Join(root, "trees")
	if err := os.Mkdir(trees, 0o755); err != nil {
		t.Fatal(err)
	}
	artifact := filepath.Join(trees, "artifact-only")
	real := filepath.Join(trees, "real-notes")
	gitRun(t, main, "worktree", "add", "-q", "-b", "wt-artifact", artifact)
	gitRun(t, main, "worktree", "add", "-q", "-b", "wt-real", real)
	gitRun(t, artifact, "push", "-q", "-u", "origin", "wt-artifact")
	gitRun(t, real, "push", "-q", "-u", "origin", "wt-real")
	if err := os.MkdirAll(filepath.Join(artifact, ".agent-brief"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(artifact, ".agent-brief", "task.md"), []byte("brief"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(real, "notes.txt"), []byte("private"), 0o600); err != nil {
		t.Fatal(err)
	}

	legacy := worktreeClass(t, trees, 2)
	report := Evaluate("legacy", legacy, time.Now().Add(time.Second))
	if report.EligibleCandidates != 0 {
		t.Fatalf("without an allowlist both trees must stay: %+v", report)
	}

	allowed := worktreeClass(t, trees, 2)
	allowed.Destroy.IgnorableUntracked = []string{".agent-brief/"}
	report = Evaluate("allowed", allowed, time.Now().Add(time.Second))
	if report.EligibleCandidates != 1 || len(report.Candidates) != 1 || report.Candidates[0].Path != artifact {
		t.Fatalf("allowlist must admit only the artifact-only tree: %+v", report.Candidates)
	}
	reasons := map[string]string{}
	for _, retained := range report.Retained {
		reasons[retained.Path] = retained.Reason
	}
	if reasons[real] != "vcs_clean:untracked_present" {
		t.Fatalf("real untracked content kept for the wrong reason: %q", reasons[real])
	}
}

// A squash merge delivers the branch's changes without preserving its commits.
// With merged-work detection the branch passes the sync gate by patch-id
// equivalence; without it the same branch stays kept, and a branch whose
// patch is genuinely unique stays kept either way.
func TestMergedWorkDetectionAdmitsSquashDeliveredBranches(t *testing.T) {
	root := t.TempDir()
	origin := filepath.Join(root, "origin.git")
	main := filepath.Join(root, "main")
	gitRun(t, root, "init", "-q", "--bare", "-b", "main", origin)
	gitRun(t, root, "clone", "-q", origin, main)
	gitRun(t, main, "commit", "--allow-empty", "-qm", "one")
	gitRun(t, main, "push", "-q", "origin", "main")

	trees := filepath.Join(root, "trees")
	if err := os.Mkdir(trees, 0o755); err != nil {
		t.Fatal(err)
	}
	delivered := filepath.Join(trees, "squash-delivered")
	unique := filepath.Join(trees, "unique-work")
	gitRun(t, main, "worktree", "add", "-q", "-b", "wt-delivered", delivered)
	if err := os.WriteFile(filepath.Join(delivered, "feature.txt"), []byte("delivered change"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, delivered, "add", "feature.txt")
	gitRun(t, delivered, "commit", "-qm", "delivered change")
	gitRun(t, delivered, "push", "-q", "-u", "origin", "wt-delivered")
	// Squash-merge the branch into main, push, and delete the remote branch:
	// the worktree's commits now exist nowhere as commits.
	gitRun(t, main, "merge", "-q", "--squash", "wt-delivered")
	gitRun(t, main, "commit", "-qm", "squash: delivered change")
	gitRun(t, main, "push", "-q", "origin", "main")
	gitRun(t, main, "push", "-q", "origin", "--delete", "wt-delivered")
	gitRun(t, main, "worktree", "add", "-q", "-b", "wt-unique", unique)
	if err := os.WriteFile(filepath.Join(unique, "wip.txt"), []byte("never landed"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, unique, "add", "wip.txt")
	gitRun(t, unique, "commit", "-qm", "never landed")

	legacy := worktreeClass(t, trees, 2)
	report := Evaluate("legacy", legacy, time.Now().Add(time.Second))
	if report.EligibleCandidates != 0 {
		t.Fatalf("without merged-work detection both trees must stay: %+v", report)
	}

	merged := worktreeClass(t, trees, 2)
	merged.VcsSynced.MergedWork = &config.MergedWork{PatchEquivalence: true}
	report = Evaluate("merged", merged, time.Now().Add(time.Second))
	if report.EligibleCandidates != 1 || len(report.Candidates) != 1 || report.Candidates[0].Path != delivered {
		t.Fatalf("patch-equivalent branch must be admitted: %+v", report.Candidates)
	}
	reasons := map[string]string{}
	for _, retained := range report.Retained {
		reasons[retained.Path] = retained.Reason
	}
	if !strings.Contains(reasons[unique], "not delivered") {
		t.Fatalf("unique work must stay kept with a merged-work reason: %q", reasons[unique])
	}
}
