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
	for _, tc := range []string{"scratch", "scratch-artifact", "cap-exact", "generated-over-cap", "aggregate-cap", "cap", "credential-different", "credential-identical", "late-file", "late-edit", "late-hardlink", "symlink", "fifo", "sparse", "hardlink", "gate-failure"} {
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
			writeFixtureFile(t, filepath.Join(tree, "node_modules", "dependency", "generated.js"), strings.Repeat("g", 16384))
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
			scratchInfo, err := os.Lstat(scratch)
			if err != nil {
				t.Fatal(err)
			}
			allocated := scratchInfo.Sys().(*syscall.Stat_t).Blocks * 512
			if scratchInfo.Mode().IsRegular() && allocated < scratchInfo.Size() {
				t.Fatal("ordinary fixture unexpectedly sparse")
			}
			if tc == "hardlink" {
				if err := os.Link(scratch, filepath.Join(filepath.Dir(tree), "scratch-alias")); err != nil {
					t.Fatal(err)
				}
			}
			if tc == "sparse" {
				if err := os.Truncate(scratch, 64<<10); err != nil {
					t.Fatal(err)
				}
				info, err := os.Lstat(scratch)
				if err != nil {
					t.Fatal(err)
				}
				if info.Sys().(*syscall.Stat_t).Blocks*512 >= info.Size() {
					t.Fatal("fixture did not create a sparse file")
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
				cap = allocated
			}
			if tc == "aggregate-cap" {
				cap = allocated
			}
			if tc == "cap" {
				cap = allocated - 1
				if cap < scratchInfo.Size() {
					t.Fatal("cap fixture must fit logical bytes but exceed allocated-byte cap")
				}
			}
			ctx := model.WithIgnoredSalvage(context.Background(), model.IgnoredSalvagePolicy{Enabled: true, MaxBytes: cap})
			files, err := CaptureNativeIgnoredSalvage(ctx, tree, true)
			blocked := tc == "cap" || tc == "aggregate-cap" || tc == "credential-different" || tc == "symlink" || tc == "fifo" || tc == "sparse" || tc == "hardlink"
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
			withArtifact := tc == "scratch-artifact" || tc == "late-file" || tc == "late-edit" || tc == "late-hardlink"
			if withArtifact {
				writeFixtureFile(t, filepath.Join(tree, "agent-brief.md"), "untracked artifact")
			}
			requireDarwinProbeTools(t)
			adapter := New()
			adapter.ApplyRunner = ignoredSalvageDiagnosticRunner{t}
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
				if tc == "late-hardlink" {
					if err := os.Link(scratch, filepath.Join(filepath.Dir(tree), "late-alias")); err != nil {
						t.Fatal(err)
					}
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
			kept := tc == "late-file" || tc == "late-edit" || tc == "late-hardlink" || tc == "gate-failure"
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
func TestIgnoredSalvageUnboundOpenIsPartialAndAbsenceStaysAllowlist(t *testing.T) {
	root := t.TempDir()
	writeFixtureFile(t, filepath.Join(root, "note.txt"), "draft")
	policy := model.IgnoredSalvagePolicy{Enabled: true, MaxBytes: 1 << 20}
	parent, cancel := context.WithCancel(context.Background())
	cancel()
	failure := safeApply()
	cancelled := model.WithIgnoredSalvage(parent, policy)
	if salvageAllowance(cancelled, root, nil, nil, &failure)("note.txt") || failure.Safe || failure.Code != "credential_probe_partial" {
		t.Fatalf("cancelled settle admitted or looked like an allowlist miss: %+v", failure)
	}
	liveFailure := safeApply()
	live := model.WithIgnoredSalvage(context.Background(), policy)
	if !salvageAllowance(live, root, nil, nil, &liveFailure)("note.txt") || !liveFailure.Safe {
		t.Fatalf("quiescent file refused: %+v", liveFailure)
	}
	absent := safeApply()
	if salvageAllowance(live, root, nil, nil, &absent)("missing.txt") || absent.Safe || absent.Code != "ignored_content_not_allowlisted" {
		t.Fatalf("absent file: %+v", absent)
	}
}

func sortedKeys(files map[string][]byte) []string {
	var keys []string
	for key := range files {
		keys = append(keys, key)
	}
	return keys
}

// Preserve native probe behavior and identify the actual holder when a live
// host process races a fixture. Output contains lsof metadata, never file bytes.
type ignoredSalvageDiagnosticRunner struct{ t *testing.T }

func (r ignoredSalvageDiagnosticRunner) Run(ctx context.Context, name string, args ...string) (ApplyProbeOutput, error) {
	out, err := (ExecApplyProbeRunner{}).Run(ctx, name, args...)
	if name == lsofPath && len(out.Stdout) != 0 {
		r.t.Logf("native fixture handles: %q", out.Stdout)
	}
	return out, err
}
