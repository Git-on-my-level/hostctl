package eval

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
)

func TestParseGitGarbageFailsClosed(t *testing.T) {
	gitDir := "/r/.git"
	pack := gitDir + "/objects/pack/"
	ok := "warning: garbage found: " + pack + "tmp_pack_A\nwarning: no corresponding .idx: " + pack + ".tmp-1-pack-ab.pack\n"
	paths, err := parseGitGarbage(gitDir, []byte("count: 0\ngarbage: 2\nsize-garbage: 9\n"), []byte(ok))
	if err != nil || len(paths) != 2 || !paths[pack+"tmp_pack_A"] || !paths[pack+".tmp-1-pack-ab.pack"] {
		t.Fatalf("paths=%v err=%v", paths, err)
	}
	cases := map[string][2]string{
		"no total":           {"count: 0\n", ""},
		"count disagrees":    {"garbage: 3\n", ok},
		"unknown diagnostic": {"garbage: 1\n", "warning: something new: " + pack + "x\n"},
		"outside pack dir":   {"garbage: 1\n", "warning: garbage found: /r/.git/objects/tmp_pack_A\n"},
		"relative path":      {"garbage: 1\n", "warning: garbage found: .git/objects/pack/tmp_pack_A\n"},
		"other store":        {"garbage: 1\n", "warning: garbage found: /other/.git/objects/pack/tmp_pack_A\n"},
	}
	for name, c := range cases {
		if _, err := parseGitGarbage(gitDir, []byte(c[0]), []byte(c[1])); err == nil {
			t.Errorf("%s: parsed without error", name)
		}
	}
}

