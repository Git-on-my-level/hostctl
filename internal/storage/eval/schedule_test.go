package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
)

func TestScheduleResumesOnlyPastStartedCandidates(t *testing.T) {
	s := &Schedule{Window: 2}
	paths := []string{"/a", "/b", "/c", "/d"}
	if got := s.Select("trees", paths); !reflect.DeepEqual(got, paths[:2]) {
		t.Fatal(got)
	}
	s.Started("trees", "/a") // deadline before /b started
	data, _ := json.Marshal(s.Last)
	next := &Schedule{Window: 2}
	json.Unmarshal(data, &next.Last)
	if got := next.Select("trees", paths); !reflect.DeepEqual(got, paths[1:3]) {
		t.Fatal(got)
	}
	next.Started("trees", "/c")
	next.Select("trees", paths)
	next.Started("trees", "/d")
	if got := next.Select("trees", paths); !reflect.DeepEqual(got, paths[:2]) {
		t.Fatal(got)
	}
	if !s.Deferred {
		t.Fatal("silent candidate window cap")
	}
}
func TestDiscoveryQueueSurvivesDeadlineAndDoesNotCacheAdmission(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"a", "b", "c"} {
		p := filepath.Join(root, name)
		os.Mkdir(p, 0700)
		os.WriteFile(filepath.Join(p, ".git"), []byte("gitdir: missing\n"), 0600)
	}
	class := config.Class{HandlerParameters: config.HandlerParameters{Discovery: config.Discovery{Mode: "linked_worktrees", WorktreeMaxDepth: 1}}}
	r := config.Root{Path: root, MaxDepth: 1}
	key := discoveryQueueKey("", class, r)
	s := &Schedule{Discovery: map[string]*DiscoveryQueue{key: {Pending: []string{filepath.Join(root, "b"), filepath.Join(root, "c")}, Found: []string{filepath.Join(root, "a")}, Discovered: 1}}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if found, err := s.discover(ctx, r, class, &Report{}); err == nil || len(found) != 0 {
		t.Fatal("partial discovery became actionable", found, err)
	}
	// Persist/reload scheduling names, then remove one. Discovery never promotes
	// the stale name into an eligible candidate; evaluation must recheck it.
	data, _ := json.Marshal(s.Discovery)
	next := &Schedule{}
	json.Unmarshal(data, &next.Discovery)
	os.RemoveAll(filepath.Join(root, "b"))
	report := Report{}
	found, err := next.discover(context.Background(), r, class, &report)
	if err != nil || !reflect.DeepEqual(found, []string{filepath.Join(root, "a"), filepath.Join(root, "c")}) {
		t.Fatal(found, err)
	}
	if len(report.Candidates) != 0 || len(next.Discovery) != 0 {
		t.Fatal("queue cached admission or failed to reset")
	}
}

type budgetContext struct {
	context.Context
	calls int
}

func (c *budgetContext) Err() error {
	c.calls++
	// The first child checks its gitfile in addition to the queue deadline.
	if c.calls > 3 {
		return context.DeadlineExceeded
	}
	return nil
}
func TestDiscoveryQueueActuallyMakesProgressBeforeDeadline(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"a", "b", "c"} {
		p := filepath.Join(root, name)
		os.Mkdir(p, 0700)
		os.WriteFile(filepath.Join(p, ".git"), []byte("gitdir: missing\n"), 0600)
	}
	class := config.Class{HandlerParameters: config.HandlerParameters{Discovery: config.Discovery{Mode: "linked_worktrees", WorktreeMaxDepth: 1}}}
	r := config.Root{Path: root, MaxDepth: 1}
	s := &Schedule{}
	if _, err := s.discover(&budgetContext{Context: context.Background()}, r, class, &Report{}); err == nil {
		t.Fatal("deadline missing")
	}
	key := discoveryQueueKey("", class, r)
	if len(s.Discovery[key].Found) != 1 || len(s.Discovery[key].Pending) != 2 {
		t.Fatal(s.Discovery[key])
	}
	report := Report{}
	found, err := s.discover(context.Background(), r, class, &report)
	if err != nil || len(found) != 3 || report.DiscoveredCandidates != 3 {
		t.Fatal(found, err, report)
	}
}
func TestWorkerStartOrderCannotMoveCursorBackward(t *testing.T) {
	s := &Schedule{Window: 4}
	s.Select("trees", []string{"/a", "/b", "/c", "/d"})
	s.Started("trees", "/c")
	s.Started("trees", "/a")
	if s.Last["trees"] != "/c" {
		t.Fatal(s.Last)
	}
}

