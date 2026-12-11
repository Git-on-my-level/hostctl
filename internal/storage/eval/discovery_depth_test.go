package eval

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Git-on-my-level/hostctl/internal/config"
)

func chmodUnreadable(t *testing.T, path string) {
	t.Helper()
	if err := os.Chmod(path, 0o111); err != nil {
		t.Fatal(err)
	}
}

func restoreReadable(t *testing.T, path string) {
	t.Helper()
	if err := os.Chmod(path, 0o755); err != nil {
		t.Fatal(err)
	}
}

func canChmodUnreadable() bool {
	if runtime.GOOS == "windows" {
		return false
	}
	return os.Getuid() != 0
}

func stagedArtifactClass(root string, worktreeDepth, artifactDepth int) config.Class {
	class := basicClass(root)
	class.Handler = "worktree_artifacts"
	class.HandlerParameters.Discovery = config.Discovery{
		Mode:                 "staged_worktrees",
		WorktreeMarker:       ".git",
		WorktreeMaxDepth:     worktreeDepth,
		ArtifactNames:        []string{"build"},
		ArtifactMaxDepth:     artifactDepth,
		PruneAtArtifactMatch: true,
	}
	return class
}

func TestDiscoverBoundedSelectsAtBoundaryAndSkipsDeepDescendants(t *testing.T) {
	root := t.TempDir()
	boundary := filepath.Join(root, "boundary")
	if err := os.MkdirAll(filepath.Join(boundary, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	class := basicClass(root)
	class.Roots[0].MaxDepth = 1
	class.NameGlobs = []string{"boundary"}
	report := Report{State: "healthy"}
	paths, err := discoverBounded(context.Background(), class.Roots[0], class, &report)
	if err != nil {
		t.Fatalf("discoverBounded: %v", err)
	}
	if len(paths) != 1 || paths[0] != boundary {
		t.Fatalf("paths=%v want [%s]", paths, boundary)
	}
}

func TestDiscoverBoundedZeroDepthFindsNothing(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "child"), 0o755); err != nil {
		t.Fatal(err)
	}
	class := basicClass(root)
	class.Roots[0].MaxDepth = 0
	class.Roots[0].AllChildren = true
	report := Report{State: "healthy"}
	paths, err := discoverBounded(context.Background(), class.Roots[0], class, &report)
	if err != nil || len(paths) != 0 || report.DiscoveredCandidates != 0 {
		t.Fatalf("paths=%v discovered=%d err=%v", paths, report.DiscoveredCandidates, err)
	}
}

func TestDiscoverBoundedDoesNotEnterDescendantsBeyondMaxDepth(t *testing.T) {
	if !canChmodUnreadable() {
		t.Skip("chmod-based descendant pruning test requires a non-root Unix user")
	}
	root := t.TempDir()
	holder := filepath.Join(root, "holder")
	secret := filepath.Join(holder, "secret")
	if err := os.MkdirAll(secret, 0o755); err != nil {
		t.Fatal(err)
	}
	chmodUnreadable(t, holder)
	defer restoreReadable(t, holder)

	class := basicClass(root)
	class.Roots[0].MaxDepth = 1
	class.NameGlobs = []string{"other"}
	report := Report{State: "healthy"}
	_, err := discoverBounded(context.Background(), class.Roots[0], class, &report)
	if err != nil {
		t.Fatalf("discoverBounded descended into unreadable descendants beyond max depth: %v", err)
	}
}

