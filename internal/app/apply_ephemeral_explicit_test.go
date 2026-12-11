package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/vcs"
	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
)

// A class that sets destroy.ephemeral_ttl_reclaim declares no judgment policy,
// yet storage apply accepts its plan: such a plan carries no administrative
// removal, so the refusal for an unjudged registered worktree does not reach
// it. SPEC states this exception; this pins it for both the dry run and the
// mutating apply, for a worktree Git still registers and for a leftover whose
// administrative directory is gone.
func TestExplicitApplyReclaimsAnEphemeralTreeOfAnUnjudgedClass(t *testing.T) {
	t.Run("registered worktree", func(t *testing.T) {
		f := newApplyFixture(t)
		git := func(dir string, args ...string) {
			t.Helper()
			cmd := exec.Command(gittool.Path, append([]string{"-C", dir}, args...)...)
			cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v: %s", args, err, out)
			}
		}
		main := filepath.Join(f.root, "main")
		trees := filepath.Join(f.root, "ephemeral")
		tree := filepath.Join(trees, "task")
		if err := os.Mkdir(trees, 0o700); err != nil {
			t.Fatal(err)
		}
		git(f.root, "init", "-q", "-b", "main", main)
		git(main, "commit", "--allow-empty", "-qm", "initial")
		git(main, "worktree", "add", "-q", "-b", "task", tree)
		if registered, err := vcs.IsRegisteredLinkedContext(context.Background(), tree); err != nil || !registered {
			t.Fatalf("fixture worktree is not registered: registered=%v err=%v", registered, err)
		}
		if err := os.WriteFile(filepath.Join(tree, "draft.txt"), []byte("work to keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		explicitlyApplyEphemeralTree(t, f, trees, tree)
		admin := filepath.Join(main, ".git", "worktrees", "task")
		if _, err := os.Lstat(admin); !os.IsNotExist(err) {
			t.Fatalf("the worktree is still registered at %s: %v", admin, err)
		}
	})
	t.Run("unregistered leftover", func(t *testing.T) {
		f := newApplyFixture(t)
		trees := filepath.Join(f.root, "ephemeral")
		tree := filepath.Join(trees, "stale")
		if err := os.MkdirAll(tree, 0o700); err != nil {
			t.Fatal(err)
		}
		for name, content := range map[string]string{".git": "gitdir: ../../gone/.git/worktrees/task\n", "draft.txt": "work to keep"} {
			if err := os.WriteFile(filepath.Join(tree, name), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		explicitlyApplyEphemeralTree(t, f, trees, tree)
	})
}

// explicitlyApplyEphemeralTree prescribes an unjudged ephemeral class over
// trees, then plans, dry-runs and applies the one idle tree inside it.
func explicitlyApplyEphemeralTree(t *testing.T, f *applyFixture, trees, stale string) {
	t.Helper()
	archive := filepath.Join(f.root, "archive")
	old := f.now.Add(-48 * time.Hour)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	document := filepath.Join(f.root, "claims.json")
	claims := fmt.Sprintf(`{"protocol":"claims-v1","authority_id":"process-cwd","generated_at":%q,"ttl_seconds":300,"coverage_roots":[%q],"claims":[]}`, f.now.Format(time.RFC3339), trees)
	if err := os.WriteFile(document, []byte(claims), 0o600); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(f.configDir, "storage", "ephemeral.yaml")
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	class := cfg["classes"].(map[string]any)["targets"].(map[string]any)
	class["handler"] = "worktree_reclaim"
	class["handler_parameters"] = map[string]any{"discovery": map[string]any{"mode": "linked_worktrees", "worktree_max_depth": 4}, "sub_actions": []any{}}
	class["roots"] = []config.Root{{Path: trees, MaxDepth: 1, AllChildren: true, ExcludeNames: []string{}}}
	class["destroy"] = config.Destroy{Scope: "worktree", Salvage: "patch", SalvageRoot: archive, EphemeralTTLReclaim: true}
	class["active_claim"] = config.ActiveClaim{AuthorityID: "process-cwd", Document: document}
	class["age"].(map[string]any)["min_age_hours"] = 24
	class["coverage"] = config.Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1}
	if _, judged := class["judgment"]; judged {
		t.Fatal("the fixture class must declare no judgment policy")
	}
	raw, err = json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	appInitGit(t, f.configDir)
	a := f.mutatingApp()
	a.Storage = &openHandleStorage{}
	provisionApplyLock(t)
	artifact := f.planWithApp(t, a)
	if len(artifact.Actions) != 1 || artifact.Actions[0].Path != stale {
		t.Fatalf("plan should hold the one idle tree: %+v", artifact.Actions)
	}
	planPath := writePlanFile(t, artifact)

	dry, exit := a.Run(Request{Command: "storage.apply", ConfigPath: f.configDir, PlanPath: planPath, DryRun: true})
	if exit != contract.ExitOK {
		t.Fatalf("dry run exit=%d errors=%+v", exit, dry.Errors)
	}
	if report := applyResultOf(t, dry); !report.Validation.Passed || !report.WouldProceed {
		t.Fatalf("dry run refused an ephemeral plan: validation=%+v blockers=%v", report.Validation, report.Blockers)
	}
	if _, err := os.Lstat(stale); err != nil {
		t.Fatalf("dry run touched the tree: %v", err)
	}

	applied, exit := a.Run(Request{Command: "storage.apply", ConfigPath: f.configDir, PlanPath: planPath})
	if exit != contract.ExitOK {
		t.Fatalf("apply exit=%d errors=%+v", exit, applied.Errors)
	}
	if result := mutatingResultOf(t, applied); !result.Mutated || !result.Validation.Passed {
		t.Fatalf("apply did not act: %+v", result)
	}
	if _, err := os.Lstat(stale); !os.IsNotExist(err) {
		t.Fatalf("idle tree remains: %v", err)
	}
	files, err := filepath.Glob(filepath.Join(archive, "*", "untracked", "draft.txt"))
	if err != nil || len(files) != 1 {
		t.Fatalf("draft archive paths=%v err=%v", files, err)
	}
}