func TestQueuedDiscoveryMatchesExistingSelectors(t *testing.T) {
	for _, mode := range []string{"bounded", "staged_worktrees"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			for _, name := range []string{"one/node_modules", "two/deep/node_modules", "skip/node_modules", "one/.node_modules.seeding/id/node_modules"} {
				if err := os.MkdirAll(filepath.Join(root, name), 0700); err != nil {
					t.Fatal(err)
				}
			}
			os.WriteFile(filepath.Join(root, "one", ".git"), []byte("gitdir: unused\n"), 0600)
			os.WriteFile(filepath.Join(root, "two", ".git"), []byte("gitdir: unused\n"), 0600)
			r := config.Root{Path: root, MaxDepth: 4, ExcludeNames: []string{"skip"}}
			cl := config.Class{Roots: []config.Root{r}, NameGlobs: []string{"node_modules"}, HandlerParameters: config.HandlerParameters{Discovery: config.Discovery{Mode: mode, WorktreeMarker: ".git", WorktreeMaxDepth: 2, ArtifactMaxDepth: 4, ArtifactNames: []string{"node_modules"}, PruneAtMatch: true, PruneAtArtifactMatch: true}}}
			old, new := Report{}, Report{}
			var want []string
			var err error
			if mode == "bounded" {
				want, err = discoverBounded(context.Background(), r, cl, &old)
			} else {
				want, err = discoverStaged(context.Background(), r, cl, &old)
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err := (&Schedule{}).discover(context.Background(), r, cl, &new)
			sort.Strings(want)
			sort.Strings(got)
			if err != nil || !reflect.DeepEqual(got, want) || old.DiscoveredCandidates != new.DiscoveredCandidates {
				t.Fatalf("got %v/%d want %v/%d: %v", got, new.DiscoveredCandidates, want, old.DiscoveredCandidates, err)
			}
			if mode == "staged_worktrees" && !reflect.DeepEqual(old.candidateWorktrees, new.candidateWorktrees) {
				t.Fatal(new.candidateWorktrees, old.candidateWorktrees)
			}
		})
	}
}

func TestClassPoolResumesPastStartedClassesAfterParentDeadline(t *testing.T) {
	s := &Schedule{}
	ctx, cancel := context.WithCancel(WithSchedule(context.Background(), s))
	names := []string{"a", "b", "c", "d"}
	if got := ScheduledClasses(ctx, names); !reflect.DeepEqual(got, names) {
		t.Fatal(got)
	}
	BeginScheduledClass(ctx, "b")
	BeginScheduledClass(ctx, "a") // concurrent start order
	cancel()
	BeginScheduledClass(ctx, "c") // assigned after expiry is not started
	next := WithSchedule(context.Background(), &Schedule{LastClass: s.LastClass})
	if got := ScheduledClasses(next, names); !reflect.DeepEqual(got, []string{"c", "d", "a", "b"}) {
		t.Fatal("class prefix starved later work", got)
	}
}
func TestPrefetchTimeoutAdvancesCandidateAndPreservesGateBudget(t *testing.T) {
	s := &Schedule{Window: 2}
	paths := s.Select("artifacts", []string{"/a", "/b"})
	parent, stop := context.WithTimeout(WithSchedule(context.Background(), s), 5*time.Second)
	defer stop()
	ctx, cancel := context.WithTimeout(parent, 10*time.Millisecond)
	defer cancel()
	cache := NewTrackedStateCache()
	cache.pending["/a"] = &trackedStateProbe{done: make(chan struct{})}
	report := Report{Name: "artifacts"}
	cl := config.Class{HandlerParameters: config.HandlerParameters{Discovery: config.Discovery{Mode: "linked_worktrees"}}}
	prefetchTrackedStates(ctx, cl, paths, &report, cache)
	if parent.Err() != nil || s.Last["artifacts"] != "/a" {
		t.Fatal("prefetch consumed gate budget or lost cursor", parent.Err(), s.Last)
	}
	if _, ok := report.trackedStates["/b"]; ok {
		t.Fatal("prefetch visited an unstarted candidate after its deadline")
	}
	next := s.Select("artifacts", paths)
	if next[0] != "/b" {
		t.Fatal("prefetch restarted the same timed-out path", next)
	}
}