func TestDiscoverStagedWorktreeSelectsAtBoundary(t *testing.T) {
	root := t.TempDir()
	worktree := filepath.Join(root, "wt")
	for _, dir := range []string{".git", "build"} {
		if err := os.MkdirAll(filepath.Join(worktree, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	class := stagedArtifactClass(root, 1, 1)
	report := Report{State: "healthy", candidateWorktrees: map[string]string{}}
	paths, err := discoverStaged(context.Background(), class.Roots[0], class, &report)
	if err != nil {
		t.Fatalf("discoverStaged: %v", err)
	}
	if len(paths) != 1 || paths[0] != filepath.Join(worktree, "build") {
		t.Fatalf("paths=%v want artifact at boundary depth", paths)
	}
}

func TestDiscoverStagedWorktreeZeroDepthFindsNothing(t *testing.T) {
	root := t.TempDir()
	worktree := filepath.Join(root, "wt")
	if err := os.MkdirAll(filepath.Join(worktree, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	class := stagedArtifactClass(root, 0, 1)
	report := Report{State: "healthy", candidateWorktrees: map[string]string{}}
	paths, err := discoverStaged(context.Background(), class.Roots[0], class, &report)
	if err != nil || len(paths) != 0 {
		t.Fatalf("paths=%v err=%v", paths, err)
	}
}

func TestDiscoverStagedArtifactZeroDepthFindsNothing(t *testing.T) {
	root := t.TempDir()
	worktree := filepath.Join(root, "wt")
	for _, dir := range []string{".git", "build"} {
		if err := os.MkdirAll(filepath.Join(worktree, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	class := stagedArtifactClass(root, 1, 0)
	report := Report{State: "healthy", candidateWorktrees: map[string]string{}}
	paths, err := discoverStaged(context.Background(), class.Roots[0], class, &report)
	if err != nil || len(paths) != 0 {
		t.Fatalf("paths=%v err=%v", paths, err)
	}
}

func TestDiscoverStagedArtifactDoesNotEnterDescendantsBeyondMaxDepth(t *testing.T) {
	if !canChmodUnreadable() {
		t.Skip("chmod-based descendant pruning test requires a non-root Unix user")
	}
	root := t.TempDir()
	worktree := filepath.Join(root, "wt")
	artifact := filepath.Join(worktree, "build")
	secret := filepath.Join(artifact, "secret")
	for _, dir := range []string{filepath.Join(worktree, ".git"), artifact, secret} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	chmodUnreadable(t, artifact)
	defer restoreReadable(t, artifact)

	class := stagedArtifactClass(root, 1, 1)
	class.HandlerParameters.Discovery.PruneAtArtifactMatch = false
	report := Report{State: "healthy", candidateWorktrees: map[string]string{}}
	paths, err := discoverStaged(context.Background(), class.Roots[0], class, &report)
	if err != nil {
		t.Fatalf("discoverStaged descended into unreadable descendants beyond artifact max depth: %v", err)
	}
	if len(paths) != 1 || paths[0] != artifact {
		t.Fatalf("paths=%v want boundary artifact %s", paths, artifact)
	}
}

func TestDiscoverStagedWorktreePassDoesNotEnterDescendantsBeyondMaxDepth(t *testing.T) {
	if !canChmodUnreadable() {
		t.Skip("chmod-based descendant pruning test requires a non-root Unix user")
	}
	root := t.TempDir()
	holder := filepath.Join(root, "holder")
	secret := filepath.Join(holder, "secret")
	if err := os.MkdirAll(secret, 0o755); err != nil {
		t.Fatal(err)
	}
	chmodUnreadable(t, holder)
	defer restoreReadable(t, holder)

	class := stagedArtifactClass(root, 1, 1)
	report := Report{State: "healthy", candidateWorktrees: map[string]string{}}
	paths, err := discoverStaged(context.Background(), class.Roots[0], class, &report)
	if err != nil {
		t.Fatalf("discoverStaged worktree pass descended beyond worktree max depth: %v", err)
	}
	if len(paths) != 0 {
		t.Fatalf("paths=%v want no artifacts without a worktree marker", paths)
	}
}

func TestDiscoverLinkedZeroDepthFindsNothing(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "child"), 0o755); err != nil {
		t.Fatal(err)
	}
	class := basicClass(root)
	class.HandlerParameters.Discovery = config.Discovery{Mode: "linked_worktrees", WorktreeMaxDepth: 0}
	report := Report{State: "healthy", encounteredGitDirs: map[string]struct{}{}}
	paths, err := discoverLinked(context.Background(), class.Roots[0], class, &report)
	if err != nil || len(paths) != 0 || report.DiscoveredCandidates != 0 {
		t.Fatalf("paths=%v discovered=%d err=%v", paths, report.DiscoveredCandidates, err)
	}
}

func TestDiscoverLinkedDoesNotEnterDescendantsBeyondMaxDepth(t *testing.T) {
	if !canChmodUnreadable() {
		t.Skip("chmod-based descendant pruning test requires a non-root Unix user")
	}
	root := t.TempDir()
	holder := filepath.Join(root, "holder")
	secret := filepath.Join(holder, "secret")
	if err := os.MkdirAll(secret, 0o755); err != nil {
		t.Fatal(err)
	}
	chmodUnreadable(t, holder)
	defer restoreReadable(t, holder)

	class := basicClass(root)
	class.HandlerParameters.Discovery = config.Discovery{Mode: "linked_worktrees", WorktreeMaxDepth: 1}
	report := Report{State: "healthy", encounteredGitDirs: map[string]struct{}{}}
	_, err := discoverLinked(context.Background(), class.Roots[0], class, &report)
	if err != nil {
		t.Fatalf("discoverLinked descended into unreadable descendants beyond max depth: %v", err)
	}
}
