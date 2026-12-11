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
	"sync"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/vcs"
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
	started                                  time.Time
	pendingKnown                             bool
	group                                    string
	budget                                   time.Duration
	readers                                  int
	duration                                 time.Duration
	entries, directories, pending, processed int
	names                                    *SharedDiscoveryNames
	err                                      error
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
			key := discoveryHash(phase) + ":gitfile-kind"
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

// PrepareSharedDiscovery is the synchronous preparation helper. App callers use
// RunScheduledClasses so discovery jobs overlap independent class evaluations.
func PrepareSharedDiscovery(ctx context.Context, classes map[string]config.Class) {
	for _, group := range prepareSharedGroups(ctx, classes) {
		scheduleFrom(ctx).runSharedGroup(ctx, group)
	}
}

// Prepare metadata before workers start. Queue ownership then belongs to exactly
// one group job; map membership is protected by Schedule.mu throughout the run.
func prepareSharedGroups(ctx context.Context, classes map[string]config.Class) []stagedGroup {
	s := scheduleFrom(ctx)
	if s == nil {
		return nil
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
	for key := range s.Discovery {
		if strings.HasPrefix(key, sharedDiscoveryPrefix) && !current[key] {
			delete(s.Discovery, key)
		}
	}
	for _, group := range groups {
		for _, p := range group.roots {
			delete(s.Discovery, discoveryQueueKey(p.name, p.class, p.root))
		}
	}
	return groups
}

func (s *Schedule) runSharedGroup(ctx context.Context, group stagedGroup) {
	walkCtx, stop := context.WithTimeout(ctx, group.budget)
	started := time.Now()
	stats := &discoveryWalkStats{}
	walkCtx = context.WithValue(walkCtx, discoveryStatsKey{}, stats)
	q, err := s.discoverShared(walkCtx, group)
	duration := time.Since(started)
	pending := 0
	if q != nil {
		pending = len(q.Pending)
	}
	stop()
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		s.MarkDiscoveryLimited()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range group.roots {
		if s.sharedDiscovery[p.name] == nil {
			s.sharedDiscovery[p.name] = map[string]sharedDiscoveryResult{}
		}
		var names *SharedDiscoveryNames
		if err == nil {
			names = q.Results[p.id]
		}
		s.sharedDiscovery[p.name][discoveryHash(p.root)] = sharedDiscoveryResult{
			group: group.key, budget: group.budget, readers: s.discoveryReaders(), names: names, err: err, started: started, duration: duration, entries: stats.entries, directories: stats.directories, pending: pending, pendingKnown: q != nil, processed: stats.processed,
		}
	}
}

// RunScheduledClasses uses a worker slot for each shared group, never for a
// member waiting on it. Independent classes are ready immediately; members are
// released only after all their groups finish, including failed/canceled groups.
// evaluate is called once per name even after cancellation so failures remain
// visible. All workers join before the caller can persist scheduling evidence.
func RunScheduledClasses(ctx context.Context, classes map[string]config.Class, names []string, workers, readers int, evaluate func(string)) {
	if s := scheduleFrom(ctx); s != nil {
		s.SharedDiscoveryReaders = readers
	}
	groups := prepareSharedGroups(ctx, classes)
	type job struct {
		name  string
		group *stagedGroup
	}
	dependencies := map[string]int{}
	for _, group := range groups {
		members := map[string]bool{}
		for _, p := range group.participants {
			members[p.name] = true
		}
		for name := range members {
			dependencies[name]++
		}
	}
	ready := []job{}
	for _, name := range names {
		if dependencies[name] == 0 {
			ready = append(ready, job{name: name})
		}
	}
	for i := range groups {
		ready = append(ready, job{group: &groups[i]})
	}
	jobs := make(chan job)
	done := make(chan job, max(1, workers))
	var wg sync.WaitGroup
	for i := 0; i < max(1, workers); i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				if j.group != nil {
					scheduleFrom(ctx).runSharedGroup(ctx, *j.group)
				} else {
					evaluate(j.name)
				}
				done <- j
			}
		}()
	}
	active := 0
	for len(ready) > 0 || active > 0 {
		var send chan job
		var next job
		if len(ready) > 0 {
			send, next = jobs, ready[0]
		}
		select {
		case send <- next:
			ready = ready[1:]
			active++
		case completed := <-done:
			active--
			if completed.group != nil {
				members := map[string]bool{}
				for _, p := range completed.group.participants {
					members[p.name] = true
				}
				for name := range members {
					dependencies[name]--
				}
				for _, name := range names {
					if members[name] && dependencies[name] == 0 {
						ready = append(ready, job{name: name})
					}
				}
			}
		}
	}
	close(jobs)
	wg.Wait()
}

func (s *Schedule) discoveryReaders() int {
	if s.SharedDiscoveryReaders == 0 {
		return 4
	}
	return s.SharedDiscoveryReaders
}

