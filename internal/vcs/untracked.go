package vcs

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"hostctl/internal/boundedexec"
	"hostctl/internal/vcs/gittool"
)

// UntrackedPathsContext lists the untracked, non-ignored paths Git reports for
// the worktree at path, in the collapsed form `git status --porcelain` prints:
// a wholly untracked directory appears once as "dir/", never per file. The
// probe is read-only and bounded; a failure is an error, never an empty list.
func UntrackedPathsContext(ctx context.Context, path string) ([]string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	out, err := boundedexec.Run(ctx, "", append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0"), 10*time.Second, gittool.Path, "-C", path, "status", "--porcelain=v1", "-z", "--untracked-files=normal", "--no-renames")
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, entry := range strings.Split(string(out), "\x00") {
		if entry == "" {
			continue
		}
		// Porcelain v1 records two status columns, a space, then the path.
		// Only "??" rows are untracked; every other row is tracked state the
		// caller's clean gate already handles.
		if len(entry) < 4 || entry[0] != '?' || entry[1] != '?' || entry[2] != ' ' {
			continue
		}
		rel := strings.TrimSuffix(entry[3:], "/")
		if rel == "" {
			continue
		}
		paths = append(paths, rel)
	}
	return paths, nil
}

// UntrackedMatcher answers whether an untracked path is a configured known
// artifact. Patterns are relative to the worktree root:
//
//   - a pattern ending in "/" matches that directory and everything under it;
//   - any other pattern is a single-segment-aware filepath.Match against the
//     collapsed untracked path ("*" and "?" never cross "/").
//
// An untracked path that matches nothing is unique content and still keeps a
// destroy-scoped worktree.
type UntrackedMatcher struct {
	patterns []string
}

// CompileUntrackedMatcher prepares the allowlist. A nil or empty pattern set
// compiles to a matcher that ignores nothing.
func CompileUntrackedMatcher(patterns []string) *UntrackedMatcher {
	return &UntrackedMatcher{patterns: append([]string{}, patterns...)}
}

// Empty reports whether no allowlist is configured.
func (m *UntrackedMatcher) Empty() bool { return m == nil || len(m.patterns) == 0 }

// Ignorable reports whether one collapsed untracked path matches the allowlist.
func (m *UntrackedMatcher) Ignorable(rel string) bool {
	if m.Empty() {
		return false
	}
	rel = strings.TrimSuffix(rel, "/")
	if rel == "" {
		return false
	}
	for _, pattern := range m.patterns {
		if strings.HasSuffix(pattern, "/") {
			dir := strings.TrimSuffix(pattern, "/")
			if dir != "" && (rel == dir || strings.HasPrefix(rel, dir+"/")) {
				return true
			}
			continue
		}
		if ok, err := filepath.Match(pattern, rel); err == nil && ok {
			return true
		}
	}
	return false
}

// AllIgnorable reports whether every untracked path is a known artifact. An
// empty path list is trivially ignorable: the caller only asks after Git
// reported untracked content.
func (m *UntrackedMatcher) AllIgnorable(paths []string) bool {
	for _, rel := range paths {
		if !m.Ignorable(rel) {
			return false
		}
	}
	return true
}
