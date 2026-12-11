package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/maintenance"
	"github.com/Git-on-my-level/hostctl/internal/schema"
	storageeval "github.com/Git-on-my-level/hostctl/internal/storage/eval"
)

func TestCleanupGoalAdmissionCadenceAndSLO(t *testing.T) {
	for _, tc := range []struct {
		name    string
		goal    *float64
		free    int64
		reclaim bool
		scoped  bool
	}{
		{"absent-above-target", nil, 550, false, false},
		{"absent-below-target", nil, 450, true, false},
		{"between-target-and-goal", goalGiB(931), 550, true, false},
		{"bounded-between-target-and-goal", goalGiB(931), 550, true, false},
		{"reaches-goal-during-tick", goalGiB(931), 930, true, false},
		{"at-goal", goalGiB(931), 931, false, false},
		{"above-goal", goalGiB(931), 950, false, false},
		{"scoped-at-goal", goalGiB(931), 931, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := newMixedEligibilityFixture(t)
			path := filepath.Join(f.configDir, "storage", "ephemeral.yaml")
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var cfg map[string]any
			if err := json.Unmarshal(data, &cfg); err != nil {
				t.Fatal(err)
			}
			head := cfg["headroom"].(map[string]any)
			head["target_free_gib"] = 500
			if tc.goal != nil {
				head["goal_free_gib"] = *tc.goal
			}
			if tc.name == "bounded-between-target-and-goal" {
				cfg["automatic"].(map[string]any)["max_items"] = 1
			}
			data, _ = json.Marshal(cfg)
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			commitFixtureConfig(t, f.configDir)
			a := f.mutatingApp()
			provisionApplyLock(t)
			free := tc.free * (1 << 30)
			a.Storage = &supportedApplyStorage{freeBytes: &free}
			a.ApplyRemoveDirectory = func(_ context.Context, path string) error {
				if err := os.RemoveAll(path); err != nil {
					return err
				}
				if tc.name == "reaches-goal-during-tick" {
					free += 1 << 30
				} else {
					free += 1 << 20
				}
				return nil
			}
			before := appSnapshot(t, f.targets)
			request := Request{Command: "storage.auto", ConfigPath: f.configDir}
			if tc.scoped {
				request.Class = "targets"
			}

			env, exit := a.Run(request)
			if exit != contract.ExitOK {
				t.Fatalf("exit %d: %+v", exit, env.Errors)
			}
			r := autoResultOf(t, env)
			assertAutoResultMatchesSchema(t, r)
			goal := int64(500 * (1 << 30))
			if tc.goal != nil {
				goal = int64(*tc.goal * (1 << 30))
			}
			if r.TargetFreeBytes != 500*(1<<30) || r.GoalFreeBytes != goal || r.Maintenance.Last.GoalFreeBytes != goal || r.Maintenance.Last.Scope != request.Class || r.Maintenance.Last.TargetFreeBytes != r.TargetFreeBytes {
				t.Fatalf("thresholds %+v %+v", r, r.Maintenance)
			}
			if r.Plan.Pressure.Tier != storageeval.PressureTierNormal {
				t.Fatalf("goal changed pressure: %+v", r.Plan.Pressure)
			}
			after := free
			receipt := storageLoopReceipt(env, exit, &free, &after, f.now)
			wantSLO := float64(0)
			if tc.free >= 500 {
				wantSLO = 1
			}
			if receipt.Metrics["storage_slo_met"] != wantSLO || receipt.GoalFreeBytes == nil || *receipt.GoalFreeBytes != goal || receipt.TargetFreeBytes == nil || *receipt.TargetFreeBytes != r.TargetFreeBytes {
				t.Fatalf("receipt %+v", receipt)
			}
			if tc.reclaim {
				raw, _ := json.Marshal(r.Plan)
				var malformed map[string]any
				if err := json.Unmarshal(raw, &malformed); err != nil {
					t.Fatal(err)
				}
				malformed["storage_classes"] = []any{}
				malformed["class_counts"] = map[string]any{}
				malformed["class_selector_digests"] = map[string]any{}
				raw, _ = json.Marshal(malformed)
				validator, err := schema.NewValidator()
				if err != nil {
					t.Fatal(err)
				}
				if len(validator.ValidateJSON("hostctl/storage-plan/2.0", raw)) == 0 {
					t.Fatal("empty-class plan schema authorized real actions")
				}
				wantContinue := free < goal
				wantNext := "hourly"
				if wantContinue {
					wantNext = "continue"
				}
				if r.Summary.Applied == 0 || ContinueStorageAuto(env, exit) != wantContinue || r.NextAction != wantNext {
					t.Fatalf("cleanup stopped short of goal: %+v", r)
				}
				if tc.free >= 500 && r.Plan.Limits.MaxActionBytes != gibBytes(cfg["automatic"].(map[string]any)["max_bytes_gib"].(float64)) {
					t.Fatal("goal expanded the per-tick byte budget")
				}
				for _, age := range r.Plan.AgeSelections {
					if age.Source != storageeval.AgeSelectionSourceIdle || age.SelectedMinAgeHours != age.IdleMinAgeHours {
						t.Fatalf("goal changed age: %+v", age)
					}
				}
				if tc.name == "bounded-between-target-and-goal" {
					if r.Summary.Applied != 1 || len(r.Plan.Actions) != 1 || r.Plan.Limits.MaxActionItems != 1 || r.Plan.Batch == nil || !r.Plan.Batch.BacklogRemaining {
						t.Fatalf("goal bypassed item budget: %+v", r.Summary)
					}
					remaining := appSnapshot(t, f.targets)
					free = 931 * (1 << 30)
					final, code := a.Run(request)
					if code != contract.ExitOK {
						t.Fatal(code, final.Errors)
					}
					stopped := autoResultOf(t, final)
					assertAutoResultMatchesSchema(t, stopped)
					if stopped.NextAction != "hourly" || stopped.Mutated || ContinueStorageAuto(final, code) || appSnapshot(t, f.targets) != remaining {
						t.Fatal("serial ticks did not stop at goal")
					}
				}
			} else {
				if r.Mutated || r.Summary.Applied != 0 || len(r.Plan.Actions) != 0 || r.NextAction != "hourly" || ContinueStorageAuto(env, exit) {
					t.Fatalf("cleanup ran at goal: %+v", r)
				}
				if appSnapshot(t, f.targets) != before {
					t.Fatal("goal no-op changed candidates")
				}
				if tc.scoped {
					store, err := maintenance.DefaultStore()
					if err != nil {
						t.Fatal(err)
					}
					if _, err := store.Read(); !os.IsNotExist(err) {
						t.Fatalf("scoped goal-stop wrote whole-host freshness: %v", err)
					}
				}
				if r.Eligibility["targets"].State != "not_evaluated" || r.Maintenance.Last.BacklogKnown {
					t.Fatal("goal no-op fabricated class coverage")
				}
			}
		})
	}
}