func sharedDiscoveryFrom(ctx context.Context, name string, root config.Root) (sharedDiscoveryResult, bool) {
	if s := scheduleFrom(ctx); s != nil {
		s.mu.Lock()
		defer s.mu.Unlock()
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
	s.mu.Lock()
	if s.Discovery == nil {
		s.Discovery = map[string]*DiscoveryQueue{}
	}
	stored := s.Discovery[group.key]
	if stored == nil {
		q := &SharedDiscoveryQueue{Pending: []SharedDiscoveryEntry{{Path: root.Path, Active: names}}, Results: map[string]*SharedDiscoveryNames{}}
		for _, name := range names {
			q.Results[name] = &SharedDiscoveryNames{Found: []string{}, CandidateWorktrees: map[string]string{}}
		}
		stored = &DiscoveryQueue{Shared: q}
		s.Discovery[group.key] = stored
	}
	s.mu.Unlock()
	q := stored.Shared
	if err := validateSharedQueue(q, root.Path, participants); err != nil {
		return nil, err
	}
	// Readers produce private transactions, never touching the checkpoint or
	// progress callbacks. A bounded batch remains Pending until the coordinator
	// commits it in queue order. Failed and uncommitted in-flight entries therefore
	// survive unchanged; all readers join before returning or persisting state.
	type work struct {
		item   SharedDiscoveryEntry
		result chan sharedDirectoryResult
	}
	jobs := make(chan work)
	var wg sync.WaitGroup
	for i := 0; i < s.discoveryReaders(); i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for job := range jobs {
				if err := ctx.Err(); err != nil {
					job.result <- sharedDirectoryResult{err: err}
					continue
				}
				job.result <- processSharedDirectory(job.item, root, participants, readDirectory, checkRoot)
			}
		}()
	}
	defer func() { close(jobs); wg.Wait() }()
	for len(q.Pending) > 0 {
		if err := ctx.Err(); err != nil {
			return q, err
		}
		count := min(s.discoveryReaders(), len(q.Pending))
		results := make([]chan sharedDirectoryResult, count)
		for i := range results {
			results[i] = make(chan sharedDirectoryResult, 1)
			jobs <- work{q.Pending[i], results[i]}
		}
		// Drain every result before returning, including on I/O failure/cancellation.
		batch := make([]sharedDirectoryResult, count)
		for i := range results {
			batch[i] = <-results[i]
		}
		stats, _ := ctx.Value(discoveryStatsKey{}).(*discoveryWalkStats)
		if stats != nil {
			for _, result := range batch {
				stats.entries += result.entries
				stats.directories += result.directories
			}
		}
		for _, result := range batch {
			if err := ctx.Err(); err != nil {
				return q, err
			}
			if result.err != nil {
				return q, result.err
			}
			item := q.Pending[0]
			q.Pending[0] = SharedDiscoveryEntry{}
			q.Pending = append(q.Pending[1:], result.next...)
			if stats != nil {
				stats.processed++
			}
			for _, name := range result.excluded {
				q.Results[name].Excluded++
			}
			for _, name := range result.found {
				q.Results[name].Found = append(q.Results[name].Found, item.Path)
				q.Results[name].CandidateWorktrees[item.Path] = item.Worktree
				reportProgress(ctx, "discovered", item.Path)
			}
			if result.newWorktree {
				reportProgress(ctx, "discovery_worktree", item.Path)
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return q, err
	}
	for _, result := range q.Results {
		sort.Strings(result.Found)
	}
	s.mu.Lock()
	delete(s.Discovery, group.key)
	s.mu.Unlock()
	return q, nil
}

type discoveryStatsKey struct{}
type discoveryWalkStats struct{ entries, directories, processed int }

type sharedDirectoryResult struct {
	entries, directories int
	next                 []SharedDiscoveryEntry
	found, excluded      []string
	newWorktree          bool
	err                  error
}

func processSharedDirectory(item SharedDiscoveryEntry, root config.Root, participants map[string]stagedParticipant, readDirectory func(string) ([]fs.DirEntry, error), checkRoot func(config.Root, string, fs.DirEntry, *Report) (bool, error)) (result sharedDirectoryResult) {
	info, err := os.Lstat(item.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return sharedDirectoryResult{}
	}
	if err != nil {
		return sharedDirectoryResult{err: err}
	}
	entriesVisited := 1
	defer func() {
		result.entries = entriesVisited
		if info.IsDir() {
			result.directories = 1
		}
	}()
	entry := fs.FileInfoToDirEntry(info)
	var descend, matchedWorktree, found, excluded []string
	worktree := item.Worktree
	newWorktree := false
	// Root policies are independent in both phases. Identical exclusion sets
	// share live probes for this item only, never across items or resumes.
	scopeExclusions := map[string]bool{}
	var markerChecked, markerFound bool
	var gitFileChecked, linked, submodule bool
	for _, name := range item.Active {
		p := participants[name]
		d := p.class.HandlerParameters.Discovery
		if item.Path != root.Path && item.Path != item.Worktree {
			scopeExcluded, checked := scopeExclusions[p.exclusionDigest]
			if !checked {
				scopeExcluded, err = checkRoot(p.root, item.Path, entry, nil)
				if err != nil {
					return sharedDirectoryResult{err: err}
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
			return sharedDirectoryResult{err: err}
		}
		depth := pathDepth(rel)
		if item.Path == base {
			depth = 0
		}
		if depth > maxDepth || !entry.IsDir() {
			continue // Lstat and directory-only children never follow links
		}
		if item.Path != root.Path && item.Path != item.Worktree {
			if !gitFileChecked {
				linked, submodule, err = vcs.WorktreeGitFileContext(context.Background(), item.Path)
				if err != nil {
					return sharedDirectoryResult{err: err}
				}
				gitFileChecked = true
			}
			if submodule || (linked && item.Worktree != "") {
				continue
			}
		}
		if item.Worktree == "" && item.Path != root.Path {
			if !markerChecked {
				_, err := os.Lstat(filepath.Join(item.Path, d.WorktreeMarker))
				if err != nil && !errors.Is(err, fs.ErrNotExist) {
					return sharedDirectoryResult{err: err}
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
			return sharedDirectoryResult{err: err}
		}
		for _, child := range entries {
			if !child.IsDir() {
				entriesVisited++
			}
			if child.IsDir() {
				next = append(next, SharedDiscoveryEntry{filepath.Join(item.Path, child.Name()), worktree, descend})
			}
		}
	}

	return sharedDirectoryResult{entries: entriesVisited, next: next, found: found, excluded: excluded, newWorktree: newWorktree}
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
