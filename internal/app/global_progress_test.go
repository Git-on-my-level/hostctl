package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/contract"
	storageplan "github.com/Git-on-my-level/hostctl/internal/storage/plan"
)

func TestAutoSpendsSharedDeadlineOnLargestClassFirst(t *testing.T) {
	f := newDirectoryUnitApplyFixture(t)
	cache := filepath.Join(f.root, "cache")
	if err := os.Mkdir(cache, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a", "b"} {
		if err := os.WriteFile(filepath.Join(cache, name), []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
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
	classes := cfg["classes"].(map[string]any)
	large := classes["targets"]
	smallBytes, err := json.Marshal(large)
	if err != nil {
		t.Fatal(err)
	}
	var small map[string]any
	if err := json.Unmarshal(smallBytes, &small); err != nil {
		t.Fatal(err)
	}
	small["roots"] = []any{map[string]any{"path": cache, "max_depth": 1, "all_children": true, "exclude_names": []string{}}}
	cfg["classes"] = map[string]any{"go-build-cache": small, "worktrees": large}
	raw, err = json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, raw, 0600); err != nil {
		t.Fatal(err)
	}
	appInitGit(t, f.configDir)
	a := f.mutatingApp()
	provisionApplyLock(t)
	now := f.now
	a.Now = func() time.Time { return now }
	// The second action reaches the shared deadline. Only the first candidate
	// can finish; previously that slot went to the alphabetically first cache.
	a.ApplyBeforeAction = func(index int, _ storageplan.Action) {
		if index == 1 {
			now = now.Add(time.Hour)
		}
	}
	env, exit := a.Run(Request{Command: "storage.auto", ConfigPath: f.configDir})
	if exit != contract.ExitPartial {
		t.Fatalf("expected bounded partial progress, exit=%d errors=%+v", exit, env.Errors)
	}
	result := autoResultOf(t, env)
	if len(result.Actions) == 0 || result.Actions[0].Path != filepath.Join(f.targets, "venv") || result.Actions[0].Result != "applied" || result.Actions[0].MeasuredBytes == 0 {
		t.Fatalf("large tree made no progress before deadline: %+v", result.Actions)
	}
	if _, err := os.Stat(filepath.Join(f.targets, "venv")); !os.IsNotExist(err) {
		t.Fatalf("large candidate remains: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cache, "a")); err != nil {
		t.Fatalf("deadline unexpectedly removed cache: %v", err)
	}
}
