package eval

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
)

func TestRegistryFailureRemainsVisibleAfterOutsideScopeNoise(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "a-repo")
	bad := filepath.Join(root, "z-not-a-repository")
	for _, dir := range []string{repo, bad} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command(testGitBinary(), args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	run("init", "-q")
	run("commit", "--allow-empty", "-qm", "fixture")
	for i := 0; i < evidenceLimit; i++ {
		run("worktree", "add", "-q", filepath.Join(root, "outside-"+twoDigits(i)))
	}
	class := basicClass(filepath.Join(root, "reclaim-scope"))
	var first []Evidence
	for iteration := 0; iteration < 3; iteration++ {
		report := Report{State: "healthy", encounteredGitDirs: map[string]struct{}{
			filepath.Join(repo, ".git"): {}, bad: {},
		}}
		reportOutsideScope(context.Background(), class, &report)
		if report.State != "indeterminate" || len(report.EvidenceSample) != evidenceLimit {
			t.Fatalf("state=%s evidence=%v", report.State, report.EvidenceSample)
		}
		found := false
		for _, item := range report.EvidenceSample {
			if item.Path == bad && item.Outcome == "worktree_indeterminate" && len(item.Details) > 0 {
				found = true
			}
		}
		if !found {
			t.Fatalf("class failure hidden by ordinary registry facts: %v", report.EvidenceSample)
		}
		if report.MatchedCandidates != 0 || len(report.Candidates) != 0 {
			t.Fatal("diagnostics admitted reclaim candidates")
		}
		if iteration == 0 {
			first = report.EvidenceSample
		} else if !reflect.DeepEqual(first, report.EvidenceSample) {
			t.Fatal("registry evidence changed with map iteration order")
		}
	}
}

func TestDeadlineFailureRemainsVisibleAfterRetentionEvidence(t *testing.T) {
	report := Report{Name: "fixture", State: "healthy"}
	for i := 0; i < evidenceLimit; i++ {
		addEvidence(&report, "retained-"+twoDigits(i), "retained", "active work")
	}
	markContextFailure(&report, context.DeadlineExceeded)
	if report.State != "indeterminate" || len(report.Assertions) != 1 || report.Assertions[0].Status != "failed" {
		t.Fatalf("deadline did not withhold evaluation: %+v", report)
	}
	found := false
	for _, item := range report.EvidenceSample {
		found = found || item.Outcome == "indeterminate"
	}
	if !found || len(report.EvidenceSample) > evidenceLimit {
		t.Fatalf("deadline cause missing or sample unbounded: %v", report.EvidenceSample)
	}
}
