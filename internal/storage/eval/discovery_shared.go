package eval

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"hostctl/internal/config"
)

// SharedDiscoveryQueue persists only traversal names, including the classes
// that have not pruned each pending subtree. It never persists gate evidence.
type SharedDiscoveryQueue struct {
	Pending []SharedDiscoveryEntry           `json:"pending"`
	Results map[string]*SharedDiscoveryNames `json:"results"`
}

type SharedDiscoveryEntry struct {
	Path     string   `json:"path"`
	Worktree string   `json:"worktree,omitempty"`
	Active   []string `json:"active"`
}

type SharedDiscoveryNames struct {
	Found              []string          `json:"found"`
	CandidateWorktrees map[string]string `json:"candidate_worktrees"`
	Excluded           int               `json:"excluded"`
}

type stagedParticipant struct {
	name            string
	id              string // distinguishes unlike root declarations within one class
	exclusionDigest string
	class           config.Class
	root            config.Root
}

type stagedGroup struct {
	key          string
	participants []stagedParticipant // unique class/root participants in sorted id order
	roots        []stagedParticipant // every participating root declaration
	budget       time.Duration
}

type sharedDiscoveryResult struct {
	group  string
	budget time.Duration
	names  *SharedDiscoveryNames
	err    error
}

const sharedDiscoveryPrefix = "shared-staged-v1:"

func discoveryBudget(class config.Class) time.Duration {
	return evaluationTimeout(class) / 3 / time.Duration(max(1, len(class.Roots)))
}

func discoveryHash(value any) string {
	data, _ := json.Marshal(value) // all callers pass JSON-safe structs/slices
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

// A sorted exclusion-set digest coalesces probes without coupling policies.
func rootExclusionDigest(root config.Root) string {
	sorted := func(values []string) []string {
		out := append([]string{}, values...)
		sort.Strings(out)
		return out
	}
	return discoveryHash(struct {
		Names, Globs, Markers []string
	}{sorted(root.ExcludeNames), sorted(root.ExcludeGlobs), sorted(root.ExcludeMarkers)})
}

func stagedGroups(classes map[string]config.Class) []stagedGroup {
	byPhase := map[string][]stagedParticipant{}
	for name, class := range classes {
		if class.Handler != "worktree_artifacts" || class.HandlerParameters.Discovery.Mode != "staged_worktrees" {
			continue
		}
		d := class.HandlerParameters.Discovery
		for _, root := range class.Roots {
			phase := struct {
				Root, Marker string
				Depth        int
			}{root.Path, d.WorktreeMarker, d.WorktreeMaxDepth}
			key := discoveryHash(phase)
			byPhase[key] = append(byPhase[key], stagedParticipant{name: name, class: class, root: root, exclusionDigest: rootExclusionDigest(root)})
		}
	}
	var groups []stagedGroup
	for phase, participants := range byPhase {
		declarations := map[string]map[string]bool{}
		for _, p := range participants {
			if declarations[p.name] == nil {
				declarations[p.name] = map[string]bool{}
			}
			declarations[p.name][discoveryHash(p.root)] = true
		}
		if len(declarations) < 2 {
			continue // repeated roots in one class are not shared discovery
		}
		for i := range participants {
			p := &participants[i]
			p.id = p.name
			if len(declarations[p.name]) > 1 {
				p.id += ":" + discoveryHash(p.root)
			}
		}
		sort.Slice(participants, func(i, j int) bool { return participants[i].id < participants[j].id })
		var selectors []string
		var unique []stagedParticipant
		var budget time.Duration
		for _, p := range participants {
			budget += discoveryBudget(p.class)
			if len(unique) != 0 && unique[len(unique)-1].id == p.id {
				continue
			}
			unique = append(unique, p)
			selectors = append(selectors, p.id+":"+selectorDigest(p.class)+":"+discoveryHash(p.class))
		}
		groups = append(groups, stagedGroup{key: sharedDiscoveryPrefix + phase + ":" + discoveryHash(selectors), participants: unique, roots: participants, budget: budget})
	}
	sort.Slice(groups, func(i, j int) bool { return groups[i].key < groups[j].key })
	return groups
}

// PrepareSharedDiscovery runs before class workers start, outside their private
// evaluation deadlines but inside the whole-run deadline. Each member contributes
// its usual per-root discovery allowance. Class gates still run independently.
// With no Schedule this is a no-op: read-only solo discovery stays unchanged.
func PrepareSharedDiscovery(ctx context.Context, classes map[string]config.Class) {
	s := scheduleFrom(ctx)
	if s == nil {
		return
	}
	groups := stagedGroups(classes)
	s.sharedDiscovery = map[string]map[string]sharedDiscoveryResult{}
	if s.Discovery == nil {
		s.Discovery = map[string]*DiscoveryQueue{}
	}
	current := map[string]bool{}
	for _, group := range groups {
		current[group.key] = true
	}
	// Membership or selector changes discard obsolete shared queues, rather
	// than accumulating stale names or reusing a narrower/wider traversal.
	for key := range s.Discovery {
		if strings.HasPrefix(key, sharedDiscoveryPrefix) && !current[key] {
			delete(s.Discovery, key)
		}
	}
	for _, group := range groups {
		for _, p := range group.roots {
			// Migration from the old one-queue-per-class representation.
			delete(s.Discovery, p.name+":"+selectorDigest(p.class)+":"+p.root.Path)
		}
		walkCtx, stop := context.WithTimeout(ctx, group.budget)
		q, err := s.discoverShared(walkCtx, group)
		stop()
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			s.MarkLimited()
		}
		for _, p := range group.roots {
			if s.sharedDiscovery[p.name] == nil {
				s.sharedDiscovery[p.name] = map[string]sharedDiscoveryResult{}
			}
			var names *SharedDiscoveryNames
			if err == nil {
				names = q.Results[p.id]
			}
			s.sharedDiscovery[p.name][discoveryHash(p.root)] = sharedDiscoveryResult{group.key, group.budget, names, err}
		}
	}
}

