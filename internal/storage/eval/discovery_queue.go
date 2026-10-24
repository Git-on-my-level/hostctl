package eval

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"hostctl/internal/config"
)

// DiscoveryQueue contains scheduling names, never gate verdicts. No partial
// scan is plannable. Every completed scan starts anew on the next invocation.
type DiscoveryQueue struct {
	Shared             *SharedDiscoveryQueue `json:"shared,omitempty"`
	Pending            []string              `json:"pending"`
	Found              []string              `json:"found"`
	Worktrees          map[string]string     `json:"worktrees,omitempty"`
	CandidateWorktrees map[string]string     `json:"candidate_worktrees,omitempty"`
	Discovered         int                   `json:"discovered"`
	Excluded           int                   `json:"excluded"`
}

func (s *Schedule) discoverLinked(ctx context.Context, root config.Root, class config.Class, report *Report) ([]string, error) {
	return s.discover(ctx, root, class, report)
}
func (s *Schedule) discover(ctx context.Context, root config.Root, class config.Class, report *Report) ([]string, error) {
	key := report.Name + ":" + selectorDigest(class) + ":" + root.Path
	s.mu.Lock()
	if s.Discovery == nil {
		s.Discovery = map[string]*DiscoveryQueue{}
	}
	q := s.Discovery[key]
	if q == nil {
		q = &DiscoveryQueue{Pending: []string{root.Path}, Worktrees: map[string]string{}, CandidateWorktrees: map[string]string{}}
		s.Discovery[key] = q
	}
	s.mu.Unlock()
	if q.Worktrees == nil {
		q.Worktrees = map[string]string{}
	}
	if q.CandidateWorktrees == nil {
		q.CandidateWorktrees = map[string]string{}
	}
	mode := class.HandlerParameters.Discovery.Mode
	for len(q.Pending) > 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		path := q.Pending[0]
		info, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			q.Pending = q.Pending[1:]
			continue
		}
		if err != nil {
			return nil, err
		}
		entry := fs.FileInfoToDirEntry(info)
		worktree := q.Worktrees[path]
		if path != root.Path && path != worktree {
			excluded, err := excludedByRoot(root, path, entry, nil)
			if err != nil {
				return nil, err
			}
			if excluded {
				q.Excluded++
				q.Pending = q.Pending[1:]
				continue
			}
		}
		prune := false
		d := class.HandlerParameters.Discovery
		maxDepth := root.MaxDepth
		base := root.Path
		if mode == "linked_worktrees" || mode == "staged_worktrees" {
			maxDepth = d.WorktreeMaxDepth
		}
		if worktree != "" {
			base = worktree
			maxDepth = d.ArtifactMaxDepth
		}
		rel, _ := filepath.Rel(base, path)
		depth := pathDepth(rel)
		if path == base {
			depth = 0
		}
		if depth > maxDepth {
			q.Pending = q.Pending[1:]
			continue
		}
		switch {
		case mode == "linked_worktrees":
			if !entry.IsDir() {
				prune = true
				break
			}
			if path != root.Path {
				marker, err := os.Lstat(filepath.Join(path, ".git"))
				if err != nil && !errors.Is(err, fs.ErrNotExist) {
					return nil, err
				}
				if err == nil && marker.Mode().IsRegular() {
					q.Found = append(q.Found, path)
					q.Discovered++
					reportProgress(ctx, "discovered", path)
					prune = true
				}
			}
		case mode == "staged_worktrees" && worktree == "":
			if !entry.IsDir() {
				prune = true
				break
			}
			if path != root.Path {
				_, err := os.Lstat(filepath.Join(path, d.WorktreeMarker))
				if err != nil && !errors.Is(err, fs.ErrNotExist) {
					return nil, err
				}
				if err == nil {
					q.Pending = q.Pending[1:]
					q.Pending = append(q.Pending, path)
					q.Worktrees[path] = path
					reportProgress(ctx, "discovery_worktree", path)
					continue
				}
			}
		case mode == "staged_worktrees":
			if path != worktree {
				if rel == ".git" || strings.HasPrefix(rel, ".git"+string(filepath.Separator)) || seedingArtifactName(entry.Name(), d.ArtifactNames) {
					prune = true
					break
				}
				if entry.IsDir() && contains(d.ArtifactNames, entry.Name()) {
					q.Found = append(q.Found, path)
					q.Discovered++
					reportProgress(ctx, "discovered", path)
					q.CandidateWorktrees[path] = worktree
					prune = d.PruneAtArtifactMatch
				}
			}
		default:
			if path != root.Path {
				q.Discovered++
				reportProgress(ctx, "discovered", path)
				matched, err := selectorMatches(path, entry.Name(), entry.IsDir(), depth == 1 && root.AllChildren, class)
				if err != nil {
					return nil, err
				}
				if matched {
					q.Found = append(q.Found, path)
					prune = d.PruneAtMatch && entry.IsDir()
				}
			}
		}
		if entry.IsDir() && !prune && depth < maxDepth {
			// Never follow a symlink or let a single enormous directory silently
			// exceed the traversal contract. The queue is also bounded by localstate.
			entries, err := readDiscoveryDirectory(path)
			if err != nil {
				return nil, err
			}
			for _, child := range entries {
				if mode == "linked_worktrees" || mode == "staged_worktrees" {
					if !child.IsDir() {
						continue
					}
				}
				next := filepath.Join(path, child.Name())
				q.Pending = append(q.Pending, next)
				if worktree != "" {
					q.Worktrees[next] = worktree
				}
			}
		}
		q.Pending = q.Pending[1:]
	}
	found := append([]string{}, q.Found...)
	report.DiscoveredCandidates += q.Discovered
	report.excludedEntries += q.Excluded
	if report.candidateWorktrees == nil {
		report.candidateWorktrees = map[string]string{}
	}
	for path, worktree := range q.CandidateWorktrees {
		report.candidateWorktrees[path] = worktree
	}
	s.mu.Lock()
	delete(s.Discovery, key)
	s.mu.Unlock()
	return found, nil
}

// Used by solo and shared queues. These flags are available on Darwin and Linux.
func readDiscoveryDirectory(path string) ([]fs.DirEntry, error) {
	handle, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	fd := os.NewFile(uintptr(handle), path)
	defer fd.Close()
	entries, err := fd.ReadDir(100001)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if len(entries) > 100000 {
		return nil, errors.New("discovery directory exceeds 100000 entries")
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	return entries, nil
}
