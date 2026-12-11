package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	storageeval "github.com/Git-on-my-level/hostctl/internal/storage/eval"
	"github.com/Git-on-my-level/hostctl/internal/storage/model"
	storageplan "github.com/Git-on-my-level/hostctl/internal/storage/plan"
)

func TestScheduledSharedDiscoveryPreservesGatesAndPlan(t *testing.T) {
	root := t.TempDir()
	worktree := filepath.Join(root, "tree")
	if err := os.Mkdir(worktree, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(worktree, ".gitignore"), []byte("build/\nnode_modules/\n.venv/\nproducts/\n"), 0600); err != nil {
		t.Fatal(err)
	}
	appInitGit(t, worktree)
	// Age uses ctime as well as mtime. Move the observation clock, rather than
	// pretending Chtimes can backdate inode changes on either platform.
	now := time.Now().UTC().Add(72 * time.Hour).Truncate(time.Second)
	old := now.Add(-48 * time.Hour)
	for _, path := range []string{"build", "sub/build", "young/build", "node_modules", "sub/node_modules", ".venv", "products"} {
		path = filepath.Join(worktree, path)
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, "payload"), []byte("fixture bytes"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	young := now.Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(worktree, "young/build"), young, young); err != nil {
		t.Fatal(err)
	}
	storage := &config.Storage{Classes: map[string]config.Class{}}
	storage.Plans.MaxAgeMinutes = 30
	readers := 3
	storage.Automatic.SharedDiscoveryReaders = &readers
	storage.Automatic.MaxItems = 100
	storage.Automatic.MaxBytesGiB = 1
	for _, name := range []string{"build", "node_modules", ".venv", "products"} {
		class := config.Class{
			Eligibility: "auto", Handler: "worktree_artifacts",
			HandlerParameters: config.HandlerParameters{Discovery: config.Discovery{Mode: "staged_worktrees", WorktreeMarker: ".git", WorktreeMaxDepth: 1, ArtifactMaxDepth: 4, ArtifactNames: []string{name}, PruneAtArtifactMatch: true}},
			Roots:             []config.Root{{Path: root, MaxDepth: 1}},
			Age:               config.AgePolicy{Source: "self"},
			ProtectMarkers:    []string{"KEEP"},
			Sentinels:         map[string]config.Sentinel{"ignored": {Type: "git_ignored"}, "untracked": {Type: "git_tracked_empty"}},
			RequireSentinels:  []string{"ignored", "untracked"},
		}
		switch name {
		case "build":
			class.Age.MinAgeHours = 24
		case "node_modules":
			class.MinSizeBytes = 1 << 20
		case ".venv":
			class.EntryTypes = []string{"file"}
		case "products":
			class.EntryTypes = []string{"directory"}
		}
		storage.Classes[name] = class
	}
	// A gate-changing edit after shared discovery MUST still be observed by
	// evaluation, proving the group carries no cached safety verdicts.
	schedule := &storageeval.Schedule{Window: -1}
	ctx := storageeval.WithSchedule(context.Background(), schedule)
	storageeval.PrepareSharedDiscovery(ctx, storage.Classes)
	if err := os.WriteFile(filepath.Join(worktree, "build", "KEEP"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(worktree, "build"), old, old); err != nil {
		t.Fatal(err)
	}
	solo, shared := map[string]storageeval.Report{}, map[string]storageeval.Report{}
	for name, class := range storage.Classes {
		solo[name] = storageeval.EvaluateContext(storageeval.WithSchedule(context.Background(), &storageeval.Schedule{Window: -1}), name, class, now)
		shared[name] = storageeval.EvaluateContext(ctx, name, class, now)
		a, b := solo[name], shared[name]
		if !reflect.DeepEqual(a.MatchedPaths, b.MatchedPaths) || !reflect.DeepEqual(a.Candidates, b.Candidates) || !reflect.DeepEqual(a.Withheld, b.Withheld) || !reflect.DeepEqual(a.Assertions, b.Assertions) {
			t.Fatalf("%s sharing changed selection or gates:\nsolo=%+v\nshared=%+v", name, a, b)
		}
	}
	if shared["build"].EligibleCandidates != 1 || len(shared["build"].Withheld) != 2 || shared["node_modules"].MatchedCandidates != 0 || shared[".venv"].MatchedCandidates != 0 || shared["products"].EligibleCandidates != 1 {
		t.Fatalf("fixture did not exercise distinct class gates: %+v", shared)
	}
	build := func(reports map[string]storageeval.Report) storageplan.Artifact {
		sourcePath, sourceDigest := "/config", "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		artifact, err := storageplan.Build(storageplan.BuildInput{HostID: "fixture:host", AdapterID: "storage/linux-fs", AdapterVersion: "2.1.0", HostctlVersion: "0.5.0", Now: now, Source: contract.Config{Source: &sourcePath, Digest: &sourceDigest}, Storage: storage, Reports: reports})
		if err != nil {
			t.Fatal(err)
		}
		return artifact
	}
	want, _ := json.Marshal(build(solo))
	got, _ := json.Marshal(build(shared))
	if string(got) != string(want) {
		t.Fatalf("shared plan differs from solo:\n%s\n%s", got, want)
	}
	// Exercise the actual app entry point, including its concurrent class pool,
	// and the successful automatic-output projection (no auto command is run).
	pooled := evaluateClassesContext(storageeval.WithSchedule(context.Background(), &storageeval.Schedule{Window: -1}), storage, now, nil)
	doctor, _ := doctorResult(model.Observation{}, model.Growth{}, storage, pooled, nil)
	encoded, err := json.Marshal(doctor)
	if err != nil {
		t.Fatal(err)
	}
	var output struct {
		Classes []map[string]any `json:"classes"`
	}
	if err := json.Unmarshal(encoded, &output); err != nil {
		t.Fatal(err)
	}
	if len(output.Classes) != len(pooled) {
		t.Fatal("doctor dropped evaluated classes")
	}
	for _, class := range output.Classes {
		if class["evaluation_started_at"] == nil || class["discovery_duration_seconds"] == nil {
			t.Fatalf("doctor omitted operational metrics: %v", class)
		}
		roots := class["roots"].([]any)
		root := roots[0].(map[string]any)
		if pending, ok := root["discovery_pending_directories"]; !ok || pending != float64(0) {
			t.Fatal("completed shared frontier was not explicitly reported empty", root)
		}
	}
	eligibility := eligibilityCounts(pooled)
	groupID := ""
	for name, counts := range eligibility {
		if len(counts.Roots) != 1 || !counts.Roots[0].DiscoveryComplete || counts.Roots[0].DiscoveryGroupID == "" || counts.Roots[0].DiscoveryBudgetSeconds <= 0 || counts.Roots[0].DiscoveryReaders != readers {
			t.Fatalf("%s successful root lost shared discovery evidence: %+v", name, counts)
		}
		if groupID != "" && counts.Roots[0].DiscoveryGroupID != groupID {
			t.Fatal("participants used different group identities")
		}
		groupID = counts.Roots[0].DiscoveryGroupID
	}
}

// Judgment uses the same pool with WithDiscoveryOnly; exercise both contexts
// without invoking a storage command or writing a judgment document.
func TestClassPoolOverlapsSharedWalkForEvaluationAndJudgmentDiscovery(t *testing.T) {
	for _, discoveryOnly := range []bool{false, true} {
		t.Run(fmt.Sprint(discoveryOnly), func(t *testing.T) {
			sharedRoot, soloRoot := t.TempDir(), t.TempDir()
			for _, path := range []string{filepath.Join(sharedRoot, "tree", ".git"), filepath.Join(soloRoot, "candidate")} {
				if err := os.MkdirAll(path, 0700); err != nil {
					t.Fatal(err)
				}
			}
			class := config.Class{Handler: "worktree_artifacts", Roots: []config.Root{{Path: sharedRoot}},
				HandlerParameters: config.HandlerParameters{Discovery: config.Discovery{Mode: "staged_worktrees", WorktreeMarker: ".git", WorktreeMaxDepth: 1, ArtifactMaxDepth: 1, ArtifactNames: []string{"build"}}}}
			storage := &config.Storage{Classes: map[string]config.Class{"a": class, "b": class,
				"z-independent": {Handler: "bounded_tree", Roots: []config.Root{{Path: soloRoot, MaxDepth: 1, AllChildren: true}}}}}
			workers, readers := 2, 2
			storage.Automatic.EvaluationWorkers = &workers
			storage.Automatic.SharedDiscoveryReaders = &readers
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			ctx = storageeval.WithSchedule(ctx, &storageeval.Schedule{Window: -1})
			if discoveryOnly {
				ctx = storageeval.WithDiscoveryOnly(ctx)
			}
			soloStarted, groupStarted := make(chan struct{}), make(chan struct{})
			var soloOnce, groupOnce sync.Once
			ctx = storageeval.WithProgress(ctx, func(phase, path string) {
				if phase == "discovered" && filepath.Dir(path) == soloRoot {
					soloOnce.Do(func() { close(soloStarted) })
				}
				if phase == "discovery_worktree" {
					groupOnce.Do(func() { close(groupStarted) })
					// Shared preparation before the pool would block until the deadline.
					select {
					case <-soloStarted:
					case <-ctx.Done():
					}
				}
			})
			reports := evaluateClassesContext(ctx, storage, time.Now(), nil)
			if ctx.Err() != nil {
				t.Fatal("shared walk serialized the class pool", ctx.Err())
			}
			select {
			case <-groupStarted:
			default:
				t.Fatal("shared walk not exercised")
			}
			select {
			case <-soloStarted:
			default:
				t.Fatal("independent class not exercised")
			}
			for _, name := range []string{"a", "b"} {
				rr := reports[name].Roots
				if len(rr) != 1 || !rr[0].DiscoveryComplete || rr[0].DiscoveryReaders != readers {
					t.Fatalf("%s shared evidence: %+v", name, rr)
				}
			}
		})
	}
}
