package darwinapfs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"hostctl/internal/storage/model"
	"hostctl/internal/vcs"
)

func TestIgnoredScratchSalvage(t *testing.T) {
	for _, tc := range []string{"scratch", "scratch-artifact", "cap-exact", "generated-over-cap", "aggregate-cap", "cap", "credential-different", "credential-identical", "late-file", "late-edit", "symlink", "fifo", "gate-failure"} {
		t.Run(tc, func(t *testing.T) {
			primary, tree := ignoredCopiesFixture(t)
			writeFixtureFile(t, filepath.Join(primary, ".git", "info", "exclude"), ".local/\nnode_modules/\n")
			scratch := filepath.Join(tree, ".local", "agent-tasks", "review", "request.json")
			if err := os.MkdirAll(filepath.Dir(scratch), 0700); err != nil {
				t.Fatal(err)
			}
			writeFixtureFile(t, scratch, "agent scratch payload")
			if err := os.MkdirAll(filepath.Join(tree, "node_modules", "dependency"), 0700); err != nil {
				t.Fatal(err)
			}
			writeFixtureFile(t, filepath.Join(tree, "node_modules", "dependency", "generated.js"), strings.Repeat("g", 4096))
			if tc == "credential-different" || tc == "credential-identical" {
				if err := os.MkdirAll(filepath.Join(tree, "app"), 0700); err != nil {
					t.Fatal(err)
				}
				writeFixtureFile(t, filepath.Join(tree, "app", ".dev.env"), "fixture-only")
				ref := "different fixture"
				if tc == "credential-identical" {
					ref = "fixture-only"
				}
				writeFixtureFile(t, filepath.Join(primary, "app", ".dev.env"), ref)
			}
			if tc == "symlink" || tc == "fifo" {
				if err := os.Remove(scratch); err != nil {
					t.Fatal(err)
				}
				var err error
				if tc == "symlink" {
					err = os.Symlink(filepath.Join(primary, "tracked.txt"), scratch)
				} else {
					err = syscall.Mkfifo(scratch, 0600)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			if tc == "generated-over-cap" {
				writeFixtureFile(t, filepath.Join(tree, ".local", "agent-tasks", "local.properties"), "sdk.dir=x\n")
			}
			if tc == "aggregate-cap" {
				writeFixtureFile(t, filepath.Join(filepath.Dir(scratch), "second.json"), "another scratch payload")
			}
			cap := int64(256 << 20)
			if tc == "cap-exact" || tc == "generated-over-cap" {
				cap = int64(len("agent scratch payload"))
			}
			if tc == "aggregate-cap" {
				cap = 30
			}
			if tc == "cap" {
				cap = 4
			}
			ctx := model.WithIgnoredSalvage(context.Background(), model.IgnoredSalvagePolicy{Enabled: true, MaxBytes: cap})
			files, err := CaptureNativeIgnoredSalvage(ctx, tree, true)
			blocked := tc == "cap" || tc == "aggregate-cap" || tc == "credential-different" || tc == "symlink" || tc == "fifo"
			if blocked {
				if err == nil {
					t.Fatal("unsafe content admitted")
				}
				// Even a stale pre-admitted plan must fail capture before removal.
				result, removeErr := vcs.RemoveLinkedJudgedSalvagingContext(ctx, tree, filepath.Join(filepath.Dir(tree), "salvage"), time.Now(), vcs.SalvageOptions{Remote: "origin", AllowDeliveredRemoval: true, CaptureIgnored: func(ctx context.Context, path string) (map[string][]byte, error) {
					return CaptureNativeIgnoredSalvage(ctx, path, true)
				}})
				if removeErr == nil || result.Removed || result.Bundle != "" {
					t.Fatalf("unsafe capture reached removal: %+v %v", result, removeErr)
				}
				if _, statErr := os.Stat(tree); statErr != nil {
					t.Fatal(statErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(files) != 1 || string(files[".local/agent-tasks/review/request.json"]) != "agent scratch payload" {
				t.Fatalf("unexpected archive payload set: %v", sortedKeys(files))
			}
			withArtifact := tc == "scratch-artifact" || tc == "late-file" || tc == "late-edit"
			if withArtifact {
				writeFixtureFile(t, filepath.Join(tree, "agent-brief.md"), "untracked artifact")
			}
			requireDarwinProbeTools(t)
			adapter := New()
			options := model.WorktreeSafetyOptions{Judged: true, IgnoredCopiesOfPrimary: true, SalvageIgnored: true, SalvageIgnoredMaxBytes: cap}
			opts := vcs.SalvageOptions{Remote: "origin", AllowDeliveredRemoval: true, IgnorableUntracked: []string{"agent-brief.md"}, CaptureIgnored: func(ctx context.Context, path string) (map[string][]byte, error) {
				return CaptureNativeIgnoredSalvage(model.WithIgnoredSalvage(ctx, model.IgnoredSalvagePolicy{Enabled: true, MaxBytes: cap}), path, true)
			}, BeforeRemove: func(ctx context.Context, path string) error {
				if tc == "gate-failure" {
					return fmt.Errorf("fixture archival follow-up failure")
				}
				v := adapter.ProbeWorktreeApplySafetyOptions(ctx, path, options)
				if !v.Safe {
					return fmt.Errorf("%s: %s", v.Code, v.Detail)
				}
				return nil
			}, FinalContentActivity: func(ctx context.Context, path string) error {
				if withArtifact {
					if _, err := os.Stat(filepath.Join(path, "agent-brief.md")); !os.IsNotExist(err) {
						t.Fatal("final gate ran before artifact archival")
					}
				}

				if tc == "late-file" {
					writeFixtureFile(t, filepath.Join(filepath.Dir(scratch), "late.txt"), "new draft")
				}
				if tc == "late-edit" {
					writeFixtureFile(t, scratch, "changed draft")
				}
				v := adapter.ProbeWorktreeContentActivity(ctx, path, options)
				if !v.Safe {
					return fmt.Errorf("%s: %s", v.Code, v.Detail)
				}
				return nil
			}}
			result, err := vcs.RemoveLinkedJudgedSalvagingContext(ctx, tree, filepath.Join(filepath.Dir(tree), "salvage"), time.Now(), opts)
			kept := tc == "late-file" || tc == "late-edit" || tc == "gate-failure"
			if kept {
				if err == nil || result.Removed {
					t.Fatalf("expected kept: %+v %v", result, err)
				}
			} else if err != nil || !result.Removed {
				t.Fatalf("expected removal: %+v %v", result, err)
			}
			_, statErr := os.Stat(tree)
			if kept && statErr != nil || !kept && !os.IsNotExist(statErr) {
				t.Fatalf("candidate existence: %v", statErr)
			}
			manifestBytes, err := os.ReadFile(filepath.Join(result.Bundle, "manifest.json"))
			if err != nil {
				t.Fatal(err)
			}
			var manifest vcs.SalvageManifest
			if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
				t.Fatal(err)
			}
			if len(manifest.Ignored) != 1 {
				t.Fatalf("ignored manifest: %+v", manifest.Ignored)
			}
			f := manifest.Ignored[0]
			data, err := os.ReadFile(filepath.Join(result.Bundle, "ignored", filepath.FromSlash(f.Path)))
			if err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256(data)
			if f.SHA256 != hex.EncodeToString(sum[:]) || f.Size != int64(len(data)) {
				t.Fatal("archive readback mismatch")
			}
		})
	}
}
func sortedKeys(files map[string][]byte) []string {
	var keys []string
	for key := range files {
		keys = append(keys, key)
	}
	return keys
}
