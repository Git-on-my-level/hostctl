package vcs

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
)

func salvageFixture(t *testing.T) (root, repo string, run func(args ...string) string) {
	t.Helper()
	if _, err := os.Stat(gittool.Path); err != nil {
		t.Skipf("pinned Git is unavailable: %v", err)
	}
	root = t.TempDir()
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	repo = filepath.Join(root, "repo")
	if err := os.Mkdir(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	run = func(args ...string) string {
		t.Helper()
		identity := []string{"GIT_AUTHOR_NAME=hostctl", "GIT_AUTHOR_EMAIL=hostctl@example.invalid", "GIT_COMMITTER_NAME=hostctl", "GIT_COMMITTER_EMAIL=hostctl@example.invalid"}
		cmd := exec.Command(gittool.Path, args...)
		cmd.Env = append(os.Environ(), identity...)
		if len(args) > 4 && args[0] == "-C" && args[2] == "-c" && args[3] == "protocol.file.allow=always" && args[4] == "submodule" {
			cmd = submodulePorcelain(t, args[1], args[5:]...)
			cmd.Env = append(cmd.Env, identity...)
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return string(out)
	}
	run("-C", repo, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("build/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("-C", repo, "add", "tracked.txt", ".gitignore")
	run("-C", repo, "commit", "-qm", "initial")
	return root, repo, run
}

func TestSalvageReadRejectsUnsafePathsAndBudgets(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "safe"), []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("safe", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "dir"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("dir", filepath.Join(root, "parent")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "dir", "safe"), []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(root, "fifo"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"../safe", "dir/../safe", "/safe", "link", "parent/safe", "fifo", "dir", "missing"} {
		t.Run(rel, func(t *testing.T) {
			if got, err := readSalvageFile(context.Background(), root, rel, 2, nil); err == nil || got != nil {
				t.Fatalf("unsafe read accepted: length=%d err=%v", len(got), err)
			}
		})
	}
	if got, err := readSalvageFile(context.Background(), root, "safe", 1, nil); err == nil || got != nil {
		t.Fatalf("over-budget read accepted: length=%d err=%v", len(got), err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := readSalvageFile(ctx, root, "safe", 2, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled read: %v", err)
	}
}

func TestSalvageReadDetectsConcurrentGrowthAndReplacement(t *testing.T) {
	for _, change := range []string{"grow", "mode", "same-size-edit", "restored-mtime-edit", "replace", "parent-symlink", "cancel"} {
		t.Run(change, func(t *testing.T) {
			root := t.TempDir()
			parent := filepath.Join(root, "notes")
			if err := os.Mkdir(parent, 0o700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(parent, "draft")
			if err := os.WriteFile(path, []byte("ok"), 0o600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var descriptor *os.File
			got, err := readSalvageFile(ctx, root, "notes/draft", 16, func(f *os.File) error {
				switch change {
				case "grow":
					fd, err := syscall.Dup(int(f.Fd()))
					if err != nil {
						return err
					}
					descriptor = os.NewFile(uintptr(fd), "growth-probe")
					t.Cleanup(func() { descriptor.Close() })
					return os.Truncate(path, 10<<20)
				case "mode":
					return os.Chmod(path, 0o700)
				case "same-size-edit":
					if err := os.WriteFile(path, []byte("no"), 0o600); err != nil {
						return err
					}
					return os.Chtimes(path, time.Now(), time.Now().Add(time.Hour))
				case "restored-mtime-edit":
					before, err := f.Stat()
					if err != nil {
						return err
					}
					if err := os.WriteFile(path, []byte("no"), 0o600); err != nil {
						return err
					}
					return os.Chtimes(path, before.ModTime(), before.ModTime())
				case "replace":
					if err := os.Rename(path, path+"-old"); err != nil {
						return err
					}
					return os.WriteFile(path, []byte("ok"), 0o600)
				case "parent-symlink":
					if err := os.Rename(parent, parent+"-old"); err != nil {
						return err
					}
					return os.Symlink(parent+"-old", parent)
				case "cancel":
					cancel()
				}
				return nil
			})
			if err == nil || got != nil {
				t.Fatalf("changed read accepted: length=%d err=%v", len(got), err)
			}
			if change == "grow" {
				position, seekErr := descriptor.Seek(0, 1)
				if seekErr != nil || position != 3 {
					t.Fatalf("growth read exceeded snapshotted length+1: position=%d err=%v", position, seekErr)
				}
			}
		})
	}
}

func TestSalvageSyncFailuresAlwaysKeepTheWorktree(t *testing.T) {
	for _, failure := range []string{"file", "nested-directory", "staging-directory", "publication-directory", "ancestor-directory"} {
		t.Run(failure, func(t *testing.T) {
			root, repo, run := salvageFixture(t)
			dirty := filepath.Join(root, "dirty")
			run("-C", repo, "worktree", "add", "-q", dirty, "-b", "dirty")
			if err := os.MkdirAll(filepath.Join(dirty, "notes", "deep"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dirty, "notes", "deep", "draft"), []byte("unique"), 0o600); err != nil {
				t.Fatal(err)
			}
			salvageRoot := filepath.Join(root, "new-parent", "salvage")
			rootSyncs := 0
			failed := false
			result, err := removeLinkedJudgedSalvagingWithSync(context.Background(), dirty, salvageRoot, time.Now(), func(f *os.File) error {
				info, err := f.Stat()
				if err != nil {
					return err
				}
				if f.Name() == salvageRoot {
					rootSyncs++
				}
				fail := (failure == "file" && info.Mode().IsRegular()) ||
					(failure == "nested-directory" && info.IsDir() && filepath.Base(f.Name()) == "deep") ||
					(failure == "staging-directory" && info.IsDir() && strings.HasPrefix(filepath.Base(f.Name()), ".salvage-")) ||
					(failure == "publication-directory" && f.Name() == salvageRoot && rootSyncs == 2) ||
					(failure == "ancestor-directory" && f.Name() == filepath.Dir(salvageRoot))
				if fail {
					failed = true
					return errors.New("injected durability failure")
				}
				return f.Sync()
			}, SalvageOptions{})
			if !failed || err == nil || !strings.Contains(err.Error(), "worktree kept") {
				t.Fatalf("sync refusal: injected=%v result=%+v err=%v", failed, result, err)
			}
			if got, err := os.ReadFile(filepath.Join(dirty, "notes", "deep", "draft")); err != nil || string(got) != "unique" {
				t.Fatalf("source was not retained: err=%v", err)
			}
			if failure == "publication-directory" {
				if result.Bundle == "" {
					t.Fatal("already-published recovery bundle was not reported")
				}
				if _, err := os.Stat(filepath.Join(result.Bundle, "manifest.json")); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestSalvageRefusesDestinationInsideSourceOrThroughAnAlias(t *testing.T) {
	for _, alias := range []bool{false, true} {
		root, repo, run := salvageFixture(t)
		dirty := filepath.Join(root, "dirty")
		run("-C", repo, "worktree", "add", "-q", dirty, "-b", "dirty")
		if err := os.WriteFile(filepath.Join(dirty, "draft"), []byte("unique"), 0o600); err != nil {
			t.Fatal(err)
		}
		salvageRoot := filepath.Join(dirty, "recovery")
		if alias {
			link := filepath.Join(root, "alias")
			if err := os.Symlink(dirty, link); err != nil {
				t.Fatal(err)
			}
			salvageRoot = filepath.Join(link, "recovery")
		}
		if _, err := RemoveLinkedJudgedSalvagingContext(context.Background(), dirty, salvageRoot, time.Now(), SalvageOptions{}); err == nil {
			t.Fatal("unsafe destination was accepted")
		}
		if _, err := os.Stat(filepath.Join(dirty, "draft")); err != nil {
			t.Fatal("source was not kept")
		}
	}
}

func TestSalvageAndJudgedRemovalRefuseHiddenTrackedChanges(t *testing.T) {
	for _, flag := range []string{"--assume-unchanged", "--skip-worktree"} {
		t.Run(flag, func(t *testing.T) {
			root, repo, run := salvageFixture(t)
			dirty := filepath.Join(root, "dirty")
			run("-C", repo, "worktree", "add", "-q", dirty, "-b", "dirty")
			run("-C", dirty, "update-index", flag, "tracked.txt")
			if err := os.WriteFile(filepath.Join(dirty, "tracked.txt"), []byte("hidden unique edit\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if got := run("-C", dirty, "status", "--porcelain=v1"); strings.TrimSpace(got) != "" {
				t.Fatalf("fixture did not hide status: %q", got)
			}
			if _, err := RemoveLinkedJudgedSalvagingContext(context.Background(), dirty, filepath.Join(root, "salvage"), time.Now(), SalvageOptions{}); err == nil {
				t.Fatal("hidden change bypassed clean salvage fast-path")
			}
			if _, err := RemoveLinkedDeliveredContext(context.Background(), dirty, SalvageOptions{Remote: "origin"}); err == nil {
				t.Fatal("hidden change bypassed delivered remover")
			}
			if _, err := os.Stat(filepath.Join(dirty, "tracked.txt")); err != nil {
				t.Fatal("source was not kept")
			}
		})
	}
}

func TestSalvageDisablesExternalDiffAndTextconv(t *testing.T) {
	root, repo, run := salvageFixture(t)
	dirty := filepath.Join(root, "dirty")
	run("-C", repo, "worktree", "add", "-q", dirty, "-b", "dirty")
	run("-C", dirty, "config", "diff.external", "/usr/bin/true")
	run("-C", dirty, "config", "diff.hostctl.textconv", "/usr/bin/true")
	if err := os.WriteFile(filepath.Join(dirty, ".gitattributes"), []byte("tracked.txt diff=hostctl\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirty, "tracked.txt"), []byte("unique raw edit\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := RemoveLinkedJudgedSalvagingContext(context.Background(), dirty, filepath.Join(root, "salvage"), time.Now(), SalvageOptions{})
	if err != nil {
		t.Fatal(err)
	}
	patch, err := os.ReadFile(filepath.Join(result.Bundle, "tracked.patch"))
	if err != nil || !strings.Contains(string(patch), "+unique raw edit") {
		t.Fatalf("raw edit was not preserved: size=%d err=%v", len(patch), err)
	}
}

func TestSalvageAndJudgedRemovalKeepDistinctStagedContent(t *testing.T) {
	for _, working := range []string{"unstaged B\n", "base\n"} {
		root, repo, run := salvageFixture(t)
		dirty := filepath.Join(root, "dirty")
		run("-C", repo, "worktree", "add", "-q", dirty, "-b", "dirty")
		if err := os.WriteFile(filepath.Join(dirty, "tracked.txt"), []byte("staged A\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		run("-C", dirty, "add", "tracked.txt")
		if err := os.WriteFile(filepath.Join(dirty, "tracked.txt"), []byte(working), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := RemoveLinkedJudgedSalvagingContext(context.Background(), dirty, filepath.Join(root, "salvage"), time.Now(), SalvageOptions{}); err == nil || !strings.Contains(err.Error(), "staged") {
			t.Fatalf("distinct staged content was not refused: %v", err)
		}
		if _, err := RemoveLinkedDeliveredContext(context.Background(), dirty, SalvageOptions{Remote: "origin"}); err == nil {
			t.Fatal("distinct staged content bypassed delivered remover")
		}
		if got := run("-C", dirty, "show", ":tracked.txt"); got != "staged A\n" {
			t.Fatal("refusal changed the staged content")
		}
	}
}

func TestSalvageAndJudgedRemovalRefuseTrackedFiltersBeforeExecution(t *testing.T) {
	root, repo, run := salvageFixture(t)
	dirty := filepath.Join(root, "dirty")
	run("-C", repo, "worktree", "add", "-q", dirty, "-b", "dirty")
	if err := os.WriteFile(filepath.Join(dirty, ".gitattributes"), []byte("tracked.txt filter=discard\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(root, "filter-executed")
	// Git would execute this if a status/diff probe ran before attribute refusal.
	run("-C", dirty, "config", "filter.discard.clean", "touch "+marker)
	if err := os.WriteFile(filepath.Join(dirty, "tracked.txt"), []byte("unique raw edit\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := RemoveLinkedJudgedSalvagingContext(context.Background(), dirty, filepath.Join(root, "salvage"), time.Now(), SalvageOptions{}); err == nil || !strings.Contains(err.Error(), "filter") {
		t.Fatalf("tracked filter was not refused: %v", err)
	}
	if _, err := RemoveLinkedDeliveredContext(context.Background(), dirty, SalvageOptions{Remote: "origin"}); err == nil {
		t.Fatal("tracked filter bypassed delivered remover")
	}
	if _, err := os.Lstat(marker); !os.IsNotExist(err) {
		t.Fatalf("configured filter executed during preservation admission: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dirty, "tracked.txt")); err != nil {
		t.Fatal("source was not retained")
	}
}

func TestSalvageDisablesFSMonitorAndKeepsNativeGitStdoutSeparate(t *testing.T) {
	root, repo, run := salvageFixture(t)
	dirty := filepath.Join(root, "dirty")
	run("-C", repo, "worktree", "add", "-q", dirty, "-b", "dirty")
	marker := filepath.Join(root, "fsmonitor-executed")
	monitor := filepath.Join(root, "monitor")
	if err := os.WriteFile(monitor, []byte("#!/bin/sh\ntouch '"+marker+"'\nprintf 'clock\\000'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	run("-C", dirty, "config", "core.fsmonitor", monitor)
	if err := os.WriteFile(filepath.Join(dirty, "tracked.txt"), []byte("edit\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_TRACE", "1")
	bundle, _, err := salvageWithSync(context.Background(), dirty, filepath.Join(root, "salvage"), time.Now(), (*os.File).Sync, SalvageOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(marker); !os.IsNotExist(err) {
		t.Fatalf("configured fsmonitor executed: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(bundle, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest SalvageManifest
	if err := json.Unmarshal(raw, &manifest); err != nil || len(manifest.Head) != 40 {
		t.Fatalf("Git diagnostics contaminated archive metadata: %v", err)
	}
}

func TestSalvagePreservesUniqueContentThenRemovesTheTree(t *testing.T) {
	root, repo, run := salvageFixture(t)
	dirty := filepath.Join(root, "dirty")
	run("-C", repo, "worktree", "add", "-q", dirty, "-b", "dirty")
	if err := os.WriteFile(filepath.Join(dirty, "tracked.txt"), []byte("local edit\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dirty, "notes"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirty, "notes", "plan.md"), []byte("unfinished thought\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dirty, "build"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirty, "build", "out.bin"), []byte("generated"), 0o600); err != nil {
		t.Fatal(err)
	}
	salvageRoot := filepath.Join(root, "salvage")
	result, err := RemoveLinkedJudgedSalvagingContext(context.Background(), dirty, salvageRoot, time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC), SalvageOptions{})
	if err != nil {
		t.Fatalf("salvaging removal failed: %v", err)
	}
	if _, err := os.Lstat(dirty); !os.IsNotExist(err) {
		t.Fatalf("worktree still exists after salvaging removal: %v", err)
	}
	if filepath.Dir(result.Bundle) != salvageRoot || !strings.HasPrefix(filepath.Base(result.Bundle), "dirty-") {
		t.Fatalf("bundle location = %q", result.Bundle)
	}
	raw, err := os.ReadFile(filepath.Join(result.Bundle, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m SalvageManifest
	if err := json.Unmarshal(raw, &m); err != nil || m.Schema != SalvageSchema || m.Branch != "dirty" || len(m.Untracked) != 1 || m.Untracked[0].Path != "notes/plan.md" {
		t.Fatalf("manifest = %+v, %v", m, err)
	}
	// Ignored generated output is not unique content and is not bundled.
	if _, err := os.Stat(filepath.Join(result.Bundle, "untracked", "build")); !os.IsNotExist(err) {
		t.Fatalf("ignored build output was bundled: %v", err)
	}
	// The bundle restores the work: the patch applies to a fresh checkout of
	// the recorded HEAD and reproduces the edit.
	restored := filepath.Join(root, "restored")
	run("-C", repo, "worktree", "add", "-q", "--detach", restored, m.Head)
	run("-C", restored, "apply", "--index", filepath.Join(result.Bundle, "tracked.patch"))
	if got, _ := os.ReadFile(filepath.Join(restored, "tracked.txt")); string(got) != "local edit\n" {
		t.Fatalf("restored tracked.txt = %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(result.Bundle, "untracked", "notes", "plan.md")); string(got) != "unfinished thought\n" {
		t.Fatalf("bundled untracked file = %q", got)
	}
	leftovers, _ := filepath.Glob(filepath.Join(salvageRoot, ".salvage-*"))
	if len(leftovers) != 0 {
		t.Fatalf("temporary bundle directories left behind: %v", leftovers)
	}
}

func TestSalvageRefusesOversizedContentAndKeepsTheTree(t *testing.T) {
	root, repo, run := salvageFixture(t)
	big := filepath.Join(root, "big")
	run("-C", repo, "worktree", "add", "-q", big, "-b", "big")
	f, err := os.Create(filepath.Join(big, "huge.dat"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(MaxSalvageBytes + 1); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := os.WriteFile(filepath.Join(big, "tracked.txt"), []byte("edit\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	salvageRoot := filepath.Join(root, "salvage")
	if _, err := RemoveLinkedJudgedSalvagingContext(context.Background(), big, salvageRoot, time.Now(), SalvageOptions{}); err == nil || !strings.Contains(err.Error(), "worktree kept") {
		t.Fatalf("oversized salvage = %v", err)
	}
	if _, err := os.Stat(filepath.Join(big, "tracked.txt")); err != nil {
		t.Fatal("tree was removed although salvage failed")
	}
	entries, _ := os.ReadDir(salvageRoot)
	if len(entries) != 0 {
		t.Fatalf("a failed salvage left a bundle: %v", entries)
	}
}

func TestSalvageOfACleanTreeRetainsARegisteredRecovery(t *testing.T) {
	root, repo, run := salvageFixture(t)
	clean := filepath.Join(root, "clean")
	run("-C", repo, "worktree", "add", "-q", clean, "-b", "clean")
	salvageRoot := filepath.Join(root, "salvage")
	result, err := RemoveLinkedJudgedSalvagingContext(context.Background(), clean, salvageRoot, time.Now(), SalvageOptions{})
	if err != nil || result.Bundle == "" {
		t.Fatalf("clean tree: bundle=%q err=%v", result.Bundle, err)
	}
	if _, err := os.Lstat(clean); !os.IsNotExist(err) {
		t.Fatalf("clean tree still exists: %v", err)
	}
	if registered, err := IsRegisteredLinkedContext(context.Background(), filepath.Join(result.Bundle, "worktree")); err != nil || !registered {
		t.Fatalf("recovery not registered: %v %v", registered, err)
	}
}

func TestSalvageFinalGateAndRecaptureFailuresKeepSource(t *testing.T) {
	for _, kind := range []string{"active_cwd", "new_claim", "new_untracked", "new_detached_commit", "timeout"} {
		t.Run(kind, func(t *testing.T) {
			root, repo, run := salvageFixture(t)
			path := filepath.Join(root, "tree")
			run("-C", repo, "worktree", "add", "-q", "--detach", path)
			err := os.WriteFile(filepath.Join(path, "agent-brief.md"), []byte("artifact"), 0600)
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			opts := SalvageOptions{BeforeRemove: func(ctx context.Context, candidate string) error {
				calls++
				// The callback must run after durable bundle publication, not before IO.
				entries, err := os.ReadDir(filepath.Join(root, "salvage"))
				if err != nil || len(entries) != 1 {
					t.Fatal("final gates preceded salvage publication")
				}
				switch kind {
				case "active_cwd", "new_claim":
					return errors.New(kind + " observed after salvage")
				case "timeout":
					return context.DeadlineExceeded
				case "new_untracked":
					return os.WriteFile(filepath.Join(candidate, "new-source.go"), []byte("unique source"), 0600)
				case "new_detached_commit":
					run("-C", candidate, "commit", "--allow-empty", "-qm", "late detached commit")
				}
				return nil
			}}
			result, err := RemoveLinkedJudgedSalvagingContext(context.Background(), path, filepath.Join(root, "salvage"), time.Now(), opts)
			if err == nil || calls != 1 || result.Bundle == "" {
				t.Fatalf("late gate/content change accepted: %s %+v %v calls=%d", kind, result, err, calls)
			}
			if registered, err := IsRegisteredLinkedContext(context.Background(), path); err != nil || !registered {
				t.Fatalf("source lost: %v %v", registered, err)
			}
		})
	}
}

func TestWritesAfterFinalRecaptureSurviveInRegisteredRecovery(t *testing.T) {
	for _, kind := range []string{"new_untracked", "new_detached_commit", "open_descriptor"} {
		t.Run(kind, func(t *testing.T) {
			root, repo, run := salvageFixture(t)
			path := filepath.Join(root, "tree")
			run("-C", repo, "worktree", "add", "-q", "--detach", path)
			if err := os.WriteFile(filepath.Join(path, "agent-brief.md"), []byte("artifact"), 0600); err != nil {
				t.Fatal(err)
			}
			var descriptor *os.File
			var lateHead string
			opts := SalvageOptions{beforeMove: func(candidate string) error {
				switch kind {
				case "new_untracked":
					return os.WriteFile(filepath.Join(candidate, "new-source.go"), []byte("unique late source"), 0600)
				case "new_detached_commit":
					run("-C", candidate, "commit", "--allow-empty", "-qm", "late detached commit")
					lateHead = strings.TrimSpace(run("-C", candidate, "rev-parse", "HEAD"))
				case "open_descriptor":
					var err error
					descriptor, err = os.OpenFile(filepath.Join(candidate, "agent-brief.md"), os.O_WRONLY|os.O_APPEND, 0600)
					return err
				}
				return nil
			}}
			result, err := RemoveLinkedJudgedSalvagingContext(context.Background(), path, filepath.Join(root, "salvage"), time.Now(), opts)
			if err != nil {
				t.Fatal(err)
			}
			recovery := filepath.Join(result.Bundle, "worktree")
			if registered, err := IsRegisteredLinkedContext(context.Background(), recovery); err != nil || !registered {
				t.Fatalf("recovery not rooted: %v %v", registered, err)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatal("active path not reclaimed")
			}
			switch kind {
			case "new_untracked":
				data, err := os.ReadFile(filepath.Join(recovery, "new-source.go"))
				if err != nil || string(data) != "unique late source" {
					t.Fatalf("late file lost: %q %v", data, err)
				}
			case "new_detached_commit":
				run("-C", repo, "reflog", "expire", "--expire=now", "--all")
				run("-C", repo, "gc", "--prune=now")
				if head := strings.TrimSpace(run("-C", recovery, "rev-parse", "HEAD")); head != lateHead {
					t.Fatalf("late detached head lost: %s want %s", head, lateHead)
				}
				run("-C", repo, "cat-file", "-e", lateHead+"^{commit}")
			case "open_descriptor":
				if _, err := descriptor.WriteString(" late write"); err != nil {
					t.Fatal(err)
				}
				descriptor.Close()
				data, err := os.ReadFile(filepath.Join(recovery, "agent-brief.md"))
				if err != nil || string(data) != "artifact late write" {
					t.Fatalf("open writer's bytes lost: %q %v", data, err)
				}
			}
		})
	}
}

func TestProcessEnteringAfterRecaptureCanWriteInRetainedTree(t *testing.T) {
	root, repo, run := salvageFixture(t)
	path := filepath.Join(root, "tree")
	run("-C", repo, "worktree", "add", "-q", "--detach", path)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var child *exec.Cmd
	var input io.WriteCloser
	opts := SalvageOptions{beforeMove: func(candidate string) error {
		child = exec.CommandContext(ctx, "/bin/sh", "-c", "printf 'ready\\n'; read release; printf 'unique process work' > process.txt")
		child.Dir = candidate
		var err error
		input, err = child.StdinPipe()
		if err != nil {
			return err
		}
		output, err := child.StdoutPipe()
		if err != nil {
			return err
		}
		if err := child.Start(); err != nil {
			return err
		}
		t.Cleanup(func() {
			if child.Process != nil {
				child.Process.Kill()
			}
		})
		ready, err := bufio.NewReader(output).ReadString('\n')
		if err != nil {
			return err
		}
		if ready != "ready\n" {
			return errors.New("writer did not enter candidate")
		}
		return nil
	}}
	result, err := RemoveLinkedJudgedSalvagingContext(ctx, path, filepath.Join(root, "salvage"), time.Now(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := input.Write([]byte("release\n")); err != nil {
		t.Fatal(err)
	}
	input.Close()
	if err := child.Wait(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(result.Bundle, "worktree", "process.txt"))
	if err != nil || string(data) != "unique process work" {
		t.Fatalf("late process write lost: %q %v", data, err)
	}
}

func TestRecaptureDetectsSubstitutionOfEmptyUntrackedFiles(t *testing.T) {
	root, repo, run := salvageFixture(t)
	path := filepath.Join(root, "tree")
	run("-C", repo, "worktree", "add", "-q", "--detach", path)
	old := filepath.Join(path, "old.marker")
	if err := os.WriteFile(old, nil, 0600); err != nil {
		t.Fatal(err)
	}
	opts := SalvageOptions{BeforeRemove: func(context.Context, string) error {
		if err := os.Remove(old); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(path, "unique-empty-source.go"), nil, 0600)
	}}
	if _, err := RemoveLinkedJudgedSalvagingContext(context.Background(), path, filepath.Join(root, "salvage"), time.Now(), opts); err == nil {
		t.Fatal("changed empty-file path set passed recapture")
	}
	if _, err := os.Stat(filepath.Join(path, "unique-empty-source.go")); err != nil {
		t.Fatal("empty source work lost")
	}
}

func TestIgnoredSalvagePublicationFailureKeepsTree(t *testing.T) {
	for _, corrupt := range []bool{false, true} {
		t.Run(map[bool]string{false: "sync", true: "readback"}[corrupt], func(t *testing.T) {
			root, repo, run := salvageFixture(t)
			tree := filepath.Join(root, "ignored-tree")
			run("-C", repo, "worktree", "add", "-q", tree, "-b", "ignored-tree")
			opts := SalvageOptions{CaptureIgnored: func(context.Context, string) (map[string][]byte, error) {
				return map[string][]byte{"scratch.txt": []byte("preserve this")}, nil
			}}
			syncFile := func(f *os.File) error {
				if strings.Contains(filepath.ToSlash(f.Name()), "/ignored/") {
					if !corrupt {
						return errors.New("fixture ignored-file sync failure")
					}
					if err := os.WriteFile(f.Name(), []byte("corrupt"), 0600); err != nil {
						return err
					}
				}
				return f.Sync()
			}
			result, err := removeLinkedJudgedSalvagingWithSync(t.Context(), tree, filepath.Join(root, "salvage"), time.Now(), syncFile, opts)
			if err == nil || result.Removed {
				t.Fatalf("failed archive allowed removal: %+v %v", result, err)
			}
			if _, err := os.Stat(tree); err != nil {
				t.Fatal("tree lost on archive failure")
			}
		})
	}
}

func TestSalvageSeparatesDeletedPathsAndRestoresThem(t *testing.T) {
	for _, staged := range []bool{false, true} {
		t.Run(map[bool]string{false: "unstaged", true: "staged"}[staged], func(t *testing.T) {
			root, repo, run := salvageFixture(t)
			deleted := []string{"big.txt", "deleted ' [one]\nfile.txt"}
			large := bytes.Repeat([]byte("source line\n"), 500000)
			for _, rel := range deleted {
				if err := os.WriteFile(filepath.Join(repo, rel), large, 0600); err != nil {
					t.Fatal(err)
				}
			}
			run("-C", repo, "add", ".")
			run("-C", repo, "commit", "-qm", "large deletion bases")
			for _, rel := range deleted {
				if staged {
					run("--literal-pathspecs", "-C", repo, "rm", "--", rel)
				} else if err := os.Remove(filepath.Join(repo, rel)); err != nil {
					t.Fatal(err)
				}
			}

			// A file-to-directory replacement needs deletions applied before additions.
			if err := os.Mkdir(filepath.Join(repo, deleted[0]), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(repo, deleted[0], "child"), []byte("replacement"), 0600); err != nil {
				t.Fatal(err)
			}
			if staged {
				run("-C", repo, "add", "big.txt/child")
			}
			if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("local edit\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := CheckSalvageContentContext(context.Background(), repo); err != nil {
				t.Fatal(err)
			}
			c, err := captureLocalContent(context.Background(), repo)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(c.deleted, deleted) || len(c.patch) > 1024 {
				t.Fatalf("deletions=%q patch size=%d", c.deleted, len(c.patch))
			}
			// Only the deletion set changes: restoring HEAD bytes adds no patch.
			run("--literal-pathspecs", "-C", repo, "restore", "--source=HEAD", "--staged", "--worktree", "--", deleted[1])
			changed, err := captureLocalContent(context.Background(), repo)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(c.patch, changed.patch) || c.equal(changed) {
				t.Fatal("recapture ignored changed deletion set")
			}
			if staged {
				run("--literal-pathspecs", "-C", repo, "rm", "--", deleted[1])
			} else if err := os.Remove(filepath.Join(repo, deleted[1])); err != nil {
				t.Fatal(err)
			}
			bundleRoot := filepath.Join(root, "salvage")
			if err := os.Mkdir(bundleRoot, 0700); err != nil {
				t.Fatal(err)
			}
			bundle, _, err := salvageWithSync(context.Background(), repo, bundleRoot, time.Now(), (*os.File).Sync, SalvageOptions{})
			if err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(filepath.Join(bundle, "manifest.json"))
			if err != nil {
				t.Fatal(err)
			}
			var m SalvageManifest
			if err := json.Unmarshal(raw, &m); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(m.Deleted, deleted) {
				t.Fatalf("manifest deletions=%q", m.Deleted)
			}
			_, script, ok := strings.Cut(m.Restore, "absolute destination:\n")
			if !ok {
				t.Fatal("missing restore command")
			}
			restored := filepath.Join(root, "restored")
			cmd := exec.Command("/bin/sh", "-c", strings.ReplaceAll(script, "<dir>", salvageShellQuote(restored)))
			cmd.Dir = bundle
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("restore: %v %s", err, out)
			}
			if got, err := os.ReadFile(filepath.Join(restored, deleted[0], "child")); err != nil || string(got) != "replacement" {
				t.Fatalf("replacement not restored: %q %v", got, err)
			}
			for _, rel := range deleted[1:] {
				if _, err := os.Lstat(filepath.Join(restored, rel)); !os.IsNotExist(err) {
					t.Fatalf("deleted path restored: %q %v", rel, err)
				}
			}
			if got, err := os.ReadFile(filepath.Join(restored, "tracked.txt")); err != nil || string(got) != "local edit\n" {
				t.Fatalf("edit not restored: %q %v", got, err)
			}
		})
	}
}

func TestMarshalSalvageManifestEnforcesCapAndTrailingNewline(t *testing.T) {
	manifest := SalvageManifest{
		Schema:    SalvageSchema,
		Worktree:  "/tmp/wt",
		Head:      strings.Repeat("a", 40),
		CreatedAt: "2026-10-15T00:00:00Z",
		Untracked: []SalvageFile{},
		Restore:   "restore",
	}
	encoded, err := marshalSalvageManifest(manifest, MaxManifestBytes)
	if err != nil {
		t.Fatalf("marshalSalvageManifest failed for small manifest: %v", err)
	}
	if len(encoded) == 0 || encoded[len(encoded)-1] != '\n' {
		t.Fatalf("manifest missing trailing newline: %q", encoded)
	}
	// Enforcing a tighter cap than the encoded payload must fail closed with
	// errSalvageByteLimit so salvage can never emit an unreadable manifest.
	if _, err := marshalSalvageManifest(manifest, int64(len(encoded)-1)); !errors.Is(err, errSalvageByteLimit) {
		t.Fatalf("oversized manifest error = %v, want errSalvageByteLimit", err)
	}
}
