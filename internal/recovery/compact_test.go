package recovery

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hostctl/internal/vcs"
	"hostctl/internal/vcs/gittool"
)

var compactNames = []string{"node_modules"}

// compactNow is well past the fixture's 2026-10-15 salvage time.
var compactNow = time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)

// newCompactable extends the review fixture into what salvage writes for a
// dirty tree: a tracked modification and a deletion captured in a byte-exact
// tracked.patch, and one ignored, non-regenerable file copied under ignored/.
func newCompactable(t *testing.T) fixture {
	t.Helper()
	fx := newRecovery(t)
	if err := os.WriteFile(filepath.Join(fx.recovery, "feature.txt"), []byte("unique work, edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(fx.recovery, "package.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fx.recovery, ".gitignore"), []byte("node_modules/\n.env.local\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	secret := []byte("LOCAL=1\n")
	if err := os.WriteFile(filepath.Join(fx.recovery, ".env.local"), secret, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(gittool.Path, "-C", fx.recovery, "diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--diff-filter=d", "--binary", "HEAD", "--")
	patch, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fx.bundle, "tracked.patch"), patch, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(fx.bundle, "ignored"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fx.bundle, "ignored", ".env.local"), secret, 0o600); err != nil {
		t.Fatal(err)
	}
	rec, ok, err := readBundle(fx.bundle)
	if err != nil || !ok {
		t.Fatalf("fixture bundle unreadable: %v", err)
	}
	m := rec.Manifest
	m.PatchSHA256, m.PatchSize = sum(patch), int64(len(patch))
	m.Deleted = []string{"package.json"}
	m.Ignored = []vcs.SalvageFile{{Path: ".env.local", Size: int64(len(secret)), SHA256: sum(secret)}}
	data, _ := json.Marshal(m)
	if err := os.WriteFile(filepath.Join(fx.bundle, "manifest.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	return fx
}

func mustRecovery(t *testing.T, path string) Recovery {
	t.Helper()
	rec, ok, err := ReadRecovery(path)
	if err != nil || !ok {
		t.Fatalf("recovery unreadable: %v %v", ok, err)
	}
	return rec
}

func TestCompactRemovesProvablyCoveredRecovery(t *testing.T) {
	fx := newCompactable(t)
	git(t, fx.recovery, "checkout", "-q", "--detach")
	head := git(t, fx.recovery, "rev-parse", "HEAD")
	git(t, fx.repo, "branch", "-q", "-D", fx.branch)
	ctx := context.Background()
	if err := ProveLossless(ctx, mustRecovery(t, fx.recovery), compactNames, compactNow, 24*time.Hour); err != nil {
		t.Fatalf("covered recovery refused: %v", err)
	}
	if err := Compact(ctx, fx.recovery, compactNames, compactNow, 24*time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(fx.recovery); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("worktree still present: %v", err)
	}
	if strings.Contains(git(t, fx.repo, "worktree", "list"), fx.recovery) {
		t.Fatal("worktree still registered")
	}
	pin := "refs/hostctl/recovered/" + filepath.Base(fx.bundle)
	if got := git(t, fx.repo, "rev-parse", pin); got != head {
		t.Fatalf("pin %s = %s, want %s", pin, got, head)
	}
	for _, kept := range []string{vcs.RetainedRecoveryMarker, "manifest.json", "tracked.patch", filepath.Join("untracked", ".brief.md"), filepath.Join("ignored", ".env.local")} {
		if _, err := os.Lstat(filepath.Join(fx.bundle, kept)); err != nil {
			t.Fatalf("bundle lost %s: %v", kept, err)
		}
	}
	if _, ok, err := readBundle(fx.bundle); err != nil || ok {
		t.Fatalf("compacted bundle still enumerates as a recovery: %v %v", ok, err)
	}
	// The bundle restores the tree: the patch applies on the pinned HEAD.
	restored := filepath.Join(filepath.Dir(fx.repo), "restored")
	git(t, fx.repo, "worktree", "add", "-q", "--detach", restored, head)
	git(t, restored, "rm", "-q", "--", "package.json")
	git(t, restored, "apply", "--index", filepath.Join(fx.bundle, "tracked.patch"))
	if data, _ := os.ReadFile(filepath.Join(restored, "feature.txt")); string(data) != "unique work, edited\n" {
		t.Fatalf("restored feature.txt = %q", data)
	}
}

func TestCompactRefusesAnythingTheBundleDoesNotHold(t *testing.T) {
	for name, mutate := range map[string]func(t *testing.T, fx fixture){
		"tracked change after salvage": func(t *testing.T, fx fixture) {
			if err := os.WriteFile(filepath.Join(fx.recovery, "feature.txt"), []byte("later\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		},
		"new untracked file": func(t *testing.T, fx fixture) {
			if err := os.WriteFile(filepath.Join(fx.recovery, "notes.txt"), []byte("new\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		},
		"untracked file edited": func(t *testing.T, fx fixture) {
			if err := os.WriteFile(filepath.Join(fx.recovery, ".brief.md"), []byte("edited\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		},
		"ignored file edited": func(t *testing.T, fx fixture) {
			if err := os.WriteFile(filepath.Join(fx.recovery, ".env.local"), []byte("LOCAL=2\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"ignored file not in the bundle": func(t *testing.T, fx fixture) {
			// Ignored through info/exclude, so the tracked patch is unchanged.
			if err := os.WriteFile(filepath.Join(fx.repo, ".git", "info", "exclude"), []byte("scratch/\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(fx.recovery, "scratch"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(fx.recovery, "scratch", "data.bin"), []byte("only here\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		},
		"bundled patch damaged": func(t *testing.T, fx fixture) {
			if err := os.WriteFile(filepath.Join(fx.bundle, "tracked.patch"), []byte("garbage"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"bundled ignored copy missing": func(t *testing.T, fx fixture) {
			if err := os.Remove(filepath.Join(fx.bundle, "ignored", ".env.local")); err != nil {
				t.Fatal(err)
			}
		},
		"new commit": func(t *testing.T, fx fixture) {
			git(t, fx.recovery, "commit", "-q", "-am", "later commit")
		},
		"merge in progress": func(t *testing.T, fx fixture) {
			admin := git(t, fx.recovery, "rev-parse", "--absolute-git-dir")
			head := git(t, fx.recovery, "rev-parse", "HEAD")
			if err := os.WriteFile(filepath.Join(admin, "MERGE_HEAD"), []byte(head+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		},
		"per-worktree ref": func(t *testing.T, fx fixture) {
			git(t, fx.recovery, "update-ref", "refs/worktree/keep", "HEAD")
		},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newCompactable(t)
			mutate(t, fx)
			err := Compact(context.Background(), fx.recovery, compactNames, compactNow, 24*time.Hour)
			if err == nil {
				t.Fatal("compaction succeeded")
			}
			t.Log(err)
			if _, err := os.Lstat(fx.recovery); err != nil {
				t.Fatalf("recovery not kept: %v", err)
			}
		})
	}
}

func TestCompactIgnoresRegenerableArtifactsAndHonoursAge(t *testing.T) {
	fx := newCompactable(t)
	ctx := context.Background()
	rec := mustRecovery(t, fx.recovery)
	// node_modules holds bytes the bundle never copied; it is regenerable.
	if err := ProveLossless(ctx, rec, compactNames, compactNow, 24*time.Hour); err != nil {
		t.Fatalf("regenerable artifact blocked compaction: %v", err)
	}
	if err := ProveLossless(ctx, rec, nil, compactNow, 24*time.Hour); err == nil {
		t.Fatal("unprescribed node_modules was treated as covered")
	}
	young := time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC)
	if err := ProveLossless(ctx, rec, compactNames, young, 24*time.Hour); err == nil {
		t.Fatal("salvage younger than compact_after_hours was compacted")
	}
	if err := ProveLossless(ctx, rec, compactNames, compactNow, 0); err == nil {
		t.Fatal("compaction proceeded without a prescription")
	}
}
