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
	mu        sync.Mutex
	orders    map[string]map[string]int
	started   map[string]int
	Last      map[string]string
	Window    int
	Discovery map[string]*DiscoveryQueue
	Deferred  bool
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
	if limit <= 0 {
		limit = 64
	}
	if len(ordered) > limit {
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
