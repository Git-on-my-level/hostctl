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

	"github.com/Git-on-my-level/hostctl/internal/vcs"
	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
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
	if err := ProveCompaction(ctx, mustRecovery(t, fx.recovery), compactNames, compactNow, 24*time.Hour, false); err != nil {
		t.Fatalf("covered recovery refused: %v", err)
	}
	if err := Compact(ctx, fx.recovery, compactNames, compactNow, 24*time.Hour, false, nil); err != nil {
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
			err := Compact(context.Background(), fx.recovery, compactNames, compactNow, 24*time.Hour, false, nil)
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
	if err := ProveCompaction(ctx, rec, compactNames, compactNow, 24*time.Hour, false); err != nil {
		t.Fatalf("regenerable artifact blocked compaction: %v", err)
	}
	if err := ProveCompaction(ctx, rec, nil, compactNow, 24*time.Hour, false); err == nil {
		t.Fatal("unprescribed node_modules was treated as covered")
	}
	young := time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC)
	if err := ProveCompaction(ctx, rec, compactNames, young, 24*time.Hour, false); err == nil {
		t.Fatal("salvage younger than compact_after_hours was compacted")
	}
	if err := ProveCompaction(ctx, rec, compactNames, compactNow, 0, false); err == nil {
		t.Fatal("compaction proceeded without a prescription")
	}
}

