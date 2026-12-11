package eval

import (
	"context"
	"github.com/Git-on-my-level/hostctl/internal/config"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWorktreeDiscoveryHonorsRootExclusions(t *testing.T) {
	for _, mode := range []string{"staged_worktrees", "linked_worktrees"} {
		for _, exclusion := range []string{"name", "glob", "marker"} {
			t.Run(mode+"/"+exclusion, func(t *testing.T) {
				root := t.TempDir()
				excluded := filepath.Join(root, "keep-this")
				if err := os.MkdirAll(filepath.Join(excluded, ".build"), 0755); err != nil {
					t.Fatal(err)
				}
				// An invalid marker would fail linked discovery if the excluded directory
				// were probed. Scope must prune it before asking the Git authority.
				if err := os.WriteFile(filepath.Join(excluded, ".git"), []byte("invalid git marker"), 0644); err != nil {
					t.Fatal(err)
				}
				r := config.Root{Path: root, MaxDepth: 3}
				switch exclusion {
				case "name":
					r.ExcludeNames = []string{"keep-this"}
				case "glob":
					r.ExcludeGlobs = []string{"keep-*"}
				case "marker":
					r.ExcludeMarkers = []string{"KEEP"}
					if err := os.WriteFile(filepath.Join(excluded, "KEEP"), nil, 0644); err != nil {
						t.Fatal(err)
					}
				}
				class := basicClass(root)
				class.HandlerParameters.Discovery = config.Discovery{Mode: mode, WorktreeMarker: ".git", WorktreeMaxDepth: 3, ArtifactNames: []string{".build"}, ArtifactMaxDepth: 3, PruneAtArtifactMatch: true}
				report := Report{State: "healthy"}
				var paths []string
				var err error
				if mode == "staged_worktrees" {
					paths, err = discoverStaged(context.Background(), r, class, &report)
				} else {
					paths, err = discoverLinked(context.Background(), r, class, &report)
				}
				if err != nil || len(paths) != 0 || report.DiscoveredCandidates != 0 {
					t.Fatalf("paths=%v report=%+v err=%v", paths, report, err)
				}
			})
		}
	}
}

func TestStagedArtifactExclusionRetainsOtherArtifacts(t *testing.T) {
	root := t.TempDir()
	wt := filepath.Join(root, "worktree")
	for _, dir := range []string{".git", "excluded/.build", "included/.build"} {
		if err := os.MkdirAll(filepath.Join(wt, dir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	class := basicClass(root)
	class.HandlerParameters.Discovery = config.Discovery{Mode: "staged_worktrees", WorktreeMarker: ".git", WorktreeMaxDepth: 2, ArtifactNames: []string{".build"}, ArtifactMaxDepth: 3, PruneAtArtifactMatch: true}
	report := Report{State: "healthy"}
	paths, err := discoverStaged(context.Background(), config.Root{Path: root, MaxDepth: 3, ExcludeNames: []string{"excluded"}}, class, &report)
	if err != nil || len(paths) != 1 || paths[0] != filepath.Join(wt, "included/.build") {
		t.Fatalf("paths=%v err=%v", paths, err)
	}
}

func TestEvaluationWindowRemainsBoundedByParent(t *testing.T) {
	class := basicClass(t.TempDir())
	if evaluationTimeout(class) != 2*time.Minute {
		t.Fatal("default changed")
	}
	seconds := 600
	class.EvaluationTimeoutSeconds = &seconds
	if evaluationTimeout(class) != 10*time.Minute {
		t.Fatal("configured window ignored")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	report := EvaluateContext(ctx, "large", class, time.Now())
	if report.State != "indeterminate" || assertionStatus(report.Assertions, "evaluation_complete") != "failed" {
		t.Fatalf("parent cancellation ignored: %+v", report)
	}
}
