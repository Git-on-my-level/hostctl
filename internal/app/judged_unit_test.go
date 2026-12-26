package app

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/Git-on-my-level/hostctl/internal/boundedfs"
	"github.com/Git-on-my-level/hostctl/internal/storage/apply"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/judgment"
	"github.com/Git-on-my-level/hostctl/internal/storage/model"
	storageplan "github.com/Git-on-my-level/hostctl/internal/storage/plan"
	"github.com/Git-on-my-level/hostctl/internal/vcs"
)

type judgedUnitStorage struct {
	judgmentTestStorage
	missingCapability bool
	changedAdmin      bool
}

func (s *judgedUnitStorage) Capabilities(o *model.Observation, err error, now time.Time) contract.CapabilitySet {
	caps := s.judgmentTestStorage.Capabilities(o, err, now)
	if s.missingCapability {
		capability := caps["worktree_reclaim"]
		capability.Status, capability.Executable = "unavailable", false
		caps["worktree_reclaim"] = capability
	}
	return caps
}

func (s *judgedUnitStorage) ProbeJudgedWorktreeApplySafety(path string) model.ApplySafety {
	result := s.judgmentTestStorage.ProbeJudgedWorktreeApplySafety(path)
	if s.changedAdmin {
		result.AdministrativeRoot += "-changed"
	}
	return result
}

func TestJudgedRootUnitRequiresCapabilityAndExactNativeRegistration(t *testing.T) {
	for _, scenario := range []string{"missing_capability", "changed_administration", "native_success", "native_estimated"} {
		t.Run(scenario, func(t *testing.T) {
			f, a, path, cl, d := appJudgmentFixture(t)
			judgeFixtureOrigin(t, f.root)
			cl.Destroy.Salvage, cl.Destroy.SalvageRoot = "patch", filepath.Join(f.root, "salvage")
			file := filepath.Join(f.configDir, "storage", "ephemeral.yaml")
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			var cfg map[string]any
			json.Unmarshal(raw, &cfg)
			cfg["classes"] = map[string]config.Class{"targets": cl}
			raw, err = json.Marshal(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, raw, 0644); err != nil {
				t.Fatal(err)
			}
			appInitGit(t, f.configDir)
			if err := os.WriteFile(filepath.Join(path, "tracked.txt"), []byte("base\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if scenario == "native_success" {
				// Real dependency store exceeds the old cumulative ceiling.
				// Keep shallow safety scope small while exercising complete
				// sizing, retained-recovery safety and native Git removal.
				generated := filepath.Join(path, "node_modules", "store", "objects")
				if err := os.MkdirAll(generated, 0700); err != nil {
					t.Fatal(err)
				}
				for i := 0; i < 100_100; i++ {
					if err := os.WriteFile(filepath.Join(generated, fmt.Sprint(i)), []byte("x"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.WriteFile(filepath.Join(f.root, "main", ".git", "info", "exclude"), []byte("node_modules/\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Chtimes(path, f.now.Add(-48*time.Hour), f.now.Add(-48*time.Hour)); err != nil {
				t.Fatal(err)
			}
			evidence, err := judgment.Snapshot(context.Background(), path)
			if err != nil {
				t.Fatal(err)
			}
			d.Verdicts[0].StateDigest = evidence.StateDigest
			if err := judgment.Write(cl.Judgment.Document, d); err != nil {
				t.Fatal(err)
			}
			storage := &judgedUnitStorage{missingCapability: scenario == "missing_capability"}
			a.Storage = storage
			provisionApplyLock(t)
			artifact := f.planWithApp(t, a)
			if len(artifact.Actions) != 1 || artifact.Actions[0].ExpectedAdministrativeRoot == "" || artifact.Actions[0].Path != path {
				t.Fatalf("not a bound root unit: %+v", artifact.Actions)
			}
			storage.changedAdmin = scenario == "changed_administration"
			if scenario == "native_estimated" {
				a.ApplyMeasure = func(ctx context.Context, path string, _ os.FileInfo, _ bool) (int64, error) {
					return boundedfs.Measure(ctx, path, 1)
				}
			}
			a.ApplyRemoveDirectory = func(context.Context, string) error { t.Fatal("native unit reached generic removal"); return nil }
			env, exit := a.Run(Request{Command: "storage.apply", ConfigPath: f.configDir, PlanPath: writePlanFile(t, artifact)})
			r := mutatingResultOf(t, env)
			switch scenario {
			case "missing_capability":
				encoded, err := json.Marshal(r)
				if err != nil {
					t.Fatal(err)
				}
				if exit != contract.ExitRefusal || r.Validation.Passed || !strings.Contains(string(encoded), "worktree_reclaim") {
					t.Fatalf("missing native capability admitted: %d %+v", exit, r)
				}
			case "changed_administration":
				if exit != contract.ExitPartial || r.Summary.SkippedGate != 1 || !strings.Contains(r.Actions[0].Reason, "worktree_administrative_scope_changed") {
					t.Fatalf("changed registration admitted: %d %+v", exit, r)
				}
			case "native_success", "native_estimated":
				if exit != contract.ExitOK || r.Summary.Applied != 1 || r.MutationUncertain {
					t.Fatalf("native root unit failed: %d %+v", exit, r)
				}
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatalf("tree remains: %v", err)
				}
				if _, err := os.Stat(artifact.Actions[0].ExpectedAdministrativeRoot); !os.IsNotExist(err) {
					t.Fatalf("removed administration still present: %v", err)
				}
				if scenario == "native_estimated" {
					assertMutatingResultMatchesSchema(t, r)
					if r.Summary.EstimatedMeasurements != 1 {
						t.Fatalf("summary lost estimate: %+v", r.Summary)
					}
					if !r.Actions[0].MeasurementEstimated || !strings.Contains(r.Actions[0].Reason, "estimated lower bound") {
						t.Fatalf("unlabelled estimate: %+v", r.Actions[0])
					}
					journal, err := apply.ReplayJournal(r.Journal.Path)
					if err != nil {
						t.Fatal(err)
					}
					if !strings.Contains(journal.Records[len(journal.Records)-1].Detail, "estimated lower bound") {
						t.Fatalf("journal lost estimate: %+v", journal)
					}
				}
				if scenario == "native_success" && r.Summary.MeasuredBytes < 100_100 {
					t.Fatalf("dependency bytes disappeared: %+v", r.Summary)
				}
				if (scenario != "native_estimated" && r.Summary.MeasuredBytes <= 0) || !strings.Contains(r.Actions[0].Reason, "without force") {
					t.Fatalf("delivered deletion did not report disk reclaim: %+v", r)
				}
				return
			}
			if _, err := os.Stat(path); err != nil {
				t.Fatalf("refused tree lost: %v", err)
			}
			if registered, err := vcs.IsRegisteredLinkedContext(context.Background(), path); err != nil || !registered {
				t.Fatalf("refused registration lost: %v %v", registered, err)
			}
		})
	}
}

// Ensure the optional binding remains covered by the canonical plan digest.
func TestJudgedAdministrativeBindingChangesPlanDigest(t *testing.T) {
	f, a, _, _, _ := appJudgmentFixture(t)
	artifact := f.planWithApp(t, a)
	before := artifact.Digest
	artifact.Actions[0].ExpectedAdministrativeRoot += "-other"
	after, err := storageplan.Digest(artifact)
	if err != nil {
		t.Fatal(err)
	}
	if before == after {
		t.Fatal("administrative binding not in plan digest")
	}
}
