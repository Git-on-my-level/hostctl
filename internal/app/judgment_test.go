package app

import (
	"context"
	"encoding/json"
	"hostctl/internal/config"
	"hostctl/internal/contract"
	"hostctl/internal/judgment"
	"hostctl/internal/lock"
	"hostctl/internal/storage/darwinapfs"
	storageeval "hostctl/internal/storage/eval"
	"hostctl/internal/storage/model"
	storageplan "hostctl/internal/storage/plan"
	"hostctl/internal/vcs"
	"hostctl/internal/vcs/gittool"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func appJudgmentFixture(t *testing.T) (*applyFixture, *App, string, config.Class, judgment.Document) {
	t.Helper()
	f := newApplyFixture(t)
	main := filepath.Join(f.root, "main")
	trees := filepath.Join(f.root, "trees")
	os.Mkdir(trees, 0700)
	path := filepath.Join(trees, "task")
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command(gittool.Path, append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
		if b, e := cmd.CombinedOutput(); e != nil {
			t.Fatalf("git: %v %s", e, b)
		}
	}
	run(f.root, "init", "-q", main)
	if err := os.WriteFile(filepath.Join(main, "tracked.txt"), []byte("base\n"), 0600); err != nil {
		t.Fatal(err)
	}
	run(main, "add", "tracked.txt")
	run(main, "commit", "-qm", "base")
	run(main, "worktree", "add", "-qb", "task", path)
	if err := os.WriteFile(filepath.Join(path, "tracked.txt"), []byte("local\n"), 0600); err != nil {
		t.Fatal(err)
	}
	os.Chtimes(path, f.now.Add(-48*time.Hour), f.now.Add(-48*time.Hour))
	claimsPath := filepath.Join(f.root, "claims.json")
	b, _ := json.Marshal(map[string]any{"protocol": "claims-v1", "authority_id": "claims", "generated_at": f.now.Format(time.RFC3339Nano), "ttl_seconds": 3600, "coverage_roots": []string{trees}, "claims": []any{}})
	os.WriteFile(claimsPath, b, 0600)
	policy := []byte("require origin evidence")
	os.WriteFile(filepath.Join(f.configDir, "policy.md"), policy, 0600)
	cl := config.Class{Eligibility: "auto", Handler: "worktree_reclaim", HandlerParameters: config.HandlerParameters{Discovery: config.Discovery{Mode: "linked_worktrees", WorktreeMaxDepth: 1}, SubActions: []config.SubAction{}}, Roots: []config.Root{{Path: trees, MaxDepth: 1, AllChildren: true, ExcludeNames: []string{}}}, NameGlobs: []string{"*"}, ProtectMarkers: []string{"DISK_SPACE_KEEP"}, DisposableMarkers: []string{}, Sentinels: map[string]config.Sentinel{}, RequireSentinels: []string{}, ExactPins: []string{}, Destroy: &config.Destroy{Scope: "worktree"}, VcsSynced: &config.VcsSynced{Remote: "origin"}, Age: config.AgePolicy{Source: "self", MinAgeHours: 24, ExcludeGlobs: []string{}}, Coverage: config.Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1}, ActiveClaim: &config.ActiveClaim{AuthorityID: "claims", Document: claimsPath}, Judgment: &config.Judgment{AuthorityID: "reclaim", Document: filepath.Join(f.root, "judgment.json"), PolicyRoot: f.configDir, Policy: "policy.md"}}
	file := filepath.Join(f.configDir, "storage", "ephemeral.yaml")
	raw, _ := os.ReadFile(file)
	var cfg map[string]any
	json.Unmarshal(raw, &cfg)
	cfg["classes"] = map[string]config.Class{"targets": cl}
	raw, _ = json.Marshal(cfg)
	os.WriteFile(file, raw, 0644)
	appInitGit(t, f.configDir)
	e, err := judgment.Snapshot(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	d := judgment.Document{Protocol: judgment.Protocol, AuthorityID: "reclaim", GeneratedAt: f.now.Format(time.RFC3339Nano), TTLSeconds: 3600, PolicyDigest: judgment.Digest(policy), Publisher: judgment.Publisher{Provider: "zai", Model: "glm-5.3-flash"}, Verdicts: []judgment.Verdict{{Path: path, Decision: "reclaim", RemoteEvidence: []string{"origin contains HEAD"}, StateDigest: e.StateDigest, Reason: "already remote"}}}
	if err := judgment.Write(cl.Judgment.Document, d); err != nil {
		t.Fatal(err)
	}
	a := f.mutatingApp()
	a.Storage = &autoReclaimStorage{}
	return f, a, path, cl, d
}
func TestJudgmentApplyRechecksStaleDocumentUnderLock(t *testing.T) {
	f, a, path, cl, d := appJudgmentFixture(t)
	provisionApplyLock(t)
	artifact := f.planWithApp(t, a)
	planPath := writePlanFile(t, artifact)
	a.ApplyBeforeAction = func(_ int, _ storageplan.Action) {
		d.GeneratedAt = f.now.Add(-2 * time.Hour).Format(time.RFC3339Nano)
		if err := judgment.Write(cl.Judgment.Document, d); err != nil {
			t.Fatal(err)
		}
	}
	a.ApplyRemoveDirectory = func(context.Context, string) error { t.Fatal("stale judgment reached removal"); return nil }
	env, exit := a.Run(Request{Command: "storage.apply", ConfigPath: f.configDir, PlanPath: planPath})
	if exit != contract.ExitPartial {
		t.Fatalf("exit=%d env=%+v", exit, env)
	}
	r := mutatingResultOf(t, env)
	if r.Summary.SkippedGate == 0 {
		t.Fatalf("no skipped gate: %+v", r)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("candidate lost")
	}
}
func TestJudgmentDoctorFindings(t *testing.T) {
	for _, kind := range []string{"missing", "stale", "publisher_missing", "model"} {
		t.Run(kind, func(t *testing.T) {
			f, a, path, cl, d := appJudgmentFixture(t)
			t.Setenv("PATH", t.TempDir())
			switch kind {
			case "missing":
				os.Remove(cl.Judgment.Document)
			case "stale":
				d.GeneratedAt = f.now.Add(-7 * time.Hour).Format(time.RFC3339Nano)
				judgment.Write(cl.Judgment.Document, d)
			case "model":
				d.Publisher.Model = "substitute"
				judgment.Write(cl.Judgment.Document, d)
			}
			result := map[string]any{"findings": []finding{}}
			env := contract.Envelope{}
			source := config.Source{Storage: &config.Storage{Classes: map[string]config.Class{"targets": cl}}}
			a.addJudgmentHealth(result, source, map[string]storageeval.Report{"targets": {Withheld: []storageeval.Candidate{{Path: path, Reason: "needs_judgment:pending"}}}}, &env)
			codes := map[string]bool{}
			for _, f := range result["findings"].([]finding) {
				codes[f.Code] = true
			}
			expected := map[string]string{"missing": "judgment_document_missing", "stale": "judgment_document_stale", "publisher_missing": "judgment_publisher_unavailable", "model": "judgment_publisher_model_mismatch"}[kind]
			if !codes[expected] || !codes["judgment_unit_not_loaded"] {
				t.Fatalf("findings %v", codes)
			}
			if (kind == "missing" || kind == "stale") && !codes["needs_judgment_without_fresh_verdicts"] {
				t.Fatal("silent waiting candidates")
			}
			if len(env.NextActions) < 2 {
				t.Fatal("missing enrollment remediation")
			}
		})
	}
}

func TestJudgmentDoctorFlagsExpiredCarriedVerdicts(t *testing.T) {
	f, a, path, cl, d := appJudgmentFixture(t)
	t.Setenv("PATH", t.TempDir())
	d.Verdicts[0].JudgedAt = f.now.Add(-2 * time.Hour).Format(time.RFC3339Nano)
	if err := judgment.Write(cl.Judgment.Document, d); err != nil {
		t.Fatal(err)
	}
	result := map[string]any{"findings": []finding{}}
	env := contract.Envelope{}
	source := config.Source{Storage: &config.Storage{Classes: map[string]config.Class{"targets": cl}}}
	a.addJudgmentHealth(result, source, map[string]storageeval.Report{"targets": {Withheld: []storageeval.Candidate{{Path: path, Reason: "needs_judgment:the verdict for this candidate has expired"}}}}, &env)
	codes := map[string]bool{}
	for _, item := range result["findings"].([]finding) {
		codes[item.Code] = true
	}
	if !codes["needs_judgment_without_fresh_verdicts"] {
		t.Fatalf("expired carried verdicts hid a waiting backlog: %v", codes)
	}
}

// A fresh admission must not make a dirty worktree's failed non-force removal
// fall through to unlinking its administrative directory.
func TestJudgmentDirtyApplyPreservesGitAdministration(t *testing.T) {
	f, a, path, _, _ := appJudgmentFixture(t)
	a.Storage = &judgmentTestStorage{}
	provisionApplyLock(t)
	artifact := f.planWithApp(t, a)
	planPath := writePlanFile(t, artifact)
	env, exit := a.Run(Request{Command: "storage.apply", ConfigPath: f.configDir, PlanPath: planPath})
	if exit != contract.ExitPartial {
		t.Fatalf("exit=%d env=%+v", exit, env)
	}
	r := mutatingResultOf(t, env)
	if r.Summary.Failed != 1 {
		t.Fatalf("expected Git refusal: %+v", r)
	}
	if registered, err := vcs.IsRegisteredLinked(path); err != nil || !registered {
		t.Fatalf("failed Git removal damaged registration: %v %v", registered, err)
	}
	if _, err := os.Stat(filepath.Join(path, "tracked.txt")); err != nil {
		t.Fatal("dirty content lost")
	}
}

type judgmentTestStorage struct{ autoReclaimStorage }

func (s *judgmentTestStorage) ProbeJudgedWorktreeApplySafety(path string) model.ApplySafety {
	a := darwinapfs.New()
	a.ApplyRunner = autoReclaimRunner{}
	return a.ProbeJudgedWorktreeApplySafety(path)
}

func TestJudgeCapsRotatesAndDoesNotHoldApplyLock(t *testing.T) {
	f, a, path, cl, _ := appJudgmentFixture(t)
	second := filepath.Join(filepath.Dir(path), "task2")
	cmd := exec.Command(gittool.Path, "-C", path, "worktree", "add", "-qb", "task2", second)
	if b, e := cmd.CombinedOutput(); e != nil {
		t.Fatalf("%v %s", e, b)
	}
	os.Chtimes(second, f.now.Add(-48*time.Hour), f.now.Add(-48*time.Hour))
	file := filepath.Join(f.configDir, "storage", "ephemeral.yaml")
	raw, _ := os.ReadFile(file)
	var cfg map[string]any
	json.Unmarshal(raw, &cfg)
	cfg["classes"].(map[string]any)["targets"].(map[string]any)["judgment"].(map[string]any)["max_items"] = 1
	raw, _ = json.Marshal(cfg)
	os.WriteFile(file, raw, 0644)
	appInitGit(t, f.configDir)
	stubDir := t.TempDir()
	stub := `#!/usr/bin/python3
import json,sys
prompt=""
for a in sys.argv[1:]:
    if a.startswith("@"):
        prompt=open(a[1:]).read()
pack=json.loads(prompt.split("\nEvidence JSON:\n",1)[1])
verdicts=[dict(path=e["path"], decision="retain", remote_evidence=[], reason="No origin evidence", state_digest=e["state_digest"]) for e in pack["candidates"]]
msg=dict(role="assistant",provider="zai",model="glm-5.3-flash",stopReason="stop",content=[dict(type="text",text=json.dumps(dict(verdicts=verdicts)))])
print(json.dumps(dict(type="message_start", message=msg)))
print(json.dumps(dict(type="message_end", message=msg)))
`
	os.WriteFile(filepath.Join(stubDir, "omp"), []byte(stub), 0700)
	t.Setenv("PATH", stubDir)
	// Start without the fixture's reclaim verdict: a fresh reclaim is carried
	// rather than re-judged, which is covered by its own test below.
	if err := os.Remove(cl.Judgment.Document); err != nil {
		t.Fatal(err)
	}
	provisionApplyLock(t)
	held, err := lock.AcquireExclusive("storage")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	seen := map[string]bool{}
	for i := 0; i < 2; i++ {
		env, exit := a.Run(Request{Command: "storage.judge", ConfigPath: f.configDir})
		if exit != contract.ExitOK {
			t.Fatalf("exit=%d env=%+v", exit, env)
		}
		r := env.Result.(judgeResult)
		if !r.Limited || !env.Limits.Limited || r.Classes[0].Published != 1 {
			t.Fatalf("silent cap: %+v %+v", env.Limits, r)
		}
		p := storageeval.JudgmentProbe(cl, f.now)
		if !p.Answering {
			t.Fatal(p)
		}
		seen[p.Document.Verdicts[0].Path] = true
	}
	if len(seen) != 2 {
		t.Fatalf("publisher starved remaining candidates: %v", seen)
	}
}

func TestJudgeCarriesFreshReclaimAndDefersTreesTooYoungToUseAVerdict(t *testing.T) {
	f, a, path, cl, _ := appJudgmentFixture(t)
	add := func(name string, age time.Duration) string {
		t.Helper()
		tree := filepath.Join(filepath.Dir(path), name)
		cmd := exec.Command(gittool.Path, "-C", path, "worktree", "add", "-qb", name, tree)
		if b, e := cmd.CombinedOutput(); e != nil {
			t.Fatalf("%v %s", e, b)
		}
		os.Chtimes(tree, f.now.Add(-age), f.now.Add(-age))
		return tree
	}
	// min_age is 24h and the fixture's verdict lifetime is the 6h default, so
	// a tree touched 2h ago cannot pass the age gate before any verdict issued
	// now expires, while one touched 20h ago can.
	young := add("young", 2*time.Hour)
	nearly := add("nearly", 20*time.Hour)
	seeded := storageeval.JudgmentProbe(cl, f.now).Document
	seeded.TTLSeconds = judgment.DefaultTTL
	if err := judgment.Write(cl.Judgment.Document, seeded); err != nil {
		t.Fatal(err)
	}
	stubDir := t.TempDir()
	stub := `#!/usr/bin/python3
import json,sys
prompt=""
for a in sys.argv[1:]:
    if a.startswith("@"):
        prompt=open(a[1:]).read()
pack=json.loads(prompt.split("\nEvidence JSON:\n",1)[1])
open(sys.argv[0]+".judged","a").write("".join(e["path"]+"\n" for e in pack["candidates"]))
verdicts=[dict(path=e["path"], decision="retain", remote_evidence=[], reason="No origin evidence", state_digest=e["state_digest"]) for e in pack["candidates"]]
msg=dict(role="assistant",provider="zai",model="glm-5.3-flash",stopReason="stop",content=[dict(type="text",text=json.dumps(dict(verdicts=verdicts)))])
print(json.dumps(dict(type="message_start", message=msg)))
print(json.dumps(dict(type="message_end", message=msg)))
`
	os.WriteFile(filepath.Join(stubDir, "omp"), []byte(stub), 0700)
	t.Setenv("PATH", stubDir)
	env, exit := a.Run(Request{Command: "storage.judge", ConfigPath: f.configDir})
	if exit != contract.ExitOK {
		t.Fatalf("exit=%d env=%+v", exit, env)
	}
	r := env.Result.(judgeResult)
	if r.Classes[0].Carried != 1 || r.Classes[0].DeferredYoung != 1 || r.Classes[0].Published != 1 {
		t.Fatalf("result = %+v", r.Classes[0])
	}
	judged, _ := os.ReadFile(filepath.Join(stubDir, "omp.judged"))
	if string(judged) != nearly+"\n" {
		t.Fatalf("publisher judged %q, want only %s (not the carried %s or the young %s)", judged, nearly, path, young)
	}
	p := storageeval.JudgmentProbe(cl, f.now)
	if !p.Answering || p.Evaluate(path).Decision != "reclaim" || p.Evaluate(nearly).Decision != "retain" {
		t.Fatalf("carried reclaim lost or batch missing: %+v", p.Document.Verdicts)
	}
	// The carried verdict keeps its original time, so it expires on schedule
	// even though the document that carries it is fresh.
	later := storageeval.JudgmentProbe(cl, f.now.Add(5*time.Hour))
	if later.Evaluate(path).Decision != "reclaim" {
		t.Fatalf("carried verdict expired early: %+v", later.Evaluate(path))
	}
	if expired := storageeval.JudgmentProbe(cl, f.now.Add(6*time.Hour+time.Minute)); expired.Answering {
		t.Fatalf("document outlived its TTL: %+v", expired)
	}
	for _, v := range p.Document.Verdicts {
		if v.Path == path && v.JudgedAt != f.now.Format(time.RFC3339Nano) {
			t.Fatalf("carried verdict was renewed: judged_at=%s", v.JudgedAt)
		}
	}
}
