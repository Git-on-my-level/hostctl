package eval

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
)

func TestDirectoryFrontierDefaultDiscoveryEquivalence(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"dir/sub/match-a", "dir/sub/skip-file", "dir/match-a", "match-a", "skip-dir/match-a", "marked/match-a", "marked/KEEP", "disposable/DISPOSE", "prune-a/inside-a"} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, link := range []struct{ name, target string }{{"link-file-a", "match-a"}, {"link-dir-a", "dir"}, {"broken-a", "missing"}} {
		if err := os.Symlink(link.target, filepath.Join(root, link.name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, mode := range []string{"", "bounded"} {
		for _, depth := range []int{0, 1, 3} {
			for _, all := range []bool{false, true} {
				for _, prune := range []bool{false, true} {
					class := config.Class{Handler: "bounded_tree", NameGlobs: []string{"*-a"}, DisposableMarkers: []string{"DISPOSE"}, Roots: []config.Root{{Path: root, MaxDepth: depth, AllChildren: all, ExcludeNames: []string{"skip-dir"}, ExcludeGlobs: []string{"skip-*"}, ExcludeMarkers: []string{"KEEP"}}}, HandlerParameters: config.HandlerParameters{Discovery: config.Discovery{Mode: mode, PruneAtMatch: prune}}, Age: config.AgePolicy{Source: "self"}}
					for _, types := range [][]string{nil, {"file"}, {"directory"}, {"file", "directory"}} {
						class.EntryTypes = types
						want := EvaluateContext(context.Background(), "fixture", class, time.Now())
						got := EvaluateContext(WithSchedule(context.Background(), &Schedule{Window: -1}), "fixture", class, time.Now())
						if !reflect.DeepEqual(got.MatchedPaths, want.MatchedPaths) || got.DiscoveredCandidates != want.DiscoveredCandidates || got.Roots[0].ExcludedEntries != want.Roots[0].ExcludedEntries || !reflect.DeepEqual(got.Candidates, want.Candidates) || !reflect.DeepEqual(got.Withheld, want.Withheld) || !reflect.DeepEqual(got.Assertions, want.Assertions) {
							t.Fatalf("mode=%q depth=%d all=%v prune=%v types=%v\nwant=%+v\ngot=%+v", mode, depth, all, prune, types, want, got)
						}
					}
				}
			}
		}
	}
}

func TestInlineFilesInterruptedDirectoryIsAtomic(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"a", "b", "skip"} {
		if err := os.WriteFile(filepath.Join(root, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	class := config.Class{NameGlobs: []string{"*"}, Roots: []config.Root{{Path: root, MaxDepth: 1, ExcludeNames: []string{"skip"}}}}
	s := &Schedule{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx = WithProgress(ctx, func(phase, path string) {
		if phase == "discovered" {
			cancel()
		}
	})
	if paths, err := s.discover(ctx, class.Roots[0], class, &Report{Name: "fixture"}); !errors.Is(err, context.Canceled) || len(paths) != 0 {
		t.Fatal(paths, err)
	}
	for _, q := range s.Discovery {
		if !reflect.DeepEqual(q.Pending, []string{root}) || len(q.Found) != 0 || q.Excluded != 0 || q.Discovered != 0 {
			t.Fatalf("partially committed directory: %+v", q)
		}
	}
	report := &Report{Name: "fixture"}
	got, err := s.discover(context.Background(), class.Roots[0], class, report)
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(got)
	if !reflect.DeepEqual(got, []string{filepath.Join(root, "a"), filepath.Join(root, "b")}) || report.DiscoveredCandidates != 2 || report.excludedEntries != 1 || len(s.Discovery) != 0 {
		t.Fatal(got, report, s.Discovery)
	}
}

func TestDiscoveryAttributionContainsOnlyPendingDirectories(t *testing.T) {
	root := t.TempDir()
	tree := filepath.Join(root, "tree")
	if err := os.MkdirAll(filepath.Join(tree, "sub", "build"), 0700); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(tree, ".git"), nil, 0600)
	class := config.Class{HandlerParameters: config.HandlerParameters{Discovery: config.Discovery{Mode: "staged_worktrees", WorktreeMarker: ".git", WorktreeMaxDepth: 1, ArtifactMaxDepth: 3, ArtifactNames: []string{"build"}}}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx = WithProgress(ctx, func(phase, path string) {
		if phase == "discovered" {
			cancel()
		}
	})
	s := &Schedule{}
	_, _ = s.discover(ctx, config.Root{Path: root}, class, &Report{Name: "fixture"})
	for _, q := range s.Discovery {
		for path := range q.Worktrees {
			found := false
			for _, pending := range q.Pending {
				found = found || pending == path
			}
			if !found {
				t.Fatalf("processed directory retained attribution: %s", path)
			}
		}
	}
}

func TestScheduleLimitReasonsDistinguishBudgets(t *testing.T) {
	s := &Schedule{}
	s.MarkDiscoveryLimited()
	if got := s.LimitReason(context.Background()); got != "class discovery budget exhausted; next run resumes from the persisted cursor" {
		t.Fatal(got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := s.LimitReason(ctx); got != "whole-run evaluation window exhausted; next run resumes from the persisted cursor" {
		t.Fatal(got)
	}
}

func TestDiscoveryMetricsCoverSuccessFailureAndSharedPhysicalWork(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "file"), nil, 0600)
	class := config.Class{Handler: "bounded_tree", NameGlobs: []string{"*"}, Roots: []config.Root{{Path: root, MaxDepth: 1}}, Age: config.AgePolicy{Source: "self"}}
	for _, scheduled := range []bool{false, true} {
		for _, canceled := range []bool{false, true} {
			ctx, cancel := context.WithCancel(context.Background())
			if canceled {
				cancel()
			}
			if scheduled {
				ctx = WithSchedule(ctx, &Schedule{Window: -1})
			}
			r := EvaluateContext(ctx, "fixture", class, time.Now())
			cancel()
			start, err := time.Parse(time.RFC3339Nano, r.EvaluationStartedAt)
			if err != nil {
				t.Fatal(err)
			}
			end, err := time.Parse(time.RFC3339Nano, r.EvaluationEndedAt)
			if err != nil || end.Before(start) || r.EvaluationDurationSeconds < 0 || r.DiscoveryDurationSeconds > r.EvaluationDurationSeconds {
				t.Fatal(r.EvaluationMetrics, err)
			}
			if !canceled && (r.DiscoveryEntriesVisited != 2 || r.DiscoveryDirectoriesVisited != 1 || r.DiscoveryDurationSeconds <= 0) {
				t.Fatal(r.EvaluationMetrics)
			}
		}
	}
	_, classes := sharedFixture(t)
	s := &Schedule{}
	ctx := WithSchedule(context.Background(), s)
	PrepareSharedDiscovery(ctx, classes)
	for name, c := range classes {
		r := EvaluateContext(ctx, name, c, time.Now())
		if r.DiscoveryDirectoriesVisited <= 0 || r.DiscoveryEntriesVisited < r.DiscoveryDirectoriesVisited || r.DiscoveryDurationSeconds <= 0 || r.DiscoveryDurationSeconds > r.EvaluationDurationSeconds || r.Roots[0].DiscoveryDirectoriesProcessed == nil || *r.Roots[0].DiscoveryDirectoriesProcessed != r.DiscoveryDirectoriesVisited || r.Roots[0].DiscoveryPendingDirectories == nil || *r.Roots[0].DiscoveryPendingDirectories != 0 {
			t.Fatal(name, r.EvaluationMetrics, r.Roots)
		}
	}
}

func TestOperationalMetricsProjectionPreservesCoreJSON(t *testing.T) {
	r := Report{Name: "fixture", State: "healthy", EvaluationMetrics: EvaluationMetrics{EvaluationStartedAt: "2026-10-24T00:00:00Z", EvaluationEndedAt: "2026-10-24T00:00:01Z", EvaluationDurationSeconds: 1, DiscoveryDurationSeconds: 0.5, DiscoveryEntriesVisited: 3, DiscoveryDirectoriesVisited: 1}}
	stable, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	projected, err := json.Marshal(r.WithEvaluationMetrics())
	if err != nil {
		t.Fatal(err)
	}
	var core, observed map[string]any
	json.Unmarshal(stable, &core)
	json.Unmarshal(projected, &observed)
	for _, field := range []string{"evaluation_started_at", "evaluation_ended_at", "evaluation_duration_seconds", "discovery_duration_seconds", "discovery_entries_visited", "discovery_directories_visited"} {
		if _, ok := core[field]; ok {
			t.Fatalf("operational metric entered core identity: %s", field)
		}
		if _, ok := observed[field]; !ok {
			t.Fatalf("reporting projection omitted %s", field)
		}
		delete(observed, field)
	}
	if !reflect.DeepEqual(core, observed) {
		t.Fatal("projection changed safety/evidence JSON")
	}
}
