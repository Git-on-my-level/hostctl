package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hostctl/internal/contract"
	"hostctl/internal/storage/apply"
	"hostctl/internal/vcs/gittool"
)

// A whole-worktree class with no judgment policy is removed by storage auto and
// never by storage apply. The dry run used to validate such a plan as storage
// auto would and report would_proceed, after which the mutating apply refused
// it. This pins both halves: the dry run names the refusal ahead of time, and
// the refusal says the class has no judgment policy.
func TestExplicitApplyOfUnjudgedWorktreeClassIsRefusedAndTheDryRunSaysSo(t *testing.T) {
	f := newApplyFixture(t)
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command(gittool.Path, append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	origin := filepath.Join(f.root, "origin.git")
	main := filepath.Join(f.root, "main")
	trees := filepath.Join(f.root, "trees")
	if err := os.Mkdir(trees, 0o700); err != nil {
		t.Fatal(err)
	}
	run(f.root, "init", "--bare", "-q", "-b", "main", origin)
	run(f.root, "clone", "-q", origin, main)
	run(main, "commit", "--allow-empty", "-qm", "initial")
	run(main, "push", "-q", "origin", "main")
	linked := filepath.Join(trees, "linked")
	run(main, "worktree", "add", "-q", "-b", "task", linked)
	run(linked, "push", "-q", "-u", "origin", "task")
	old := f.now.Add(-48 * time.Hour)
	if err := os.Chtimes(linked, old, old); err != nil {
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
	class["handler_parameters"] = map[string]any{"discovery": map[string]any{"mode": "linked_worktrees", "worktree_max_depth": 1}, "sub_actions": []any{}}
	class["roots"] = []any{map[string]any{"path": trees, "max_depth": 1, "all_children": true, "exclude_names": []any{}}}
	class["destroy"] = map[string]any{"scope": "worktree"}
	class["vcs_synced"] = map[string]any{"remote": "origin"}
	class["active_claim"] = map[string]any{"authority_id": "process-cwd", "document": document}
	class["age"].(map[string]any)["min_age_hours"] = 24
	class["coverage"] = map[string]any{"min_discovered_items": 1, "min_matched_items": 1}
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
	a.Storage = &autoReclaimStorage{}
	provisionApplyLock(t)
	planPath := writePlanFile(t, f.planWithApp(t, a))

	dry, exit := a.Run(Request{Command: "storage.apply", ConfigPath: f.configDir, PlanPath: planPath, DryRun: true})
	if exit != contract.ExitOK {
		t.Fatalf("dry run exit=%d errors=%+v", exit, dry.Errors)
	}
	report := applyResultOf(t, dry)
	if !report.Validation.Passed || len(report.Actions) == 0 {
		t.Fatalf("the dry run should still report each action: %+v", report)
	}
	if report.WouldProceed {
		t.Fatal("would_proceed was true for a plan the mutating apply refuses")
	}
	if len(report.Blockers) == 0 || report.Blockers[0] != apply.ReasonWorktreeDestroyUnsupported {
		t.Fatalf("blockers should lead with the refusal the mutating apply returns: %v", report.Blockers)
	}
	warned := false
	for _, warning := range dry.Warnings {
		if warning.Code != "apply_worktree_class_unjudged" {
			continue
		}
		warned = true
		classes, _ := warning.Details["classes"].([]string)
		if len(classes) != 1 || classes[0] != "targets" {
			t.Fatalf("warning names classes %v", warning.Details["classes"])
		}
	}
	if !warned {
		t.Fatalf("dry run did not warn that the class is unjudged: %+v", dry.Warnings)
	}

	a.ApplyRemoveDirectory = func(_ context.Context, path string) error {
		t.Fatalf("refused plan reached removal of %s", path)
		return nil
	}
	refused, exit := a.Run(Request{Command: "storage.apply", ConfigPath: f.configDir, PlanPath: planPath})
	if exit != contract.ExitRefusal {
		t.Fatalf("mutating apply exit=%d envelope=%+v", exit, refused)
	}
	encoded, err := json.Marshal(refused)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{apply.ReasonWorktreeDestroyUnsupported, "declares no judgment policy"} {
		if !strings.Contains(string(encoded), want) {
			t.Fatalf("refusal did not contain %q: %s", want, encoded)
		}
	}
	if _, err := os.Lstat(linked); err != nil {
		t.Fatalf("refused worktree was touched: %v", err)
	}
}
