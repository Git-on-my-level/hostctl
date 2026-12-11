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

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/vcs"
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

func discoveryQueueKey(name string, class config.Class, root config.Root) string {
	key := name + ":" + selectorDigest(class) + ":" + root.Path
	if mode := class.HandlerParameters.Discovery.Mode; mode == "linked_worktrees" || mode == "staged_worktrees" {
		key += ":gitfile-kind"
	}
	return key
}

func (s *Schedule) discoverLinked(ctx context.Context, root config.Root, class config.Class, report *Report) ([]string, error) {
	return s.discover(ctx, root, class, report)
}
func (s *Schedule) discover(ctx context.Context, root config.Root, class config.Class, report *Report) ([]string, error) {
	key := discoveryQueueKey(report.Name, class, root)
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
	for len(q.Pending) > 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		path := q.Pending[0]
		tx, err := processDiscoveryDirectory(ctx, path, q.Worktrees[path], root, class)
		report.DiscoveryEntriesVisited += tx.entries
		report.DiscoveryDirectoriesVisited += tx.directories
		if err != nil {
			return nil, err
		}
		// Commit a complete directory or none of it. Interrupted inline files
		// never enter Pending and their parent remains available for retry.
		q.Pending[0] = ""
		q.Pending = append(q.Pending[1:], tx.queue.Pending...)
		delete(q.Worktrees, path)
		for path, owner := range tx.queue.Worktrees {
			q.Worktrees[path] = owner
		}
		q.Found = append(q.Found, tx.queue.Found...)
		for path, owner := range tx.queue.CandidateWorktrees {
			q.CandidateWorktrees[path] = owner
		}
		q.Discovered += tx.queue.Discovered
		q.Excluded += tx.queue.Excluded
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

type discoveryDirectoryResult struct {
	queue                DiscoveryQueue
	entries, directories int
}

// File children need only name/type for scope and discovery selection. Live
// metadata gates (entry_types, size, admission) still run after discovery.
func processDiscoveryDirectory(ctx context.Context, path, owner string, root config.Root, class config.Class) (tx discoveryDirectoryResult, err error) {
	q := &tx.queue
	q.Worktrees = map[string]string{}
	q.CandidateWorktrees = map[string]string{}
	mode := class.HandlerParameters.Discovery.Mode
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return tx, nil
	}
	if err != nil {
		return tx, err
	}
	entry := fs.FileInfoToDirEntry(info)
	tx.entries++
	if entry.IsDir() {
		tx.directories++
	}
	worktree := owner
	if path != root.Path && path != worktree {
		excluded, err := excludedByRoot(root, path, entry, nil)
		if err != nil {
			return tx, err
		}
		if excluded {
			q.Excluded++
			return tx, nil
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
		return tx, nil
	}
	linked := false
	if entry.IsDir() && path != root.Path && path != worktree && (mode == "linked_worktrees" || mode == "staged_worktrees") {
		var submodule bool
		linked, submodule, err = vcs.WorktreeGitFileContext(ctx, path)
		if err != nil || submodule || (linked && worktree != "") {
			return tx, err
		}
	}
	switch {
	case mode == "linked_worktrees":
		if !entry.IsDir() {
			prune = true
			break
		}
		if linked {
			q.Found = append(q.Found, path)
			q.Discovered++
			reportProgress(ctx, "discovered", path)
			prune = true
		}
	case mode == "staged_worktrees" && worktree == "":
		if !entry.IsDir() {
			prune = true
			break
		}
		if path != root.Path {
			_, err := os.Lstat(filepath.Join(path, d.WorktreeMarker))
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return tx, err
			}
			if err == nil {
				q.Pending = append(q.Pending, path)
				q.Worktrees[path] = path
				reportProgress(ctx, "discovery_worktree", path)
				return tx, nil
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
				return tx, err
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
			return tx, err
		}
		for _, child := range entries {
			if mode == "linked_worktrees" || mode == "staged_worktrees" {
				if !child.IsDir() {
					continue
				}
			}
			next := filepath.Join(path, child.Name())
			if !child.IsDir() {
				if err := ctx.Err(); err != nil {
					return tx, err
				}
				tx.entries++
				excluded, err := excludedByRoot(root, next, child, nil)
				if err != nil {
					return tx, err
				}
				if excluded {
					q.Excluded++
					continue
				}
				q.Discovered++
				reportProgress(ctx, "discovered", next)
				matched, err := selectorMatches(next, child.Name(), false, depth+1 == 1 && root.AllChildren, class)
				if err != nil {
					return tx, err
				}
				if matched {
					q.Found = append(q.Found, next)
				}
				continue
			}
			q.Pending = append(q.Pending, next)
			if worktree != "" {
				q.Worktrees[next] = worktree
			}
		}
	}

	return tx, nil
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
