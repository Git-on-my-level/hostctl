package maintenance

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"hostctl/internal/contract"
	"hostctl/internal/lock"
)

func fixture(t *testing.T) (Store, *lock.Exclusive, time.Time) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	store, err := DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Dir(store.LockPath), 0700)
	os.WriteFile(store.LockPath, nil, 0600)
	held, err := lock.AcquireExclusive("storage")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { held.Close() })
	return store, held, time.Date(2026, 9, 4, 0, 0, 0, 0, time.UTC)
}
func TestLifecycleFreshnessAndCrash(t *testing.T) {
	s, h, now := fixture(t)
	if health := s.Health(now); health.Healthy || health.Status != "unavailable" {
		t.Fatal(health)
	}
	if err := s.Begin(h, "one", "digest", now); err != nil {
		t.Fatal(err)
	}
	if health := s.Health(now); health.Status != "unfinished" {
		t.Fatal(health)
	}
	if _, err := s.Finish(h, "wrong", Completion{}, now); err == nil {
		t.Fatal("wrong identity")
	}
	state, err := s.Finish(h, "one", Completion{BacklogKnown: true}, now.Add(time.Second))
	if err != nil || state.Last.Outcome != "no_work" {
		t.Fatal(state, err)
	}
	if !s.Health(now.Add(time.Hour)).Healthy {
		t.Fatal("successful noop should be healthy")
	}
	if s.Health(now.Add(27*time.Hour)).Status != "stale" {
		t.Fatal("stale success")
	}
	s.Begin(h, "interrupted", "digest", now.Add(2*time.Hour))
	s.Begin(h, "next", "digest", now.Add(3*time.Hour))
	state, err = s.Read()
	if err != nil || state.InterruptedRuns != 1 {
		t.Fatal(state, err)
	}
}
func TestNoProgressAndFailClosedState(t *testing.T) {
	s, h, now := fixture(t)
	for i := 0; i < 3; i++ {
		now = now.Add(time.Minute)
		if err := s.Begin(h, "id", "digest", now); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Finish(h, "id", Completion{ExitCode: contract.ExitPartial, BacklogKnown: true, BacklogRemaining: true}, now); err != nil {
			t.Fatal(err)
		}
	}
	if health := s.Health(now); health.Status != "no_progress" {
		t.Fatal(health)
	}
	if err := s.Begin(nil, "x", "d", now); err == nil {
		t.Fatal("unlocked write")
	}
	os.WriteFile(s.Path, []byte(`{broken`), 0600)
	if err := s.Begin(h, "x", "d", now); err == nil {
		t.Fatal("corrupt state overwritten")
	}
	if health := s.Health(now); health.Status != "indeterminate" {
		t.Fatal(health)
	}
}

func TestProgressingPartialRunRemainsHealthy(t *testing.T) {
	s, h, now := fixture(t)
	if err := s.Begin(h, "progress", "digest", now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Finish(h, "progress", Completion{
		ExitCode:         contract.ExitPartial,
		BacklogKnown:     true,
		BacklogRemaining: true,
		Applied:          4,
		ObservedBytes:    1 << 20,
	}, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	health := s.Health(now.Add(2 * time.Second))
	if !health.Healthy || health.Status != "partial" {
		t.Fatalf("progressing bounded run should be healthy: %+v", health)
	}
}

func TestOutcomeUsesContractExitCodes(t *testing.T) {
	for code, want := range map[int]string{contract.ExitOK: "succeeded", contract.ExitPartial: "partial", contract.ExitRefusal: "blocked", contract.ExitOperational: "failed", contract.ExitConfig: "failed", contract.ExitUsage: "failed"} {
		s, h, now := fixture(t)
		if err := s.Begin(h, "outcome", "digest", now); err != nil {
			t.Fatal(err)
		}
		got, err := s.Finish(h, "outcome", Completion{ExitCode: code}, now)
		if err != nil || got.Last.Outcome != want {
			t.Fatalf("exit %d: outcome=%s err=%v", code, got.Last.Outcome, err)
		}
	}
}

func TestHealthAtReasonsFollowStoreScope(t *testing.T) {
	s, h, now := fixture(t)
	if health := s.Health(now); health.Reason != "no completed unscoped storage auto run has been recorded" {
		t.Fatal(health)
	}
	scoped, err := ScopedStore("targets")
	if err != nil {
		t.Fatal(err)
	}
	if health := scoped.Health(now); health.Reason != "no completed storage auto run for the selected class has been recorded" {
		t.Fatal(health)
	}
	if err := scoped.Begin(h, "scoped", "digest", now); err != nil {
		t.Fatal(err)
	}
	state, err := scoped.Read()
	if err != nil || state.Last.Scope != "targets" || state.Last.Outcome != "running" {
		t.Fatal(state, err)
	}
	if _, err := scoped.Finish(h, "scoped", Completion{BacklogKnown: true}, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	health := scoped.Health(now.Add(time.Hour))
	if !health.Healthy || health.Reason != "the last invocation for the selected class completed within the freshness window" {
		t.Fatal(health)
	}
	if err := s.Begin(h, "whole", "digest", now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Finish(h, "whole", Completion{BacklogKnown: true}, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if health := s.Health(now.Add(time.Hour)); !health.Healthy || health.Reason != "the last unscoped invocation completed within the freshness window" {
		t.Fatal(health)
	}
}

func TestPhaseRequiresOwnershipAndHashedScopePath(t *testing.T) {
	s, h, now := fixture(t)
	if err := s.Begin(h, "one", "digest", now); err != nil {
		t.Fatal(err)
	}
	if err := s.Phase(h, "other", "", "apply", now); err == nil {
		t.Fatal("accepted wrong owner")
	}
	if err := s.Phase(nil, "one", "", "apply", now); err == nil {
		t.Fatal("accepted unlocked phase")
	}
	if err := s.Phase(h, "one", "", "invented", now); err == nil {
		t.Fatal("accepted unknown phase")
	}
	scoped, err := ScopedStore("../../escape")
	if err != nil || filepath.Dir(scoped.Path) != filepath.Dir(s.Path) {
		t.Fatal(scoped, err)
	}
}