func goalGiB(v float64) *float64 { return &v }

func TestCleanupGoalSLOIsIndependentOfContinuation(t *testing.T) {
	now := time.Now()
	free := int64(550 * (1 << 30))
	r := autoResult{TargetFreeBytes: 500 * (1 << 30), GoalFreeBytes: 931 * (1 << 30), NextAction: "continue", Summary: mutatingApplySummary{Applied: 1}, Effectiveness: applyEffectiveness{FreeBytesBefore: free - 1, FreeBytesAfter: free}, Maintenance: &maintenance.State{LastSuccessAt: now.Format(time.RFC3339Nano)}}
	env := contract.Envelope{Result: r}
	if !ContinueStorageAuto(env, 0) || storageLoopReceipt(env, 0, &free, &free, now).Metrics["storage_slo_met"] != 1 {
		t.Fatal("cleanup goal colored the SLO")
	}
	atGoal := r
	atGoal.Effectiveness.FreeBytesAfter = atGoal.GoalFreeBytes
	if ContinueStorageAuto(contract.Envelope{Result: atGoal}, 0) {
		t.Fatal("serial continuation ignored goal")
	}
	r.Effectiveness.FreeBytesAfter = r.Effectiveness.FreeBytesBefore
	if ContinueStorageAuto(contract.Envelope{Result: r}, 0) {
		t.Fatal("goal bypassed no-progress brake")
	}
}
