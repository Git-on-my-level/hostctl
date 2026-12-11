package maintenance

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/lock"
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
		Details:          &OutcomeDetails{SummaryKnown: true, GateReasons: map[string]int{}, ErrorCodes: []string{}},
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

func TestCleanupGoalNoopClearsOnlyObsoleteNoProgressStreak(t *testing.T) {
	for _, tc := range []struct {
		name        string
		free        int64
		exit        int
		wantHealthy bool
	}{
		{"goal-met", 931, contract.ExitOK, true},
		{"goal-pending", 550, contract.ExitOK, false},
		{"failed-at-goal", 950, contract.ExitPartial, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, h, now := fixture(t)
			for i := 0; i < 3; i++ {
				if err := s.Begin(h, "stalled", "digest", now); err != nil {
					t.Fatal(err)
				}
				if _, err := s.Finish(h, "stalled", Completion{ExitCode: contract.ExitPartial, BacklogKnown: true, BacklogRemaining: true}, now); err != nil {
					t.Fatal(err)
				}
			}
			if s.Health(now).Status != "no_progress" {
				t.Fatal("fixture did not establish a real stall")
			}
			if err := s.Begin(h, "next", "digest", now); err != nil {
				t.Fatal(err)
			}
			free := tc.free * (1 << 30)
			state, err := s.Finish(h, "next", Completion{ExitCode: tc.exit, TargetFreeBytes: 500 * (1 << 30), GoalFreeBytes: 931 * (1 << 30), FreeBytesAfter: &free}, now)
			if err != nil {
				t.Fatal(err)
			}
			if state.Last.BacklogKnown {
				t.Fatal("goal-stop fabricated backlog evidence")
			}
			if health := s.Health(now); health.Healthy != tc.wantHealthy {
				t.Fatalf("unexpected health: %+v", health)
			}
		})
	}
}
