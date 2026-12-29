package eval

import (
	"context"
	"sort"
	"sync"
)

// Schedule is operational scheduling evidence, never cached gate evidence.
// The caller persists Last under the existing storage lock before acting on
// results. Read-only callers can use an ephemeral Schedule without writing.
type Schedule struct {
	CheckpointStats DiscoveryCheckpointStats
	LastClass       string
	classOrder      map[string]int
	classStarted    int
	mu              sync.Mutex
	orders          map[string]map[string]int
	started         map[string]int
	Last            map[string]string
	// A negative Window evaluates until the phase deadline: ineligible paths
	// cannot spend a fixed item window before later reclaimable candidates.
	Window           int
	Discovery        map[string]*DiscoveryQueue
	DiscoveryLimited bool
	flatLimited      bool
	Deferred         bool
	// Reader bound is configured before workers start. Group results are
	// published under mu and read only after the corresponding group job joins.
	SharedDiscoveryReaders int
	sharedDiscovery        map[string]map[string]sharedDiscoveryResult
}
type scheduleKey struct{}

func WithSchedule(ctx context.Context, s *Schedule) context.Context {
	return context.WithValue(ctx, scheduleKey{}, s)
}
func scheduleFrom(ctx context.Context) *Schedule {
	s, _ := ctx.Value(scheduleKey{}).(*Schedule)
	return s
}
func (s *Schedule) Select(name string, paths []string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(paths) == 0 {
		return paths
	}
	ordered := append([]string{}, paths...)
	sort.Strings(ordered)
	i := sort.Search(len(ordered), func(i int) bool { return ordered[i] > s.Last[name] })
	ordered = append(ordered[i:], ordered[:i]...)
	limit := s.Window
	if limit == 0 {
		limit = 64
	}
	if limit > 0 && len(ordered) > limit {
		ordered = ordered[:limit]
		s.Deferred = true
	}
	if s.Last == nil {
		s.Last = map[string]string{}
	}
	if s.orders == nil {
		s.orders = map[string]map[string]int{}
		s.started = map[string]int{}
	}
	s.orders[name] = map[string]int{}
	s.started[name] = -1
	for i, path := range ordered {
		s.orders[name][path] = i
	}
	// Cursor advances only when a worker actually starts, never past unattempted jobs.
	return ordered
}

type discoveryOnlyKey struct{}

// WithDiscoveryOnly is for the judgment publisher, which collects its own live
// evidence. It cannot be used by plan or apply to authorize a candidate.
func WithDiscoveryOnly(ctx context.Context) context.Context {
	return context.WithValue(ctx, discoveryOnlyKey{}, true)
}
func discoveryOnly(ctx context.Context) bool { v, _ := ctx.Value(discoveryOnlyKey{}).(bool); return v }

func (s *Schedule) Started(name, path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Last == nil {
		s.Last = map[string]string{}
	}
	if order, ok := s.orders[name][path]; ok && order > s.started[name] {
		s.started[name] = order
		s.Last[name] = path
	}
}

type progressKey struct{}

func WithProgress(ctx context.Context, report func(string, string)) context.Context {
	return context.WithValue(ctx, progressKey{}, report)
}
func reportProgress(ctx context.Context, phase, path string) {
	if report, ok := ctx.Value(progressKey{}).(func(string, string)); ok {
		report(phase, path)
	}
}

func (s *Schedule) MarkLimited() { s.mu.Lock(); defer s.mu.Unlock(); s.Deferred = true }

// ScheduledClasses rotates the class pool too: a parent deadline must not keep
// later classes behind the same expensive prefix on every unattended run.
func ScheduledClasses(ctx context.Context, names []string) []string {
	s := scheduleFrom(ctx)
	if s == nil || len(names) == 0 {
		return names
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ordered := append([]string{}, names...)
	sort.Strings(ordered)
	i := sort.Search(len(ordered), func(i int) bool { return ordered[i] > s.LastClass })
	ordered = append(ordered[i:], ordered[:i]...)
	s.classOrder = map[string]int{}
	s.classStarted = -1
	for i, name := range ordered {
		s.classOrder[name] = i
	}
	return ordered
}
func BeginScheduledClass(ctx context.Context, name string) {
	if ctx.Err() != nil {
		return
	}
	s := scheduleFrom(ctx)
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if i, ok := s.classOrder[name]; ok && i > s.classStarted {
		s.LastClass = name
		s.classStarted = i
	}
}

func (s *Schedule) MarkDiscoveryLimited() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Deferred = true
	s.DiscoveryLimited = true
}

// LimitReason is read after every worker has joined. A class budget does not
// imply that the caller's whole-run window elapsed.
func (s *Schedule) LimitReason(ctx context.Context) string {
	if ctx.Err() != nil {
		return "whole-run evaluation window exhausted; next run resumes from the persisted cursor"
	}
	if s.flatLimited {
		return "flat directory discovery reached the entry limit; remaining entries deferred to a later pass"
	}
	if s.DiscoveryLimited {
		return "class discovery budget exhausted; next run resumes from the persisted cursor"
	}
	return "class evaluation budget or candidate window exhausted; next run resumes from the persisted cursor"
}

type DiscoveryCheckpointStats struct {
	Format          int  `json:"format"`
	JSONBytes       int  `json:"json_bytes"`
	StoredBytes     int  `json:"stored_bytes"`
	MaxJSONBytes    int  `json:"max_json_bytes"`
	MaxStoredBytes  int  `json:"max_stored_bytes"`
	DiscardedLegacy bool `json:"discarded_legacy"`
}
