package vcs

import (
	"context"
	"path/filepath"
	"sync"
)

// RegistryCache shares one repository's `git worktree list` enumeration across
// the candidates of a single evaluation. Classes whose roots hold hundreds of
// linked worktrees share one administrative repository; asking Git to
// enumerate the registry once per directory spent the whole class deadline on
// duplicate subprocesses before any gate could run.
//
// The cache is per invocation, so a later run always rechecks the live
// registry. Apply-time rechecks pass a nil cache and probe directly. A
// cancelled or deadline-exhausted enumeration is not stored: that result
// belongs to the caller, not to the repository.
type RegistryCache struct {
	mu      sync.Mutex
	lists   map[string]map[string]struct{}
	pending map[string]*registryProbe
}

type registryProbe struct {
	done chan struct{}
}

// NewRegistryCache returns an empty invocation-scoped cache.
func NewRegistryCache() *RegistryCache {
	return &RegistryCache{lists: map[string]map[string]struct{}{}, pending: map[string]*registryProbe{}}
}

// ContainsContext reports whether the live registry claims path, enumerating
// the shared repository registry at most once per evaluation. A nil cache
// probes directly, exactly like IsRegisteredLinkedContext.
func (c *RegistryCache) ContainsContext(ctx context.Context, path string) (bool, error) {
	if c == nil {
		return IsRegisteredLinkedContext(ctx, path)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	gitDir, err := resolveGitDirContext(ctx, path)
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		return false, nil
	}
	present, err := statGitDir(ctx, gitDir)
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		return false, err
	}
	if !present {
		return false, nil
	}
	// Dedup requires the shared administrative directory; a repository that
	// cannot name one keeps the direct, uncached probe rather than a wrong key.
	common, err := commonGitDirContext(ctx, gitDir)
	if err != nil {
		return IsRegisteredLinkedContext(ctx, path)
	}
	for {
		c.mu.Lock()
		if set, ok := c.lists[common]; ok {
			c.mu.Unlock()
			return registryContains(set, path), nil
		}
		if probe, ok := c.pending[common]; ok {
			c.mu.Unlock()
			select {
			case <-probe.done:
				if ctx.Err() != nil {
					return false, ctx.Err()
				}
				continue
			case <-ctx.Done():
				return false, ctx.Err()
			}
		}
		probe := &registryProbe{done: make(chan struct{})}
		c.pending[common] = probe
		c.mu.Unlock()
		set, err := enumerateRegistryAt(ctx, common)
		c.mu.Lock()
		delete(c.pending, common)
		if ctx.Err() == nil && err == nil {
			c.lists[common] = set
		}
		close(probe.done)
		c.mu.Unlock()
		if err != nil {
			return false, err
		}
		return registryContains(set, path), nil
	}
}

// LeftoverContext reports whether path is a linked-worktree-shaped directory
// the live registry does not claim, sharing this cache's enumeration.
func (c *RegistryCache) LeftoverContext(ctx context.Context, path string) (bool, error) {
	linked, err := IsLinkedWorktreeContext(ctx, path)
	if err != nil || !linked {
		return false, err
	}
	registered, err := c.ContainsContext(ctx, path)
	if err != nil {
		return false, err
	}
	return !registered, nil
}

func registryContains(set map[string]struct{}, path string) bool {
	want := filepath.Clean(path)
	wantResolved, err := filepath.EvalSymlinks(want)
	if err != nil {
		wantResolved = want
	}
	for got := range set {
		if got == want {
			return true
		}
		gotResolved, err := filepath.EvalSymlinks(got)
		if err != nil {
			gotResolved = got
		}
		if gotResolved == wantResolved {
			return true
		}
	}
	return false
}
