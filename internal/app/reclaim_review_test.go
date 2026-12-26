package app

import (
	"context"
	"encoding/json"
	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/judgment"
	"github.com/Git-on-my-level/hostctl/internal/storage/model"
	storageplan "github.com/Git-on-my-level/hostctl/internal/storage/plan"
	"github.com/Git-on-my-level/hostctl/internal/vcs"
	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeReclaimClass(t *testing.T, f *applyFixture, cl config.Class) {
	t.Helper()
	file := filepath.Join(f.configDir, "storage", "ephemeral.yaml")
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	cfg["classes"] = map[string]config.Class{"targets": cl}
	raw, err = json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, raw, 0644); err != nil {
		t.Fatal(err)
	}
	appInitGit(t, f.configDir)
}

func TestSixtyFourDayDetachedArtifactTreeReclaimsActivePathSafely(t *testing.T) {
	f, a, path, cl, d := appJudgmentFixture(t)
	judgeFixtureOrigin(t, f.root)
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(gittool.Path, append([]string{"-C", path, "-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("restore", "tracked.txt")
	run("switch", "--detach")
	if err := os.WriteFile(filepath.Join(path, "tracked.txt"), []byte("unique committed review work\n"), 0600); err != nil {
		t.Fatal(err)
	}
	run("add", "tracked.txt")
	run("commit", "-qm", "unique detached review")
	head := run("rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(path, "agent-brief.md"), []byte("agent artifact"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, f.now.Add(-64*24*time.Hour), f.now.Add(-64*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	cl.Destroy.Salvage = "patch"
	cl.Destroy.SalvageRoot = filepath.Join(f.root, "salvage")
	cl.Destroy.IgnorableUntracked = []string{"agent-brief.md"}
	cl.Destroy.UniqueWorkSalvageAfterHours = 336
	cl.VcsSynced.MergedWork = &config.MergedWork{PatchEquivalence: true}
	writeReclaimClass(t, f, cl)
	e := judgment.NewCollector().CollectRemote(context.Background(), path, "origin")
	v, decided := judgment.HostVerdictForPolicy(e, hostPolicyForClass(cl, f.now))
	if !decided || v.Decision != "reclaim" {
		t.Fatalf("old artifact-only detached tree kept: %+v %+v", e, v)
	}
	d.Publisher = judgment.HostPublisher
	d.Verdicts = []judgment.Verdict{v}
	if err := judgment.Write(cl.Judgment.Document, d); err != nil {
		t.Fatal(err)
	}
	a.Storage = &judgmentTestStorage{}
	provisionApplyLock(t)
	artifact := f.planWithApp(t, a)
	if len(artifact.Actions) != 1 {
		t.Fatalf("old review not planned: %+v", artifact.Actions)
	}
	env, exit := a.Run(Request{Command: "storage.apply", ConfigPath: f.configDir, PlanPath: writePlanFile(t, artifact)})
	r := mutatingResultOf(t, env)
	if exit != contract.ExitOK || r.Summary.Applied != 1 || r.Summary.MeasuredBytes != 0 {
		t.Fatalf("safe retention failed: %d %+v", exit, r)
	}
	entries, err := os.ReadDir(cl.Destroy.SalvageRoot)
	if err != nil || len(entries) != 1 {
		t.Fatalf("missing recovery: %v", err)
	}
	recovery := filepath.Join(cl.Destroy.SalvageRoot, entries[0].Name(), "worktree")
	if registered, err := vcs.IsRegisteredLinkedContext(context.Background(), recovery); err != nil || !registered {
		t.Fatalf("recovery registration lost: %v %v", registered, err)
	}
	got, err := vcs.HeadCommitContext(context.Background(), recovery)
	if err != nil || got != head {
		t.Fatalf("unique detached commit lost: %s %v", got, err)
	}
	data, err := os.ReadFile(filepath.Join(recovery, "agent-brief.md"))
	if err != nil || string(data) != "agent artifact" {
		t.Fatalf("artifact lost: %q %v", data, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("old active path was not reclaimed")
	}
}

func TestSixtyFourDayDeliveredArtifactTreeFreesDisk(t *testing.T) {
	f, a, path, cl, d := appJudgmentFixture(t)
	judgeFixtureOrigin(t, f.root)
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(gittool.Path, append([]string{"-C", path, "-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("restore", "tracked.txt")
	run("switch", "--detach")
	head := run("rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(path, "agent-brief.md"), []byte("agent artifact"), 0600); err != nil {
		t.Fatal(err)
	}
	// Ignored build output models the large disposable caches in old trees.
	common := run("rev-parse", "--git-common-dir")
	if !filepath.IsAbs(common) {
		common = filepath.Join(path, common)
	}
	if err := os.WriteFile(filepath.Join(common, "info", "exclude"), []byte("node_modules/\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(path, "node_modules"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "node_modules", "large-cache"), make([]byte, 128*1024), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, f.now.Add(-64*24*time.Hour), f.now.Add(-64*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	cl.Destroy.Salvage = "patch"
	cl.Destroy.SalvageRoot = filepath.Join(f.root, "salvage")
	cl.Destroy.IgnorableUntracked = []string{"agent-brief.md"}
	cl.Destroy.UniqueWorkSalvageAfterHours = 336
	cl.VcsSynced.MergedWork = &config.MergedWork{PatchEquivalence: true}
	writeReclaimClass(t, f, cl)
	e := judgment.NewCollector().CollectRemote(context.Background(), path, "origin")
	v, decided := judgment.HostVerdictForPolicy(e, hostPolicyForClass(cl, f.now))
	if !decided || v.Decision != "reclaim" {
		t.Fatalf("old artifact-only detached tree kept: %+v %+v", e, v)
	}
	d.Publisher = judgment.HostPublisher
	d.Verdicts = []judgment.Verdict{v}
	if err := judgment.Write(cl.Judgment.Document, d); err != nil {
		t.Fatal(err)
	}
	a.Storage = &judgmentTestStorage{}
	provisionApplyLock(t)
	artifact := f.planWithApp(t, a)
	if len(artifact.Actions) != 1 {
		t.Fatalf("old review not planned: %+v", artifact.Actions)
	}
	env, exit := a.Run(Request{Command: "storage.apply", ConfigPath: f.configDir, PlanPath: writePlanFile(t, artifact)})
	r := mutatingResultOf(t, env)
	if exit != contract.ExitOK || r.Summary.Applied != 1 || r.Summary.MeasuredBytes <= 0 {
		t.Fatalf("real reclamation failed: %d %+v", exit, r)
	}
	entries, err := os.ReadDir(cl.Destroy.SalvageRoot)
	if err != nil || len(entries) != 1 {
		t.Fatalf("missing recovery: %v", err)
	}
	bundle := filepath.Join(cl.Destroy.SalvageRoot, entries[0].Name())
	if _, err := os.Stat(filepath.Join(bundle, "worktree")); !os.IsNotExist(err) {
		t.Fatal("delivered tree was relocated instead of deleted")
	}
	data, err := os.ReadFile(filepath.Join(bundle, "removed-artifacts", "agent-brief.md"))
	if err != nil || string(data) != "agent artifact" {
		t.Fatalf("artifact lost: %q %v", data, err)
	}
	cmd := exec.Command(gittool.Path, "--git-dir", common, "for-each-ref", "--format=%(objectname)", "refs/hostctl/reclaimed/")
	pins, err := cmd.Output()
	if err != nil || strings.TrimSpace(string(pins)) != head {
		t.Fatalf("HEAD not pinned: %s %v", pins, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("old active path was not reclaimed")
	}
}

func TestApplyRepeatsDeliveryAfterRemoteRevert(t *testing.T) {
	f, a, path, cl, d := appJudgmentFixture(t)
	judgeFixtureOrigin(t, f.root)
	run := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command(gittool.Path, append([]string{"-C", dir, "-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run(path, "restore", "tracked.txt")
	if err := os.WriteFile(filepath.Join(path, "tracked.txt"), []byte("landed unique task\n"), 0600); err != nil {
		t.Fatal(err)
	}
	run(path, "add", ".")
	run(path, "commit", "-qm", "local task")
	head := run(path, "rev-parse", "HEAD")
	run(path, "switch", "--detach")
	main := filepath.Join(f.root, "main")
	run(main, "merge", "--squash", head)
	run(main, "commit", "-qm", "squash of task")
	run(main, "push", "-q", "origin", "HEAD:main")
	if err := os.Chtimes(path, f.now.Add(-48*time.Hour), f.now.Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	cl.Destroy.Salvage, cl.Destroy.SalvageRoot = "patch", filepath.Join(f.root, "salvage")
	cl.VcsSynced.MergedWork = &config.MergedWork{PatchEquivalence: true}
	writeReclaimClass(t, f, cl)
	e, err := judgment.Snapshot(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	d.Verdicts[0].StateDigest = e.StateDigest
	if err := judgment.Write(cl.Judgment.Document, d); err != nil {
		t.Fatal(err)
	}
	a.Storage = &judgmentTestStorage{}
	provisionApplyLock(t)
	artifact := f.planWithApp(t, a)
	if len(artifact.Actions) != 1 {
		t.Fatal("landed task not planned")
	}
	a.ApplyBeforeAction = func(_ int, _ storageplan.Action) {
		run(main, "revert", "--no-edit", "HEAD")
		run(main, "push", "-q", "origin", "HEAD:main")
	}
	env, exit := a.Run(Request{Command: "storage.apply", ConfigPath: f.configDir, PlanPath: writePlanFile(t, artifact)})
	r := mutatingResultOf(t, env)
	if exit != contract.ExitPartial || r.Summary.SkippedGate != 1 || r.Summary.Applied != 0 {
		t.Fatalf("remote revert did not veto stale delivery: %d %+v", exit, r)
	}
	if _, err := os.Stat(cl.Destroy.SalvageRoot); !os.IsNotExist(err) {
		t.Fatal("failed delivery proof published a bundle")
	}
	if headNow, err := vcs.HeadCommitContext(context.Background(), path); err != nil || headNow != head {
		t.Fatalf("local work lost: %s %v", headNow, err)
	}
}

type lateGateStorage struct {
	judgmentTestStorage
	claim func()
	busy  bool
}

func (s *lateGateStorage) ProbeWorktreeApplySafetyOptions(ctx context.Context, path string, opts model.WorktreeSafetyOptions) model.ApplySafety {
	if s.busy {
		return model.ApplySafety{Code: "open_handle_present", Detail: "process entered during salvage"}
	}
	result := s.judgmentTestStorage.ProbeWorktreeApplySafetyOptions(ctx, path, opts)
	if s.claim != nil {
		s.claim()
		s.claim = nil
	}
	return result
}

func TestApplyRepeatsActivityAndClaimsAfterSalvageIO(t *testing.T) {
	for _, kind := range []string{"activity", "claim"} {
		t.Run(kind, func(t *testing.T) {
			f, a, path, cl, d := appJudgmentFixture(t)
			judgeFixtureOrigin(t, f.root)
			cl.Destroy.Salvage, cl.Destroy.SalvageRoot = "patch", filepath.Join(f.root, "salvage")
			writeReclaimClass(t, f, cl)
			// Retain the fixture's admitted tracked edit so salvage performs bundle IO.
			if err := judgment.Write(cl.Judgment.Document, d); err != nil {
				t.Fatal(err)
			}
			storage := &lateGateStorage{busy: kind == "activity"}
			if kind == "claim" {
				storage.claim = func() {
					raw, err := os.ReadFile(cl.ActiveClaim.Document)
					if err != nil {
						t.Fatal(err)
					}
					var doc map[string]any
					if err := json.Unmarshal(raw, &doc); err != nil {
						t.Fatal(err)
					}
					doc["claims"] = []any{map[string]any{"path": path, "holder": "late-owner", "state": "running"}}
					raw, err = json.Marshal(doc)
					if err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(cl.ActiveClaim.Document, raw, 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			a.Storage = storage
			provisionApplyLock(t)
			artifact := f.planWithApp(t, a)
			if len(artifact.Actions) != 1 {
				t.Fatalf("candidate not admitted before late %s", kind)
			}
			env, exit := a.Run(Request{Command: "storage.apply", ConfigPath: f.configDir, PlanPath: writePlanFile(t, artifact)})
			r := mutatingResultOf(t, env)
			if exit != contract.ExitOK || r.Summary.SkippedInUse != 1 || r.Summary.Failed != 0 || r.Summary.Applied != 0 || !r.Mutated {
				t.Fatalf("late %s not caught after publication: %d %+v", kind, exit, r)
			}
			if registered, err := vcs.IsRegisteredLinkedContext(context.Background(), path); err != nil || !registered {
				t.Fatalf("late %s lost source registration: %v %v", kind, registered, err)
			}
			entries, err := os.ReadDir(cl.Destroy.SalvageRoot)
			if err != nil || len(entries) != 1 {
				t.Fatalf("expected published bundle before late gate: %v", err)
			}
		})
	}
}
