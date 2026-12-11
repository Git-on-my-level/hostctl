package app

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/judgment"
	storageeval "github.com/Git-on-my-level/hostctl/internal/storage/eval"
	storageplan "github.com/Git-on-my-level/hostctl/internal/storage/plan"
	"github.com/Git-on-my-level/hostctl/internal/vcs"
	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
)

func ignoredAdmissionFixture(t *testing.T, copies bool) (*applyFixture, *App, string, string, config.Class, int64) {
	t.Helper()
	f, a, big, cl, d := appJudgmentFixture(t)
	judgeFixtureOrigin(t, f.root)
	cl.Destroy.Salvage, cl.Destroy.SalvageRoot = "patch", filepath.Join(f.root, "salvage")
	a.Storage = &judgmentTestStorage{}
	provisionApplyLock(t)
	if err := os.WriteFile(filepath.Join(big, "tracked.txt"), []byte("base\n"), 0600); err != nil {
		t.Fatal(err)
	}
	small := filepath.Join(filepath.Dir(big), "small")
	cmd := exec.Command(gittool.Path, "-C", big, "worktree", "add", "-qb", "small", small)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git: %v %s", err, out)
	}
	primary := filepath.Join(f.root, "main")
	if err := os.WriteFile(filepath.Join(primary, ".git", "info", "exclude"), []byte("private.local\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(big, "private.local"), []byte(strings.Repeat("private source draft\n", 4096)), 0600); err != nil {
		t.Fatal(err)
	}
	d.Publisher, d.TTLSeconds, d.Verdicts = judgment.HostPublisher, judgment.DefaultTTL, nil
	for _, path := range []string{big, small} {
		if err := os.Chtimes(path, f.now.Add(-48*time.Hour), f.now.Add(-48*time.Hour)); err != nil {
			t.Fatal(err)
		}
		e, err := judgment.Snapshot(context.Background(), path)
		if err != nil {
			t.Fatal(err)
		}
		d.Verdicts = append(d.Verdicts, judgment.Verdict{Path: path, Decision: "reclaim", Reason: "fixture conclusion", Source: judgment.SourceHost, StateDigest: e.StateDigest, RemoteEvidence: []string{"fixture existing conclusion"}, JudgedAt: f.now.Format(time.RFC3339Nano)})
	}
	if err := judgment.Write(cl.Judgment.Document, d); err != nil {
		t.Fatal(err)
	}
	if copies {
		cl.Destroy.IgnoredCopiesOf = "primary_worktree"
	}
	// Freeze the same one-root byte ceiling that previously selected the
	// blocked largest tree forever. This synthetic projection sizes both
	// roots, but only the real CLI's fresh admission may schedule removal.
	storage := &config.Storage{Classes: map[string]config.Class{"targets": cl}}
	storage.Plans.MaxAgeMinutes, storage.Automatic.MaxItems, storage.Automatic.MaxBytesGiB = 30, 500, 1
	sourcePath, sourceDigest := f.configDir, "sha256:"+strings.Repeat("a", 64)
	potential, err := storageplan.Build(storageplan.BuildInput{HostID: f.hostID, AdapterID: "storage/darwin-apfs", AdapterVersion: "0.1.0", HostctlVersion: Version, Now: f.now, Source: contract.Config{Source: &sourcePath, Digest: &sourceDigest}, Storage: storage, Reports: map[string]storageeval.Report{"targets": {State: "healthy", MatchedCandidates: 2, EligibleCandidates: 2, Candidates: []storageeval.Candidate{{Path: big}, {Path: small}}}}})
	if err != nil || len(potential.Actions) != 2 || potential.Actions[0].Path != big {
		t.Fatalf("potential byte ordering: %v %+v", err, potential.Actions)
	}
	budget := potential.Actions[0].Metadata.SizeBytes
	configPath := filepath.Join(f.configDir, "storage", "ephemeral.yaml")
	b, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	cfg["classes"] = map[string]config.Class{"targets": cl}
	cfg["automatic"].(map[string]any)["max_bytes_gib"] = float64(budget) / (1 << 30)
	b, _ = json.Marshal(cfg)
	if err := os.WriteFile(configPath, b, 0600); err != nil {
		t.Fatal(err)
	}
	commitFixtureConfig(t, f.configDir)
	return f, a, big, small, cl, budget
}

