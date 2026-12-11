package app

import (
	"context"
	"errors"
	"io/fs"
	"math"
	"sort"
	"sync"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/boundedfs"
	"github.com/Git-on-my-level/hostctl/internal/judgment"
)

// Only scheduling uses these bounded apparent-byte observations. A partial
// measurement never supplies an admission byte charge or a safety verdict.
func judgeSizes(ctx context.Context, paths []string) (map[string]int64, int) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	sizes := make([]int64, len(paths))
	complete := make([]bool, len(paths))
	jobs := make(chan int)
	var workers sync.WaitGroup
	for i := 0; i < min(judgeCollectWorkers, len(paths)); i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for i := range jobs {
				candidate, stop := context.WithTimeout(ctx, time.Second)
				err := boundedfs.Walk(candidate, paths[i], boundedfs.MaxEntries, boundedfs.MaxDepth, func(_ string, entry fs.DirEntry, err error) error {
					if err != nil {
						return err
					}
					info, err := entry.Info()
					if err != nil {
						return err
					}
					if info.Mode().IsRegular() {
						if info.Size() < 0 || sizes[i] > math.MaxInt64-info.Size() {
							return errors.New("candidate scheduling byte total overflow")
						}
						sizes[i] += info.Size()
					}
					return nil
				})
				stop()
				complete[i] = err == nil
			}
		}()
	}
	for i := range paths {
		jobs <- i
	}
	close(jobs)
	workers.Wait()
	out := map[string]int64{}
	incomplete := 0
	for i, path := range paths {
		out[path] = sizes[i]
		if !complete[i] {
			incomplete++
		}
	}
	return out, incomplete
}

// Absence/expiry always wins over refreshing an existing answer. Completed
// publication itself is the durable cursor: a timed-out model leaves its
// unfinished candidates ahead of the answers already checkpointed.
func orderJudgePaths(paths []string, previous judgment.Probe, sizes map[string]int64, refreshWithin ...time.Duration) {
	priority := map[string]int{}
	for _, v := range previous.Document.Verdicts {
		if previous.Answering && !previous.Expired(v) {
			if len(refreshWithin) > 0 && v.Decision == "reclaim" && previous.ExpiresWithin(v, refreshWithin[0]) {
				continue
			}
			priority[v.Path] = 2
			if judgment.TransientVerdict(v) {
				priority[v.Path] = 1
			}
		}
	}
	sort.Slice(paths, func(i, j int) bool {
		a, b := paths[i], paths[j]
		if priority[a] != priority[b] {
			return priority[a] < priority[b]
		}
		if sizes[a] != sizes[b] {
			return sizes[a] > sizes[b]
		}
		return a < b
	})
}

func verdictsByPath(rows []judgment.Verdict) map[string]judgment.Verdict {
	out := map[string]judgment.Verdict{}
	for _, v := range rows {
		out[v.Path] = v
	}
	return out
}

func judgeCoverage(result *judgeClassResult, paths []string, probe judgment.Probe) {
	result.Matched = len(paths)
	result.CoverageKnown = probe.Answering
	rows := verdictsByPath(probe.Document.Verdicts)
	for _, path := range paths {
		v, ok := rows[path]
		if !probe.Answering || !ok || probe.Expired(v) {
			result.UnevaluatedRemaining++
			continue
		}
		if judgment.TransientVerdict(v) {
			result.TransientRemaining++
		}
	}
}
