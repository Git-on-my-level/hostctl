package darwinapfs

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/storage/model"
	"github.com/Git-on-my-level/hostctl/internal/vcs"
)

func TestPostArchiveContentActivityRecheck(t *testing.T) {
	requireDarwinProbeTools(t)
	for _, arrival := range []string{".env", "app.db", "open-handle", "cwd", "clean"} {
		t.Run(arrival, func(t *testing.T) {
			path := newLinkedWorktreeProbeFixture(t)
			primary := filepath.Join(filepath.Dir(path), "main")
			writeFixtureFile(t, filepath.Join(primary, ".git", "info", "exclude"), ".env\napp.db\n")
			writeFixtureFile(t, filepath.Join(path, "agent-brief.md"), "known artifact")
			salvageRoot := filepath.Join(filepath.Dir(path), "salvage")
			adapter := newQuiet()
			calls := 0
			var handle *os.File
			options := model.WorktreeSafetyOptions{Judged: true}
			opts := vcs.SalvageOptions{Remote: "origin", AllowDeliveredRemoval: true, IgnorableUntracked: []string{"agent-brief.md"}, BeforeRemove: func(ctx context.Context, path string) error {
				verdict := adapter.ProbeWorktreeApplySafetyOptions(ctx, path, options)
				if !verdict.Safe {
					return errors.New(verdict.Code + ": " + verdict.Detail)
				}
				return nil
			}, FinalContentActivity: func(ctx context.Context, path string) error {
				calls++
				if _, err := os.Stat(filepath.Join(path, "agent-brief.md")); !os.IsNotExist(err) {
					t.Fatal("final gate ran before artifact archival")
				}
				if arrival == ".env" || arrival == "app.db" {
					writeFixtureFile(t, filepath.Join(path, arrival), "unique unsaved ignored content")
				}
				if arrival == "open-handle" {
					var err error
					handle, err = os.Open(filepath.Join(path, ".git"))
					if err != nil {
						t.Fatal(err)
					}
					defer handle.Close()
				}
				if arrival == "cwd" {
					process := exec.Command("/bin/sleep", "20")
					process.Dir = path
					if err := process.Start(); err != nil {
						t.Fatal(err)
					}
					defer func() { _ = process.Process.Kill(); _ = process.Wait() }()
				}
				verdict := adapter.ProbeWorktreeContentActivity(ctx, path, options)
				if !verdict.Safe {
					return errors.New(verdict.Code + ": " + verdict.Detail)
				}
				return nil
			}}
			result, err := vcs.RemoveLinkedJudgedSalvagingContext(t.Context(), path, salvageRoot, time.Now(), opts)
			if calls != 1 {
				t.Fatalf("final post-archive probe calls=%d: %v", calls, err)
			}
			if arrival == "clean" {
				if err != nil || !result.Removed {
					t.Fatalf("own HEAD.lock wedged clean deletion: %+v %v", result, err)
				}
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatal("delivered tree remains")
				}
				return
			}
			if err == nil || result.Removed {
				t.Fatalf("late %s was removed: %+v %v", arrival, result, err)
			}
			if _, err := os.Stat(path); err != nil {
				t.Fatal("late ignored content/activity did not retain the tree")
			}
			if arrival == ".env" || arrival == "app.db" {
				data, err := os.ReadFile(filepath.Join(path, arrival))
				if err != nil || string(data) != "unique unsaved ignored content" {
					t.Fatalf("late ignored work lost: %q %v", data, err)
				}
			}
			data, err := os.ReadFile(filepath.Join(result.Bundle, "removed-artifacts", "agent-brief.md"))
			if err != nil || string(data) != "known artifact" {
				t.Fatalf("archived artifact lost: %q %v", data, err)
			}
		})
	}
}