func TestIgnoredAdmissionLetsSafeSmallerPassByteBound(t *testing.T) {
	f, a, big, small, cl, budget := ignoredAdmissionFixture(t, false)
	a.ApplyBeforeAction = func(_ int, action storageplan.Action) {
		if action.CandidateRoot == big {
			t.Fatal("ignored-content refusal consumed an action slot")
		}
	}
	for run := 0; run < 2; run++ {
		env, exit := a.Run(Request{Command: "storage.auto", ConfigPath: f.configDir})
		if exit != contract.ExitOK {
			t.Fatalf("run %d: exit=%d errors=%+v", run, exit, env.Errors)
		}
		r := autoResultOf(t, env)
		assertAutoResultMatchesSchema(t, r)
		if r.Plan.ClassCounts["targets"].AdmissionRejections["ignored_content_not_allowlisted"] != 1 {
			t.Fatalf("admission rejection counts missing: %+v", r.Plan.ClassCounts)
		}
		if r.Plan.Limits.PlannedActionBytes > budget {
			t.Fatal("ignored admission weakened byte ceiling")
		}
		if run == 0 && (r.Summary.Applied != 1 || len(r.Plan.Actions) != 1 || r.Plan.Actions[0].Path != small || r.Plan.ClassCounts["targets"].MatchedCandidates != 2 || r.Plan.ClassCounts["targets"].EligibleCandidates != 1) {
			t.Fatalf("safe smaller starved behind blocked larger: %+v", r)
		}
		if run == 1 && (r.Summary.Applied != 0 || len(r.Plan.Actions) != 0) {
			t.Fatalf("unchanged refusal was scheduled again: %+v", r)
		}
	}
	if _, err := os.Stat(small); !os.IsNotExist(err) {
		t.Fatalf("safe smaller remains: %v", err)
	}
	if _, err := os.Stat(filepath.Join(big, "private.local")); err != nil {
		t.Fatalf("unique ignored source lost: %v", err)
	}
	reports := evaluateClassesContext(context.Background(), &config.Storage{Classes: map[string]config.Class{"targets": cl}}, f.now, nil, a.Storage)
	r := reports["targets"]
	if r.MatchedCandidates != 1 || r.EligibleCandidates != 0 || len(r.Withheld) != 1 || !strings.HasPrefix(r.Withheld[0].Reason, "ignored_content_not_allowlisted:") || len(r.Retained) != 0 {
		t.Fatalf("blocked source hidden or retained sub-actions allowed: %+v", r)
	}
	ledger, err := judgment.ReadRefusals()
	if err != nil || len(ledger.Refusals) != 0 {
		t.Fatalf("ignored refusal persisted under incomplete snapshot binding: %+v %v", ledger, err)
	}
}

func TestIgnoredAdmissionReReadsCandidateAndPrimaryEveryRun(t *testing.T) {
	f, a, big, _, cl, _ := ignoredAdmissionFixture(t, true)
	primaryFile := filepath.Join(f.root, "main", "private.local")
	localFile := filepath.Join(big, "private.local")
	local, err := os.ReadFile(localFile)
	if err != nil {
		t.Fatal(err)
	}
	storage := &config.Storage{Classes: map[string]config.Class{"targets": cl}}
	probe := func(want bool) {
		t.Helper()
		r := evaluateClassesContext(context.Background(), storage, f.now, nil, a.Storage)["targets"]
		found := false
		for _, c := range r.Candidates {
			found = found || c.Path == big
		}
		if found != want {
			t.Fatalf("big admission=%v want=%v: %+v", found, want, r)
		}
	}
	before, err := judgment.Snapshot(context.Background(), big)
	if err != nil {
		t.Fatal(err)
	}
	probe(false)
	if err := os.WriteFile(primaryFile, local, 0600); err != nil {
		t.Fatal(err)
	}
	probe(true)
	changed := []byte(strings.Repeat("another source draft\n", 4096))
	if err := os.WriteFile(localFile, changed, 0600); err != nil {
		t.Fatal(err)
	}
	probe(false)
	if err := os.WriteFile(primaryFile, changed, 0600); err != nil {
		t.Fatal(err)
	}
	probe(true)
	if err := os.WriteFile(primaryFile, local, 0600); err != nil {
		t.Fatal(err)
	}
	probe(false)
	after, err := judgment.Snapshot(context.Background(), big)
	if err != nil || before.StateDigest != after.StateDigest {
		t.Fatalf("test did not isolate bytes outside snapshot: %v %s %s", err, before.StateDigest, after.StateDigest)
	}
}

