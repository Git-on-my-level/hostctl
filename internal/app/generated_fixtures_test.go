package app

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/storage/model"
)

type fixtureProofTestStorage struct {
	supportedApplyStorage
	finalCalls int
}

func (s *fixtureProofTestStorage) ProbeGeneratedFixtureCredentials(ctx context.Context, path string, proofs []config.GeneratedFixtureProof) model.ApplySafety {
	return quietDarwinAdapter().ProbeGeneratedFixtureCredentials(ctx, path, proofs)
}
func (s *fixtureProofTestStorage) ProbeApplySafetyWithGeneratedFixtures(ctx context.Context, path string, proofs []config.GeneratedFixtureProof) model.ApplySafety {
	s.finalCalls++
	return s.ProbeGeneratedFixtureCredentials(ctx, path, proofs)
}

func TestGeneratedFixtureProofPlanInventoryAndFinalApplyAgree(t *testing.T) {
	f := newApplyFixture(t)
	if err := os.RemoveAll(f.targets); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(f.targets, "node_modules")
	path := filepath.Join(root, "pkg", ".local.env")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	public := []byte("PUBLIC_FIXTURE=example\n")
	if err := os.WriteFile(path, public, 0600); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(f.configDir, "storage", "ephemeral.yaml")
	bytes, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(bytes, &document); err != nil {
		t.Fatal(err)
	}
	class := document["classes"].(map[string]any)["targets"].(map[string]any)
	class["name_globs"] = []string{"node_modules"}
	class["coverage"] = map[string]any{"min_discovered_items": 1, "min_matched_items": 1}
	class["generated_fixture_proofs"] = []config.GeneratedFixtureProof{{Path: "pkg/.local.env", SHA256: fmt.Sprintf("sha256:%x", sha256.Sum256(public))}}
	bytes, _ = json.Marshal(document)
	if err := os.WriteFile(configPath, bytes, 0600); err != nil {
		t.Fatal(err)
	}
	commitFixtureConfig(t, f.configDir)
	a := f.mutatingApp()
	adapter := &fixtureProofTestStorage{}
	a.Storage = adapter
	plan := f.planWithApp(t, a)
	if len(plan.Actions) != 1 || plan.Actions[0].CandidateRoot != root {
		t.Fatalf("public fixture plan=%+v", plan.Actions)
	}
	inv, exit := a.Run(Request{Command: "storage.inventory", ConfigPath: f.configDir, MatchedSet: true})
	if exit != contract.ExitOK {
		t.Fatalf("inventory exit=%d", exit)
	}
	matched := inv.Result.(map[string]any)["matched_set"].(map[string]any)["classes"].([]map[string]any)[0]
	if len(matched["eligible_paths"].([]string)) != 1 {
		t.Fatalf("inventory disagrees with plan: %+v", matched)
	}
	planPath := writePlanFile(t, plan)
	if err := os.WriteFile(path, []byte("PRIVATE_TOKEN=planted-private-value\n"), 0600); err != nil {
		t.Fatal(err)
	}
	source := config.Resolve(f.configDir, &f.hostID, f.now)
	reports := evaluateClassesContext(context.Background(), source.Storage, f.now, nil, adapter)
	if report := reports["targets"]; report.EligibleCandidates != 0 || len(report.Withheld) != 1 || !strings.HasPrefix(report.Withheld[0].Reason, "ignored_credential_marker:") {
		t.Fatalf("modified fixture planned: %+v", report)
	}
	provisionApplyLock(t)
	env, exit := a.Run(Request{Command: "storage.apply", ConfigPath: f.configDir, PlanPath: planPath})
	result := mutatingResultOf(t, env)
	if exit != contract.ExitPartial || adapter.finalCalls != 1 || result.Summary.SkippedGate != 1 || !strings.HasPrefix(result.Actions[0].Reason, "ignored_credential_marker:") {
		t.Fatalf("frozen plan bypassed fixture recheck: exit=%d finalcalls=%d result=%+v", exit, adapter.finalCalls, result)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("private fixture was removed: %v", err)
	}
	unsupported := &supportedApplyStorage{}
	if report := evaluateClassesContext(context.Background(), source.Storage, f.now, nil, unsupported)["targets"]; report.EligibleCandidates != 0 || report.State != "indeterminate" || !strings.Contains(report.Withheld[0].Reason, "apply_safety_probe_unavailable") {
		t.Fatalf("unsupported adapter ignored proof: %+v", report)
	}
}

func TestRequiresGitObjectGarbageOnlyForRequiredSentinel(t *testing.T) {
	garbage := map[string]config.Sentinel{"g": {Type: "git_object_garbage"}, "i": {Type: "git_ignored"}}
	cases := []struct {
		name  string
		class config.Class
		want  bool
	}{
		{"required", config.Class{Sentinels: garbage, RequireSentinels: []string{"g"}}, true},
		{"declared but not required", config.Class{Sentinels: garbage, RequireSentinels: []string{"i"}}, false},
		{"retention class", config.Class{Sentinels: garbage, RequireSentinels: []string{"g"}, Retention: &config.RetentionPolicy{}}, false},
		{"none", config.Class{}, false},
	}
	for _, c := range cases {
		if got := requiresGitObjectGarbage(c.class); got != c.want {
			t.Fatalf("%s: got %v", c.name, got)
		}
	}
}
