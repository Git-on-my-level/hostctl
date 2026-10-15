package plan

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"hostctl/internal/config"
	"hostctl/internal/contract"
	"hostctl/internal/storage/eval"
)

func TestLargestBatchPrioritizesWorktreesAcrossClasses(t *testing.T) {
	root := t.TempDir()
	reports := map[string]eval.Report{}
	classes := map[string]config.Class{
		"go-build-cache": {Eligibility: "auto", Handler: "bounded_tree"},
		"worktrees":      {Eligibility: "auto", Handler: "worktree_reclaim", Destroy: &config.Destroy{Scope: "worktree"}, Age: config.AgePolicy{Source: "self"}},
	}
	// Reproduce the important proportions: 133 eligible worktrees, and enough
	// tiny cache files to fill a 500-item class budget on every pass.
	for name, count := range map[string]int{"go-build-cache": 501, "worktrees": 133} {
		report := eval.Report{Name: name, State: "healthy", MatchedCandidates: count, EligibleCandidates: count}
		for i := 0; i < count; i++ {
			path := filepath.Join(root, fmt.Sprintf("%s-%03d", name, i))
			size := int64(1)
			if name == "worktrees" {
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
				// An unregistered leftover is still a whole worktree directory unit.
				if err := os.WriteFile(filepath.Join(path, ".git"), []byte("gitdir: "+filepath.Join(root, "missing", fmt.Sprint(i))+"\n"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(path, "payload"), bytes.Repeat([]byte{'x'}, 4096+i), 0600); err != nil {
					t.Fatal(err)
				}
				size = 4096 // Evaluation's inode size is deliberately not the ranking key.
			} else if err := os.WriteFile(path, []byte("x"), 0600); err != nil {
				t.Fatal(err)
			}
			report.Candidates = append(report.Candidates, eval.Candidate{Path: path, SizeBytes: size})
		}
		reports[name] = report
	}
	storage := &config.Storage{Classes: classes}
	storage.Automatic.MaxItems = 500
	storage.Automatic.MaxBytesGiB = 200
	storage.Plans.MaxAgeMinutes = 30
	source, digest := "/config", "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	input := BuildInput{HostID: "fixture", Now: time.Now(), Source: contract.Config{Source: &source, Digest: &digest}, Storage: storage, Reports: reports}
	artifact, err := Build(input)
	if err != nil {
		t.Fatal(err)
	}
	if artifact.ClassCounts["worktrees"].PlannedCandidates != 133 || artifact.ClassCounts["go-build-cache"].PlannedCandidates != 500 {
		t.Fatalf("budgets are not per class: %+v", artifact.ClassCounts)
	}
	for i, action := range artifact.Actions[:133] {
		if action.Class != "worktrees" {
			t.Fatalf("action %d spent the shared deadline on cache first: %+v", i, action)
		}
	}
	batch, err := PromoteBoundedBatch(artifact, storage, reports)
	if err != nil {
		t.Fatal(err)
	}
	if batch.Batch.SelectionOrder != BoundedBatchSelectionOrderGlobalLargest {
		t.Fatalf("order=%s", batch.Batch.SelectionOrder)
	}
	again, err := Build(input)
	if err != nil || again.Digest != artifact.Digest {
		t.Fatalf("nondeterministic plan: %v", err)
	}
	storage.Automatic.SelectionOrder = selectionOrderLegacy
	legacy, err := Build(input)
	if err != nil {
		t.Fatal(err)
	}
	if legacy.Actions[0].Class != "go-build-cache" {
		t.Fatal("explicit lexicographic order changed")
	}
}

func TestGlobalByteOrderKeepsWholeCandidateExpansions(t *testing.T) {
	actions := []Action{
		{Class: "cache", CandidateRoot: "/cache/small", Path: "/cache/small", Metadata: Metadata{SizeBytes: 1}},
		{Class: "trees", CandidateRoot: "/trees/large", Path: "/trees/large", Metadata: Metadata{SizeBytes: 100}},
		{Class: "trees", CandidateRoot: "/trees/large", Path: "/repo/admin/HEAD", Scope: ScopeAdministrative, Metadata: Metadata{SizeBytes: 2}},
		{Class: "trees", CandidateRoot: "/trees/large", Path: "/repo/admin", Scope: ScopeAdministrative, Metadata: Metadata{SizeBytes: 3}},
	}
	want := append(append([]Action(nil), actions[1:]...), actions[0])
	orderCandidateGroupsByBytes(actions, &config.Storage{Classes: map[string]config.Class{"cache": {Eligibility: "auto"}, "trees": {Eligibility: "auto"}}})
	if !reflect.DeepEqual(actions, want) {
		t.Fatalf("candidate expansion split or reordered: %+v", actions)
	}
}
