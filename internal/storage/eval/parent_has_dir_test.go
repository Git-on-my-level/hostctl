package eval

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
)

func TestParentHasDirAdmitsIgnoredBuildBesideProjectBundle(t *testing.T) {
	root, build := xcodeProductTree(t)
	worktree := filepath.Dir(filepath.Dir(filepath.Dir(build)))
	if err := os.WriteFile(filepath.Join(worktree, "README.md"), []byte("edited\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(t, worktree, "add", "README.md")
	class := xcodeProductClass(root)
	now := time.Now().Add(time.Second)
	report := Evaluate("xcode-products", class, now)
	if report.State != "healthy" || report.EligibleCandidates != 1 || report.Candidates[0].Path != build {
		t.Fatalf("project bundle did not admit the ignored build: state=%s eligible=%d candidates=%+v withheld=%+v evidence=%+v", report.State, report.EligibleCandidates, report.Candidates, report.Withheld, report.EvidenceSample)
	}
	joined := strings.Join(evidenceDetails(report, build), " ")
	if !strings.Contains(joined, "project_dir=App.xcodeproj") || !strings.Contains(joined, "ignored,untracked,project") {
		t.Fatalf("eligible evidence did not name the project dir and the git gates: %v", report.EvidenceSample)
	}
	recheck := RecheckCandidate(build, class, now)
	if !recheck.Passed {
		t.Fatalf("apply recheck refused a proved build: %+v", recheck)
	}

	workspace := filepath.Join(filepath.Dir(build), "App.xcworkspace")
	if err := os.Rename(filepath.Join(filepath.Dir(build), "App.xcodeproj"), workspace); err != nil {
		t.Fatal(err)
	}
	report = Evaluate("xcode-products", class, now)
	if report.EligibleCandidates != 1 {
		t.Fatalf("xcworkspace bundle did not satisfy any_of: eligible=%d withheld=%+v", report.EligibleCandidates, report.Withheld)
	}
}

func TestParentHasDirRefusesAbsentSymlinkSpoofFileAndOutside(t *testing.T) {
	now := time.Now().Add(time.Second)
	t.Run("absent", func(t *testing.T) {
		root, build := xcodeProductTree(t)
		if err := os.RemoveAll(filepath.Join(filepath.Dir(build), "App.xcodeproj")); err != nil {
			t.Fatal(err)
		}
		refuseParentDir(t, root, build, now, "no project dir")
	})
	t.Run("symlink", func(t *testing.T) {
		root, build := xcodeProductTree(t)
		parent := filepath.Dir(build)
		real := filepath.Join(parent, "real-project")
		if err := os.Mkdir(real, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(filepath.Join(parent, "App.xcodeproj")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(real, filepath.Join(parent, "App.xcodeproj")); err != nil {
			t.Fatal(err)
		}
		refuseParentDir(t, root, build, now, "symlink")
	})
	t.Run("name spoof", func(t *testing.T) {
		root, build := xcodeProductTree(t)
		parent := filepath.Dir(build)
		if err := os.RemoveAll(filepath.Join(parent, "App.xcodeproj")); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"App.xcodeproj.bak", "App.xcodeproj.txt", "xcodeproj"} {
			if err := os.Mkdir(filepath.Join(parent, name), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.MkdirAll(filepath.Join(parent, "nested", "Hidden.xcodeproj"), 0o755); err != nil {
			t.Fatal(err)
		}
		refuseParentDir(t, root, build, now, "no project dir")
	})
	t.Run("file not dir", func(t *testing.T) {
		root, build := xcodeProductTree(t)
		parent := filepath.Dir(build)
		if err := os.RemoveAll(filepath.Join(parent, "App.xcodeproj")); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(parent, "App.xcodeproj"), []byte("not a bundle\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		refuseParentDir(t, root, build, now, "not a directory")
	})
	t.Run("outside worktree", func(t *testing.T) {
		repo := t.TempDir()
		initGitWorktree(t, repo, "build/\n")
		scan := filepath.Join(repo, "scan")
		parent := filepath.Join(scan, "loose", "macos")
		if err := os.MkdirAll(filepath.Join(parent, "App.xcodeproj"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(parent, "App.xcodeproj", "project.pbxproj"), []byte("//\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		build := filepath.Join(parent, "build")
		if err := os.Mkdir(build, 0o755); err != nil {
			t.Fatal(err)
		}
		runGit(t, repo, "add", "scan")
		runGit(t, repo, "commit", "-qm", "add project outside a marked worktree")
		class := xcodeProductClass(scan)
		recheck := RecheckCandidate(build, class, now)
		if recheck.Passed || !strings.Contains(recheck.Reason, "outside the worktree") {
			t.Fatalf("path outside the worktree was accepted: %+v", recheck)
		}

		foreign := t.TempDir()
		initGitWorktree(t, foreign, "build/\n")
		foreignParent := filepath.Join(foreign, "macos")
		if err := os.MkdirAll(filepath.Join(foreignParent, "App.xcodeproj"), 0o755); err != nil {
			t.Fatal(err)
		}
		foreignBuild := filepath.Join(foreignParent, "build")
		if err := os.Mkdir(foreignBuild, 0o755); err != nil {
			t.Fatal(err)
		}
		recheck = RecheckCandidate(foreignBuild, class, now)
		if recheck.Passed || !strings.Contains(recheck.Reason, "outside declared roots") {
			t.Fatalf("path outside declared roots was accepted: %+v", recheck)
		}
	})
}

func TestParentHasDirKeepsGitAndAgeGates(t *testing.T) {
	root, build := xcodeProductTree(t)
	class := xcodeProductClass(root)
	now := time.Now().Add(time.Second)
	worktree := filepath.Dir(filepath.Dir(filepath.Dir(build)))
	if err := os.WriteFile(filepath.Join(worktree, ".gitignore"), []byte("tmp/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	report := Evaluate("xcode-products", class, now)
	if report.EligibleCandidates != 0 || !hasReasonContaining(withheldReasons(report), "not ignored") {
		t.Fatalf("git_ignored did not still refuse the build: eligible=%d withheld=%+v", report.EligibleCandidates, report.Withheld)
	}

	root, build = xcodeProductTree(t)
	class = xcodeProductClass(root)
	class.RequireSentinels = []string{"untracked", "ignored", "project"}
	tracked := filepath.Join(build, "tracked.bin")
	if err := os.WriteFile(tracked, []byte("tracked"), 0o600); err != nil {
		t.Fatal(err)
	}
	worktree = filepath.Dir(filepath.Dir(filepath.Dir(build)))
	runGit(t, worktree, "add", "-f", "desktop/macos/build/tracked.bin")
	runGit(t, worktree, "commit", "-qm", "track build output")
	report = Evaluate("xcode-products", class, now)
	if report.EligibleCandidates != 0 || !hasReasonContaining(withheldReasons(report), "tracked paths present") {
		t.Fatalf("git_tracked_empty did not still refuse the build: eligible=%d withheld=%+v", report.EligibleCandidates, report.Withheld)
	}

	root, build = xcodeProductTree(t)
	class = xcodeProductClass(root)
	class.Age.MinAgeHours = 24
	recheck := RecheckCandidate(build, class, now)
	if recheck.Passed || !strings.Contains(recheck.Reason, "age_below_minimum") {
		t.Fatalf("age gate did not still refuse a fresh build: %+v", recheck)
	}
}

func TestParentHasDirReportsTheEarliestWitness(t *testing.T) {
	root := t.TempDir()
	worktree := filepath.Join(root, "worktree")
	initGitWorktree(t, worktree, "build/\n")
	parent := filepath.Join(worktree, "desktop", "macos")
	if err := os.MkdirAll(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	// Later name first, so an unsorted directory listing would report B.
	for _, name := range []string{"B.xcodeproj", "A.xcodeproj"} {
		if err := os.Mkdir(filepath.Join(parent, name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(parent, name, "project.pbxproj"), []byte("//\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	build := filepath.Join(parent, "build")
	if err := os.Mkdir(build, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(build, "product"), []byte("app"), 0o600); err != nil {
		t.Fatal(err)
	}
	entries, err := readParentEntries(context.Background(), parent, parentDirListLimit)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, len(entries))
	for i, entry := range entries {
		names[i] = entry.Name()
	}
	if !sort.StringsAreSorted(names) {
		t.Fatalf("parent listing is not name order: %v", names)
	}
	now := time.Now().Add(time.Second)
	report := Evaluate("xcode-products", xcodeProductClass(root), now)
	if report.EligibleCandidates != 1 {
		t.Fatalf("two project bundles did not admit the build: eligible=%d withheld=%+v", report.EligibleCandidates, report.Withheld)
	}
	joined := strings.Join(evidenceDetails(report, build), " ")
	if !strings.Contains(joined, "project_dir=A.xcodeproj") || strings.Contains(joined, "B.xcodeproj") {
		t.Fatalf("witness was not the earliest name: %s", joined)
	}
}

func TestParentHasDirRejectsSelfAndSiblingWitness(t *testing.T) {
	t.Run("self", func(t *testing.T) {
		root, build := dotBuildTree(t)
		// Clock after the fixture exists. A clock taken before a slow git
		// commit makes a just-written directory look newer than "now".
		refuseClass(t, dotBuildClass(root, ".build"), build, time.Now().Add(time.Second), "project dir is the candidate")
	})
	t.Run("sibling candidate", func(t *testing.T) {
		root, build := dotBuildTree(t, "cache.build")
		refuseClass(t, dotBuildClass(root, ".build", "cache.build"), build, time.Now().Add(time.Second), "project dir is a sibling candidate")
	})
	t.Run("real directory still admits", func(t *testing.T) {
		root, build := dotBuildTree(t, "App.build")
		worktree := filepath.Dir(filepath.Dir(filepath.Dir(build)))
		if err := os.WriteFile(filepath.Join(filepath.Dir(build), "App.build", "project"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		runGit(t, worktree, "add", "desktop/macos/App.build")
		runGit(t, worktree, "commit", "-qm", "add project bundle")
		class := dotBuildClass(root, ".build")
		report := Evaluate("xcode-products", class, time.Now().Add(time.Second))
		if report.EligibleCandidates != 1 {
			t.Fatalf("a non-candidate project dir did not admit the cache: eligible=%d withheld=%+v", report.EligibleCandidates, report.Withheld)
		}
		if joined := strings.Join(evidenceDetails(report, build), " "); !strings.Contains(joined, "project_dir=App.build") {
			t.Fatalf("evidence did not name the separate project dir: %v", report.EvidenceSample)
		}
	})
}

func TestParentHasDirListingStopsAtBudget(t *testing.T) {
	root, build := xcodeProductTree(t)
	class := xcodeProductClass(root)
	now := time.Now().Add(time.Second)
	entries, err := os.ReadDir(filepath.Dir(build))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) < 2 {
		t.Fatalf("parent has %d entries, need at least 2 to prove the cap", len(entries))
	}
	previous := parentDirListLimit
	t.Cleanup(func() { parentDirListLimit = previous })
	parentDirListLimit = len(entries)
	if recheck := RecheckCandidate(build, class, now); !recheck.Passed {
		t.Fatalf("a parent within the listing budget was refused: %+v", recheck)
	}
	parentDirListLimit = len(entries) - 1
	recheck := RecheckCandidate(build, class, now)
	want := "parent directory listing exceeded"
	if recheck.Passed || !strings.Contains(recheck.Reason, want) {
		t.Fatalf("over-budget parent was not indeterminate: %+v", recheck)
	}
}

func TestParentHasDirHonorsCancellation(t *testing.T) {
	root, build := xcodeProductTree(t)
	class := xcodeProductClass(root)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ok, _, err := evaluateParentHasDir(ctx, build, class, class.Sentinels["project"])
	if ok || !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-canceled evaluation: ok=%v err=%v", ok, err)
	}
	if _, err := readParentEntries(ctx, filepath.Dir(build), parentDirListLimit); !errors.Is(err, context.Canceled) {
		t.Fatalf("listing did not observe cancellation: %v", err)
	}
	info, err := os.Lstat(build)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]struct{}{"build": {}}
	if _, _, err := projectDirForPattern(ctx, filepath.Dir(build), build, info, names, []os.DirEntry{nil}, "*.xcodeproj"); !errors.Is(err, context.Canceled) {
		t.Fatalf("matching did not observe cancellation: %v", err)
	}
	if _, _, err := anyProjectDir(ctx, filepath.Dir(build), build, info, names, []os.DirEntry{nil}, []string{"*.xcodeproj", "*.xcworkspace"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("pattern loop did not observe cancellation: %v", err)
	}
}

func refuseClass(t *testing.T, class config.Class, build string, now time.Time, fragment string) {
	t.Helper()
	report := Evaluate("xcode-products", class, now)
	if report.EligibleCandidates != 0 || !hasReasonContaining(withheldReasons(report), fragment) {
		t.Fatalf("evaluation accepted or missed %q: eligible=%d withheld=%+v", fragment, report.EligibleCandidates, report.Withheld)
	}
	recheck := RecheckCandidate(build, class, now)
	if recheck.Passed || !strings.Contains(recheck.Reason, fragment) {
		t.Fatalf("apply recheck accepted or missed %q: %+v", fragment, recheck)
	}
}

func dotBuildTree(t *testing.T, extra ...string) (string, string) {
	t.Helper()
	root := t.TempDir()
	worktree := filepath.Join(root, "worktree")
	initGitWorktree(t, worktree, ".build/\ncache.build/\n")
	parent := filepath.Join(worktree, "desktop", "macos")
	build := filepath.Join(parent, ".build")
	if err := os.MkdirAll(build, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(build, "out"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range extra {
		if err := os.Mkdir(filepath.Join(parent, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return root, build
}

func dotBuildClass(root string, names ...string) config.Class {
	class := xcodeProductClass(root)
	class.HandlerParameters.Discovery.ArtifactNames = append([]string(nil), names...)
	mapping := map[string]config.ParentDirs{}
	for _, name := range names {
		mapping[name] = config.ParentDirs{AnyOf: []string{"*.build"}}
	}
	class.Sentinels["project"] = config.Sentinel{Type: "parent_has_dir", ParentDirsByCandidate: mapping}
	return class
}

func refuseParentDir(t *testing.T, root, build string, now time.Time, fragment string) {
	t.Helper()
	class := xcodeProductClass(root)
	report := Evaluate("xcode-products", class, now)
	if report.EligibleCandidates != 0 || !hasReasonContaining(withheldReasons(report), fragment) {
		t.Fatalf("evaluation accepted or missed %q: eligible=%d withheld=%+v", fragment, report.EligibleCandidates, report.Withheld)
	}
	recheck := RecheckCandidate(build, class, now)
	if recheck.Passed || !strings.Contains(recheck.Reason, fragment) {
		t.Fatalf("apply recheck accepted or missed %q: %+v", fragment, recheck)
	}
}

func xcodeProductTree(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	worktree := filepath.Join(root, "worktree")
	initGitWorktree(t, worktree, "build/\n")
	parent := filepath.Join(worktree, "desktop", "macos")
	if err := os.MkdirAll(filepath.Join(parent, "App.xcodeproj"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(parent, "App.xcodeproj", "project.pbxproj"), []byte("//\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	build := filepath.Join(parent, "build")
	if err := os.Mkdir(build, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(build, "product"), []byte("app"), 0o600); err != nil {
		t.Fatal(err)
	}
	return root, build
}

func xcodeProductClass(root string) config.Class {
	class := basicClass(root)
	class.Handler = "worktree_artifacts"
	class.HandlerParameters.Discovery = config.Discovery{
		Mode: "staged_worktrees", WorktreeMarker: ".git", WorktreeMaxDepth: 1,
		ArtifactNames: []string{"build"}, ArtifactMaxDepth: 6, PruneAtArtifactMatch: true,
	}
	class.Roots[0].MaxDepth = 2
	class.Sentinels = map[string]config.Sentinel{
		"ignored":   {Type: "git_ignored"},
		"untracked": {Type: "git_tracked_empty"},
		"project": {Type: "parent_has_dir", ParentDirsByCandidate: map[string]config.ParentDirs{
			"build": {AnyOf: []string{"*.xcodeproj", "*.xcworkspace"}},
		}},
	}
	class.RequireSentinels = []string{"ignored", "untracked", "project"}
	class.Coverage = config.Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1}
	return class
}

// An unreadable parent is "did not look", never "looked and found nothing":
// both the planning evaluation and the apply recheck must report it as an
// indeterminate gate, not a failed sentinel and never a pass.
func TestParentHasDirUnreadableParentIsIndeterminate(t *testing.T) {
	if !canChmodUnreadable() {
		t.Skip("root bypasses directory read permissions")
	}
	root, build := xcodeProductTree(t)
	class := xcodeProductClass(root)
	// The project sentinel first, so the recheck reason is its own error.
	class.RequireSentinels = []string{"project", "ignored", "untracked"}
	now := time.Now().Add(time.Second)
	parent := filepath.Dir(build)
	// Search but not read: lstat of the candidate still works, listing the
	// parent does not.
	if err := os.Chmod(parent, 0o311); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o755) })

	ok, detail, err := evaluateParentHasDir(context.Background(), build, class, class.Sentinels["project"])
	if ok || err == nil || !errors.Is(err, os.ErrPermission) {
		t.Fatalf("unreadable parent was not a probe error: ok=%v detail=%q err=%v", ok, detail, err)
	}
	recheck := RecheckCandidate(build, class, now)
	if recheck.Passed || recheck.Err == nil || !strings.HasPrefix(recheck.Reason, "candidate_gate_indeterminate:sentinel project:") {
		t.Fatalf("unreadable parent was not an indeterminate gate at apply: %+v", recheck)
	}
}

// Two named sentinels compose by require_sentinels conjunction (SPEC §10.2).
// A parent_has_dir proof never substitutes for a missing parent_has_file
// proof, nor the other way round.
func TestParentHasDirAndParentHasFileAreConjunctive(t *testing.T) {
	withManifest := func(t *testing.T, write bool) (config.Class, string) {
		t.Helper()
		root, build := xcodeProductTree(t)
		if write {
			worktree := filepath.Dir(filepath.Dir(filepath.Dir(build)))
			if err := os.WriteFile(filepath.Join(filepath.Dir(build), "Makefile"), []byte("all:\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			runGit(t, worktree, "add", "desktop/macos/Makefile")
			runGit(t, worktree, "commit", "-qm", "add manifest")
		}
		class := xcodeProductClass(root)
		class.Sentinels["manifest"] = config.Sentinel{Type: "parent_has_file", ParentFilesByCandidate: map[string]config.ParentFiles{"build": {AllOf: []string{"Makefile"}}}}
		class.RequireSentinels = []string{"ignored", "untracked", "project", "manifest"}
		return class, build
	}
	t.Run("both hold", func(t *testing.T) {
		class, build := withManifest(t, true)
		now := time.Now().Add(time.Second)
		if report := Evaluate("xcode-products", class, now); report.EligibleCandidates != 1 {
			t.Fatalf("both proofs present but not eligible: withheld=%+v", report.Withheld)
		}
		if recheck := RecheckCandidate(build, class, now); !recheck.Passed {
			t.Fatalf("apply refused a doubly proved build: %+v", recheck)
		}
	})
	t.Run("project dir alone", func(t *testing.T) {
		class, build := withManifest(t, false)
		refuseClass(t, class, build, time.Now().Add(time.Second), "sentinel_failed:manifest:missing Makefile")
	})
	t.Run("manifest alone", func(t *testing.T) {
		class, build := withManifest(t, true)
		if err := os.RemoveAll(filepath.Join(filepath.Dir(build), "App.xcodeproj")); err != nil {
			t.Fatal(err)
		}
		refuseClass(t, class, build, time.Now().Add(time.Second), "sentinel_failed:project:no project dir")
	})
}