func TestUnattendedEvaluationPassesIneligiblePrefixWithoutItemWindow(t *testing.T) {
	root := t.TempDir()
	for n := 0; n < 100; n++ {
		path := filepath.Join(root, fmt.Sprintf("%03d", n))
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
		if n < 90 {
			os.WriteFile(filepath.Join(path, "DISK_SPACE_KEEP"), nil, 0600)
		}
	}
	class := config.Class{Eligibility: "auto", Handler: "bounded_tree", HandlerParameters: config.HandlerParameters{Discovery: config.Discovery{Mode: "bounded"}}, Roots: []config.Root{{Path: root, MaxDepth: 1, AllChildren: true}}, ProtectMarkers: []string{"DISK_SPACE_KEEP"}, Age: config.AgePolicy{Source: "self"}}
	schedule := &Schedule{Window: -1}
	report := EvaluateContext(WithSchedule(context.Background(), schedule), "cache", class, time.Now())
	if report.EligibleCandidates != 10 || report.MatchedCandidates != 100 || schedule.Deferred {
		t.Fatalf("ineligible prefix spent the evaluation window: %+v", report)
	}
	if len(report.Withheld) != 90 {
		t.Fatal("pins lost")
	}
}

func TestObservedSizesIgnoreDescendantsEvaluatedBeforeTheirParent(t *testing.T) {
	now := time.Now()
	report := Report{MatchedCandidates: 3}
	accountObservedSizes(&report, []candidateResult{
		{candidate: evaluatedCandidate{candidate: Candidate{Path: "/targets/a/nested", AgeTime: now, SizeBytes: 6, sizeComplete: true}}},
		{candidate: evaluatedCandidate{candidate: Candidate{Path: "/targets/a-other", AgeTime: now, SizeBytes: 3, sizeComplete: true}}},
		{candidate: evaluatedCandidate{candidate: Candidate{Path: "/targets/a", AgeTime: now, SizeBytes: 9, sizeComplete: true}}},
	})
	if report.ObservedBytes != 12 || !report.ObservedSizeComplete {
		t.Fatalf("observed byte count=%d complete=%t", report.ObservedBytes, report.ObservedSizeComplete)
	}
}

func TestFlatDiscoveryBatchesDrainAndRotate(t *testing.T) {
	previous := maxTraversalEntries
	maxTraversalEntries = 3
	t.Cleanup(func() { maxTraversalEntries = previous })
	for _, all := range []bool{true, false} {
		root := t.TempDir()
		class := basicClass(root)
		class.Roots[0].AllChildren = all
		if !all {
			class.NameGlobs = []string{"item-*"}
		}
		for i := 0; i < 5; i++ {
			if err := os.Mkdir(filepath.Join(root, fmt.Sprintf("item-%d", i)), 0700); err != nil {
				t.Fatal(err)
			}
		}
		run := func(s *Schedule) Report {
			r := EvaluateContext(WithSchedule(context.Background(), s), "flat", class, time.Now())
			if r.State != "healthy" || r.EligibleCandidates != r.DiscoveredCandidates || r.DiscoveredCandidates > maxTraversalEntries {
				t.Fatalf("batch = %+v", r)
			}
			return r
		}
		first := &Schedule{}
		r := run(first)
		if !first.Deferred || !r.Truncated || r.Roots[0].DiscoveryComplete || r.Roots[0].Budget == nil || r.EligibleCandidates != 3 {
			t.Fatalf("missing bounded coverage: %+v", r)
		}
		// A retained or unmatched prefix must not hide the tail forever.
		data, err := json.Marshal(first.Discovery)
		if err != nil {
			t.Fatal(err)
		}
		second := &Schedule{}
		if err := json.Unmarshal(data, &second.Discovery); err != nil {
			t.Fatal(err)
		}
		tail := run(second)
		if !second.Deferred || !tail.Truncated || tail.EligibleCandidates != 2 || len(second.Discovery) != 0 {
			t.Fatalf("tail = %+v", tail)
		}
		for _, c := range tail.Candidates {
			for _, seen := range r.Candidates {
				if c.Path == seen.Path {
					t.Fatal("tail repeated a prefix entry")
				}
			}
			if err := os.Remove(c.Path); err != nil {
				t.Fatal(err)
			}
		}
		// A now stale offset beyond EOF restarts on the smaller directory.
		last := &Schedule{Discovery: first.Discovery}
		drained := run(last)
		if last.Deferred || drained.Truncated || !drained.Roots[0].DiscoveryComplete || drained.EligibleCandidates != 3 || len(last.Discovery) != 0 {
			t.Fatalf("drained = %+v", drained)
		}
	}
}
