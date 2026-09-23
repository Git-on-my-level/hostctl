package vcs

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hostctl/internal/vcs/gittool"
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
		cmd := exec.Command(gittool.Path, args...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=hostctl", "GIT_AUTHOR_EMAIL=hostctl@example.invalid", "GIT_COMMITTER_NAME=hostctl", "GIT_COMMITTER_EMAIL=hostctl@example.invalid")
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
	result, err := RemoveLinkedJudgedSalvagingContext(context.Background(), dirty, salvageRoot, time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC))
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
	if _, err := RemoveLinkedJudgedSalvagingContext(context.Background(), big, salvageRoot, time.Now()); err == nil || !strings.Contains(err.Error(), "worktree kept") {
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

func writeExec(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
}

func TestSalvageTrackedPatchAppliesDespiteDiffFilters(t *testing.T) {
	root, repo, run := salvageFixture(t)
	textconv := filepath.Join(root, "textconv.sh")
	external := filepath.Join(root, "external.sh")
	writeExec(t, textconv, "#!/bin/sh\nsed 's/.*/TEXTCONV/' \"$1\"\n")
	writeExec(t, external, "#!/bin/sh\necho NOT-A-PATCH\n")
	run("-C", repo, "config", "color.ui", "always")
	run("-C", repo, "config", "color.diff", "always")
	run("-C", repo, "config", "diff.external", external)
	run("-C", repo, "config", "diff.secret.textconv", textconv)
	attrRel := strings.TrimSpace(run("-C", repo, "rev-parse", "--git-path", "info/attributes"))
	attrPath := attrRel
	if !filepath.IsAbs(attrPath) {
		attrPath = filepath.Join(repo, attrRel)
	}
	if err := os.MkdirAll(filepath.Dir(attrPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(attrPath, []byte("tracked.txt diff=secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dirty := filepath.Join(root, "dirty")
	run("-C", repo, "worktree", "add", "-q", dirty, "-b", "filters")
	if err := os.WriteFile(filepath.Join(dirty, "tracked.txt"), []byte("unique-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	salvageRoot := filepath.Join(root, "salvage")
	result, err := RemoveLinkedJudgedSalvagingContext(context.Background(), dirty, salvageRoot, time.Now())
	if err != nil {
		t.Fatalf("salvaging removal failed: %v", err)
	}
	patch, err := os.ReadFile(filepath.Join(result.Bundle, "tracked.patch"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(patch, []byte("\x1b[")) || bytes.Contains(patch, []byte("TEXTCONV")) || bytes.Contains(patch, []byte("NOT-A-PATCH")) {
		t.Fatalf("tracked patch is not applyable:\n%s", patch)
	}
	restored := filepath.Join(root, "restored")
	run("-C", repo, "worktree", "add", "-q", "--detach", restored, "HEAD")
	run("-C", restored, "apply", "--index", filepath.Join(result.Bundle, "tracked.patch"))
	if got, _ := os.ReadFile(filepath.Join(restored, "tracked.txt")); string(got) != "unique-secret\n" {
		t.Fatalf("restored tracked.txt = %q", got)
	}
}

func TestSalvageIncludesIndexOnlyStagedBlobs(t *testing.T) {
	root, repo, run := salvageFixture(t)
	dirty := filepath.Join(root, "dirty")
	run("-C", repo, "worktree", "add", "-q", dirty, "-b", "index-only")
	if err := os.WriteFile(filepath.Join(dirty, "tracked.txt"), []byte("staged-only\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("-C", dirty, "add", "tracked.txt")
	run("-C", dirty, "restore", "--source=HEAD", "--worktree", "tracked.txt")
	salvageRoot := filepath.Join(root, "salvage")
	result, err := RemoveLinkedJudgedSalvagingContext(context.Background(), dirty, salvageRoot, time.Now())
	if err != nil {
		t.Fatalf("index-only salvage failed: %v", err)
	}
	if _, err := os.Lstat(dirty); !os.IsNotExist(err) {
		t.Fatalf("worktree still exists after index-only salvage: %v", err)
	}
	restored := filepath.Join(root, "restored")
	run("-C", repo, "worktree", "add", "-q", "--detach", restored, "HEAD")
	run("-C", restored, "apply", "--index", filepath.Join(result.Bundle, "tracked.patch"))
	if got, _ := os.ReadFile(filepath.Join(restored, "tracked.txt")); string(got) != "staged-only\n" {
		t.Fatalf("restored tracked.txt = %q", got)
	}
}

func TestSalvageRefusesDivergentIndexAndWorkingTreeBlobs(t *testing.T) {
	root, repo, run := salvageFixture(t)
	dirty := filepath.Join(root, "dirty")
	run("-C", repo, "worktree", "add", "-q", dirty, "-b", "divergent")
	if err := os.WriteFile(filepath.Join(dirty, "tracked.txt"), []byte("staged-unique\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("-C", dirty, "add", "tracked.txt")
	if err := os.WriteFile(filepath.Join(dirty, "tracked.txt"), []byte("worktree-unique\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	salvageRoot := filepath.Join(root, "salvage")
	if _, err := RemoveLinkedJudgedSalvagingContext(context.Background(), dirty, salvageRoot, time.Now()); err == nil || !strings.Contains(err.Error(), "worktree kept") {
		t.Fatalf("divergent salvage = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dirty, "tracked.txt")); err != nil {
		t.Fatal("tree was removed although salvage failed")
	}
	if got, _ := os.ReadFile(filepath.Join(dirty, "tracked.txt")); string(got) != "worktree-unique\n" {
		t.Fatalf("working tree content = %q", got)
	}
	entries, _ := os.ReadDir(salvageRoot)
	if len(entries) != 0 {
		t.Fatalf("a failed salvage left a bundle: %v", entries)
	}
}

func TestSalvageOfACleanTreeIsAnOrdinaryJudgedRemoval(t *testing.T) {
	root, repo, run := salvageFixture(t)
	clean := filepath.Join(root, "clean")
	run("-C", repo, "worktree", "add", "-q", clean, "-b", "clean")
	salvageRoot := filepath.Join(root, "salvage")
	result, err := RemoveLinkedJudgedSalvagingContext(context.Background(), clean, salvageRoot, time.Now())
	if err != nil || result.Bundle != "" {
		t.Fatalf("clean tree: bundle=%q err=%v", result.Bundle, err)
	}
	if _, err := os.Lstat(clean); !os.IsNotExist(err) {
		t.Fatalf("clean tree still exists: %v", err)
	}
}
