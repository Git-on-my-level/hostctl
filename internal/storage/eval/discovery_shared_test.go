package eval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
)

func sharedFixture(t *testing.T) (string, map[string]config.Class) {
	t.Helper()
	root := t.TempDir()
	for _, path := range []string{
		"one/.git/build", "one/build/node_modules/build", "one/src/build/deep/build",
		"one/src/node_modules/.venv", "one/blocked/build", "one/drop-name/build",
		"one/drop-glob/build", "one/.build.seeding/id/node_modules/build",
		"one/.node_modules.seeding.id/build", "one/file-artifact", "one/links",
		"group/two/.git", "group/two/build", "group/two/src/.venv", "group/two/drop-name/build",
		"excluded/.git", "excluded/build", "marked/.git", "marked/build",
		"one/nested/.git", "one/nested/build", "too/deep/tree/.git", "too/deep/tree/build",
		"file-marker/build", "link-marker/build", "node_modules/.git", "node_modules/build",
		"build/.git", "build/node_modules", "one/swift-blocked/build", "one/swift-skip/build",
	} {
		if err := os.MkdirAll(filepath.Join(root, path), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{"one/blocked/STOP", "marked/STOP", "one/file-build", "file-marker/.git", "one/swift-blocked/SWIFTSTOP"} {
		if err := os.WriteFile(filepath.Join(root, path), []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for path, target := range map[string]string{
		"one/symlink":      filepath.Join(root, "group/two"),
		"one/src/symlink":  filepath.Join(root, "one/build"),
		"link-worktree":    filepath.Join(root, "one"),
		"one/dangling":     filepath.Join(root, "missing"),
		"one/links/build":  filepath.Join(root, "group/two"),
		"link-marker/.git": filepath.Join(root, "missing-marker"),
	} {
		if err := os.Symlink(target, filepath.Join(root, path)); err != nil {
			t.Fatal(err)
		}
	}
	classes := map[string]config.Class{}
	for i, names := range [][]string{{"build"}, {"node_modules"}, {".venv", "build"}, {"build", "node_modules", "file-build"}} {
		class := stagedArtifactClass(root, 2, i+1)
		class.Roots[0].ExcludeNames = []string{"excluded", "drop-name"}
		class.Roots[0].ExcludeGlobs = []string{"drop-*"}
		class.Roots[0].ExcludeMarkers = []string{"STOP"}
		// Reciprocal artifact exclusions mirror separate live artifact classes.
		// The fourth participant also has extra name/marker exclusions.
		if i%2 == 0 {
			class.Roots[0].ExcludeNames = append(class.Roots[0].ExcludeNames, "node_modules")
		} else if i == 1 {
			class.Roots[0].ExcludeNames = append(class.Roots[0].ExcludeNames, "build")
		}
		class.Roots[0].ExcludeGlobs = append(class.Roots[0].ExcludeGlobs, fmt.Sprintf(".%s.seeding*", names[0]))
		if i == 3 {
			class.Roots[0].ExcludeNames = append(class.Roots[0].ExcludeNames, "swift-skip")
			class.Roots[0].ExcludeMarkers = append(class.Roots[0].ExcludeMarkers, "SWIFTSTOP")
		}
		class.HandlerParameters.Discovery.ArtifactNames = names
		class.HandlerParameters.Discovery.PruneAtArtifactMatch = i%2 == 0
		class.HandlerParameters.Discovery.PruneAtMatch = i%2 != 0
		classes[fmt.Sprintf("class-%d", i)] = class
	}
	return root, classes
}

// Compare the independently implemented solo walker AND the old scheduled
// walker with the shared one. Sorted JSON pins the complete path bytes, not
// just counts; candidate -> worktree attribution is also part of equivalence.
func assertSharedEquivalent(t *testing.T, classes map[string]config.Class) {
	t.Helper()
	for _, readers := range []int{1, 4} {
		t.Run(fmt.Sprintf("readers-%d", readers), func(t *testing.T) {
			assertSharedEquivalentWithReaders(t, classes, readers)
		})
	}
}

func assertSharedEquivalentWithReaders(t *testing.T, classes map[string]config.Class, readers int) {
	t.Helper()
	s := &Schedule{SharedDiscoveryReaders: readers}
	ctx := WithSchedule(context.Background(), s)
	PrepareSharedDiscovery(ctx, classes)
	for name, class := range classes {
		root := class.Roots[0]
		shared, ok := sharedDiscoveryFrom(ctx, name, root)
		if !ok || shared.err != nil {
			t.Fatalf("%s missing/failed shared result: %+v", name, shared)
		}
		for _, scheduled := range []bool{false, true} {
			solo := Report{}
			var paths []string
			var err error
			if scheduled {
				paths, err = (&Schedule{}).discover(context.Background(), root, class, &solo)
			} else {
				paths, err = discoverStaged(context.Background(), root, class, &solo)
			}
			if err != nil {
				t.Fatal(err)
			}
			sort.Strings(paths)
			want, _ := json.Marshal(append([]string{}, paths...))
			got, _ := json.Marshal(shared.names.Found)
			if string(got) != string(want) || !reflect.DeepEqual(shared.names.CandidateWorktrees, solo.candidateWorktrees) || len(shared.names.Found) != solo.DiscoveredCandidates {
				t.Fatalf("%s scheduled=%t: shared %s/%v, solo %s/%v", name, scheduled, got, shared.names.CandidateWorktrees, want, solo.candidateWorktrees)
			}
			if scheduled && shared.names.Excluded != solo.excludedEntries {
				t.Fatalf("%s shared exclusions=%d solo=%d", name, shared.names.Excluded, solo.excludedEntries)
			}
		}
	}
	if len(s.Discovery) != 0 {
		t.Fatal("completed discovery retained queue")
	}
	for _, phase := range []string{"discovery_worktree", "discovered"} {
		partial := &Schedule{SharedDiscoveryReaders: readers, Discovery: map[string]*DiscoveryQueue{}}
		interrupted, cancel := context.WithCancel(context.Background())
		interrupted = WithProgress(interrupted, func(got, _ string) {
			if got == phase {
				cancel()
			}
		})
		_, err := partial.discoverShared(interrupted, stagedGroups(classes)[0])
		cancel()
		if err == nil { // A zero-work fixture may never reach this phase.
			continue
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		encoded, err := json.Marshal(partial.Discovery)
		if err != nil {
			t.Fatal(err)
		}
		resumed := &Schedule{SharedDiscoveryReaders: 5 - readers}
		if err := json.Unmarshal(encoded, &resumed.Discovery); err != nil {
			t.Fatal(err)
		}
		PrepareSharedDiscovery(WithSchedule(context.Background(), resumed), classes)
		for name, roots := range s.sharedDiscovery {
			for root, want := range roots {
				got := resumed.sharedDiscovery[name][root]
				wantJSON, _ := json.Marshal(want.names)
				gotJSON, _ := json.Marshal(got.names)
				if got.err != nil || string(gotJSON) != string(wantJSON) {
					t.Fatalf("%s resume at %s changed names/attribution/exclusions: %s != %s (%v)", name, phase, gotJSON, wantJSON, got.err)
				}
			}
		}
		if len(resumed.Discovery) != 0 {
			t.Fatal("resumed discovery retained queue")
		}
	}
}

func TestSharedStagedDiscoverySoloEquivalence(t *testing.T) {
	_, classes := sharedFixture(t)
	assertSharedEquivalent(t, classes)
	// Both phase boundaries include zero and the exact boundary, with every
	// combination of participant pruning and nested artifact matches.
	for worktreeDepth := 0; worktreeDepth <= 3; worktreeDepth++ {
		for depth := 0; depth <= 4; depth++ {
			t.Run(fmt.Sprintf("depth-%d-%d", worktreeDepth, depth), func(t *testing.T) {
				for name, class := range classes {
					class.HandlerParameters.Discovery.WorktreeMaxDepth = worktreeDepth
					class.HandlerParameters.Discovery.ArtifactMaxDepth = depth
					classes[name] = class
				}
				assertSharedEquivalent(t, classes)
			})
		}
	}
}

func TestSharedStagedGeneratedTreesSoloEquivalence(t *testing.T) {
	// Reproducible generated trees exercise many parent/child match and seeding
	// combinations that are easy to miss in a hand-written union fixture.
	for seed := int64(0); seed < 12; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			root, classes := sharedFixture(t)
			rng := rand.New(rand.NewSource(seed))
			components := []string{"build", "node_modules", ".venv", "src", "drop-name", "drop-glob", ".build.seeding", ".node_modules.seeding.id"}
			for n := 0; n < 65; n++ {
				path := filepath.Join(root, "one")
				for depth := 0; depth < 1+rng.Intn(6); depth++ {
					path = filepath.Join(path, components[rng.Intn(len(components))])
				}
				if err := os.MkdirAll(path, 0700); err != nil {
					t.Fatal(err)
				}
				if n%7 == 0 {
					if err := os.WriteFile(filepath.Join(path, "STOP"), nil, 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			for i := 0; i < 4; i++ {
				name := fmt.Sprintf("class-%d", i)
				class := classes[name]
				class.HandlerParameters.Discovery.ArtifactMaxDepth = rng.Intn(7)
				class.HandlerParameters.Discovery.PruneAtArtifactMatch = rng.Intn(2) == 0
				classes[name] = class
			}
			assertSharedEquivalent(t, classes)
		})
	}
}

func TestSharedStagedGroupIdentityAndBudget(t *testing.T) {
	root := t.TempDir()
	base := stagedArtifactClass(root, 2, 4)
	base.Roots[0].ExcludeNames = []string{"b", "a"}
	base.Roots[0].ExcludeGlobs = []string{"skip-*"}
	base.Roots[0].ExcludeMarkers = []string{"STOP"}
	seconds := 90
	base.EvaluationTimeoutSeconds = &seconds
	other := base
	other.Roots = append([]config.Root{}, base.Roots...)
	other.Roots[0].ExcludeNames = []string{"a", "b"}
	other.Roots = append(other.Roots, config.Root{Path: filepath.Join(root, "other")})
	seconds2 := 180
	other.EvaluationTimeoutSeconds = &seconds2
	groups := stagedGroups(map[string]config.Class{"b": other, "a": base})
	if len(groups) != 1 || groups[0].budget != 60*time.Second {
		t.Fatalf("sum of per-class per-root budgets: %+v", groups)
	}
	key := groups[0].key
	for _, tc := range []struct {
		name   string
		change func(*config.Class)
		share  bool
	}{
		{"root", func(c *config.Class) { c.Roots[0].Path += "-other" }, false},
		{"marker", func(c *config.Class) { c.HandlerParameters.Discovery.WorktreeMarker = "MARK" }, false},
		{"phase-one-depth", func(c *config.Class) { c.HandlerParameters.Discovery.WorktreeMaxDepth++ }, false},
		{"exclude-name", func(c *config.Class) { c.Roots[0].ExcludeNames = []string{"a"} }, true},
		{"exclude-glob", func(c *config.Class) { c.Roots[0].ExcludeGlobs = []string{"other-*"} }, true},
		{"exclude-marker", func(c *config.Class) { c.Roots[0].ExcludeMarkers = []string{"OTHER"} }, true},
		{"artifact-depth", func(c *config.Class) { c.HandlerParameters.Discovery.ArtifactMaxDepth++ }, true},
		{"artifact-names", func(c *config.Class) { c.HandlerParameters.Discovery.ArtifactNames = []string{"node_modules"} }, true},
		{"prune", func(c *config.Class) { c.HandlerParameters.Discovery.PruneAtArtifactMatch = false }, true},
		{"entry-types", func(c *config.Class) { c.EntryTypes = []string{"file"} }, true},
		{"min-size", func(c *config.Class) { c.MinSizeBytes = 123 }, true},
		{"age", func(c *config.Class) { c.Age.MinAgeHours++ }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := other
			changed.Roots = append([]config.Root{}, other.Roots...)
			tc.change(&changed)
			got := stagedGroups(map[string]config.Class{"a": base, "b": changed})
			if !tc.share {
				if len(got) != 0 {
					t.Fatal("incompatible phase-one selectors shared")
				}
			} else if len(got) != 1 || got[0].key == key {
				t.Fatal("changed selector reused checkpoint identity", got)
			}
		})
	}
}

func TestSharedStagedDeadlineResumeAndMembershipInvalidation(t *testing.T) {
	_, classes := sharedFixture(t)
	group := stagedGroups(classes)[0]
	s := &Schedule{Discovery: map[string]*DiscoveryQueue{}}
	ctx, cancel := context.WithCancel(context.Background())
	ctx = WithProgress(ctx, func(phase, path string) {
		if phase == "discovered" {
			cancel()
		}
	})
	if _, err := s.discoverShared(ctx, group); !errors.Is(err, context.Canceled) {
		t.Fatal("partial discovery succeeded", err)
	}
	encoded, err := json.Marshal(s.Discovery)
	if err != nil {
		t.Fatal(err)
	}
	next := &Schedule{}
	if err := json.Unmarshal(encoded, &next.Discovery); err != nil {
		t.Fatal(err)
	}
	ctx = WithSchedule(context.Background(), next)
	PrepareSharedDiscovery(ctx, classes)
	for name, class := range classes {
		got, _ := sharedDiscoveryFrom(ctx, name, class.Roots[0])
		want := &Report{}
		paths, err := (&Schedule{}).discover(context.Background(), class.Roots[0], class, want)
		sort.Strings(paths)
		if got.err != nil || err != nil || !reflect.DeepEqual(got.names.Found, append([]string{}, paths...)) || !reflect.DeepEqual(got.names.CandidateWorktrees, want.candidateWorktrees) || got.names.Excluded != want.excludedEntries {
			t.Fatalf("resume changed %s candidates: %+v / %v (%v)", name, got, paths, err)
		}
	}
	// A complete scan is not a reusable cache on the following invocation.
	added := filepath.Join(group.participants[0].root.Path, "one", "later", "build")
	if err := os.MkdirAll(added, 0700); err != nil {
		t.Fatal(err)
	}
	PrepareSharedDiscovery(ctx, classes)
	if !contains(next.sharedDiscovery["class-3"][discoveryHash(classes["class-3"].Roots[0])].names.Found, added) {
		t.Fatal("completed scan cached across runs")
	}
	// Reload the unfinished old checkpoint, then change a selector or membership.
	for _, change := range []string{"selector", "exclude-name", "exclude-glob", "exclude-marker", "membership", "solo"} {
		t.Run(change, func(t *testing.T) {
			updated := map[string]config.Class{}
			for name, class := range classes {
				updated[name] = class
			}
			switch change {
			case "selector":
				c := updated["class-0"]
				c.HandlerParameters.Discovery.ArtifactNames = []string{"other"}
				updated["class-0"] = c
			case "exclude-name", "exclude-glob", "exclude-marker":
				c := updated["class-0"]
				c.Roots = append([]config.Root{}, c.Roots...)
				switch change {
				case "exclude-name":
					c.Roots[0].ExcludeNames = []string{"one"}
				case "exclude-glob":
					c.Roots[0].ExcludeGlobs = []string{"one*"}
				case "exclude-marker":
					c.Roots[0].ExcludeMarkers = []string{"SWIFTSTOP"}
				}
				updated["class-0"] = c
			case "membership":
				delete(updated, "class-0")
			case "solo":
				for name := range updated {
					if name != "class-0" {
						delete(updated, name)
					}
				}
			}
			reloaded := &Schedule{}
			if err := json.Unmarshal(encoded, &reloaded.Discovery); err != nil {
				t.Fatal(err)
			}
			// This sentinel must not survive a group identity change.
			reloaded.Discovery[group.key].Shared.Results["class-0"].Found = append(reloaded.Discovery[group.key].Shared.Results["class-0"].Found, "/invalid")
			PrepareSharedDiscovery(WithSchedule(context.Background(), reloaded), updated)
			if _, ok := reloaded.Discovery[group.key]; ok {
				t.Fatal("obsolete shared checkpoint retained")
			}
			for _, roots := range reloaded.sharedDiscovery {
				for _, result := range roots {
					if result.err != nil || contains(result.names.Found, "/invalid") {
						t.Fatal("obsolete shared checkpoint reused", result.err)
					}
				}
			}
		})
	}
}

func TestSharedStagedDeadlineReportedOnEveryClass(t *testing.T) {
	_, classes := sharedFixture(t)
	c := classes["class-0"]
	c.Roots = append([]config.Root{{Path: filepath.Join(c.Roots[0].Path, "unshared")}}, c.Roots...)
	classes["class-0"] = c
	s := &Schedule{}
	ctx, cancel := context.WithDeadline(WithSchedule(context.Background(), s), time.Now().Add(-time.Second))
	defer cancel()
	PrepareSharedDiscovery(ctx, classes)
	for name, class := range classes {
		report := EvaluateContext(ctx, name, class, time.Now())
		if len(report.Roots) != 1 || report.Roots[0].DiscoveryComplete || !strings.Contains(report.Roots[0].Error, "discovery: deadline_exhausted") || report.Roots[0].DiscoveryGroupID == "" || report.Roots[0].DiscoveryBudgetSeconds != stagedGroups(classes)[0].budget.Seconds() || report.State != "indeterminate" || len(report.Candidates) != 0 {
			t.Fatalf("%s did not visibly refuse shared deadline: %+v", name, report)
		}
	}
	if len(s.Discovery) != 1 || !s.Deferred {
		t.Fatal("deadline lost resumable group or limit evidence")
	}
}

func TestSharedStagedMalformedCheckpointFailsClosed(t *testing.T) {
	_, classes := sharedFixture(t)
	group := stagedGroups(classes)[0]
	for _, tc := range []struct {
		name    string
		corrupt func(*SharedDiscoveryQueue)
	}{
		{"missing-queue", func(q *SharedDiscoveryQueue) {}},
		{"unknown-class", func(q *SharedDiscoveryQueue) { q.Pending[0].Active = []string{"unknown"} }},
		{"outside-root", func(q *SharedDiscoveryQueue) { q.Pending[0].Path = "/outside" }},
		{"missing-results", func(q *SharedDiscoveryQueue) { delete(q.Results, "class-0") }},
		{"missing-pending", func(q *SharedDiscoveryQueue) { q.Pending = nil }},
		{"missing-found", func(q *SharedDiscoveryQueue) { q.Results["class-0"].Found = nil }},
		{"outside-worktree", func(q *SharedDiscoveryQueue) { q.Pending[0].Worktree = "/outside" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Schedule{}
			ctx, cancel := context.WithCancel(WithSchedule(context.Background(), s))
			cancel()
			PrepareSharedDiscovery(ctx, classes)
			if tc.name == "missing-queue" {
				s.Discovery[group.key].Shared = nil
			} else {
				tc.corrupt(s.Discovery[group.key].Shared)
			}
			PrepareSharedDiscovery(WithSchedule(context.Background(), s), classes)
			for _, roots := range s.sharedDiscovery {
				for _, result := range roots {
					if result.err == nil || result.names != nil {
						t.Fatal("malformed state exposed names")
					}
				}
			}
		})
	}
}

func TestSharedStagedReadsEachDirectoryOnceAndRetriesAtomically(t *testing.T) {
	root, classes := sharedFixture(t)
	group := stagedGroups(classes)[0]
	s := &Schedule{Discovery: map[string]*DiscoveryQueue{}}
	var readsMu sync.Mutex
	reads := map[string]int{}
	q, err := s.discoverSharedWithReader(context.Background(), group, func(path string) ([]fs.DirEntry, error) {
		readsMu.Lock()
		reads[path]++
		readsMu.Unlock()
		return readDiscoveryDirectory(path)
	})
	if err != nil {
		t.Fatal(err)
	}
	for path, count := range reads {
		if count != 1 {
			t.Fatalf("directory read %d times: %s", count, path)
		}
	}
	if reads[root] != 1 || reads[filepath.Join(root, "one")] != 1 || reads[filepath.Join(root, "one", "build")] != 1 {
		t.Fatal("walk did not share phase one and phase two", reads)
	}
	// Fail on a matching directory which another class must still descend.
	// No candidate or exclusion may commit before its child read succeeds.
	s = &Schedule{Discovery: map[string]*DiscoveryQueue{}}
	failed := filepath.Join(root, "one", "build")
	_, err = s.discoverSharedWithReader(context.Background(), group, func(path string) ([]fs.DirEntry, error) {
		if path == failed {
			return nil, fs.ErrPermission
		}
		return readDiscoveryDirectory(path)
	})
	if !errors.Is(err, fs.ErrPermission) {
		t.Fatal(err)
	}
	for _, result := range s.Discovery[group.key].Shared.Results {
		if contains(result.Found, failed) {
			t.Fatal("candidate committed before failed directory read")
		}
	}
	resumed, err := s.discoverShared(context.Background(), group)
	if err != nil || !reflect.DeepEqual(resumed, q) {
		t.Fatalf("retry duplicated/lost discovery: %v", err)
	}
}

func TestSharedStagedRepeatedRootDeclarationsStayIndependent(t *testing.T) {
	root, _ := sharedFixture(t)
	a := stagedArtifactClass(root, 2, 4)
	a.Roots = append(a.Roots, a.Roots[0])
	if len(stagedGroups(map[string]config.Class{"a": a})) != 0 {
		t.Fatal("repeated roots of one class were mistaken for multiple classes")
	}
	// Same path, unlike root exclusions: declarations share one group but
	// must consume independent results and contribute their own budgets.
	a.Roots[0].ExcludeNames = []string{"one"}
	b, c := a, a
	b.Roots = []config.Root{a.Roots[0]}
	c.Roots = []config.Root{a.Roots[1]}
	classes := map[string]config.Class{"a": a, "b": b, "c": c}
	groups := stagedGroups(classes)
	if len(groups) != 1 || len(groups[0].participants) != 4 {
		t.Fatal("root declarations did not share independently", groups)
	}
	ctx := WithSchedule(context.Background(), &Schedule{})
	PrepareSharedDiscovery(ctx, classes)
	for name, class := range classes {
		for _, root := range class.Roots {
			got, ok := sharedDiscoveryFrom(ctx, name, root)
			want, err := (&Schedule{}).discover(context.Background(), root, class, &Report{})
			sort.Strings(want)
			if !ok || got.err != nil || err != nil || !reflect.DeepEqual(got.names.Found, append([]string{}, want...)) || got.budget != 2*discoveryBudget(a)+discoveryBudget(b)+discoveryBudget(c) {
				t.Fatalf("%s repeated root lost its own discovery: %+v / %v (%v)", name, got, want, err)
			}
		}
	}
}

// Construct the four live policy shapes without reading any host prescription.
func TestSharedStagedFourArtifactPolicyShapesFormOneGroup(t *testing.T) {
	root, _ := sharedFixture(t)
	for _, path := range []string{"one/.build", "one/swift-blocked/.build", "one/swift-skip/.build"} {
		if err := os.MkdirAll(filepath.Join(root, path), 0700); err != nil {
			t.Fatal(err)
		}
	}
	classes := map[string]config.Class{}
	artifacts := []string{"build", "node_modules", ".venv", ".build"}
	for i, name := range []string{"artifacts", "node-dependencies", "python-environments", "swift-products"} {
		c := stagedArtifactClass(root, 4, 8)
		seconds := 900
		c.EvaluationTimeoutSeconds = &seconds
		c.HandlerParameters.Discovery.ArtifactNames = []string{artifacts[i]}
		c.Roots[0].ExcludeNames = []string{".git"}
		for j, other := range artifacts {
			if i != j {
				c.Roots[0].ExcludeNames = append(c.Roots[0].ExcludeNames, other)
			}
		}
		c.Roots[0].ExcludeGlobs = []string{"." + artifacts[i] + ".seeding*"}
		if name == "swift-products" {
			c.Roots[0].ExcludeNames = append(c.Roots[0].ExcludeNames, "swift-skip")
			c.Roots[0].ExcludeMarkers = []string{"SWIFTSTOP"}
		}
		classes[name] = c
	}
	groups := stagedGroups(classes)
	if len(groups) != 1 || len(groups[0].participants) != 4 || groups[0].budget != 1200*time.Second {
		t.Fatalf("four differing root policies must share one pooled traversal: %+v", groups)
	}
	assertSharedEquivalent(t, classes)
	ctx := WithSchedule(context.Background(), &Schedule{})
	PrepareSharedDiscovery(ctx, classes)
	for name, c := range classes {
		got, ok := sharedDiscoveryFrom(ctx, name, c.Roots[0])
		if !ok || got.err != nil || len(got.names.Found) == 0 {
			t.Fatalf("%s fixture did not exercise candidates: %+v", name, got)
		}
	}
}

func TestSharedStagedExcludedWorktreeDoesNotRegainParticipant(t *testing.T) {
	root := t.TempDir()
	for _, path := range []string{"blocked/.git", "blocked/build", "kept/.git", "kept/build"} {
		if err := os.MkdirAll(filepath.Join(root, path), 0700); err != nil {
			t.Fatal(err)
		}
	}
	a := stagedArtifactClass(root, 4, 4)
	b := stagedArtifactClass(root, 4, 4)
	a.Roots[0].ExcludeNames = []string{"blocked"}
	classes := map[string]config.Class{"a": a, "b": b}
	assertSharedEquivalent(t, classes)
	group := stagedGroups(classes)[0]
	s := &Schedule{Discovery: map[string]*DiscoveryQueue{}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx = WithProgress(ctx, func(phase, path string) {
		if phase == "discovery_worktree" && path == filepath.Join(root, "blocked") {
			cancel()
		}
	})
	q, err := s.discoverShared(ctx, group)
	if !errors.Is(err, context.Canceled) {
		t.Fatal("did not interrupt at worktree transition", err)
	}
	for _, item := range q.Pending {
		if item.Worktree == filepath.Join(root, "blocked") {
			if !reflect.DeepEqual(item.Active, []string{"b"}) {
				t.Fatalf("excluded class regained worktree participation: %+v", item)
			}
			return
		}
	}
	t.Fatal("missing phase-two checkpoint entry")
}

func TestSharedStagedMemoizesIdenticalRootExclusionsPerItem(t *testing.T) {
	root, classes := sharedFixture(t)
	// Two sets with different ordering must share probes; the other two sets
	// differ, so applying one participant's answer to the others would be wrong.
	a, b := classes["class-0"], classes["class-1"]
	b.Roots = append([]config.Root{}, a.Roots...)
	b.Roots[0].ExcludeNames = append([]string{}, a.Roots[0].ExcludeNames...)
	sort.Sort(sort.Reverse(sort.StringSlice(b.Roots[0].ExcludeNames)))
	b.Roots[0].ExcludeMarkers = []string{"STOP"}
	classes["class-1"] = b
	if rootExclusionDigest(a.Roots[0]) != rootExclusionDigest(b.Roots[0]) {
		t.Fatal("ordering changed exclusion-set identity")
	}
	var probesMu sync.Mutex
	probes := map[string]map[string]int{}
	s := &Schedule{Discovery: map[string]*DiscoveryQueue{}}
	_, err := s.discoverSharedWithProbes(context.Background(), stagedGroups(classes)[0], readDiscoveryDirectory, func(r config.Root, path string, entry fs.DirEntry, report *Report) (bool, error) {
		probesMu.Lock()
		defer probesMu.Unlock()
		if probes[path] == nil {
			probes[path] = map[string]int{}
		}
		probes[path][rootExclusionDigest(r)]++
		return excludedByRoot(r, path, entry, report)
	})
	if err != nil {
		t.Fatal(err)
	}
	for path, sets := range probes {
		for _, count := range sets {
			if count != 1 {
				t.Fatalf("repeated exclusion probe for one set/item: %s (%d)", path, count)
			}
		}
	}
	if len(probes[filepath.Join(root, "one")]) != 3 {
		t.Fatal("distinct root policies did not get independent probes", probes)
	}
	assertSharedEquivalent(t, classes)
}

func TestDiscoveryReadersNonPositiveFallsBackToDefault(t *testing.T) {
	for _, n := range []int{-5, -1, 0} {
		if got := (&Schedule{SharedDiscoveryReaders: n}).discoveryReaders(); got != 4 {
			t.Fatalf("discoveryReaders(%d) = %d, want 4", n, got)
		}
	}
	if got := (&Schedule{SharedDiscoveryReaders: 2}).discoveryReaders(); got != 2 {
		t.Fatalf("discoveryReaders(2) = %d, want 2", got)
	}
}