func sharedDiscoveryFrom(ctx context.Context, name string, root config.Root) (sharedDiscoveryResult, bool) {
	if s := scheduleFrom(ctx); s != nil {
		result, ok := s.sharedDiscovery[name][discoveryHash(root)]
		return result, ok
	}
	return sharedDiscoveryResult{}, false
}

func (r sharedDiscoveryResult) copyTo(report *Report) ([]string, error) {
	if r.err != nil {
		return nil, r.err // never expose a partial group's accumulated names
	}
	report.DiscoveredCandidates += len(r.names.Found)
	report.excludedEntries += r.names.Excluded
	for path, worktree := range r.names.CandidateWorktrees {
		report.candidateWorktrees[path] = worktree
	}
	return append([]string{}, r.names.Found...), nil
}

func (s *Schedule) discoverShared(ctx context.Context, group stagedGroup) (*SharedDiscoveryQueue, error) {
	return s.discoverSharedWithReader(ctx, group, readDiscoveryDirectory)
}

// The reader seam tests I/O coalescing and interrupted directory transactions.
// It supplies directory entries only, never a gate or eligibility verdict.
func (s *Schedule) discoverSharedWithReader(ctx context.Context, group stagedGroup, readDirectory func(string) ([]fs.DirEntry, error)) (*SharedDiscoveryQueue, error) {
	return s.discoverSharedWithProbes(ctx, group, readDirectory, excludedByRoot)
}