func gitGarbageFixture(t *testing.T) (repo, pack string) {
	t.Helper()
	repo = filepath.Join(t.TempDir(), "repo")
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command(gittool.Path, append([]string{"-C", repo}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=f", "GIT_AUTHOR_EMAIL=f@example.invalid", "GIT_COMMITTER_NAME=f", "GIT_COMMITTER_EMAIL=f@example.invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	run("init", "-q")
	if err := os.WriteFile(filepath.Join(repo, "a"), []byte("a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("add", "a")
	run("commit", "-qm", "a")
	run("-c", "gc.auto=0", "repack", "-adq")
	repo, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	pack = filepath.Join(repo, ".git", "objects", "pack")
	for _, name := range []string{"tmp_pack_ABC", "tmp_idx_DEF", ".tmp-42-pack-0123456789abcdef0123456789abcdef01234567.pack"} {
		if err := os.WriteFile(filepath.Join(pack, name), []byte("aborted"), 0o444); err != nil {
			t.Fatal(err)
		}
	}
	return repo, pack
}

func gitGarbageClass(root string, globs []string) config.Class {
	return config.Class{Eligibility: "auto", Handler: "bounded_tree", HandlerParameters: config.HandlerParameters{Discovery: config.Discovery{Mode: "bounded"}, SubActions: []config.SubAction{}},
		Roots: []config.Root{{Path: root, MaxDepth: 1, ExcludeNames: []string{}}}, NameGlobs: globs, EntryTypes: []string{"file"},
		ProtectMarkers: []string{}, DisposableMarkers: []string{}, Sentinels: map[string]config.Sentinel{"git-garbage": {Type: "git_object_garbage"}}, RequireSentinels: []string{"git-garbage"},
		Age: config.AgePolicy{Source: "self", ExcludeGlobs: []string{}}, ExactPins: []string{}, Coverage: config.Coverage{MinDiscoveredItems: 0, MinMatchedItems: 1}}
}

// Only files Git itself reports as garbage pass. A real pack the same class
// matches by name is kept, because Git does not call it garbage.
func TestGitObjectGarbageAdmitsOnlyWhatGitReports(t *testing.T) {
	_, pack := gitGarbageFixture(t)
	class := gitGarbageClass(pack, []string{"tmp_pack_*", "tmp_idx_*", ".tmp-*-pack-*", "pack-*"})
	report := Evaluate("git-garbage", class, time.Now().Add(time.Hour))
	eligible := map[string]bool{}
	for _, c := range report.Candidates {
		eligible[filepath.Base(c.Path)] = true
	}
	for _, name := range []string{"tmp_pack_ABC", "tmp_idx_DEF", ".tmp-42-pack-0123456789abcdef0123456789abcdef01234567.pack"} {
		if !eligible[name] {
			t.Errorf("git-reported garbage %s was not admitted; withheld=%+v", name, report.Withheld)
		}
	}
	keptPack := false
	for _, c := range report.Withheld {
		if strings.HasPrefix(filepath.Base(c.Path), "pack-") {
			keptPack = true
			if !strings.Contains(c.Reason, "sentinel_failed:git-garbage") {
				t.Errorf("real pack %s retained for %q, want the sentinel", c.Path, c.Reason)
			}
		}
	}
	if !keptPack || len(eligible) != 3 {
		t.Fatalf("eligible=%v withheld=%+v", eligible, report.Withheld)
	}
	for _, c := range report.Candidates {
		if recheck := RecheckCandidate(c.Path, class, time.Now().Add(time.Hour)); !recheck.Passed {
			t.Fatalf("apply recheck of %s refused: %s", c.Path, recheck.Reason)
		}
	}
}

func TestGitObjectGarbageRefusesWrongPlacementAndSymlinks(t *testing.T) {
	repo, pack := gitGarbageFixture(t)
	ctx := context.Background()
	stray := filepath.Join(repo, ".git", "objects", "tmp_pack_STRAY")
	if err := os.WriteFile(stray, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ok, _, err := evaluateGitObjectGarbage(ctx, stray); ok || err != nil {
		t.Fatalf("file outside objects/pack: ok=%v err=%v", ok, err)
	}
	if ok, _, err := evaluateGitObjectGarbage(ctx, filepath.Join(pack, "absent")); ok || err != nil {
		t.Fatalf("vanished candidate: ok=%v err=%v", ok, err)
	}
	link := filepath.Join(t.TempDir(), "objects")
	if err := os.MkdirAll(link, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(pack, filepath.Join(link, "pack")); err != nil {
		t.Fatal(err)
	}
	if ok, _, _ := evaluateGitObjectGarbage(ctx, filepath.Join(link, "pack", "tmp_pack_ABC")); ok {
		t.Fatal("a symlinked pack directory was trusted")
	}
	// A directory that only looks like an object store is not a repository:
	// Git cannot answer, so the gate is indeterminate, never passed.
	fake := filepath.Join(t.TempDir(), "fake", "objects", "pack")
	if err := os.MkdirAll(fake, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fake, "tmp_pack_X"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ok, _, err := evaluateGitObjectGarbage(ctx, filepath.Join(fake, "tmp_pack_X")); ok || err == nil {
		t.Fatalf("non-repository: ok=%v err=%v", ok, err)
	}
}

// One evaluation pass asks Git once per object store; a recheck asks again.
func TestGitObjectGarbageCachesPerEvaluationOnly(t *testing.T) {
	repo, pack := gitGarbageFixture(t)
	ctx := withGitGarbageCache(context.Background())
	target := filepath.Join(pack, "tmp_pack_ABC")
	if ok, _, err := evaluateGitObjectGarbage(ctx, target); !ok || err != nil {
		t.Fatalf("first: ok=%v err=%v", ok, err)
	}
	// Git no longer reports it once it is gone; a fresh question sees that,
	// while the same pass keeps its first answer for the other candidates.
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	cache := ctx.Value(gitGarbageCacheKey{}).(*gitGarbageCache)
	if _, ok := cache.answers[filepath.Join(repo, ".git")]; !ok {
		t.Fatal("answer was not cached for the pass")
	}
	paths, err := askGitGarbage(context.Background(), filepath.Join(repo, ".git"))
	if err != nil || paths[target] {
		t.Fatalf("fresh question still reports a removed file: %v %v", paths, err)
	}
}
