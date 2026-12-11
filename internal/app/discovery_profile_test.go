package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"runtime/trace"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/localstate"
	storageeval "github.com/Git-on-my-level/hostctl/internal/storage/eval"
)

// Opt-in, generated trees only. Run with HOSTCTL_DISCOVERY_PROFILE=<absolute
// output directory> go test ./internal/app -run '^TestDiscoveryProfile$' -v.
// Generation is outside CPU/trace/allocation measurement. No host config,
// authority, mutation command or real storage root is used.
func TestDiscoveryProfile(t *testing.T) {
	out := os.Getenv("HOSTCTL_DISCOVERY_PROFILE")
	if out == "" {
		t.Skip("opt-in generated discovery profile")
	}
	if err := os.MkdirAll(out, 0700); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(out, "trees")
	reuse := os.Getenv("HOSTCTL_DISCOVERY_FIXTURE")
	if reuse != "" {
		root = reuse
	}
	cache := filepath.Join(root, "cache")
	worktrees := filepath.Join(root, "worktrees")
	create := func(path string) {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		f.Close()
	}
	if reuse == "" {
		for d := 0; d < 16; d++ {
			for f := 0; f < 7500; f++ {
				create(filepath.Join(cache, fmt.Sprintf("%02x", d), fmt.Sprintf("%06d-a", f)))
			}
		}
		for w := 0; w < 64; w++ {
			base := filepath.Join(worktrees, fmt.Sprintf("tree-%03d", w))
			create(filepath.Join(base, ".git"))
			for d := 0; d < 32; d++ {
				for f := 0; f < 64; f++ {
					create(filepath.Join(base, fmt.Sprintf("dir-%03d", d), fmt.Sprintf("file-%03d", f)))
				}
			}
			for _, a := range []string{"build", "dist", "target", ".cache"} {
				create(filepath.Join(base, a, "payload"))
			}
		}
	}
	timeout := 900
	classes := map[string]config.Class{}
	for i := 0; i < 4; i++ {
		name := fmt.Sprintf("cache-%d", i)
		classes[name] = config.Class{Handler: "bounded_tree", NameGlobs: []string{"*-a"}, Roots: []config.Root{{Path: cache, MaxDepth: 2}}, EvaluationTimeoutSeconds: &timeout}
	}
	for i, a := range []string{"build", "dist", "target", ".cache"} {
		classes[fmt.Sprintf("staged-%d", i)] = config.Class{Handler: "worktree_artifacts", Roots: []config.Root{{Path: worktrees, MaxDepth: 1}}, HandlerParameters: config.HandlerParameters{Discovery: config.Discovery{Mode: "staged_worktrees", WorktreeMarker: ".git", WorktreeMaxDepth: 1, ArtifactMaxDepth: 4, ArtifactNames: []string{a}, PruneAtArtifactMatch: true}}, EvaluationTimeoutSeconds: &timeout}
	}
	storage := &config.Storage{Classes: classes}
	workers, readers := 4, 8
	storage.Automatic.EvaluationWorkers = &workers
	storage.Automatic.SharedDiscoveryReaders = &readers
	// Seed each cache at the same interruption point so queue size is stable
	// across worker scheduling. The measured resume uses the full class pool.
	s := &storageeval.Schedule{Window: -1}
	for i := 0; i < 4; i++ {
		name := fmt.Sprintf("cache-%d", i)
		ctx, cancel := context.WithCancel(context.Background())
		ctx = storageeval.WithProgress(storageeval.WithSchedule(ctx, s), func(phase, path string) {
			if phase == "discovered" && filepath.Base(path) == "000000-a" {
				cancel()
			}
		})
		_ = evaluateClassesContext(ctx, &config.Storage{Classes: map[string]config.Class{name: classes[name]}}, time.Now(), nil)
		cancel()
	}
	path := filepath.Join(out, "cursor.json")
	if err := writeEvaluationCursor(path, evaluationCursor{Discovery: s.Discovery}); err != nil {
		t.Fatal(err)
	}
	var manifest evaluationCursor
	if err := localstate.Read(path, &manifest); err != nil {
		t.Fatal(err)
	}
	var bytes int64
	for _, part := range manifest.DiscoveryParts {
		info, err := os.Stat(filepath.Join(out, part))
		if err != nil {
			t.Fatal(err)
		}
		bytes += info.Size()
	}
	t.Logf("initial checkpoint: %d bytes, %d parts", bytes, len(manifest.DiscoveryParts))
	cpu, err := os.Create(filepath.Join(out, "cpu.pprof"))
	if err != nil {
		t.Fatal(err)
	}
	defer cpu.Close()
	tr, err := os.Create(filepath.Join(out, "trace.out"))
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Close()
	runtime.GC()
	allocBase, err := os.Create(filepath.Join(out, "allocs-base.pprof"))
	if err != nil {
		t.Fatal(err)
	}
	pprof.Lookup("allocs").WriteTo(allocBase, 0)
	allocBase.Close()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	if err := pprof.StartCPUProfile(cpu); err != nil {
		t.Fatal(err)
	}
	if err := trace.Start(tr); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	if err := readDiscoveryParts(path, &manifest); err != nil {
		t.Fatal(err)
	}
	loaded := time.Now()
	s = &storageeval.Schedule{Window: -1, Discovery: manifest.Discovery}
	reports := evaluateClassesContext(storageeval.WithSchedule(context.Background(), s), storage, time.Now(), nil)
	evaluated := time.Now()
	for name, r := range reports {
		t.Logf("class=%s metrics=%+v", name, r.EvaluationMetrics)
	}
	if len(s.Discovery) != 0 {
		t.Fatalf("unfinished: %d queues", len(s.Discovery))
	}
	for name, r := range reports {
		if r.State == "indeterminate" {
			t.Fatalf("%s: %+v", name, r.Roots)
		}
	}
	if err := writeEvaluationCursor(path, evaluationCursor{Discovery: s.Discovery}); err != nil {
		t.Fatal(err)
	}
	ended := time.Now()
	trace.Stop()
	pprof.StopCPUProfile()
	runtime.ReadMemStats(&after)
	heap, err := os.Create(filepath.Join(out, "allocs.pprof"))
	if err != nil {
		t.Fatal(err)
	}
	defer heap.Close()
	pprof.Lookup("allocs").WriteTo(heap, 0)
	t.Logf("load=%s evaluate=%s save=%s total=%s allocated=%d mallocs=%d GC=%d pause=%s", loaded.Sub(started), evaluated.Sub(loaded), ended.Sub(evaluated), ended.Sub(started), after.TotalAlloc-before.TotalAlloc, after.Mallocs-before.Mallocs, after.NumGC-before.NumGC, time.Duration(after.PauseTotalNs-before.PauseTotalNs))
}