func TestFinalIgnoredGateRepeatsAfterAdmission(t *testing.T) {
	f, a, big, _, _, _ := ignoredAdmissionFixture(t, true)
	local, err := os.ReadFile(filepath.Join(big, "private.local"))
	if err != nil {
		t.Fatal(err)
	}
	primaryFile := filepath.Join(f.root, "main", "private.local")
	if err := os.WriteFile(primaryFile, local, 0600); err != nil {
		t.Fatal(err)
	}
	artifact := f.planWithApp(t, a)
	if len(artifact.Actions) != 1 || artifact.Actions[0].Path != big || artifact.Batch != nil {
		// Attended planning retains its ordinary loud byte-cap truncation.
		if len(artifact.Actions) != 1 || artifact.Actions[0].Path != big || !artifact.Limits.Truncated {
			t.Fatalf("largest complete copy was not admitted: %+v", artifact)
		}
	}
	// Use automatic's promotion, preserving the exact byte-bound plan, and
	// mutate only the independent primary immediately before final safety.
	a.ApplyBeforeAction = func(_ int, action storageplan.Action) {
		if action.CandidateRoot == big {
			if err := os.WriteFile(primaryFile, []byte(strings.Repeat("another source draft\n", 4096)), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	env, exit := a.Run(Request{Command: "storage.auto", ConfigPath: f.configDir})
	r := autoResultOf(t, env)
	if exit != contract.ExitPartial || r.Summary.Applied != 0 || r.Summary.SkippedGate != 1 || len(r.Actions) != 1 || !strings.HasPrefix(r.Actions[0].Reason, "ignored_content_not_allowlisted:") {
		t.Fatalf("stale primary admission bypassed final gate: exit=%d %+v", exit, r)
	}
	if _, err := os.Stat(big); err != nil {
		t.Fatalf("unique source lost after primary changed: %v", err)
	}
}

type noIgnoredAdmissionStorage struct{ StorageAdapter }

func TestMissingIgnoredAdmissionReaderIsVisibleAndFailClosed(t *testing.T) {
	f, a, _, _, cl, _ := ignoredAdmissionFixture(t, false)
	a.Storage = noIgnoredAdmissionStorage{a.Storage}
	r := evaluateClassesContext(context.Background(), &config.Storage{Classes: map[string]config.Class{"targets": cl}}, f.now, nil, a.Storage)["targets"]
	if r.State != "indeterminate" || r.MatchedCandidates != 2 || r.EligibleCandidates != 0 || len(r.Withheld) != 2 {
		t.Fatalf("missing reader became silent health: %+v", r)
	}
	for _, c := range r.Withheld {
		if !strings.HasPrefix(c.Reason, "indeterminate:worktree_apply_probe_unavailable:") {
			t.Fatalf("missing admission reader reason lost: %+v", c)
		}
	}
}

func TestIgnoredSalvageAutoWithoutPrimaryCopyWaiver(t *testing.T) {
	f, a, big, _, cl, _ := ignoredAdmissionFixture(t, false)
	cl.Destroy.SalvageIgnored = true
	configPath := filepath.Join(f.configDir, "storage", "ephemeral.yaml")
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	cfg["classes"] = map[string]config.Class{"targets": cl}
	data, _ = json.Marshal(cfg)
	if err := os.WriteFile(configPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	commitFixtureConfig(t, f.configDir)
	env, exit := a.Run(Request{Command: "storage.auto", ConfigPath: f.configDir})
	if exit != contract.ExitOK {
		t.Fatalf("exit %d: %+v", exit, env.Errors)
	}
	r := autoResultOf(t, env)
	assertAutoResultMatchesSchema(t, r)
	if r.Summary.Applied != 1 || len(r.Plan.Actions) != 1 || r.Plan.Actions[0].Path != big {
		t.Fatalf("scratch candidate not removed: %+v", r)
	}
	if _, err := os.Stat(big); !os.IsNotExist(err) {
		t.Fatalf("candidate still exists: %v", err)
	}
	entries, err := os.ReadDir(cl.Destroy.SalvageRoot)
	if err != nil || len(entries) != 1 {
		t.Fatalf("bundles %v %v", entries, err)
	}
	data, err = os.ReadFile(filepath.Join(cl.Destroy.SalvageRoot, entries[0].Name(), "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest vcs.SalvageManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	if len(manifest.Ignored) != 1 || manifest.Ignored[0].Path != "private.local" {
		t.Fatalf("ignored inventory %+v", manifest.Ignored)
	}
}

func TestDoctorReportsIgnoredAdmissionCounts(t *testing.T) {
	f, a, _, _, _, _ := ignoredAdmissionFixture(t, false)
	env, _ := a.Run(Request{Command: "storage.doctor", ConfigPath: f.configDir})
	data, err := json.Marshal(env.Result)
	if err != nil {
		t.Fatal(err)
	}

	var result struct {
		Classes []storageeval.Report `json:"classes"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Classes) != 1 || result.Classes[0].AdmissionRejections["ignored_content_not_allowlisted"] != 1 {
		t.Fatalf("missing rejection counts: %s", data)
	}
}

func TestIgnoredDisposalAutoCountsAndArchive(t *testing.T) {
	f, a, big, _, cl, _ := ignoredAdmissionFixture(t, false)
	cl.Destroy.SalvageIgnored = true
	cl.Destroy.IgnoredDisposal = "credentials_and_symlinks"
	for i := range cl.Roots {
		cl.Roots[i].Lifecycle = "ephemeral"
	}
	primary := filepath.Join(f.root, "main")
	if err := os.WriteFile(filepath.Join(primary, ".git", "info", "exclude"), []byte("private.local\n.env\nignored-link\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(big, ".env"), []byte("disposable credential fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(primary, "tracked.txt"), filepath.Join(big, "ignored-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(big, f.now.Add(-48*time.Hour), f.now.Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	// Ignore-rule evidence is part of the judgment binding; re-publish for the
	// new ignored inventory rather than weakening that binding in the fixture.
	rawDoc, err := os.ReadFile(cl.Judgment.Document)
	if err != nil {
		t.Fatal(err)
	}
	var doc judgment.Document
	if err := json.Unmarshal(rawDoc, &doc); err != nil {
		t.Fatal(err)
	}
	for i := range doc.Verdicts {
		snap, err := judgment.Snapshot(context.Background(), doc.Verdicts[i].Path)
		if err != nil {
			t.Fatal(err)
		}
		doc.Verdicts[i].StateDigest = snap.StateDigest
	}
	if err := judgment.Write(cl.Judgment.Document, doc); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(f.configDir, "storage", "ephemeral.yaml")
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	cfg["classes"] = map[string]config.Class{"targets": cl}
	cfg["automatic"].(map[string]any)["max_bytes_gib"] = 1
	cfg["automatic"].(map[string]any)["max_items"] = 1
	data, _ = json.Marshal(cfg)
	if err := os.WriteFile(configPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	commitFixtureConfig(t, f.configDir)
	env, exit := a.Run(Request{Command: "storage.auto", ConfigPath: f.configDir})
	if exit != contract.ExitOK {
		t.Fatalf("exit %d: %+v", exit, env.Errors)
	}
	r := autoResultOf(t, env)
	assertAutoResultMatchesSchema(t, r)
	if r.Summary.Credentials != 1 || r.Summary.Symlinks != 1 || len(r.Actions) != 1 || r.Actions[0].Credentials != 1 || r.Actions[0].Symlinks != 1 {
		t.Fatalf("discard counts: %+v %+v", r.Summary, r.Actions)
	}
	receipt := storageLoopReceipt(env, exit, nil, nil, f.now)
	if receipt.Credentials != 1 || receipt.Symlinks != 1 {
		t.Fatalf("receipt counts: %+v", receipt)
	}
	if r.Summary.Applied != 1 || len(r.Plan.Actions) != 1 || r.Plan.Actions[0].Path != big {
		t.Fatalf("scratch candidate not removed: %+v", r)
	}
	if _, err := os.Stat(big); !os.IsNotExist(err) {
		t.Fatalf("candidate still exists: %v", err)
	}
	entries, err := os.ReadDir(cl.Destroy.SalvageRoot)
	if err != nil || len(entries) != 1 {
		t.Fatalf("bundles %v %v", entries, err)
	}
	data, err = os.ReadFile(filepath.Join(cl.Destroy.SalvageRoot, entries[0].Name(), "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest vcs.SalvageManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	if len(manifest.Ignored) != 1 || manifest.Ignored[0].Path != "private.local" {
		t.Fatalf("ignored inventory %+v", manifest.Ignored)
	}
}
