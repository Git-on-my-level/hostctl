package app

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/storage/darwinapfs"
	storageeval "github.com/Git-on-my-level/hostctl/internal/storage/eval"
	"github.com/Git-on-my-level/hostctl/internal/storage/linuxfs"
	"github.com/Git-on-my-level/hostctl/internal/storage/model"
	storageplan "github.com/Git-on-my-level/hostctl/internal/storage/plan"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
)

func TestAutomaticClaimAdmissionIsCandidateSpecific(t *testing.T) {
	now := fixtureNow()
	root := t.TempDir()
	document := filepath.Join(root, "claims.json")
	source := config.Source{Storage: &config.Storage{Classes: map[string]config.Class{
		"trees": {ActiveClaim: &config.ActiveClaim{AuthorityID: "process-cwd", Document: document}},
	}}}
	for _, tc := range []struct {
		name, claims string
		age          time.Duration
		safe         bool
		reason       string
	}{
		{name: "unclaimed observation", claims: "[]", safe: true},
		{name: "unrelated claim", claims: fmt.Sprintf(`[{"path":%q,"holder":"busy","state":"running"}]`, filepath.Join(root, "other")), safe: true},
		{name: "claimed", claims: fmt.Sprintf(`[{"path":%q,"holder":"busy","state":"running"}]`, filepath.Join(root, "target")), reason: "active_claim_claimed"},
		{name: "expired heartbeat retains claim", claims: fmt.Sprintf(`[{"path":%q,"holder":"busy","state":"running"}]`, filepath.Join(root, "target")), age: -time.Hour, reason: "active_claim_document_stale"},
		{name: "stale empty authority", claims: "[]", age: -time.Hour, reason: "active_claim_document_stale"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"protocol":"claims-v1","authority_id":"process-cwd","generated_at":%q,"ttl_seconds":300,"coverage_roots":[%q],"claims":%s}`, now.Add(tc.age).Format(time.RFC3339), root, tc.claims)
			if err := os.WriteFile(document, []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			v := applyTimeClaimVerdict(source, "trees", filepath.Join(root, "target"), now)
			if v.safe != tc.safe || !strings.Contains(v.reason, tc.reason) {
				t.Fatalf("verdict=%+v", v)
			}
		})
	}
}

func TestApplyTimeSyncAcceptsOnlyVerifiedUnregisteredLeftover(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, ".git"), []byte("gitdir: "+filepath.Join(t.TempDir(), "gone", "worktrees", "task")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	class := config.Class{Handler: "worktree_reclaim", Destroy: &config.Destroy{Scope: "worktree"}, VcsSynced: &config.VcsSynced{Remote: "origin"}}
	if v := applyTimeSyncVerdict(class, root); !v.safe {
		t.Fatalf("leftover required origin sync: %+v", v)
	}
	if err := os.Remove(filepath.Join(root, ".git")); err != nil {
		t.Fatal(err)
	}
	if v := applyTimeSyncVerdict(class, root); v.safe {
		t.Fatalf("ordinary directory accepted as leftover: %+v", v)
	}
}

// Exercise real planning, claims, VCS, and removal; only host storage accounting
// and open handles use the fixture adapter. No origin exists for the leftover.
func TestStorageAutoDeletesDeliveredButRetainsUnregisteredAndClaimedUnits(t *testing.T) {
	f := newApplyFixture(t)
	run := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command(gittool.Path, append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return string(out)
	}
	origin := filepath.Join(f.root, "origin.git")
	main := filepath.Join(f.root, "main")
	trees := filepath.Join(f.root, "trees")
	if err := os.Mkdir(trees, 0700); err != nil {
		t.Fatal(err)
	}
	run(f.root, "init", "--bare", "-q", "-b", "main", origin)
	run(f.root, "clone", "-q", origin, main)
	run(main, "commit", "--allow-empty", "-qm", "initial")
	run(main, "push", "-q", "origin", "main")
	linked := filepath.Join(trees, "linked")
	run(main, "worktree", "add", "-q", "-b", "task", linked)
	run(linked, "push", "-q", "-u", "origin", "task")
	leftover := filepath.Join(trees, "leftover")
	claimed := filepath.Join(trees, "claimed")
	for _, path := range []string{leftover, claimed} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, ".git"), []byte("gitdir: "+filepath.Join(f.root, "missing-admin")+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		// A fresh descendant must not override the old directory's self age.
		if err := os.WriteFile(filepath.Join(path, "debris"), []byte("generated"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{linked, leftover, claimed} {
		if err := os.Chtimes(path, f.now.Add(-48*time.Hour), f.now.Add(-48*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	document := filepath.Join(f.root, "claims.json")
	body := fmt.Sprintf(`{"protocol":"claims-v1","authority_id":"process-cwd","generated_at":%q,"ttl_seconds":300,"coverage_roots":[%q],"claims":[{"path":%q,"holder":"busy","state":"running"}]}`, f.now.Format(time.RFC3339), trees, claimed)
	if err := os.WriteFile(document, []byte(body), 0600); err != nil {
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
	class["protect_markers"] = []string{"DISK_SPACE_KEEP"}
	class["age"].(map[string]any)["min_age_hours"] = 24
	class["coverage"] = map[string]any{"min_discovered_items": 3, "min_matched_items": 3}
	raw, err = json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, raw, 0644); err != nil {
		t.Fatal(err)
	}
	appInitGit(t, f.configDir)
	a := f.mutatingApp()
	a.Storage = &autoReclaimStorage{}
	provisionApplyLock(t)
	var units []string
	a.ApplyRemoveDirectory = func(ctx context.Context, path string) error {
		if path != leftover {
			t.Fatalf("registered worktree reached rm: %s", path)
		}
		units = append(units, path)
		return os.RemoveAll(path)
	}
	envelope, exit := a.Run(Request{Command: "storage.auto", ConfigPath: f.configDir})
	if exit != contract.ExitPartial {
		t.Fatalf("unsafe unbundled reclaim admitted: exit=%d envelope=%+v", exit, envelope)
	}
	result := autoResultOf(t, envelope)
	var treeActions []storageplan.Action
	for _, action := range result.Plan.Actions {
		if action.Scope != storageplan.ScopeAdministrative {
			treeActions = append(treeActions, action)
		}
	}
	if len(treeActions) != 2 {
		typed := config.Class{}
		classJSON, _ := json.Marshal(class)
		if err := json.Unmarshal(classJSON, &typed); err != nil {
			t.Fatal(err)
		}
		t.Fatalf("expected two directory units: %+v; evaluation=%+v", result.Plan, storageeval.Evaluate("targets", typed, f.now))
	}
	for _, action := range treeActions {
		if action.Operation != "remove_directory" || action.Path != action.CandidateRoot {
			t.Fatalf("expanded unit: %+v", action)
		}
	}
	for _, path := range []string{leftover} {
		if _, err := os.Lstat(path); err != nil {
			t.Fatalf("unbundled work lost %s: %v", path, err)
		}
	}
	if result.Summary.Applied != 1 {
		t.Fatalf("expected only the delivered registered tree to be deleted; summary=%+v\n%s", result.Summary, describeActionOutcomes(result.Actions))
	}
	if len(units) != 0 {
		t.Fatalf("leftover rm calls=%v", units)
	}
	if _, err := os.Lstat(claimed); err != nil {
		t.Fatalf("claimed candidate lost: %v", err)
	}
	if _, err := os.Stat(linked); !os.IsNotExist(err) {
		t.Fatal("delivered clean tree was not removed")
	}
	if registry := run(main, "worktree", "list", "--porcelain"); strings.Contains(registry, linked) {
		t.Fatalf("removed tree still registered: %s", registry)
	}
}

// describeActionOutcomes names, per action, the decision, result and the gate's
// reason, so a refused apply says which gate refused and why.
func describeActionOutcomes(actions []mutatingActionReport) string {
	var lines []string
	for _, action := range actions {
		lines = append(lines, fmt.Sprintf("  action %d %s %s: decision=%s result=%s reason=%q", action.Index, action.Operation, action.Path, action.Decision, action.Result, action.Reason))
	}
	if len(lines) == 0 {
		return "  (no actions reported)"
	}
	return strings.Join(lines, "\n")
}

type autoReclaimStorage struct{ supportedApplyStorage }

// autoReclaimGates is the production gate set for this platform. On Linux it is
// the real Linux adapter over the live /proc, so this end-to-end test exercises
// the Linux open-handle probe; elsewhere lsof is answered closed-world.
type autoReclaimGateSet interface {
	ProbeWorktreeIgnoredContent(context.Context, string, bool) model.ApplySafety
	ProbeWorktreeApplySafetyOptions(context.Context, string, model.WorktreeSafetyOptions) model.ApplySafety
	ProbeWorktreeContentActivity(context.Context, string, model.WorktreeSafetyOptions) model.ApplySafety
	ProbeWorktreeApplySafety(string, string) model.ApplySafety
	ProbeLeftoverWorktreeApplySafety(string) model.ApplySafety
}

func autoReclaimGates() autoReclaimGateSet {
	if runtime.GOOS == "linux" {
		return linuxfs.New()
	}
	a := quietDarwinAdapter()
	a.ApplyRunner = autoReclaimRunner{}
	return a
}

func (s *autoReclaimStorage) ProbeWorktreeIgnoredContent(ctx context.Context, path string, copies bool) model.ApplySafety {
	return autoReclaimGates().ProbeWorktreeIgnoredContent(ctx, path, copies)
}

func (s *autoReclaimStorage) ProbeWorktreeApplySafetyOptions(ctx context.Context, path string, options model.WorktreeSafetyOptions) model.ApplySafety {
	return autoReclaimGates().ProbeWorktreeApplySafetyOptions(ctx, path, options)
}

func (s *autoReclaimStorage) ProbeWorktreeContentActivity(ctx context.Context, path string, options model.WorktreeSafetyOptions) model.ApplySafety {
	return autoReclaimGates().ProbeWorktreeContentActivity(ctx, path, options)
}

func (s *autoReclaimStorage) Capabilities(o *model.Observation, err error, now time.Time) contract.CapabilitySet {
	set := s.supportedApplyStorage.Capabilities(o, err, now)
	capability := set["class_apply"]
	capability.Constraints = map[string]contract.Constraint{}
	for key, value := range set["class_apply"].Constraints {
		capability.Constraints[key] = value
	}
	for _, key := range []string{"registered_worktree_probe", "worktree_state_apply_recheck", "active_claim_apply_recheck"} {
		capability.Constraints[key] = capability.Constraints["ignored_content_probe"]
	}
	set["worktree_reclaim"] = capability
	return set
}
func (s *autoReclaimStorage) ProbeWorktreeApplySafety(path, remote string) model.ApplySafety {
	return autoReclaimGates().ProbeWorktreeApplySafety(path, remote)
}
func (s *autoReclaimStorage) ProbeLeftoverWorktreeApplySafety(path string) model.ApplySafety {
	return autoReclaimGates().ProbeLeftoverWorktreeApplySafety(path)
}

type autoReclaimRunner struct{}

func (autoReclaimRunner) Run(ctx context.Context, name string, args ...string) (darwinapfs.ApplyProbeOutput, error) {
	if name == "/usr/sbin/lsof" {
		return darwinapfs.ApplyProbeOutput{ExitCode: 1}, fmt.Errorf("fixture has no open handles")
	}
	return (darwinapfs.ExecApplyProbeRunner{}).Run(ctx, name, args...)
}

func TestStorageAutoEphemeralReclaimsAnUnregisteredTreeAndKeepsAnOpenTree(t *testing.T) {
	f := newApplyFixture(t)
	trees := filepath.Join(f.root, "ephemeral")
	stale := filepath.Join(trees, "stale")
	busy := filepath.Join(trees, "busy")
	archive := filepath.Join(f.root, "archive")
	for _, tree := range []string{stale, busy} {
		if err := os.MkdirAll(tree, 0o700); err != nil {
			t.Fatal(err)
		}
		for name, content := range map[string]string{".git": "gitdir: ../../gone/.git/worktrees/task\n", "draft.txt": "work to keep"} {
			if err := os.WriteFile(filepath.Join(tree, name), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		old := f.now.Add(-48 * time.Hour)
		if err := os.Chtimes(tree, old, old); err != nil {
			t.Fatal(err)
		}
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
	class["coverage"] = config.Coverage{MinDiscoveredItems: 2, MinMatchedItems: 2}
	configData, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, configData, 0o644); err != nil {
		t.Fatal(err)
	}
	appInitGit(t, f.configDir)
	a := f.mutatingApp()
	a.Storage = &openHandleStorage{busy: busy}
	provisionApplyLock(t)
	envelope, exit := a.Run(Request{Command: "storage.auto", ConfigPath: f.configDir})
	if exit != contract.ExitOK {
		t.Fatalf("auto exit=%d errors=%+v", exit, envelope.Errors)
	}
	result := autoResultOf(t, envelope)
	if result.Summary.Applied != 1 || len(result.Plan.Actions) != 1 || result.Plan.Actions[0].Path != stale {
		t.Fatalf("plan and apply should operate on the idle tree alone: %+v", result)
	}
	if _, err := os.Lstat(stale); !os.IsNotExist(err) {
		t.Fatalf("idle leftover remains: %v", err)
	}
	if _, err := os.Lstat(busy); err != nil {
		t.Fatalf("open tree disappeared: %v", err)
	}
	files, err := filepath.Glob(filepath.Join(archive, "*", "untracked", "draft.txt"))
	if err != nil || len(files) != 1 {
		t.Fatalf("draft archive paths=%v err=%v", files, err)
	}
}
