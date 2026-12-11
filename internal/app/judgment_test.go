package app

import (
	"context"
	"encoding/json"
	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/judgment"
	"github.com/Git-on-my-level/hostctl/internal/lock"
	storageeval "github.com/Git-on-my-level/hostctl/internal/storage/eval"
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

// A fresh admission must not make a dirty worktree's failed non-force removal
// fall through to unlinking its administrative directory.
func TestJudgmentDirtyApplyPreservesGitAdministration(t *testing.T) {
	f, a, path, _, _ := appJudgmentFixture(t)
	judgeFixtureOrigin(t, f.root)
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
	ledger, err := judgment.ReadRefusals()
	if err != nil || ledger.Refusals[path].StateDigest == "" {
		t.Fatalf("content refusal was not sticky: %+v %v; actions=%+v", ledger, err, r.Actions)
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
	a := quietDarwinAdapter()
	a.ApplyRunner = autoReclaimRunner{}
	return a.ProbeJudgedWorktreeApplySafety(path)
}

func TestJudgeCapsRotatesAndDoesNotHoldApplyLock(t *testing.T) {
	f, a, path, cl, _ := appJudgmentFixture(t)
	judgeFixtureOrigin(t, f.root)
	second := filepath.Join(filepath.Dir(path), "task2")
	cmd := exec.Command(gittool.Path, "-C", path, "worktree", "add", "-qb", "task2", second)
	if b, e := cmd.CombinedOutput(); e != nil {
		t.Fatalf("%v %s", e, b)
	}
	// Origin contains both HEADs and both trees carry local edits, so neither
	// is host-decidable and both compete for the single model slot.
	dirtyTracked(t, second)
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
		if r.Limited != (i == 0) || env.Limits.Limited != (i == 0) || r.Classes[0].Published != 1 {
			t.Fatalf("silent cap: %+v %+v", env.Limits, r)
		}
		p := storageeval.JudgmentProbe(cl, f.now)
		if !p.Answering {
			t.Fatal(p)
		}
		// Earlier retained diagnostics are now carried rather than erased.
		// Inspect every decision to verify that the rotating publisher still
		// reaches the second candidate while preserving the first.
		for _, v := range p.Document.Verdicts {
			seen[v.Path] = true
		}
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
	judgeFixtureOrigin(t, f.root)
	young := add("young", 2*time.Hour)
	nearly := add("nearly", 20*time.Hour)
	for _, tree := range []string{young, nearly} {
		dirtyTracked(t, tree)
	}
	os.Chtimes(young, f.now.Add(-2*time.Hour), f.now.Add(-2*time.Hour))
	os.Chtimes(nearly, f.now.Add(-20*time.Hour), f.now.Add(-20*time.Hour))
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

// judgeFixtureOrigin gives the fixture's primary checkout an origin whose
// advertised default branch contains its base commit. Do not inherit the
// platform's init.defaultBranch: the pushed branch and remote HEAD must agree.
func judgeFixtureOrigin(t *testing.T, root string) {
	t.Helper()
	main := filepath.Join(root, "main")
	origin := filepath.Join(root, "origin.git")
	for _, args := range [][]string{{"init", "-q", "--bare", origin}, {"-C", main, "remote", "add", "origin", origin}, {"-C", main, "push", "-q", "origin", "HEAD:refs/heads/main"}, {"-C", origin, "symbolic-ref", "HEAD", "refs/heads/main"}} {
		cmd := exec.Command(gittool.Path, args...)
		if b, e := cmd.CombinedOutput(); e != nil {
			t.Fatalf("git %v: %v %s", args, e, b)
		}
	}
}

func dirtyTracked(t *testing.T, tree string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(tree, "tracked.txt"), []byte("local edit\n"), 0600); err != nil {
		t.Fatal(err)
	}
}

// Host evidence decides without the model: a clean tree whose HEAD origin
// contains is reclaimed, a tree with no origin citation is retained, and a
// missing publisher neither blocks those verdicts nor hides its own failure.
func TestJudgeDecidesFromHostEvidenceWithoutThePublisher(t *testing.T) {
	f, a, path, cl, _ := appJudgmentFixture(t)
	judgeFixtureOrigin(t, f.root)
	add := func(name string) string {
		t.Helper()
		tree := filepath.Join(filepath.Dir(path), name)
		cmd := exec.Command(gittool.Path, "-C", path, "worktree", "add", "-qb", name, tree)
		if b, e := cmd.CombinedOutput(); e != nil {
			t.Fatalf("%v %s", e, b)
		}
		return tree
	}
	clean := add("clean")
	unpushed := add("unpushed")
	if err := os.WriteFile(filepath.Join(unpushed, "unique.txt"), []byte("unique unpublished work\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(gittool.Path, "-C", unpushed, "add", "unique.txt").CombinedOutput(); err != nil {
		t.Fatalf("git add: %v %s", err, out)
	}
	cmd := exec.Command(gittool.Path, "-C", unpushed, "commit", "-q", "-m", "local only")
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
	if b, e := cmd.CombinedOutput(); e != nil {
		t.Fatalf("%v %s", e, b)
	}
	for _, tree := range []string{clean, unpushed} {
		os.Chtimes(tree, f.now.Add(-48*time.Hour), f.now.Add(-48*time.Hour))
	}
	if err := os.Remove(cl.Judgment.Document); err != nil {
		t.Fatal(err)
	}
	// No publisher on PATH, and the fixture's own tree (dirty, contained in
	// origin) is the one candidate that needs the model.
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	env, exit := a.Run(Request{Command: "storage.judge", ConfigPath: f.configDir})
	if exit != contract.ExitRefusal || len(env.Errors) == 0 || env.Errors[0].Code != "judgment_publisher_unavailable" {
		t.Fatalf("a missing publisher must still be reported: exit=%d errors=%+v", exit, env.Errors)
	}
	if d := env.Errors[0].Details; d["host_decided"] != 2 || d["model_judged"] != 1 || d["document_written"] != true {
		t.Fatalf("failure details must say what was still published: %+v", d)
	}
	if d := env.Errors[0].Details; d["published"] != 2 || d["carried"] != 0 {
		t.Fatalf("failed model rows counted as published: %+v", d)
	}
	p := storageeval.JudgmentProbe(cl, f.now)
	if !p.Answering || p.Document.Publisher != judgment.HostPublisher || p.Document.ModelFailure != "judgment_publisher_unavailable" {
		t.Fatalf("host verdicts were not published or the failure was hidden: %+v", p)
	}
	if got := p.Evaluate(clean); got.Decision != "reclaim" {
		t.Fatalf("clean tree contained in origin = %+v", got)
	}
	if got := p.Evaluate(unpushed); got.Decision != "retain" {
		t.Fatalf("tree with an unpushed commit = %+v", got)
	}
	if got := p.Evaluate(path); got.Decision == "reclaim" {
		t.Fatalf("a tree needing the model was reclaimed without it: %+v", got)
	}
}

func TestJudgeReportsDocumentWriteFailureWithoutClaimingPublication(t *testing.T) {
	for _, stage := range []string{"checkpoint", "final"} {
		t.Run(stage, func(t *testing.T) {
			f, a, path, cl, _ := appJudgmentFixture(t)
			if stage == "checkpoint" {
				judgeFixtureOrigin(t, f.root)
				clean := filepath.Join(filepath.Dir(path), "clean")
				cmd := exec.Command(gittool.Path, "-C", path, "worktree", "add", "-qb", "clean", clean)
				if b, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git: %v %s", err, b)
				}
				os.Chtimes(clean, f.now.Add(-48*time.Hour), f.now.Add(-48*time.Hour))
			}
			// An unsafe existing mode deterministically fails before atomic rename
			// on every platform, including root. Its bytes must stay intact.
			before, err := os.ReadFile(cl.Judgment.Document)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(cl.Judgment.Document, 0644); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", t.TempDir())
			t.Setenv("HOME", t.TempDir())
			env, exit := a.Run(Request{Command: "storage.judge", ConfigPath: f.configDir})
			if exit != contract.ExitRefusal || len(env.Errors) != 1 || env.Errors[0].Code != "judgment_document_invalid" {
				t.Fatalf("write failure: exit=%d errors=%+v", exit, env.Errors)
			}
			d := env.Errors[0].Details
			if d["document_written"] != false || d["document_durability_confirmed"] != false || d["publication_stage"] != stage || d["model_judged"] != 0 || env.Errors[0].Message != "judgment document publication failed" {
				t.Fatalf("write failure claimed publication or model invocation: %+v", env.Errors[0])
			}
			if d["published"] != 0 || d["carried"] != 0 {
				t.Fatalf("failed first write overclaimed results: %+v", d)
			}
			after, err := os.ReadFile(cl.Judgment.Document)
			if err != nil || string(before) != string(after) {
				t.Fatalf("failed publication changed prior document: %v", err)
			}
		})
	}
}

func TestJudgeCountsOnlyActuallyPublishedAndCarriedRows(t *testing.T) {
	for _, kind := range []string{"host_carry_after_model_failure", "model_carry_after_model_substitution"} {
		t.Run(kind, func(t *testing.T) {
			f, a, path, cl, d := appJudgmentFixture(t)
			judgeFixtureOrigin(t, f.root)
			// A separate uncovered dirty tree still needs the publisher; the
			// unchanged retain must now be carried without consuming its slot.
			second := filepath.Join(filepath.Dir(path), "uncovered")
			cmd := exec.Command(gittool.Path, "-C", path, "worktree", "add", "-qb", "uncovered", second)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v %s", err, out)
			}
			dirtyTracked(t, second)
			os.Chtimes(second, f.now.Add(-48*time.Hour), f.now.Add(-48*time.Hour))
			d.TTLSeconds = judgment.DefaultTTL
			d.Verdicts[0].Decision = "retain"
			d.Verdicts[0].JudgedAt = f.now.Add(-time.Hour).Format(time.RFC3339Nano)
			d.Verdicts[0].Source = judgment.SourceHost
			d.Publisher = judgment.HostPublisher
			wantCarried, wantCode := 1, "judgment_publisher_unavailable"
			t.Setenv("PATH", t.TempDir())
			t.Setenv("HOME", t.TempDir())
			if kind == "model_carry_after_model_substitution" {
				d.Verdicts[0].Source = judgment.SourceModel
				d.Publisher = judgment.Publisher{Provider: "zai", Model: "glm-5.3-flash"}
				wantCarried, wantCode = 0, "judgment_publisher_model_mismatch"
				bin := t.TempDir()
				stream, _ := json.Marshal(map[string]any{"type": "message_end", "message": map[string]any{"role": "assistant", "provider": "zai", "model": "substitute", "stopReason": "stop", "content": []any{map[string]any{"type": "text", "text": `{"verdicts":[]}`}}}})
				output := filepath.Join(bin, "stream.json")
				if err := os.WriteFile(output, stream, 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(bin, "omp"), []byte("#!/bin/sh\n/bin/cat \"$JUDGE_STREAM\"\n"), 0700); err != nil {
					t.Fatal(err)
				}
				t.Setenv("PATH", bin)
				t.Setenv("JUDGE_STREAM", output)
			}
			if err := judgment.Write(cl.Judgment.Document, d); err != nil {
				t.Fatal(err)
			}
			env, exit := a.Run(Request{Command: "storage.judge", ConfigPath: f.configDir})
			if exit != contract.ExitRefusal || len(env.Errors) != 1 || env.Errors[0].Code != wantCode {
				t.Fatalf("model failure: exit=%d errors=%+v", exit, env.Errors)
			}
			if details := env.Errors[0].Details; details["published"] != 0 || details["carried"] != wantCarried || details["model_judged"] != 1 {
				t.Fatalf("attempted row or dropped model carry counted as published: %+v", details)
			}
			p := storageeval.JudgmentProbe(cl, f.now)
			if !p.Answering || len(p.Document.Verdicts) != wantCarried || p.Evaluate(path).Decision == "reclaim" {
				t.Fatalf("published counts differ from document: %+v", p)
			}
		})
	}
}

func TestCarriedVerdictsPreserveRetentionWithoutRenewingItsLifetime(t *testing.T) {
	now := time.Now().UTC()
	path := filepath.Join(t.TempDir(), "judgment.json")
	earlier := now.Add(-time.Hour).Format(time.RFC3339Nano)
	d := judgment.Document{Protocol: judgment.Protocol, AuthorityID: "test", GeneratedAt: now.Format(time.RFC3339Nano), TTLSeconds: judgment.DefaultTTL, PolicyDigest: judgment.Digest([]byte("policy")), Publisher: judgment.HostPublisher, Verdicts: []judgment.Verdict{}}
	for _, decision := range []string{"retain", "uncertain", "reclaim"} {
		evidence := []string{}
		if decision == "reclaim" {
			evidence = []string{"remote proof"}
		}
		d.Verdicts = append(d.Verdicts, judgment.Verdict{Path: "/work/" + decision, Decision: decision, Reason: "test", RemoteEvidence: evidence, StateDigest: judgment.Digest([]byte(decision)), Source: judgment.SourceHost, JudgedAt: earlier})
	}
	if err := judgment.Write(path, d); err != nil {
		t.Fatal(err)
	}
	p := judgment.Read(path, "test", d.PolicyDigest, now, 0)
	carry := carriedVerdicts(p)
	if len(carry) != 3 {
		t.Fatalf("carry=%+v", carry)
	}
	for _, v := range carry {
		if v.JudgedAt != earlier {
			t.Fatal("carrying renewed a verdict")
		}
	}
	if got := carriedVerdicts(judgment.Read(path, "test", d.PolicyDigest, now.Add(6*time.Hour), 0)); len(got) != 0 {
		t.Fatal("expired decisions were carried")
	}
}

func TestJudgeRateLimitBackoffKeepsPublishingHostVerdicts(t *testing.T) {
	f, a, path, cl, _ := appJudgmentFixture(t)
	judgeFixtureOrigin(t, f.root)
	if err := os.Remove(cl.Judgment.Document); err != nil {
		t.Fatal(err)
	}
	clean := filepath.Join(filepath.Dir(path), "clean")
	if out, err := exec.Command(gittool.Path, "-C", path, "worktree", "add", "-qb", "clean", clean).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if err := os.Chtimes(clean, f.now.Add(-48*time.Hour), f.now.Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	stubDir := t.TempDir()
	calls := filepath.Join(stubDir, "calls")
	capture := filepath.Join(stubDir, "stream")
	t.Setenv("JUDGE_CALLS", calls)
	t.Setenv("JUDGE_STREAM", capture)
	if err := os.WriteFile(filepath.Join(stubDir, "omp"), []byte("#!/bin/sh\n/usr/bin/printf 'call\\n' >> \"$JUDGE_CALLS\"\n/bin/cat \"$JUDGE_STREAM\"\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", stubDir)
	reset := f.now.Add(40 * time.Minute).Format(time.RFC3339)
	msg, _ := json.Marshal(map[string]any{"error": map[string]any{"type": "rate_limit_error", "code": "1308", "message": "Usage limit reached. Your limit will reset at " + reset}})
	event, _ := json.Marshal(map[string]any{"type": "message_end", "message": map[string]any{"role": "assistant", "provider": "zai", "model": "glm-5.3-flash", "stopReason": "error", "content": []any{}, "errorMessage": string(msg)}})
	if err := os.WriteFile(capture, event, 0600); err != nil {
		t.Fatal(err)
	}
	request := Request{Command: "storage.judge", ConfigPath: f.configDir}
	for tick := 0; tick < 3; tick++ {
		env, exit := a.Run(request)
		if exit != contract.ExitRefusal || len(env.Errors) == 0 || env.Errors[0].Code != "judgment_publisher_rate_limited" {
			t.Fatalf("tick=%d exit=%d env=%+v", tick, exit, env)
		}
		result, ok := env.Result.(judgeResult)
		if !ok || len(result.Classes) != 1 {
			t.Fatalf("%+v", env.Result)
		}
		c := result.Classes[0]
		expectedReset := reset
		if tick == 2 {
			expectedReset = f.now.Add(time.Hour).Format(time.RFC3339)
		}
		if c.ResetAt != expectedReset || (tick == 1 && (c.ModelJudged != 0 || c.SkippedRateLimited != 1)) || (tick != 1 && c.SkippedRateLimited != 0) {
			t.Fatalf("tick=%d %+v", tick, c)
		}
		got, err := os.ReadFile(calls)
		if err != nil {
			t.Fatal(err)
		}
		want := 1
		if tick == 2 {
			want = 2
		}
		if strings.Count(string(got), "call\n") != want {
			t.Fatalf("tick=%d calls=%q", tick, got)
		}
		p := storageeval.JudgmentProbe(cl, f.now)
		if !p.Answering || p.Evaluate(clean).Decision != "reclaim" || p.Evaluate(path).Decision == "reclaim" || p.Document.ModelFailure != "judgment_publisher_rate_limited" {
			t.Fatalf("tick=%d probe=%+v", tick, p)
		}
		if tick == 0 && p.Document.ResetAt != reset {
			t.Fatalf("reset absent from failure receipt: %+v", p.Document)
		}
		if tick == 1 && p.Document.SkippedRateLimited != 1 {
			t.Fatalf("skip absent from receipt: %+v", p.Document)
		}
		if tick == 0 {
			f.now = f.now.Add(20 * time.Minute)
		}
		if tick == 1 {
			f.now = f.now.Add(21 * time.Minute)
		}
	}
}

func TestJudgeBackoffStateProblemsStillPublishHost(t *testing.T) {
	for _, kind := range []string{"corrupt", "insecure"} {
		t.Run(kind, func(t *testing.T) {
			f, a, path, cl, _ := appJudgmentFixture(t)
			judgeFixtureOrigin(t, f.root)
			if err := os.Remove(cl.Judgment.Document); err != nil {
				t.Fatal(err)
			}
			clean := filepath.Join(filepath.Dir(path), "clean")
			if out, err := exec.Command(gittool.Path, "-C", path, "worktree", "add", "-qb", "clean", clean).CombinedOutput(); err != nil {
				t.Fatalf("%v %s", err, out)
			}
			if err := os.Chtimes(clean, f.now.Add(-48*time.Hour), f.now.Add(-48*time.Hour)); err != nil {
				t.Fatal(err)
			}
			if _, err := judgment.PublisherBackoff(f.now, nil); err != nil {
				t.Fatal(err)
			}
			dir, err := lock.RuntimeDir()
			if err != nil {
				t.Fatal(err)
			}
			statePath := filepath.Join(dir, "judgment-publisher.json")
			if kind == "corrupt" {
				err = os.WriteFile(statePath, []byte(`{"reset_at":`), 0600)
			} else {
				err = os.Mkdir(statePath, 0700)
			}
			if err != nil {
				t.Fatal(err)
			}
			stubDir := t.TempDir()
			calls := filepath.Join(stubDir, "calls")
			t.Setenv("JUDGE_CALLS", calls)
			if err := os.WriteFile(filepath.Join(stubDir, "omp"), []byte("#!/bin/sh\n/usr/bin/printf 'called' > \"$JUDGE_CALLS\"\nexit 1\n"), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", stubDir)
			for tick := 0; tick < 2; tick++ {
				env, exit := a.Run(Request{Command: "storage.judge", ConfigPath: f.configDir})
				want := contract.ExitRefusal
				if kind == "insecure" {
					want = contract.ExitOperational
				}
				if exit != want {
					t.Fatalf("kind=%s tick=%d exit=%d env=%+v", kind, tick, exit, env)
				}
				result, ok := env.Result.(judgeResult)
				if !ok || len(result.Classes) != 1 || result.Classes[0].SkippedRateLimited != 1 || result.Classes[0].ModelJudged != 0 {
					t.Fatalf("missing skipped result: %+v", env.Result)
				}
				probe := storageeval.JudgmentProbe(cl, f.now)
				if !probe.Answering || probe.Evaluate(clean).Decision != "reclaim" || probe.Evaluate(path).Decision == "reclaim" {
					t.Fatalf("host publication blocked: %+v", probe)
				}
				if _, err := os.Stat(calls); !os.IsNotExist(err) {
					t.Fatal("model ran despite state failure")
				}
				warned := false
				for _, w := range env.Warnings {
					warned = warned || w.Code == "judgment_publisher_state_recovered"
				}
				if warned != (kind == "corrupt" && tick == 0) {
					t.Fatalf("incorrect recovery warning: %+v", env.Warnings)
				}
				f.now = f.now.Add(20 * time.Minute)
			}
		})
	}
}

// A model publisher outage ends the judge early, but the retained-recovery
// review answers to a different authority and must still run.
func TestJudgeRunsRecoveryReviewWhenThePublisherFails(t *testing.T) {
	f, a, _, cl, _ := appJudgmentFixture(t)
	judgeFixtureOrigin(t, f.root)
	salvage := filepath.Join(f.root, "salvage")
	if err := os.Mkdir(salvage, 0700); err != nil {
		t.Fatal(err)
	}
	reviewDoc := filepath.Join(f.root, "recovery-review.json")
	cl.Destroy = &config.Destroy{Scope: "worktree", Salvage: "patch", SalvageRoot: salvage, RecoveryReview: &config.RecoveryReview{
		AuthorityID: "anx", Workspace: "fixture", SubjectRef: "card:fixture", Document: reviewDoc, RegenerableNames: []string{"node_modules"},
	}}
	file := filepath.Join(f.configDir, "storage", "ephemeral.yaml")
	raw, _ := os.ReadFile(file)
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	cfg["classes"] = map[string]config.Class{"targets": cl}
	raw, _ = json.Marshal(cfg)
	if err := os.WriteFile(file, raw, 0644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "."}, {"-c", "user.name=hostctl-test", "-c", "user.email=hostctl@example.invalid", "commit", "-qm", "recovery review"}} {
		if out, err := exec.Command("git", append([]string{"-C", f.configDir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	if err := os.Remove(cl.Judgment.Document); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	env, exit := a.Run(Request{Command: "storage.judge", ConfigPath: f.configDir})
	if exit != contract.ExitRefusal || len(env.Errors) == 0 || env.Errors[0].Code != "judgment_publisher_unavailable" {
		t.Fatalf("fixture must fail the publisher: exit=%d errors=%+v", exit, env.Errors)
	}
	if _, err := os.Stat(reviewDoc); err != nil {
		t.Fatalf("recovery review did not run after the publisher failed: %v; warnings=%+v", err, env.Warnings)
	}
}

func TestPublishBudgetUsesTheRestOfTheRunWithAFloor(t *testing.T) {
	if got := publishBudget(context.Background()); got != 2*time.Minute {
		t.Fatalf("no deadline: %v", got)
	}
	long, stop := context.WithTimeout(context.Background(), 8*time.Minute)
	defer stop()
	if got := publishBudget(long); got <= 7*time.Minute || got > 8*time.Minute {
		t.Fatalf("eight minutes left: %v", got)
	}
	short, stopShort := context.WithTimeout(context.Background(), 30*time.Second)
	defer stopShort()
	if got := publishBudget(short); got != 2*time.Minute {
		t.Fatalf("floor: %v", got)
	}
}

func TestJudgeSuppressesLiveRemovalRefusals(t *testing.T) {
	now := time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "judgments.json")
	digest := judgment.Digest([]byte("same"))
	v := judgment.Verdict{Path: "/tree", Decision: "retain", Reason: "test", RemoteEvidence: []string{}, StateDigest: digest, Source: judgment.SourceHost}
	d := judgment.Document{Protocol: judgment.Protocol, AuthorityID: "test", GeneratedAt: now.Format(time.RFC3339Nano), TTLSeconds: judgment.DefaultTTL, PolicyDigest: judgment.Digest([]byte("policy")), Publisher: judgment.HostPublisher, Verdicts: []judgment.Verdict{v}}
	if err := judgment.Write(path, d); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, digest, at string
		unreadable       bool
		want             int
	}{
		{name: "live", digest: digest, at: now.Format(time.RFC3339Nano)},
		{name: "expired", digest: digest, at: now.Add(-7 * time.Hour).Format(time.RFC3339Nano), want: 1},
		{name: "changed", digest: judgment.Digest([]byte("other")), at: now.Format(time.RFC3339Nano), want: 1},
		{name: "invalid timestamp", digest: digest, at: "invalid"},
		{name: "unreadable", unreadable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := judgment.Read(path, "test", d.PolicyDigest, now, 0)
			p.Refusals = map[string]judgment.Refusal{v.Path: {StateDigest: tc.digest, At: tc.at}}
			if tc.unreadable {
				p.RefusalsUnreadable = "unavailable"
			}
			host, model := withoutRemovalRefusals(p, []judgment.Verdict{v}, []judgment.Evidence{{Path: v.Path, StateDigest: digest}})
			carry := carriedVerdicts(p)
			if len(host) != tc.want || len(model) != tc.want || len(carry) != tc.want {
				t.Fatalf("host=%v model=%v carry=%v want=%d", host, model, carry, tc.want)
			}
		})
	}
}

// prescribeHostPublisher rewrites the fixture's class to prescribe no model.
func prescribeHostPublisher(t *testing.T, f *applyFixture, cl config.Class) config.Class {
	t.Helper()
	cl.Judgment.Publisher = &config.JudgmentPublisher{Adapter: judgment.AdapterHost}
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
	raw, _ = json.Marshal(cfg)
	if err := os.WriteFile(file, raw, 0644); err != nil {
		t.Fatal(err)
	}
	appInitGit(t, f.configDir)
	return cl
}

// With publisher.adapter host and no publisher tool installed, a judge run
// succeeds: host-decidable candidates are decided, and the one candidate that
// would have needed a model is published as an explicit host retain rather
// than left missing or reported as a publisher outage.
func TestJudgeWithHostAdapterNeedsNoPublisher(t *testing.T) {
	f, a, path, cl, _ := appJudgmentFixture(t)
	judgeFixtureOrigin(t, f.root)
	// max_items bounds model calls only: with no model, both undecided
	// trees must be published in one run even with a limit of one.
	cl.Judgment.MaxItems = 1
	cl = prescribeHostPublisher(t, f, cl)
	add := func(name string) string {
		t.Helper()
		tree := filepath.Join(filepath.Dir(path), name)
		if b, e := exec.Command(gittool.Path, "-C", path, "worktree", "add", "-qb", name, tree).CombinedOutput(); e != nil {
			t.Fatalf("%v %s", e, b)
		}
		os.Chtimes(tree, f.now.Add(-48*time.Hour), f.now.Add(-48*time.Hour))
		return tree
	}
	clean := add("clean")
	dirty := add("dirty")
	if err := os.WriteFile(filepath.Join(dirty, "tracked.txt"), []byte("other local\n"), 0600); err != nil {
		t.Fatal(err)
	}
	os.Chtimes(dirty, f.now.Add(-48*time.Hour), f.now.Add(-48*time.Hour))
	if err := os.Remove(cl.Judgment.Document); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	// Unreadable shared publisher state is not this contract's business.
	runtime, err := lock.RuntimeDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(runtime, 0o700); err != nil {
		t.Fatal(err)
	}
	backoff := filepath.Join(runtime, "judgment-publisher.json")
	if err := os.WriteFile(backoff, []byte(`{"reset_at":`), 0o600); err != nil {
		t.Fatal(err)
	}
	env, exit := a.Run(Request{Command: "storage.judge", ConfigPath: f.configDir})
	if exit != contract.ExitOK || len(env.Errors) != 0 {
		t.Fatalf("host-only judge must not need a publisher: exit=%d errors=%+v", exit, env.Errors)
	}
	for _, w := range env.Warnings {
		if w.Code == "judgment_publisher_state_recovered" {
			t.Fatalf("host-only judge touched publisher state: %+v", w)
		}
	}
	if data, _ := os.ReadFile(backoff); string(data) != `{"reset_at":` {
		t.Fatalf("host-only judge rewrote publisher state: %q", data)
	}
	p := storageeval.JudgmentProbe(cl, f.now)
	if !p.Answering || p.Document.Publisher != judgment.HostPublisher || p.Document.ModelFailure != "" {
		t.Fatalf("host-only document = %+v", p)
	}
	if got := p.Evaluate(clean); got.Decision != "reclaim" {
		t.Fatalf("clean tree contained in origin = %+v", got)
	}
	for _, tree := range []string{path, dirty} {
		got := p.Evaluate(tree)
		if got.Decision != "retain" || !strings.Contains(got.Reason, "adapter host") {
			t.Fatalf("undecided tree %s must be an explicit host retain: %+v", tree, got)
		}
	}

	result := map[string]any{"findings": []finding{}}
	doctor := contract.Envelope{}
	source := config.Source{Storage: &config.Storage{Classes: map[string]config.Class{"targets": cl}}}
	a.addJudgmentHealth(result, source, map[string]storageeval.Report{"targets": {}}, &doctor)
	for _, item := range result["findings"].([]finding) {
		if item.Code == "judgment_publisher_unavailable" {
			t.Fatalf("host adapter reported a publisher outage: %+v", item)
		}
	}
}

// A missing named adapter is reported as unavailable with the adapter named
// and a reason that offers the shipped alternatives, not as a config error.
func TestJudgmentDoctorNamesMissingAdapter(t *testing.T) {
	for _, adapter := range []string{"", judgment.AdapterOMP, judgment.AdapterAgentctl} {
		t.Run("adapter_"+adapter, func(t *testing.T) {
			_, a, _, cl, _ := appJudgmentFixture(t)
			t.Setenv("PATH", t.TempDir())
			t.Setenv("HOME", t.TempDir())
			if adapter != "" {
				cl.Judgment.Publisher = &config.JudgmentPublisher{Adapter: adapter}
				if adapter == judgment.AdapterAgentctl {
					cl.Judgment.Publisher.Selector = &config.PublisherSelector{Family: "any"}
				}
			}
			result := map[string]any{"findings": []finding{}}
			env := contract.Envelope{}
			source := config.Source{Storage: &config.Storage{Classes: map[string]config.Class{"targets": cl}}}
			a.addJudgmentHealth(result, source, map[string]storageeval.Report{"targets": {}}, &env)
			want := adapter
			if want == "" {
				want = judgment.AdapterOMP
			}
			for _, item := range result["findings"].([]finding) {
				if item.Code != "judgment_publisher_unavailable" {
					continue
				}
				details := item.Evidence
				if details["adapter"] != want || !strings.Contains(item.Message, "adapter host") {
					t.Fatalf("finding does not name the adapter and the host alternative: %+v", item)
				}
				return
			}
			t.Fatalf("missing %s adapter was not reported: %+v", want, result["findings"])
		})
	}
}
