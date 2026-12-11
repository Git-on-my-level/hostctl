package vcs

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Git-on-my-level/hostctl/internal/removalrefusal"
	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
)

// fixedIdentity pins author, committer and dates so fixture commit ids are
// deterministic, including commits a rebase replays.
var fixedIdentity = []string{"GIT_AUTHOR_NAME=hostctl", "GIT_AUTHOR_EMAIL=hostctl@example.invalid", "GIT_COMMITTER_NAME=hostctl", "GIT_COMMITTER_EMAIL=hostctl@example.invalid", "GIT_AUTHOR_DATE=2026-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2026-01-01T00:00:00Z"}

type submoduleFixture struct {
	root, main, tree, admin, subOrigin string
	run                                func(dir string, args ...string) string
}

func (fx submoduleFixture) sub() string     { return filepath.Join(fx.tree, "sub") }
func (fx submoduleFixture) modules() string { return filepath.Join(fx.admin, "modules") }

// newSubmoduleFixture builds a pushed superproject with one submodule "sub"
// (itself holding a submodule "leaf" when nested) and a detached linked
// worktree at its delivered default tip with every submodule populated.
func newSubmoduleFixture(t *testing.T, nested bool) submoduleFixture {
	t.Helper()
	if _, err := os.Stat(gittool.Path); err != nil {
		t.Skipf("pinned Git is unavailable: %v", err)
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	run := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command(gittool.Path, append([]string{"-c", "protocol.file.allow=always", "-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), fixedIdentity...)
		if len(args) > 0 && args[0] == "submodule" {
			cmd = submodulePorcelain(t, dir, args[1:]...)
			cmd.Env = append(cmd.Env, fixedIdentity...)
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git -C %s %v: %v\n%s", dir, args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	seed := func(name string, add func(dir string)) string {
		bare := filepath.Join(root, name+".git")
		run(root, "init", "-q", "--bare", "-b", "main", bare)
		work := filepath.Join(root, name+"-seed")
		run(root, "clone", "-q", bare, work)
		if err := os.WriteFile(filepath.Join(work, "file.txt"), []byte(name+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		run(work, "add", "file.txt")
		run(work, "commit", "-qm", name+" one")
		if err := os.WriteFile(filepath.Join(work, "file.txt"), []byte(name+" two\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		run(work, "commit", "-qam", name+" two")
		if add != nil {
			add(work)
		}
		run(work, "push", "-q", "origin", "main")
		return bare
	}
	subOrigin := ""
	if nested {
		leaf := seed("leaf", nil)
		subOrigin = seed("lib", func(work string) {
			run(work, "submodule", "add", "-q", leaf, "leaf")
			run(work, "commit", "-qm", "add leaf")
		})
	} else {
		subOrigin = seed("lib", nil)
	}
	origin := filepath.Join(root, "origin.git")
	run(root, "init", "-q", "--bare", "-b", "main", origin)
	main := filepath.Join(root, "main")
	run(root, "clone", "-q", origin, main)
	run(main, "commit", "--allow-empty", "-qm", "one")
	run(main, "submodule", "add", "-q", subOrigin, "sub")
	run(main, "commit", "-qm", "add sub")
	run(main, "push", "-q", "origin", "main")
	tree := filepath.Join(root, "tree")
	run(main, "worktree", "add", "-q", "--detach", tree, "main")
	run(tree, "submodule", "update", "-q", "--init", "--recursive")
	admin := filepath.Join(main, ".git", "worktrees", "tree")
	if _, err := os.Stat(filepath.Join(admin, "modules", "sub")); err != nil {
		t.Fatalf("fixture has no per-worktree module store: %v", err)
	}
	return submoduleFixture{root: root, main: main, tree: tree, admin: admin, subOrigin: subOrigin, run: run}
}

// unpushedSubmoduleCommit records a submodule commit no remote holds in a
// delivered superproject commit, so only the submodule's remotes decide.
func unpushedSubmoduleCommit(t *testing.T, fx submoduleFixture) {
	t.Helper()
	writeFile(t, filepath.Join(fx.sub(), "file.txt"), "local only\n")
	fx.run(fx.sub(), "commit", "-qam", "unpushed")
	// A branch, so any repository cloned from the module advertises it.
	fx.run(fx.sub(), "branch", "-q", "keep")
	fx.run(fx.tree, "add", "sub")
	fx.run(fx.tree, "commit", "-qm", "record unpushed submodule commit")
	fx.run(fx.tree, "push", "-q", "origin", "HEAD:refs/heads/record")
}

// snapshotPaths records every path and its type below the given roots, so a
// refusal can be shown to have changed nothing on disk.
func snapshotPaths(t *testing.T, roots ...string) []string {
	t.Helper()
	var paths []string
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			paths = append(paths, path+"|"+entry.Type().String())
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return paths
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDeliveredRemovalReleasesOnlyRegenerableSubmodules(t *testing.T) {
	for _, tc := range []struct {
		name    string
		nested  bool
		setup   func(t *testing.T, fx submoduleFixture)
		removed bool
		// reason is the release proof's refusal for a kept tree.
		reason string
		// check asserts the specific state a refusal must have preserved.
		check func(t *testing.T, fx submoduleFixture)
	}{
		{name: "clean pushed submodule", removed: true},
		{name: "modified tracked file", reason: "superproject has changes", setup: func(t *testing.T, fx submoduleFixture) {
			writeFile(t, filepath.Join(fx.sub(), "file.txt"), "unsaved edit\n")
		}, check: func(t *testing.T, fx submoduleFixture) {
			if data, err := os.ReadFile(filepath.Join(fx.sub(), "file.txt")); err != nil || string(data) != "unsaved edit\n" {
				t.Fatalf("modified submodule file lost: %q %v", data, err)
			}
		}},
		{name: "staged change", reason: "superproject has changes", setup: func(t *testing.T, fx submoduleFixture) {
			writeFile(t, filepath.Join(fx.sub(), "file.txt"), "staged edit\n")
			fx.run(fx.sub(), "add", "file.txt")
		}},
		{name: "untracked file", reason: "superproject has changes", setup: func(t *testing.T, fx submoduleFixture) {
			writeFile(t, filepath.Join(fx.sub(), "notes.txt"), "unique notes\n")
		}, check: func(t *testing.T, fx submoduleFixture) {
			if _, err := os.Stat(filepath.Join(fx.sub(), "notes.txt")); err != nil {
				t.Fatalf("untracked submodule file lost: %v", err)
			}
		}},
		{name: "ignored file no gate examined", reason: "staged, modified, untracked or ignored files", setup: func(t *testing.T, fx submoduleFixture) {
			writeFile(t, filepath.Join(fx.modules(), "sub", "info", "exclude"), ".env\n")
			writeFile(t, filepath.Join(fx.sub(), ".env"), "TOKEN=unique\n")
		}},
		{name: "unpushed commit recorded by the gitlink", reason: "reachable locally but from no advertised branch or tag", setup: func(t *testing.T, fx submoduleFixture) {
			writeFile(t, filepath.Join(fx.sub(), "file.txt"), "local only\n")
			fx.run(fx.sub(), "commit", "-qam", "unpushed")
			fx.run(fx.tree, "add", "sub")
			fx.run(fx.tree, "commit", "-qm", "record unpushed submodule commit")
			// The superproject commit is delivered; only the submodule's is not.
			fx.run(fx.tree, "push", "-q", "origin", "HEAD:refs/heads/record")
		}},
		{name: "pushed commit recorded by the gitlink", removed: true, setup: func(t *testing.T, fx submoduleFixture) {
			writeFile(t, filepath.Join(fx.sub(), "file.txt"), "pushed\n")
			fx.run(fx.sub(), "commit", "-qam", "pushed")
			fx.run(fx.sub(), "push", "-q", "origin", "HEAD:refs/heads/feature")
			fx.run(fx.tree, "add", "sub")
			fx.run(fx.tree, "commit", "-qm", "record pushed submodule commit")
			fx.run(fx.tree, "push", "-q", "origin", "HEAD:refs/heads/record")
		}},
		{name: "unpushed local branch not checked out", reason: "reachable locally but from no advertised branch or tag", setup: func(t *testing.T, fx submoduleFixture) {
			head := fx.run(fx.sub(), "rev-parse", "HEAD")
			fx.run(fx.sub(), "checkout", "-q", "-b", "side")
			writeFile(t, filepath.Join(fx.sub(), "file.txt"), "side work\n")
			fx.run(fx.sub(), "commit", "-qam", "side work")
			fx.run(fx.sub(), "checkout", "-q", "--detach", head)
		}},
		{name: "stash", reason: "reachable locally but from no advertised branch or tag", setup: func(t *testing.T, fx submoduleFixture) {
			writeFile(t, filepath.Join(fx.sub(), "file.txt"), "stashed\n")
			fx.run(fx.sub(), "stash", "-q")
		}},
		{name: "older stash entry only in the stash reflog", reason: "reachable locally but from no advertised branch or tag", setup: func(t *testing.T, fx submoduleFixture) {
			writeFile(t, filepath.Join(fx.sub(), "file.txt"), "first stash\n")
			fx.run(fx.sub(), "stash", "-q")
			writeFile(t, filepath.Join(fx.sub(), "file.txt"), "second stash\n")
			fx.run(fx.sub(), "stash", "-q")
			// Point refs/stash at a pushed commit; both stashes remain in its reflog.
			fx.run(fx.sub(), "update-ref", "--no-deref", "refs/stash", "HEAD")
		}},
		{name: "commit only in the HEAD reflog", reason: "reachable locally but from no advertised branch or tag", setup: func(t *testing.T, fx submoduleFixture) {
			head := fx.run(fx.sub(), "rev-parse", "HEAD")
			writeFile(t, filepath.Join(fx.sub(), "file.txt"), "abandoned\n")
			fx.run(fx.sub(), "commit", "-qam", "abandoned")
			fx.run(fx.sub(), "checkout", "-q", "--detach", head)
		}},
		{name: "commit only in an unborn HEAD reflog", reason: "reachable locally but from no advertised branch or tag", setup: func(t *testing.T, fx submoduleFixture) {
			writeFile(t, filepath.Join(fx.sub(), "file.txt"), "orphan only\n")
			fx.run(fx.sub(), "commit", "-qam", "orphan only")
			fx.run(fx.sub(), "checkout", "-q", "--orphan", "fresh")
			// No branch names that commit. Dropping the index leaves an
			// unpopulated module that only logs/HEAD still records.
			module := filepath.Join(fx.modules(), "sub")
			if err := os.Remove(filepath.Join(module, "index")); err != nil {
				t.Fatal(err)
			}
			fx.run(fx.tree, "submodule", "deinit", "-q", "-f", "sub")
		}},
		{name: "unborn HEAD whose reflog is advertised", removed: true, setup: func(t *testing.T, fx submoduleFixture) {
			fx.run(fx.sub(), "checkout", "-q", "--orphan", "fresh")
			module := filepath.Join(fx.modules(), "sub")
			if err := os.Remove(filepath.Join(module, "index")); err != nil {
				t.Fatal(err)
			}
			fx.run(fx.tree, "submodule", "deinit", "-q", "-f", "sub")
		}},
		{name: "stale remote-tracking ref is not trusted", reason: "reachable locally but from no advertised branch or tag", setup: func(t *testing.T, fx submoduleFixture) {
			head := fx.run(fx.sub(), "rev-parse", "HEAD")
			fx.run(fx.sub(), "checkout", "-q", "-b", "feature")
			writeFile(t, filepath.Join(fx.sub(), "file.txt"), "feature\n")
			fx.run(fx.sub(), "commit", "-qam", "feature")
			fx.run(fx.sub(), "push", "-q", "origin", "feature")
			fx.run(fx.sub(), "checkout", "-q", "--detach", head)
			fx.run(fx.sub(), "branch", "-q", "-D", "feature")
			// The remote drops the branch; the local tracking ref still names it.
			fx.run(fx.root, "--git-dir", fx.subOrigin, "update-ref", "-d", "refs/heads/feature")
			fx.run(fx.sub(), "rev-parse", "--verify", "refs/remotes/origin/feature")
		}},
		// Each remote below advertises the unpushed commit but is deleted
		// with the worktree, or cannot be located, so it vouches for nothing.
		{name: "remote is the module repository itself", reason: "reachable locally but from no advertised branch or tag", setup: func(t *testing.T, fx submoduleFixture) {
			unpushedSubmoduleCommit(t, fx)
			fx.run(fx.sub(), "remote", "set-url", "origin", filepath.Join(fx.modules(), "sub"))
		}},
		{name: "remote is a bare mirror inside the module store", reason: "reachable locally but from no advertised branch or tag", setup: func(t *testing.T, fx submoduleFixture) {
			unpushedSubmoduleCommit(t, fx)
			mirror := filepath.Join(fx.modules(), "sub", "mirror.git")
			fx.run(fx.root, "clone", "-q", "--bare", filepath.Join(fx.modules(), "sub"), mirror)
			fx.run(fx.sub(), "remote", "set-url", "origin", mirror)
		}},
		{name: "remote is a bare repository under the worktree", reason: "reachable locally but from no advertised branch or tag", setup: func(t *testing.T, fx submoduleFixture) {
			unpushedSubmoduleCommit(t, fx)
			mirror := filepath.Join(fx.tree, "vendor-mirror.git")
			fx.run(fx.root, "clone", "-q", "--bare", filepath.Join(fx.modules(), "sub"), mirror)
			writeFile(t, filepath.Join(fx.main, ".git", "info", "exclude"), "vendor-mirror.git/\n")
			fx.run(fx.sub(), "remote", "set-url", "origin", "file://"+mirror)
		}},
		{name: "remote is a relative path", reason: "reachable locally but from no advertised branch or tag", setup: func(t *testing.T, fx submoduleFixture) {
			unpushedSubmoduleCommit(t, fx)
			mirror := filepath.Join(fx.root, "relative-mirror.git")
			fx.run(fx.root, "clone", "-q", "--bare", filepath.Join(fx.modules(), "sub"), mirror)
			fx.run(fx.sub(), "remote", "set-url", "origin", "../../relative-mirror.git")
		}},
		{name: "remote uses an unknown transport helper", reason: "reachable locally but from no advertised branch or tag", setup: func(t *testing.T, fx submoduleFixture) {
			unpushedSubmoduleCommit(t, fx)
			fx.run(fx.sub(), "remote", "set-url", "origin", "snapshot://x/y")
		}},
		{name: "remote routed through a vcs helper", reason: "reachable locally but from no advertised branch or tag", setup: func(t *testing.T, fx submoduleFixture) {
			unpushedSubmoduleCommit(t, fx)
			mirror := filepath.Join(fx.root, "helper-mirror.git")
			fx.run(fx.root, "clone", "-q", "--bare", filepath.Join(fx.modules(), "sub"), mirror)
			fx.run(fx.sub(), "remote", "set-url", "origin", "file://"+mirror)
			fx.run(fx.sub(), "config", "remote.origin.vcs", "snapshot")
		}},
		{name: "external local file remote holding the commit", removed: true, setup: func(t *testing.T, fx submoduleFixture) {
			unpushedSubmoduleCommit(t, fx)
			mirror := filepath.Join(fx.root, "external-mirror.git")
			fx.run(fx.root, "clone", "-q", "--bare", filepath.Join(fx.modules(), "sub"), mirror)
			fx.run(fx.sub(), "remote", "set-url", "origin", "file://"+mirror)
		}},
		{name: "nested clean", nested: true, removed: true},
		{name: "nested dirty", reason: "superproject has changes", nested: true, setup: func(t *testing.T, fx submoduleFixture) {
			writeFile(t, filepath.Join(fx.sub(), "leaf", "file.txt"), "nested edit\n")
		}, check: func(t *testing.T, fx submoduleFixture) {
			if data, err := os.ReadFile(filepath.Join(fx.sub(), "leaf", "file.txt")); err != nil || string(data) != "nested edit\n" {
				t.Fatalf("nested edit lost: %q %v", data, err)
			}
		}},
		{name: "nested untracked only", reason: "superproject has changes", nested: true, setup: func(t *testing.T, fx submoduleFixture) {
			writeFile(t, filepath.Join(fx.sub(), "leaf", "nested-notes.txt"), "nested notes\n")
		}},
		{name: "deinit leftover module store", removed: true, setup: func(t *testing.T, fx submoduleFixture) {
			fx.run(fx.tree, "submodule", "deinit", "-q", "sub")
		}},
		{name: "deinit leftover with a staged blob", reason: "its index differs from its HEAD", setup: func(t *testing.T, fx submoduleFixture) {
			writeFile(t, filepath.Join(fx.sub(), "file.txt"), "staged then deinit\n")
			fx.run(fx.sub(), "add", "file.txt")
			fx.run(fx.tree, "submodule", "deinit", "-q", "-f", "sub")
		}},
		{name: "module paused mid-rebase", reason: "paused or in progress (rebase-merge)", setup: func(t *testing.T, fx submoduleFixture) {
			// Fixed dates make the replayed commit byte-identical, so the
			// submodule HEAD still matches the gitlink and only the paused
			// rebase can refuse.
			cmd := exec.Command(gittool.Path, "-C", fx.sub(), "rebase", "--exec", "false", "HEAD~1")
			cmd.Env = append(os.Environ(), fixedIdentity...)
			_ = cmd.Run()
			if _, err := os.Stat(filepath.Join(fx.modules(), "sub", "rebase-merge")); err != nil {
				t.Fatalf("fixture rebase did not pause: %v", err)
			}
		}},
		{name: "symlink planted in the module store", reason: "symlink in per-worktree submodule store", setup: func(t *testing.T, fx submoduleFixture) {
			outside := filepath.Join(fx.root, "outside")
			writeFile(t, filepath.Join(outside, "keep.txt"), "must survive\n")
			if err := os.Symlink(outside, filepath.Join(fx.modules(), "sub", "planted")); err != nil {
				t.Fatal(err)
			}
		}, check: func(t *testing.T, fx submoduleFixture) {
			if _, err := os.Stat(filepath.Join(fx.root, "outside", "keep.txt")); err != nil {
				t.Fatalf("symlink target touched: %v", err)
			}
		}},
		{name: "stray file in the module namespace", reason: "not a Git directory", setup: func(t *testing.T, fx submoduleFixture) {
			writeFile(t, filepath.Join(fx.modules(), "notes.txt"), "not a module\n")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newSubmoduleFixture(t, tc.nested)
			if tc.setup != nil {
				tc.setup(t, fx)
			}
			before := snapshotPaths(t, fx.tree, fx.admin)
			sharedConfig, err := os.ReadFile(filepath.Join(fx.main, ".git", "config"))
			if err != nil {
				t.Fatal(err)
			}
			if !tc.removed {
				// The helper's own proof refuses, independent of earlier gates.
				_, err := PrepareSubmoduleReleaseContext(t.Context(), fx.tree)
				if err == nil {
					t.Fatal("submodule release proof passed")
				}
				if !strings.Contains(err.Error(), tc.reason) {
					t.Fatalf("proof refused for another reason, want %q: %v", tc.reason, err)
				}
			}
			result, err := RemoveLinkedDeliveredContext(t.Context(), fx.tree, SalvageOptions{Remote: "origin"})
			if tc.removed {
				if err != nil || !result.Removed {
					t.Fatalf("regenerable submodules kept the tree: %+v %v", result, err)
				}
				for _, gone := range []string{fx.tree, fx.admin} {
					if _, err := os.Lstat(gone); !errors.Is(err, fs.ErrNotExist) {
						t.Fatalf("%s remains: %v", gone, err)
					}
				}
				// Release never deinits: the configuration shared with the
				// primary checkout, and its submodule registration, is unchanged.
				if after, err := os.ReadFile(filepath.Join(fx.main, ".git", "config")); err != nil || string(after) != string(sharedConfig) {
					t.Fatalf("shared repository configuration changed: %v\n%s", err, after)
				}
				if _, err := os.Stat(filepath.Join(fx.main, ".git", "modules", "sub")); err != nil {
					t.Fatalf("primary checkout's module repository touched: %v", err)
				}
				return
			}
			if err == nil || result.Removed {
				t.Fatalf("unique submodule state was removed: %+v %v", result, err)
			}
			if after := snapshotPaths(t, fx.tree, fx.admin); !slices.Equal(before, after) {
				t.Fatalf("refusal changed the tree or its administrative state")
			}
			if _, err := os.Stat(filepath.Join(fx.modules(), "sub")); err != nil {
				t.Fatalf("module repository lost: %v", err)
			}
			if code := removalrefusal.Code(err); code == "submodule_release_incomplete" || code == "git_worktree_remove_refused_after_submodule_release" {
				t.Fatalf("refusal reports a release that must not have begun: %s %v", code, err)
			}
			if tc.check != nil {
				tc.check(t, fx)
			}
		})
	}
}

func TestSubmoduleReleaseRefusalKeepsTheNativeCode(t *testing.T) {
	fx := newSubmoduleFixture(t, false)
	writeFile(t, filepath.Join(fx.modules(), "sub", "info", "exclude"), "scratch/\n")
	writeFile(t, filepath.Join(fx.sub(), "scratch", "cache"), "ignored\n")
	_, err := RemoveLinkedDeliveredContext(t.Context(), fx.tree, SalvageOptions{Remote: "origin"})
	var native *NativeRemovalError
	if !errors.As(err, &native) || removalrefusal.Code(err) != "git_worktree_remove_refused" {
		t.Fatalf("withheld release changed the refusal: %s %v", removalrefusal.Code(err), err)
	}
	for _, want := range []string{gitSubmoduleRefusal, "submodule release withheld, nothing changed", "ignored files"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal lacks %q: %v", want, err)
		}
	}
}

func TestSubmoduleReleaseNeverTouchesAPrimaryCheckout(t *testing.T) {
	fx := newSubmoduleFixture(t, false)
	before := snapshotPaths(t, filepath.Join(fx.main, ".git", "modules"), filepath.Join(fx.main, "sub"))
	if _, err := PrepareSubmoduleReleaseContext(t.Context(), fx.main); err == nil || !strings.Contains(err.Error(), "not a linked worktree") {
		t.Fatalf("primary checkout was accepted: %v", err)
	}
	if after := snapshotPaths(t, filepath.Join(fx.main, ".git", "modules"), filepath.Join(fx.main, "sub")); !slices.Equal(before, after) {
		t.Fatal("primary checkout's submodule state changed")
	}
}

func TestSubmoduleReleaseRechecksBeforeActing(t *testing.T) {
	fx := newSubmoduleFixture(t, false)
	release, err := PrepareSubmoduleReleaseContext(t.Context(), fx.tree)
	if err != nil {
		t.Fatal(err)
	}
	// Work arriving after the proof is caught by the offline re-proof.
	writeFile(t, filepath.Join(fx.sub(), "late.txt"), "late work\n")
	mutated, err := release.Release(t.Context())
	if err == nil || mutated {
		t.Fatalf("release acted on a stale proof: %v %v", mutated, err)
	}
	if _, err := os.Stat(filepath.Join(fx.sub(), ".git")); err != nil {
		t.Fatalf("submodule link removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(fx.sub(), "late.txt")); err != nil {
		t.Fatalf("late work lost: %v", err)
	}
	// A remote added after the live read is never consulted offline.
	if err := os.Remove(filepath.Join(fx.sub(), "late.txt")); err != nil {
		t.Fatal(err)
	}
	fx.run(fx.sub(), "remote", "add", "other", fx.subOrigin)
	if mutated, err := release.Release(t.Context()); err == nil || mutated || !strings.Contains(err.Error(), "remote configuration changed") {
		t.Fatalf("release ignored a changed remote configuration: %v %v", mutated, err)
	}
}

func TestNonSubmoduleRefusalSkipsRelease(t *testing.T) {
	for _, withSubmodule := range []bool{false, true} {
		name := "plain"
		if withSubmodule {
			name = "with submodule"
		}
		t.Run(name, func(t *testing.T) {
			fx := newSubmoduleFixture(t, false)
			tree := fx.tree
			if !withSubmodule {
				tree = filepath.Join(fx.root, "plain")
				fx.run(fx.main, "worktree", "add", "-q", "--detach", tree, "main~1")
				fx.run(tree, "push", "-q", "origin", "HEAD:refs/heads/plain")
			}
			opts := SalvageOptions{Remote: "origin", beforeRemove: func(path string) error {
				return os.WriteFile(filepath.Join(path, "arrived.txt"), []byte("unique\n"), 0o600)
			}}
			_, err := RemoveLinkedDeliveredContext(t.Context(), tree, opts)
			if removalrefusal.Code(err) != "git_worktree_remove_refused" {
				t.Fatalf("native refusal code changed: %s %v", removalrefusal.Code(err), err)
			}
			if _, statErr := os.Stat(filepath.Join(tree, "arrived.txt")); statErr != nil {
				t.Fatalf("arriving work lost: %v", statErr)
			}
			if withSubmodule {
				// Git reports the submodule refusal first; the proof then
				// refuses on the superproject's own change.
				if !strings.Contains(err.Error(), "superproject has changes") {
					t.Fatalf("dirty superproject passed the release proof: %v", err)
				}
				if _, statErr := os.Stat(filepath.Join(fx.modules(), "sub")); statErr != nil {
					t.Fatalf("module repository lost: %v", statErr)
				}
				return
			}
			if strings.Contains(err.Error(), "submodule") {
				t.Fatalf("release ran for a non-submodule refusal: %v", err)
			}
		})
	}
}

func TestIsSubmoduleRefusal(t *testing.T) {
	exitWith := func(code string) error {
		err := exec.Command("/bin/sh", "-c", "exit "+code).Run()
		if err == nil {
			t.Fatal("fixture exit succeeded")
		}
		return err
	}
	exit128, exit1 := exitWith("128"), exitWith("1")
	for _, tc := range []struct {
		name   string
		output string
		err    error
		want   bool
	}{
		{"exact refusal", gitSubmoduleRefusal + "\n", exit128, true},
		{"after a warning", "warning: something\n" + gitSubmoduleRefusal + "\n", exit128, true},
		{"trailing carriage return", gitSubmoduleRefusal + "\r\n", exit128, true},
		{"dirty tree refusal", "fatal: '/x' contains modified or untracked files, use --force to delete it\n", exit128, false},
		{"locked refusal", "fatal: cannot remove a locked working tree;\n", exit128, false},
		{"wrong exit status", gitSubmoduleRefusal + "\n", exit1, false},
		{"not an exit", gitSubmoduleRefusal + "\n", errors.New("deadline"), false},
		{"nil error", gitSubmoduleRefusal + "\n", nil, false},
		{"embedded in another line", "error: " + gitSubmoduleRefusal + " (quoted)\n", exit128, false},
		{"translated", "fatal: les arbres de travail contenant des sous-modules ne peuvent pas être déplacés ou supprimés\n", exit128, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsSubmoduleRefusal([]byte(tc.output), tc.err); got != tc.want {
				t.Fatalf("IsSubmoduleRefusal = %v, want %v", got, tc.want)
			}
		})
	}
}

// The per-checkout status layer stands on its own: it refuses each kind of
// local change even where the superproject's status would not be consulted.
func TestSubmoduleCheckoutProofRefusesLocalChanges(t *testing.T) {
	for name, change := range map[string]func(t *testing.T, fx submoduleFixture){
		"modified": func(t *testing.T, fx submoduleFixture) {
			writeFile(t, filepath.Join(fx.sub(), "file.txt"), "edit\n")
		},
		"staged": func(t *testing.T, fx submoduleFixture) {
			writeFile(t, filepath.Join(fx.sub(), "file.txt"), "staged\n")
			fx.run(fx.sub(), "add", "file.txt")
		},
		"untracked": func(t *testing.T, fx submoduleFixture) {
			writeFile(t, filepath.Join(fx.sub(), "notes.txt"), "notes\n")
		},
		"hidden by skip-worktree": func(t *testing.T, fx submoduleFixture) {
			fx.run(fx.sub(), "update-index", "--skip-worktree", "file.txt")
			writeFile(t, filepath.Join(fx.sub(), "file.txt"), "hidden edit\n")
		},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newSubmoduleFixture(t, false)
			release, err := PrepareSubmoduleReleaseContext(t.Context(), fx.tree)
			if err != nil {
				t.Fatal(err)
			}
			change(t, fx)
			module := filepath.Join(fx.modules(), "sub")
			probe := &SubmoduleRelease{remotes: release.remotes, offline: true}
			if err := probe.proveModule(t.Context(), module, fx.sub()); err == nil {
				t.Fatal("checkout proof passed a local change")
			}
		})
	}
}

func TestSubmoduleReleaseIncompleteKeepsItsOwnPersistentCode(t *testing.T) {
	// A transient inner code (a traversal limit) cannot downgrade a release
	// that already began deleting.
	err := submoduleReleaseIncomplete(fmt.Errorf("walk: %w", removalrefusal.New("measurement_limit", "limit")))
	var native *NativeRemovalError
	if !errors.As(err, &native) || removalrefusal.Code(err) != "submodule_release_incomplete" || removalrefusal.Transient(removalrefusal.Code(err)) {
		t.Fatalf("incomplete release lost its code: %s %v", removalrefusal.Code(err), err)
	}
}

// A claim or other host gate arriving while the submodule proof reads its
// remotes is caught: the host gates run after the proof, and a refusal there
// leaves every submodule and the tree exactly as they were.
func TestHostGatesFollowTheSubmoduleProof(t *testing.T) {
	fx := newSubmoduleFixture(t, false)
	before := snapshotPaths(t, fx.tree, fx.admin)
	claimed, proved := false, false
	opts := SalvageOptions{Remote: "origin",
		afterSubmoduleProof: func(string) error {
			proved, claimed = true, true
			return nil
		},
		BeforeRemove: func(context.Context, string) error {
			if !proved {
				t.Fatal("host gates ran before the submodule proof")
			}
			if claimed {
				return removalrefusal.New("active_claim_claimed", "claimed during the proof window")
			}
			return nil
		},
	}
	result, err := RemoveLinkedDeliveredContext(t.Context(), fx.tree, opts)
	if err == nil || result.Removed || removalrefusal.Code(err) != "active_claim_claimed" {
		t.Fatalf("claim acquired during the proof was not honoured: %+v %s %v", result, removalrefusal.Code(err), err)
	}
	if after := snapshotPaths(t, fx.tree, fx.admin); !slices.Equal(before, after) {
		t.Fatal("refused removal changed the tree or its administrative state")
	}
}

func TestRemoteOutlivesRemovalClassifiesTransports(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	tree, admin, outside := filepath.Join(root, "tree"), filepath.Join(root, "repo", ".git", "worktrees", "tree"), filepath.Join(root, "mirror.git")
	for _, dir := range []string{filepath.Join(tree, "vendor.git"), filepath.Join(admin, "modules", "sub"), outside} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r := &SubmoduleRelease{root: tree, admin: admin}
	for url, want := range map[string]bool{
		"https://example.invalid/org/lib.git":              true,
		"http://example.invalid/lib.git":                   true,
		"ssh://git@example.invalid/org/lib.git":            true,
		"git://example.invalid/lib.git":                    true,
		"git+ssh://example.invalid/lib.git":                true,
		"ssh+git://example.invalid/lib.git":                true,
		"git@example.invalid:org/lib.git":                  true,
		outside:                                            true,
		"file://" + outside:                                true,
		"snapshot://x/y":                                   false,
		"HTTPS://example.invalid/lib.git":                  false,
		"ftp://example.invalid/lib.git":                    false,
		"ftps://example.invalid/lib.git":                   false,
		"ext::ssh -o x example.invalid %S lib":             false,
		"fd::0":                                            false,
		"https::https://example.invalid/lib.git":           false,
		"../lib.git":                                       false,
		filepath.Join(tree, "vendor.git"):                  false,
		"file://" + filepath.Join(admin, "modules", "sub"): false,
		filepath.Join(root, "missing.git"):                 false,
		"file://elsewhere.invalid" + outside:               false,
		"":                                                 false,
	} {
		if got := r.remoteOutlivesRemoval(url); got != want {
			t.Errorf("remoteOutlivesRemoval(%q) = %v, want %v", url, got, want)
		}
	}
}
