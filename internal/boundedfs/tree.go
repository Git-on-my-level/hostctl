// Package boundedfs measures directory units with explicit traversal limits.
// It is cooperative host safety, not protection against a hostile same-user
// filesystem mutator. Kernel I/O itself may not be interruptible by a deadline.
package boundedfs

import (
	"context"
	"errors"
	"fmt"
	"github.com/Git-on-my-level/hostctl/internal/removalrefusal"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

const MaxEntries = 100000

// MaxWorktreeEntries accommodates large dependency stores without making
// per-entry action expansion unbounded. Walk reads each directory in batches
// of 128 entries and checks its caller's deadline between entries and batches.
const MaxWorktreeEntries = 5_000_000
const MaxDepth = 128

var ErrLimit = removalrefusal.New("measurement_limit", "directory measurement exceeded traversal limit")

// LimitError identifies the unit whose cumulative walk exhausted its budget.
// StoppedPath is an observation boundary, not a claim that this subtree is large.
type LimitError struct {
	Kind          string `json:"kind"`
	Limit         int    `json:"limit"`
	Consumed      int    `json:"consumed"`
	TraversalUnit string `json:"traversal_unit"`
	StoppedPath   string `json:"stopped_path"`
	Complete      bool   `json:"complete"`
}

func (e *LimitError) Error() string {
	return fmt.Sprintf("path %q exceeded max %s %d (consumed %d in traversal unit %q): %v", e.StoppedPath, e.Kind, e.Limit, e.Consumed, e.TraversalUnit, ErrLimit)
}
func (e *LimitError) Unwrap() error { return ErrLimit }

// EntryLimit reports a descendant-count overflow. Depth overflow is still a
// hard refusal: a 128-deep tree is a loop or a malformed layout, not landfill.
func EntryLimit(err error) bool {
	var limit *LimitError
	return errors.As(err, &limit) && limit.Kind == "entries"
}

// ImmediateEmpty is a one-ReadDir emptiness check. It does not measure the
// tree: a directory inode's st_blocks is not the reclaimable size.
func ImmediateEmpty(path string) (bool, error) {
	directory, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer directory.Close()
	entries, err := directory.ReadDir(1)
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	return len(entries) == 0, nil
}

// WalkFunc is the callback used by Walk. It has the same control values as
// fs.WalkDir: SkipDir prunes one directory and SkipAll stops the whole walk.
// Unlike filepath.WalkDir, Walk checks the context between directory batches
// and refuses to follow symlink entries.
type WalkFunc = fs.WalkDirFunc

// Walk traverses path with explicit entry and depth limits. The configured
// maxDepth is a caller's pruning policy; MaxDepth remains a hard safety bound.
// Reaching either hard limit is an error, never a successful partial walk.
func Walk(ctx context.Context, path string, maxEntries, maxDepth int, fn WalkFunc) error {
	if maxEntries <= 0 || maxEntries > MaxWorktreeEntries {
		return fmt.Errorf("max entries %d is outside boundedfs limit: %w", maxEntries, ErrLimit)
	}
	if maxDepth < 0 || maxDepth > MaxDepth {
		return fmt.Errorf("max depth %d is outside boundedfs limit: %w", maxDepth, ErrLimit)
	}
	if fn == nil {
		return errors.New("nil boundedfs walk callback")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	rootInfo, err := os.Lstat(path)
	if err != nil {
		walkErr := fn(path, nil, err)
		if errors.Is(walkErr, fs.SkipAll) {
			return nil
		}
		if walkErr == nil {
			return err
		}
		return walkErr
	}
	root := fs.FileInfoToDirEntry(rootInfo)
	count := 0
	var walk func(string, fs.DirEntry, int) error
	walk = func(current string, entry fs.DirEntry, depth int) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if depth > MaxDepth {
			return &LimitError{Kind: "depth", Limit: MaxDepth, Consumed: depth, TraversalUnit: path, StoppedPath: current}
		}
		callbackErr := fn(current, entry, nil)
		if callbackErr != nil {
			switch {
			case errors.Is(callbackErr, fs.SkipAll):
				return fs.SkipAll
			case errors.Is(callbackErr, fs.SkipDir) && entry.IsDir():
				return nil
			default:
				return callbackErr
			}
		}
		if !entry.IsDir() {
			return nil
		}
		if depth >= maxDepth && depth < MaxDepth {
			return nil
		}
		fd, err := syscall.Open(current, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
		if err != nil {
			callbackErr := fn(current, entry, err)
			if errors.Is(callbackErr, fs.SkipAll) {
				return fs.SkipAll
			}
			if callbackErr == nil && errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if callbackErr == nil {
				return err
			}
			return callbackErr
		}
		// Read the whole directory before visiting any child and close the
		// directory descriptor before recursing so deep trees use O(1) FDs
		// rather than holding up to MaxDepth+1 descriptors open at once.
		// Directory order is filesystem-specific; sorting keeps which entries
		// fall inside maxEntries, and the StoppedPath of a limit error, the
		// same on every host. Memory is bounded by one directory's entry count.
		children, readErr := func() ([]fs.DirEntry, error) {
			dir := os.NewFile(uintptr(fd), current)
			defer dir.Close()
			var entries []fs.DirEntry
			for {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				batch, err := dir.ReadDir(128)
				entries = append(entries, batch...)
				if err == io.EOF {
					return entries, nil
				}
				if err != nil {
					return nil, err
				}
			}
		}()
		if readErr != nil {
			if ctx.Err() != nil {
				return readErr
			}
			callbackErr := fn(current, entry, readErr)
			if errors.Is(callbackErr, fs.SkipAll) {
				return fs.SkipAll
			}
			if callbackErr == nil && errors.Is(readErr, fs.ErrNotExist) {
				return nil
			}
			if callbackErr == nil {
				return readErr
			}
			return callbackErr
		}
		slices.SortFunc(children, func(a, b fs.DirEntry) int {
			return strings.Compare(a.Name(), b.Name())
		})
		if depth == MaxDepth && len(children) > 0 {
			return &LimitError{Kind: "depth", Limit: MaxDepth, Consumed: depth + 1, TraversalUnit: path, StoppedPath: filepath.Join(current, children[0].Name())}
		}
		for _, child := range children {
			count++
			if count > maxEntries {
				return &LimitError{Kind: "entries", Limit: maxEntries, Consumed: count, TraversalUnit: path, StoppedPath: filepath.Join(current, child.Name())}
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			childPath := filepath.Join(current, child.Name())
			childErr := walk(childPath, child, depth+1)
			if errors.Is(childErr, fs.SkipAll) {
				return fs.SkipAll
			}
			if childErr != nil {
				return childErr
			}
		}
		return nil
	}
	err = walk(path, root, 0)
	if errors.Is(err, fs.SkipAll) {
		return nil
	}
	return err
}

// Measurement separates logical bytes from bytes no clone shares. Private is
// meaningful only when PrivateKnown: every regular file answered.
type Measurement struct {
	Apparent     int64
	Private      int64
	PrivateKnown bool
}

// MeasureDetail is Measure plus a per-file private-size query in the same walk.
// A file whose private size is unanswered (platform, volume, or a race) makes
// the private total unknown; it never fails the measurement.
func MeasureDetail(ctx context.Context, path string, maxEntries int) (Measurement, error) {
	m := Measurement{PrivateKnown: true}
	err := Walk(ctx, path, maxEntries, MaxDepth, func(entryPath string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry == nil {
			return errors.New("boundedfs root entry is missing")
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			if info.Size() < 0 || m.Apparent > math.MaxInt64-info.Size() {
				return ErrLimit
			}
			m.Apparent += info.Size()
			if m.PrivateKnown {
				private, ok, perr := PrivateSize(entryPath)
				if perr != nil || !ok || private < 0 || m.Private > math.MaxInt64-private {
					m.PrivateKnown, m.Private = false, 0
				} else {
					m.Private += private
				}
			}
		}
		return nil
	})
	if err != nil {
		// An incomplete walk cannot state a private total, even a lower bound
		// the caller would compare against observed free space.
		m.PrivateKnown, m.Private = false, 0
	}
	return m, err
}

func Measure(ctx context.Context, path string, maxEntries int) (int64, error) {
	total := int64(0)
	err := Walk(ctx, path, maxEntries, MaxDepth, func(_ string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry == nil {
			return errors.New("boundedfs root entry is missing")
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			if info.Size() < 0 || total > math.MaxInt64-info.Size() {
				return ErrLimit
			}
			total += info.Size()
		}
		return nil
	})
	return total, err
}

// ReadFlatBatch reads at most limit direct children plus one lookahead. A
// directory position is a scheduling hint only. Entries can move between
// passes, so wrap at EOF and never infer complete coverage from a later page.
// Recursive walks and measurements must use Walk instead.
func ReadFlatBatch(ctx context.Context, path string, skip, limit int) ([]fs.DirEntry, int, error) {
	if limit <= 0 || limit > MaxEntries || skip < 0 {
		return nil, 0, ErrLimit
	}
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, 0, err
	}
	dir := os.NewFile(uintptr(fd), path)
	defer dir.Close()
	// Portable directory streams cannot seek by entry number. Discard only
	// names in small chunks under the caller's discovery deadline.
	var omitted string
	for left := skip; left > 0; {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		names, err := dir.Readdirnames(min(left, 128))
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, 0, err
		}
		omitted = names[0]
		left -= len(names)
	}
	var entries []fs.DirEntry
	for len(entries) <= limit {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		batch, err := dir.ReadDir(min(128, limit+1-len(entries)))
		entries = append(entries, batch...)
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, 0, err
		}
	}
	if skip > 0 && len(entries) == 0 {
		// The previous batch drained the tail. Recheck from the beginning.
		return ReadFlatBatch(ctx, path, 0, limit)
	}
	next := 0
	if len(entries) > limit {
		omitted = entries[limit].Name()
		entries = entries[:limit]
		next = skip + limit
	}
	slices.SortFunc(entries, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	if omitted != "" {
		return entries, next, &LimitError{Kind: "entries", Limit: limit, Consumed: limit + 1, TraversalUnit: path, StoppedPath: filepath.Join(path, omitted)}
	}
	return entries, 0, nil
}