func (s *Schedule) discoverSharedWithProbes(ctx context.Context, group stagedGroup, readDirectory func(string) ([]fs.DirEntry, error), checkRoot func(config.Root, string, fs.DirEntry, *Report) (bool, error)) (*SharedDiscoveryQueue, error) {
	participants := map[string]stagedParticipant{}
	var names []string
	for _, p := range group.participants {
		participants[p.id] = p
		names = append(names, p.id)
		if err := validateGlobs(p.class); err != nil {
			return nil, err
		}
		d := p.class.HandlerParameters.Discovery
		if d.WorktreeMarker == "" || len(d.ArtifactNames) == 0 || d.WorktreeMaxDepth < 0 || d.ArtifactMaxDepth < 0 {
			return nil, fmt.Errorf("invalid staged discovery parameters")
		}
	}
	root := group.participants[0].root
	stored := s.Discovery[group.key]
	if stored == nil {
		q := &SharedDiscoveryQueue{Pending: []SharedDiscoveryEntry{{Path: root.Path, Active: names}}, Results: map[string]*SharedDiscoveryNames{}}
		for _, name := range names {
			q.Results[name] = &SharedDiscoveryNames{Found: []string{}, CandidateWorktrees: map[string]string{}}
		}
		stored = &DiscoveryQueue{Shared: q}
		s.Discovery[group.key] = stored
	}
	q := stored.Shared
	if err := validateSharedQueue(q, root.Path, participants); err != nil {
		return nil, err
	}
	for len(q.Pending) > 0 {
		if err := ctx.Err(); err != nil {
			return q, err
		}
		item := q.Pending[0]
		info, err := os.Lstat(item.Path)
		if errors.Is(err, fs.ErrNotExist) {
			q.Pending = q.Pending[1:]
			continue
		}
		if err != nil {
			return q, err
		}
		entry := fs.FileInfoToDirEntry(info)
		var descend, matchedWorktree, found, excluded []string
		worktree := item.Worktree
		newWorktree := false
		// Root policies are independent in both phases. Identical exclusion sets
		// share live probes for this item only, never across items or resumes.
		scopeExclusions := map[string]bool{}
		var markerChecked, markerFound bool
		for _, name := range item.Active {
			p := participants[name]
			d := p.class.HandlerParameters.Discovery
			if item.Path != root.Path && item.Path != item.Worktree {
				scopeExcluded, checked := scopeExclusions[p.exclusionDigest]
				if !checked {
					scopeExcluded, err = checkRoot(p.root, item.Path, entry, nil)
					if err != nil {
						return q, err
					}
					scopeExclusions[p.exclusionDigest] = scopeExcluded
				}
				if scopeExcluded {
					excluded = append(excluded, name)
					continue
				}
			}
			base, maxDepth := root.Path, d.WorktreeMaxDepth
			if item.Worktree != "" {
				base, maxDepth = item.Worktree, d.ArtifactMaxDepth
			}
			rel, err := filepath.Rel(base, item.Path)
			if err != nil {
				return q, err
			}
			depth := pathDepth(rel)
			if item.Path == base {
				depth = 0
			}
			if depth > maxDepth || !entry.IsDir() {
				continue // Lstat and directory-only children never follow links
			}
			if item.Worktree == "" && item.Path != root.Path {
				if !markerChecked {
					_, err := os.Lstat(filepath.Join(item.Path, d.WorktreeMarker))
					if err != nil && !errors.Is(err, fs.ErrNotExist) {
						return q, err
					}
					markerChecked, markerFound = true, err == nil
				}
				if markerFound {
					worktree, newWorktree = item.Path, true
					matchedWorktree = append(matchedWorktree, name)
					continue
				}
			}
			if item.Worktree != "" && item.Path != item.Worktree {
				if rel == ".git" || strings.HasPrefix(rel, ".git"+string(filepath.Separator)) || seedingArtifactName(entry.Name(), d.ArtifactNames) {
					continue
				}
				if contains(d.ArtifactNames, entry.Name()) {
					found = append(found, name)
					if d.PruneAtArtifactMatch {
						continue
					}
				}
			}
			if depth < maxDepth {
				descend = append(descend, name)
			}
		}
		var next []SharedDiscoveryEntry
		if newWorktree {
			next = append(next, SharedDiscoveryEntry{item.Path, worktree, matchedWorktree})
		} else if len(descend) > 0 {
			entries, err := readDirectory(item.Path)
			if err != nil {
				return q, err
			}
			for _, child := range entries {
				if child.IsDir() {
					next = append(next, SharedDiscoveryEntry{filepath.Join(item.Path, child.Name()), worktree, descend})
				}
			}
		}
		// Commit one directory atomically. A failed read must not duplicate
		// matches or exclusions when the same pending directory is retried.
		q.Pending = append(q.Pending[1:], next...)
		for _, name := range excluded {
			q.Results[name].Excluded++
		}
		for _, name := range found {
			q.Results[name].Found = append(q.Results[name].Found, item.Path)
			q.Results[name].CandidateWorktrees[item.Path] = item.Worktree
			reportProgress(ctx, "discovered", item.Path)
		}
		if newWorktree {
			reportProgress(ctx, "discovery_worktree", item.Path)
		}
	}
	if err := ctx.Err(); err != nil {
		return q, err
	}
	for _, result := range q.Results {
		sort.Strings(result.Found)
	}
	delete(s.Discovery, group.key)
	return q, nil
}

func validateSharedQueue(q *SharedDiscoveryQueue, root string, participants map[string]stagedParticipant) error {
	invalid := func() error { return fmt.Errorf("invalid shared discovery checkpoint") }
	if q == nil || q.Pending == nil || len(q.Results) != len(participants) {
		return invalid()
	}
	inside := func(base, path string) bool {
		rel, err := filepath.Rel(base, path)
		return err == nil && filepath.IsAbs(path) && filepath.Clean(path) == path && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
	}
	for name := range participants {
		result := q.Results[name]
		if result == nil || result.Found == nil || result.CandidateWorktrees == nil || result.Excluded < 0 || len(result.Found) != len(result.CandidateWorktrees) {
			return invalid()
		}
		seen := map[string]bool{}
		for _, path := range result.Found {
			worktree := result.CandidateWorktrees[path]
			if seen[path] || worktree == root || path == worktree || !inside(root, worktree) || !inside(worktree, path) {
				return invalid()
			}
			seen[path] = true
		}
	}
	for _, item := range q.Pending {
		if !inside(root, item.Path) || len(item.Active) == 0 || (item.Worktree != "" && (item.Worktree == root || !inside(root, item.Worktree) || !inside(item.Worktree, item.Path))) {
			return invalid()
		}
		for i, name := range item.Active {
			if _, ok := participants[name]; !ok || (i > 0 && item.Active[i-1] >= name) {
				return invalid()
			}
		}
	}
	return nil
}
