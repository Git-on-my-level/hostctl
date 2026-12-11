package eval

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/vcs"
)

// Cache-miss evaluateCandidate used to write report.trackedStates from every
// worker. Non-staged (or uncached) multi-candidate RequireVCSClean then raced
// or panicked. The shared map is now read-only during evaluation.
func TestNonStagedTrackedStateCacheMissDoesNotRace(t *testing.T) {
	root := t.TempDir()
	worktree := filepath.Join(root, "wt")
	initGitWorktree(t, worktree, "")
	const n = 24
	paths := make([]string, n)
	for i := 0; i < n; i++ {
		path := filepath.Join(worktree, fmt.Sprintf("artifact-%02d", i))
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatal(err)
		}
		paths[i] = path
	}
	class := basicClass(root)
	class.Handler = "worktree_artifacts"
	class.HandlerParameters.Discovery = config.Discovery{Mode: "staged_worktrees", WorktreeMarker: ".git", WorktreeMaxDepth: 1, ArtifactMaxDepth: 1}
	shared := map[string]vcs.TrackedState{}
	var wg sync.WaitGroup
	var mu sync.Mutex
	var evalErrs []string
	for _, path := range paths {
		path := path
		wg.Add(1)
		go func() {
			defer wg.Done()
			local := Report{trackedStates: shared, candidateWorktrees: map[string]string{}, vanishedPaths: map[string]struct{}{}}
			if _, _, _, err := evaluateCandidate(context.Background(), path, class, nil, &local); err != nil {
				mu.Lock()
				evalErrs = append(evalErrs, fmt.Sprintf("%s: %v", path, err))
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if len(evalErrs) != 0 {
		t.Fatalf("evaluateCandidate: %s", strings.Join(evalErrs, "; "))
	}
	if len(shared) != 0 {
		t.Fatalf("shared tracked-state cache was mutated during evaluation: %d keys", len(shared))
	}
}

func TestTrackedStateCacheDoesNotStoreCancelledState(t *testing.T) {
	root := t.TempDir()
	worktree := filepath.Join(root, "wt")
	initGitWorktree(t, worktree, "")
	cache := NewTrackedStateCache()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cancelled := cache.inspect(ctx, worktree)
	if cancelled.Clean {
		t.Fatalf("cancelled probe reported clean: %+v", cancelled)
	}
	live := cache.inspect(context.Background(), worktree)
	if !live.Clean || live.Reason != "clean" {
		t.Fatalf("cancelled probe poisoned the shared cache: cancelled=%+v live=%+v", cancelled, live)
	}
}

func TestTrackedStateCacheCoalescesConcurrentLookups(t *testing.T) {
	root := t.TempDir()
	worktree := filepath.Join(root, "wt")
	initGitWorktree(t, worktree, "")
	cache := NewTrackedStateCache()
	const n = 16
	states := make([]vcs.TrackedState, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			states[i] = cache.inspect(context.Background(), worktree)
		}()
	}
	wg.Wait()
	for i, state := range states {
		if !state.Clean || state.Reason != "clean" {
			t.Fatalf("states[%d]=%+v", i, state)
		}
	}
}

func TestEvaluateContextWithCacheCancelledClassDoesNotPoisonSibling(t *testing.T) {
	root := t.TempDir()
	worktree := filepath.Join(root, "wt")
	initGitWorktree(t, worktree, "build/\n")
	if err := os.Mkdir(filepath.Join(worktree, "build"), 0o755); err != nil {
		t.Fatal(err)
	}
	class := basicClass(root)
	class.Handler = "worktree_artifacts"
	class.HandlerParameters.Discovery = config.Discovery{
		Mode: "staged_worktrees", WorktreeMarker: ".git", WorktreeMaxDepth: 1,
		ArtifactNames: []string{"build"}, ArtifactMaxDepth: 1, PruneAtArtifactMatch: true,
	}
	class.Sentinels = map[string]config.Sentinel{
		"ignored":   {Type: "git_ignored"},
		"untracked": {Type: "git_tracked_empty"},
	}
	class.RequireSentinels = []string{"ignored", "untracked"}
	class.Coverage = config.Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1}
	cache := NewTrackedStateCache()
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	poisoned := cache.inspect(cancelled, worktree)
	if poisoned.Clean {
		t.Fatalf("cancelled inspect reported clean: %+v", poisoned)
	}
	dead := EvaluateContextWithCache(cancelled, "dead", class, time.Now().Add(time.Second), nil, cache)
	if dead.State != "indeterminate" {
		t.Fatalf("cancelled class state=%s evidence=%+v", dead.State, dead.EvidenceSample)
	}
	live := EvaluateContextWithCache(context.Background(), "live", class, time.Now().Add(time.Second), nil, cache)
	if live.State != "healthy" || live.EligibleCandidates != 1 {
		t.Fatalf("cancelled class poisoned sibling evaluation: state=%s eligible=%d withheld=%+v evidence=%+v", live.State, live.EligibleCandidates, live.Withheld, live.EvidenceSample)
	}
}