// A commit only the worktree's HEAD reflog reaches is pinned before the
// reflog is discarded with the worktree.
func TestCompactPinsReflogOnlyCommits(t *testing.T) {
	fx := newCompactable(t)
	git(t, fx.recovery, "stash", "-q")
	if err := os.WriteFile(filepath.Join(fx.recovery, "later.txt"), []byte("later\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, fx.recovery, "add", "later.txt")
	git(t, fx.recovery, "commit", "-q", "-m", "reflog only")
	orphan := git(t, fx.recovery, "rev-parse", "HEAD")
	git(t, fx.recovery, "reset", "-q", "--hard", "HEAD~1")
	git(t, fx.recovery, "stash", "pop", "-q")
	tips, err := reflogOnlyCommits(context.Background(), fx.recovery)
	if err != nil || len(tips) != 1 || tips[0] != orphan {
		t.Fatalf("reflog-only commits = %v %v, want [%s]", tips, err, orphan)
	}
	if err := Compact(context.Background(), fx.recovery, compactNames, compactNow, 24*time.Hour, false, nil); err != nil {
		t.Fatal(err)
	}
	pin := "refs/hostctl/recovered-reflog/" + filepath.Base(fx.bundle) + "/" + orphan
	if got := git(t, fx.repo, "rev-parse", pin); got != orphan {
		t.Fatalf("pin %s = %s", pin, got)
	}
	if _, err := os.Lstat(filepath.Join(fx.bundle, CompactingName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("quarantine left behind: %v", err)
	}
}

func TestCompactRefusesWhatABundleCannotRestore(t *testing.T) {
	t.Run("executable untracked file", func(t *testing.T) {
		fx := newCompactable(t)
		if err := os.Chmod(filepath.Join(fx.recovery, ".brief.md"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := Compact(context.Background(), fx.recovery, compactNames, compactNow, 24*time.Hour, false, nil); err == nil || !strings.Contains(err.Error(), "executable") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("executable ignored file", func(t *testing.T) {
		fx := newCompactable(t)
		if err := os.Chmod(filepath.Join(fx.recovery, ".env.local"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := Compact(context.Background(), fx.recovery, compactNames, compactNow, 24*time.Hour, false, nil); err == nil || !strings.Contains(err.Error(), "executable") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("duplicate manifest path hides an uncaptured file", func(t *testing.T) {
		fx := newCompactable(t)
		if err := os.WriteFile(filepath.Join(fx.recovery, "b.txt"), []byte("b\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		rec := mustRecovery(t, fx.recovery)
		rec.Manifest.Untracked = append(rec.Manifest.Untracked, rec.Manifest.Untracked[0])
		data, _ := json.Marshal(rec.Manifest)
		if err := os.WriteFile(filepath.Join(fx.bundle, "manifest.json"), data, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := Compact(context.Background(), fx.recovery, compactNames, compactNow, 24*time.Hour, false, nil); err == nil || !strings.Contains(err.Error(), "twice") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestRefuseChangedSubmodules(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(base, "sub")
	super := filepath.Join(base, "super")
	for _, dir := range []string{sub, super} {
		git(t, base, "init", "-q", "-b", "main", dir)
		git(t, dir, "commit", "-q", "--allow-empty", "-m", "base")
	}
	if err := os.WriteFile(filepath.Join(sub, "f.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, sub, "add", "f.txt")
	git(t, sub, "commit", "-q", "-m", "file")
	git(t, super, "-c", "protocol.file.allow=always", "submodule", "add", "-q", sub, "mod")
	git(t, super, "commit", "-q", "-m", "add submodule")
	ctx := context.Background()
	if err := refuseChangedSubmodules(ctx, super); err != nil {
		t.Fatalf("clean submodule refused: %v", err)
	}
	if err := os.WriteFile(filepath.Join(super, "mod", "f.txt"), []byte("edited inside\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := refuseChangedSubmodules(ctx, super); err == nil {
		t.Fatal("modified submodule content accepted")
	}
	git(t, filepath.Join(super, "mod"), "checkout", "-q", "--", "f.txt")
	if err := os.WriteFile(filepath.Join(super, "mod", "new.txt"), []byte("untracked inside\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := refuseChangedSubmodules(ctx, super); err == nil {
		t.Fatal("untracked submodule content accepted")
	}
}

// A write that lands after the first proof is caught by the proof on the
// quarantined tree, and the tree is moved back intact with the write.
func TestCompactMovesBackWhenTheQuarantineProofFails(t *testing.T) {
	fx := newCompactable(t)
	afterQuarantine = func(quarantine string) {
		if err := os.WriteFile(filepath.Join(quarantine, "late.txt"), []byte("late\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	defer func() { afterQuarantine = nil }()
	err := Compact(context.Background(), fx.recovery, compactNames, compactNow, 24*time.Hour, false, nil)
	if err == nil || !strings.Contains(err.Error(), "changed during compaction") {
		t.Fatalf("err = %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(fx.recovery, "late.txt")); err != nil || string(data) != "late\n" {
		t.Fatalf("late write not kept in the restored tree: %q %v", data, err)
	}
	if _, err := os.Lstat(filepath.Join(fx.bundle, CompactingName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("quarantine left behind: %v", err)
	}
	if !strings.Contains(git(t, fx.repo, "worktree", "list"), fx.recovery) {
		t.Fatal("restored tree is not registered at its recovery path")
	}
	if _, ok, err := ReadRecovery(fx.recovery); err != nil || !ok {
		t.Fatalf("restored tree is not a recovery again: %v %v", ok, err)
	}
}

// The pre-removal hook (apply's open-handle probe) runs on the quarantined
// tree; a refusal moves the tree back intact.
func TestCompactBeforeRemoveRefusalMovesTreeBack(t *testing.T) {
	fx := newCompactable(t)
	var probed string
	err := Compact(context.Background(), fx.recovery, compactNames, compactNow, 24*time.Hour, false, func(path string) error {
		probed = path
		return errors.New("open_handle_present")
	})
	if err == nil || !strings.Contains(err.Error(), "in use") {
		t.Fatalf("err = %v", err)
	}
	if probed != filepath.Join(fx.bundle, CompactingName) {
		t.Fatalf("probe ran on %q, want the quarantine", probed)
	}
	if _, ok, err := ReadRecovery(fx.recovery); err != nil || !ok {
		t.Fatalf("tree not restored as a recovery: %v %v", ok, err)
	}
}

// An interrupted compaction is never an expirable patch bundle nor silently
// skipped: expiry refuses it and enumeration counts it as malformed.
func TestInterruptedCompactionIsProtected(t *testing.T) {
	fx := newCompactable(t)
	common := git(t, fx.recovery, "rev-parse", "--path-format=absolute", "--git-common-dir")
	git(t, fx.repo, "--git-dir", common, "worktree", "move", fx.recovery, filepath.Join(fx.bundle, CompactingName))
	if err := vcs.CheckRetainedRecoveryWithContext(context.Background(), fx.bundle, vcs.RecoveryCheck{ExpireBundle: true}); err == nil {
		t.Fatal("bundle with an interrupted compaction may expire")
	}
	recs, malformed, err := Enumerate(context.Background(), filepath.Dir(fx.bundle))
	if err != nil || len(recs) != 0 || malformed != 1 {
		t.Fatalf("enumerate = %v malformed=%d err=%v", recs, malformed, err)
	}
}

func TestProofRefusesTreesWithSubmodules(t *testing.T) {
	fx := newCompactable(t)
	if err := os.WriteFile(filepath.Join(fx.repo, ".git", "info", "exclude"), []byte(".gitmodules\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fx.recovery, ".gitmodules"), []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	err := ProveCompaction(context.Background(), mustRecovery(t, fx.recovery), compactNames, compactNow, 24*time.Hour, false)
	if err == nil || !strings.Contains(err.Error(), "submodules") {
		t.Fatalf("err = %v", err)
	}
}

func TestCompactRollsBackQuarantineWhenContextCanceledAfterQuarantine(t *testing.T) {
	fx := newCompactable(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	afterQuarantine = func(string) {
		cancel()
	}
	defer func() { afterQuarantine = nil }()

	err := Compact(ctx, fx.recovery, compactNames, compactNow, 24*time.Hour, false, nil)
	if err == nil {
		t.Fatal("compaction succeeded with canceled context")
	}
	if _, statErr := os.Lstat(filepath.Join(fx.bundle, CompactingName)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("quarantine was stranded after cancellation: %v", statErr)
	}
	if _, ok, readErr := ReadRecovery(fx.recovery); readErr != nil || !ok {
		t.Fatalf("recovery was not restored after cancellation: ok=%v err=%v", ok, readErr)
	}
}
