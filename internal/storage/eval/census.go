package eval

import (
	"context"
	"errors"
	"github.com/Git-on-my-level/hostctl/internal/boundedfs"
	"github.com/Git-on-my-level/hostctl/internal/config"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
)

type CensusBucket struct {
	Path           string `json:"path"`
	VisitedEntries int    `json:"visited_entries"`
}
type CensusRoot struct {
	Path              string             `json:"path"`
	Complete          bool               `json:"complete"`
	VisitedEntries    int                `json:"visited_entries"`
	ExcludedEntries   int                `json:"excluded_entries"`
	Coverage          string             `json:"coverage"`
	Buckets           []CensusBucket     `json:"buckets"`
	UnbucketedEntries int                `json:"unbucketed_entries"`
	Error             string             `json:"error,omitempty"`
	Budget            *TraversalEvidence `json:"budget,omitempty"`
}

// CensusRootEntries is an explicitly requested diagnostic walk. It applies root
// scope exclusions and depth, never evaluates eligibility or follows symlinks.
func CensusRootEntries(ctx context.Context, root config.Root, maxEntries int) CensusRoot {
	r := CensusRoot{Path: root.Path, Coverage: "prescribed_depth_and_exclusions", Buckets: []CensusBucket{}}
	buckets := map[string]int{}
	excluded := Report{}
	err := boundedfs.Walk(ctx, root.Path, maxEntries, root.MaxDepth, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == root.Path {
			if !entry.IsDir() {
				return errors.New("root is not a directory")
			}
			return nil
		}
		r.VisitedEntries++
		rel, err := filepath.Rel(root.Path, path)
		if err != nil {
			return err
		}
		bucket := strings.Split(rel, string(filepath.Separator))[0]
		if _, ok := buckets[bucket]; ok || len(buckets) < 64 {
			buckets[bucket]++
		} else {
			r.UnbucketedEntries++
		}
		skip, err := excludedByRoot(root, path, entry, &excluded)
		if err != nil {
			return err
		}
		if skip && entry.IsDir() {
			return fs.SkipDir
		}
		return nil
	})
	r.ExcludedEntries = excluded.excludedEntries
	r.Complete = err == nil
	if err != nil {
		r.Error = err.Error()
		var limit *boundedfs.LimitError
		if errors.As(err, &limit) {
			r.Budget = &TraversalEvidence{Phase: "census", LimitError: limit}
		}
	}
	for path, count := range buckets {
		r.Buckets = append(r.Buckets, CensusBucket{Path: filepath.Join(root.Path, path), VisitedEntries: count})
	}
	sort.Slice(r.Buckets, func(i, j int) bool { return r.Buckets[i].Path < r.Buckets[j].Path })
	return r
}