func TestEvaluateStagedArtifactsTrackedStateDoesNotRace(t *testing.T) {
	root := t.TempDir()
	worktree := filepath.Join(root, "wt")
	initGitWorktree(t, worktree, ".build/\n")
	names := make([]string, 16)
	for i := 0; i < 16; i++ {
		name := fmt.Sprintf("artifact-%02d", i)
		names[i] = name
		if err := os.Mkdir(filepath.Join(worktree, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	class := basicClass(root)
	class.Handler = "worktree_artifacts"
	class.HandlerParameters.Discovery = config.Discovery{
		Mode: "staged_worktrees", WorktreeMarker: ".git", WorktreeMaxDepth: 1,
		ArtifactNames: names, ArtifactMaxDepth: 1, PruneAtArtifactMatch: true,
	}
	class.Coverage = config.Coverage{MinDiscoveredItems: 16, MinMatchedItems: 16}
	report := Evaluate("artifacts", class, time.Now().Add(time.Second))
	if report.MatchedCandidates != 16 {
		t.Fatalf("matched=%d want 16; state=%s evidence=%+v", report.MatchedCandidates, report.State, report.EvidenceSample)
	}
	if report.EligibleCandidates != 16 {
		t.Fatalf("eligible=%d want 16; withheld=%+v", report.EligibleCandidates, report.Withheld)
	}
	for i := 1; i < len(report.MatchedPaths); i++ {
		if report.MatchedPaths[i-1] >= report.MatchedPaths[i] {
			t.Fatalf("matched paths were not path-sorted: %v", report.MatchedPaths)
		}
	}
}

func TestEvaluateLinkedWorktreesWithoutDestroyDoesNotRace(t *testing.T) {
	root := t.TempDir()
	main := filepath.Join(root, "main")
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command(testGitBinary(), args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=hostctl", "GIT_AUTHOR_EMAIL=hostctl@example.invalid", "GIT_COMMITTER_NAME=hostctl", "GIT_COMMITTER_EMAIL=hostctl@example.invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if err := os.Mkdir(main, 0o755); err != nil {
		t.Fatal(err)
	}
	run(main, "init", "-q")
	run(main, "commit", "--allow-empty", "-qm", "one")
	trees := filepath.Join(root, "trees")
	if err := os.Mkdir(trees, 0o755); err != nil {
		t.Fatal(err)
	}
	const n = 12
	expected := make([]string, n)
	for i := 0; i < n; i++ {
		linked := filepath.Join(trees, fmt.Sprintf("wt-%02d", i))
		run(main, "worktree", "add", "-q", "-b", fmt.Sprintf("wt-%02d", i), linked)
		expected[i] = linked
	}
	class := basicClass(trees)
	class.Handler = "worktree_reclaim"
	class.HandlerParameters.Discovery = config.Discovery{Mode: "linked_worktrees", WorktreeMaxDepth: 1}
	class.Coverage = config.Coverage{MinDiscoveredItems: n, MinMatchedItems: n}
	report := Evaluate("trees", class, time.Now().Add(time.Second))
	if report.MatchedCandidates != n {
		t.Fatalf("matched=%d want %d; state=%s evidence=%+v withheld=%+v", report.MatchedCandidates, n, report.State, report.EvidenceSample, report.Withheld)
	}
	if report.EligibleCandidates != n {
		t.Fatalf("eligible=%d want %d; withheld=%+v", report.EligibleCandidates, n, report.Withheld)
	}
	for i, path := range report.MatchedPaths {
		if path != expected[i] {
			t.Fatalf("matched[%d]=%s want %s (ordering must stay path-sorted)", i, path, expected[i])
		}
	}
}

func TestDirectLstatDisappearanceIsVanishedNotIndeterminate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gone")
	report := Report{EvidenceSample: []Evidence{}, vanishedPaths: map[string]struct{}{}}
	// Empty worker map: the production bug only vanished when this already
	// contained the candidate, so a direct Lstat ENOENT was lost.
	local := Report{vanishedPaths: map[string]struct{}{}}
	result := candidateResult{
		candidate: evaluatedCandidate{candidate: Candidate{Path: path, Identifier: filepath.Base(path)}},
		err:       &os.PathError{Op: "lstat", Path: path, Err: fs.ErrNotExist},
		report:    local,
	}
	item, keep := absorbEvaluatedCandidate(&report, path, result)
	if keep {
		t.Fatalf("vanished candidate was kept: %+v", item)
	}
	if report.VanishedCandidates != 1 {
		t.Fatalf("vanished=%d want 1; evidence=%+v withheld=%+v", report.VanishedCandidates, report.EvidenceSample, report.Withheld)
	}
	if len(report.Withheld) != 0 {
		t.Fatalf("disappearance leaked as withheld/indeterminate: %+v", report.Withheld)
	}
	if len(report.EvidenceSample) == 0 || report.EvidenceSample[0].Outcome != "vanished" {
		t.Fatalf("evidence=%+v", report.EvidenceSample)
	}
}

func TestWorkerNestedVanishedIsMergedIntoClassReport(t *testing.T) {
	report := Report{EvidenceSample: []Evidence{}, vanishedPaths: map[string]struct{}{}}
	nested := filepath.Join(t.TempDir(), "inner")
	local := Report{vanishedPaths: map[string]struct{}{nested: {}}}
	path := filepath.Join(t.TempDir(), "candidate")
	result := candidateResult{
		candidate: evaluatedCandidate{candidate: Candidate{Path: path, Identifier: filepath.Base(path)}, safe: true},
		report:    local,
	}
	item, keep := absorbEvaluatedCandidate(&report, path, result)
	if !keep || !item.safe {
		t.Fatalf("successful candidate was dropped: keep=%v item=%+v", keep, item)
	}
	if report.VanishedCandidates != 1 {
		t.Fatalf("nested vanished walk was dropped: vanished=%d", report.VanishedCandidates)
	}
}

func TestEvaluateCandidateMissingPathMergesAsVanished(t *testing.T) {
	root := t.TempDir()
	missing := filepath.Join(root, "missing-candidate")
	class := basicClass(root)
	class.HandlerParameters.Discovery.Mode = "staged_worktrees"
	local := Report{vanishedPaths: map[string]struct{}{}, candidateWorktrees: map[string]string{}, trackedStates: map[string]vcs.TrackedState{}}
	_, _, _, err := evaluateCandidate(context.Background(), missing, class, nil, &local)
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("err=%v want ENOENT", err)
	}
	report := Report{EvidenceSample: []Evidence{}, vanishedPaths: map[string]struct{}{}}
	_, keep := absorbEvaluatedCandidate(&report, missing, candidateResult{
		candidate: evaluatedCandidate{candidate: Candidate{Path: missing, Identifier: "missing-candidate"}},
		err:       err,
		report:    local,
	})
	if keep || report.VanishedCandidates != 1 {
		t.Fatalf("keep=%v vanished=%d withheld=%+v evidence=%+v", keep, report.VanishedCandidates, report.Withheld, report.EvidenceSample)
	}
}

func TestPermissionFailureIsNotVanished(t *testing.T) {
	path := filepath.Join(t.TempDir(), "unreadable")
	report := Report{EvidenceSample: []Evidence{}, vanishedPaths: map[string]struct{}{}}
	result := candidateResult{
		candidate: evaluatedCandidate{candidate: Candidate{Path: path, Identifier: filepath.Base(path)}},
		err:       &os.PathError{Op: "lstat", Path: path, Err: fs.ErrPermission},
		report:    Report{vanishedPaths: map[string]struct{}{}},
	}
	_, keep := absorbEvaluatedCandidate(&report, path, result)
	if keep {
		t.Fatal("permission failure was kept as evaluated")
	}
	if report.VanishedCandidates != 0 {
		t.Fatalf("permission failure was vanished: %+v", report)
	}
	if len(report.Withheld) != 1 || !strings.HasPrefix(report.Withheld[0].Reason, "indeterminate:") {
		t.Fatalf("withheld=%+v", report.Withheld)
	}
}
