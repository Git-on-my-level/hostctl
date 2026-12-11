package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/lock"
	"github.com/Git-on-my-level/hostctl/internal/maintenance"
)

func TestAutomaticLoopReceiptAlwaysCapturesReadyThresholds(t *testing.T) {
	for _, tc := range []struct {
		name, path string
		target     float64
		goal       *float64
		wantGoal   int64
	}{
		{"disabled-success", "success", 0, nil, 0},
		{"disabled-held-lock", "held-lock", 0, nil, 0},
		{"explicit-zero-held-lock", "held-lock", 0, goalGiB(0), 0},
		{"separate-held-lock", "held-lock", 500, goalGiB(931), 931 * (1 << 30)},
		{"default-held-lock", "held-lock", 500, nil, 500 * (1 << 30)},
		{"scoped-held-lock", "held-lock", 500, goalGiB(931), 931 * (1 << 30)},
		{"class-refusal", "unknown-class", 500, goalGiB(931), 931 * (1 << 30)},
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
			head["target_free_gib"] = tc.target
			if tc.goal != nil {
				head["goal_free_gib"] = *tc.goal
			}
			data, err = json.Marshal(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			commitFixtureConfig(t, f.configDir)
			provisionApplyLock(t)
			a := f.mutatingApp()
			request := Request{Command: "storage.auto", ConfigPath: f.configDir}
			if tc.name == "scoped-held-lock" {
				request.Class = "targets"
			}
			if tc.path == "held-lock" {
				held, err := lock.AcquireExclusive("storage")
				if err != nil {
					t.Fatal(err)
				}
				defer held.Close()
				a.Storage = nil // lock skip must return without any adapter observation
			}
			if tc.path == "unknown-class" {
				request.Class = "missing"
				a.Storage = nil
			}
			env, exit := a.Run(request)
			wantExit := contract.ExitOK
			if tc.path == "unknown-class" {
				wantExit = contract.ExitRefusal
			}
			if exit != wantExit {
				t.Fatalf("exit=%d errors=%+v", exit, env.Errors)
			}
			if tc.path == "held-lock" {
				result, ok := env.Result.(map[string]any)
				if !ok || result["outcome"] != "skipped" || result["reason"] != "already running" {
					t.Fatalf("not a real held-lock skip: %+v", env.Result)
				}
			}
			receiptPath, err := maintenanceLoopPath(request.Class)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(receiptPath)
			if err != nil {
				t.Fatal(err)
			}
			var receipt map[string]json.RawMessage
			if err := json.Unmarshal(raw, &receipt); err != nil {
				t.Fatal(err)
			}
			wantTarget := gibBytes(tc.target)
			for key, want := range map[string]int64{"target_free_bytes": wantTarget, "goal_free_bytes": tc.wantGoal} {
				value, found := receipt[key]
				if !found || string(value) == "null" {
					t.Fatalf("%s missing or unknown in ready-config receipt: %s", key, raw)
				}
				var got int64
				if err := json.Unmarshal(value, &got); err != nil || got != want {
					t.Fatalf("%s=%s want %d: %v", key, value, want, err)
				}
			}
			if tc.path == "held-lock" {
				var got loopReceipt
				if err := json.Unmarshal(raw, &got); err != nil {
					t.Fatal(err)
				}
				if got.Reason != "already running" || got.Effects[0].Before != nil || got.Metrics != nil {
					t.Fatalf("skip fabricated capacity or SLO evidence: %+v", got)
				}
				store, err := maintenance.ScopedStore(request.Class)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := store.Read(); !os.IsNotExist(err) {
					t.Fatalf("skip refreshed execution state: %v", err)
				}
			}
		})
	}
}

func TestUnknownConfigLoopReceiptThresholdsAreExplicitNull(t *testing.T) {
	receipt := storageLoopReceipt(contract.Envelope{}, contract.ExitConfig, nil, nil, fixtureNow())
	raw, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"target_free_bytes", "goal_free_bytes"} {
		value, found := doc[key]
		if !found || string(value) != "null" {
			t.Fatalf("unknown %s must be explicit null: %s", key, raw)
		}
	}
}
