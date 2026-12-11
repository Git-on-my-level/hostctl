package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/lock"
	"github.com/Git-on-my-level/hostctl/internal/maintenance"
	"github.com/Git-on-my-level/hostctl/internal/schema"
)

// fakeLockClock drives storage auto's lock wait without sleeping: Now and the
// injected sleep share one clock that only advances when the wait pauses.
type fakeLockClock struct {
	now    time.Time
	slept  time.Duration
	pauses int
	onWake func(pause int)
}

func (c *fakeLockClock) Now() time.Time { return c.now }
func (c *fakeLockClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.pauses++
	c.slept += d
	c.now = c.now.Add(d)
	if c.onWake != nil {
		c.onWake(c.pauses)
	}
	return ctx.Err()
}

func lockWaitApp(t *testing.T, fixture *applyFixture, wait time.Duration) (*App, *fakeLockClock) {
	t.Helper()
	a := fixture.mutatingApp()
	clock := &fakeLockClock{now: fixture.now}
	a.Now = clock.Now
	a.LockWaitSleep = clock.Sleep
	a.AutoLockWait = wait
	return a, clock
}

func readUnscopedAdmission(t *testing.T) maintenance.Admission {
	t.Helper()
	store, err := maintenance.ScopedAdmissionStore("")
	if err != nil {
		t.Fatal(err)
	}
	admission, err := store.ReadForScope("")
	if err != nil {
		t.Fatal(err)
	}
	streak, err := store.ReadStreak("")
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return admission.WithStreak(streak)
}

func skipsOf(a maintenance.Admission) int {
	if a.ConsecutiveLockSkips == nil {
		return -1
	}
	return *a.ConsecutiveLockSkips
}

func TestStorageAutoWaitsForLockReleasedBeforeDeadlineAndRuns(t *testing.T) {
	fixture, _ := newMixedEligibilityFixture(t)
	provisionApplyLock(t)
	holder, err := lock.AcquireExclusive("storage")
	if err != nil {
		t.Fatal(err)
	}
	a, clock := lockWaitApp(t, fixture, 3*time.Minute)
	clock.onWake = func(pause int) {
		if pause == 4 {
			_ = holder.Close()
		}
	}
	envelope, exit := a.Run(Request{Command: "storage.auto", ConfigPath: fixture.configDir})
	if exit != contract.ExitOK {
		t.Fatalf("exit=%d errors=%+v", exit, envelope.Errors)
	}
	if _, ok := envelope.Result.(autoResult); !ok {
		t.Fatalf("a lock released within the wait still skipped: %+v", envelope.Result)
	}
	if clock.pauses != 4 || clock.slept <= 0 || clock.slept >= 3*time.Minute {
		t.Fatalf("pauses=%d slept=%v", clock.pauses, clock.slept)
	}
	admission := readUnscopedAdmission(t)
	if admission.Outcome != "admitted" || skipsOf(admission) != 0 || admission.LastAdmittedAt == "" || admission.LockWait != nil {
		t.Fatalf("admission=%+v", admission)
	}
}

func TestStorageAutoRecordsContendedSkipAfterBoundedWait(t *testing.T) {
	fixture, _ := newMixedEligibilityFixture(t)
	provisionApplyLock(t)
	holder, err := lock.AcquireExclusive("storage")
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	a, clock := lockWaitApp(t, fixture, 3*time.Minute)
	a.Storage = nil // a skip must not observe the host

	validator, err := schema.NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	for run := 1; run <= 2; run++ {
		before := clock.slept
		envelope, exit := a.Run(Request{Command: "storage.auto", ConfigPath: fixture.configDir})
		if exit != contract.ExitOK || !envelope.OK || len(envelope.Errors) != 0 {
			t.Fatalf("run %d exit=%d envelope=%+v", run, exit, envelope)
		}
		if clock.slept-before != 3*time.Minute {
			t.Fatalf("run %d waited %v, want the full bounded wait", run, clock.slept-before)
		}
		if !envelope.Limits.Limited || envelope.Limits.Reason == nil || *envelope.Limits.Reason != "storage_lock_wait_deadline" {
			t.Fatalf("deadline skip is a silent cap: %+v", envelope.Limits)
		}
		if len(envelope.Warnings) == 0 || envelope.Warnings[len(envelope.Warnings)-1].Code != "storage_auto_lock_contended" {
			t.Fatalf("skip carried no contention warning: %+v", envelope.Warnings)
		}
		data, err := json.Marshal(envelope.Result)
		if err != nil {
			t.Fatal(err)
		}
		if violations := validator.ValidateJSON("hostctl/storage-auto-result/1.0", data); len(violations) > 0 {
			t.Fatalf("skip result violates schema: %+v\n%s", violations, data)
		}
		var result struct {
			Outcome              string               `json:"outcome"`
			LockWait             maintenance.LockWait `json:"lock_wait"`
			ConsecutiveLockSkips int                  `json:"consecutive_lock_skips"`
		}
		if err := json.Unmarshal(data, &result); err != nil {
			t.Fatal(err)
		}
		if result.Outcome != "skipped" || result.ConsecutiveLockSkips != run || result.LockWait.WaitedMS != 180000 || result.LockWait.DeadlineMS != 180000 || result.LockWait.HolderMode != lock.HolderExclusive || result.LockWait.HolderIdentity != "unknown" {
			t.Fatalf("run %d result=%s", run, data)
		}
		admission := readUnscopedAdmission(t)
		if admission.Outcome != "skipped" || admission.Code != maintenance.AdmissionLockContendedCode || skipsOf(admission) != run || admission.LockWait == nil || admission.LockWait.WaitedMS != 180000 {
			t.Fatalf("run %d admission=%+v", run, admission)
		}
		raw, err := json.Marshal(admission)
		if err != nil {
			t.Fatal(err)
		}
		if violations := validator.ValidateJSON("hostctl/maintenance-admission/1.0", raw); len(violations) > 0 {
			t.Fatalf("admission violates schema: %+v\n%s", violations, raw)
		}
	}
	execution, err := maintenance.DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := execution.Read(); !os.IsNotExist(err) {
		t.Fatalf("contention skip created execution state: %v", err)
	}
}

func TestStorageAutoAdmittedRunResetsSkipStreak(t *testing.T) {
	fixture, _ := newMixedEligibilityFixture(t)
	provisionApplyLock(t)
	a, clock := lockWaitApp(t, fixture, 0)
	holder, err := lock.AcquireExclusive("storage")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		clock.now = clock.now.Add(time.Minute)
		if _, exit := a.Run(Request{Command: "storage.auto", ConfigPath: fixture.configDir}); exit != contract.ExitOK {
			t.Fatal(exit)
		}
	}
	if got := skipsOf(readUnscopedAdmission(t)); got != 2 {
		t.Fatalf("streak=%d", got)
	}
	_ = holder.Close()
	clock.now = clock.now.Add(time.Minute)
	if envelope, exit := a.Run(Request{Command: "storage.auto", ConfigPath: fixture.configDir}); exit != contract.ExitOK {
		t.Fatalf("exit=%d errors=%+v", exit, envelope.Errors)
	}
	if admission := readUnscopedAdmission(t); admission.Outcome != "admitted" || skipsOf(admission) != 0 {
		t.Fatalf("admitted run did not reset the streak: %+v", admission)
	}
}

func doctorHasFinding(t *testing.T, envelope contract.Envelope, code string) bool {
	t.Helper()
	return doctorFindingSeverity(t, envelope, code) != ""
}

func doctorFindingSeverity(t *testing.T, envelope contract.Envelope, code string) string {
	t.Helper()
	result, ok := envelope.Result.(map[string]any)
	if !ok {
		t.Fatalf("doctor result=%T", envelope.Result)
	}
	for _, f := range result["findings"].([]finding) {
		if f.Code == code {
			return f.Severity
		}
	}
	return ""
}

func TestStorageDoctorReportsLockContentionWithoutRefreshingFreshness(t *testing.T) {
	fixture, _ := newMixedEligibilityFixture(t)
	provisionApplyLock(t)
	a, clock := lockWaitApp(t, fixture, 0)
	// One admitted run establishes whole-host freshness.
	if envelope, exit := a.Run(Request{Command: "storage.auto", ConfigPath: fixture.configDir}); exit != contract.ExitOK {
		t.Fatalf("exit=%d errors=%+v", exit, envelope.Errors)
	}
	execution, err := maintenance.DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := os.ReadFile(execution.Path)
	if err != nil {
		t.Fatal(err)
	}

	holder, err := lock.AcquireExclusive("storage")
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= maintenance.LockStarvedAfter; i++ {
		// Distinct start times keep each attempt the latest receipt; the
		// fixture prescription is valid for one hour, so ticks are minutes.
		clock.now = clock.now.Add(time.Minute)
		if _, exit := a.Run(Request{Command: "storage.auto", ConfigPath: fixture.configDir}); exit != contract.ExitOK {
			t.Fatalf("skip %d exit=%d", i, exit)
		}
		if i == maintenance.LockStarvedAfter-1 {
			_ = holder.Close()
			envelope, _ := a.Run(Request{Command: "storage.doctor", ConfigPath: fixture.configDir})
			if doctorHasFinding(t, envelope, "storage_auto_lock_starved") {
				t.Fatalf("flagged below threshold after %d skips", i)
			}
			if holder, err = lock.AcquireExclusive("storage"); err != nil {
				t.Fatal(err)
			}
		}
	}
	_ = holder.Close()
	after, err := os.ReadFile(execution.Path)
	if err != nil || string(after) != string(receipt) {
		t.Fatalf("contention skips rewrote the execution receipt: err=%v", err)
	}

	// This fixture prescribes no supervisor, so the streak is reported, but
	// as information: only a scheduled unit's current streak is critical
	// (TestLockStarvationSeverityFollowsScheduleAndFreshness).
	envelope, _ := a.Run(Request{Command: "storage.doctor", ConfigPath: fixture.configDir})
	if got := doctorFindingSeverity(t, envelope, "storage_auto_lock_starved"); got != "information" {
		t.Fatalf("unscheduled streak severity=%q errors=%+v", got, envelope.Errors)
	}
	// The skips could not refresh freshness: beyond the window the receipt is
	// stale even though the most recent invocations all exited 0.
	if h := execution.HealthAt(clock.now.Add(maintenance.FreshFor), maintenance.FreshFor); h.Healthy || h.Status != "stale" {
		t.Fatalf("skips kept maintenance fresh: %+v", h)
	}

	// One admitted run clears the finding, whatever that run then concludes:
	// here the first run emptied the fixture, so it refuses on coverage drift.
	clock.now = clock.now.Add(time.Minute)
	a.Run(Request{Command: "storage.auto", ConfigPath: fixture.configDir})
	if admission := readUnscopedAdmission(t); admission.Outcome != "admitted" || skipsOf(admission) != 0 {
		t.Fatalf("admission=%+v", admission)
	}
	envelope, _ = a.Run(Request{Command: "storage.doctor", ConfigPath: fixture.configDir})
	if doctorHasFinding(t, envelope, "storage_auto_lock_starved") {
		t.Fatal("finding survived an admitted run")
	}
}

func TestStorageAutoCancelledDuringLockWaitExitsCleanly(t *testing.T) {
	fixture, _ := newMixedEligibilityFixture(t)
	provisionApplyLock(t)
	holder, err := lock.AcquireExclusive("storage")
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	a, clock := lockWaitApp(t, fixture, time.Hour)
	a.Storage = nil
	// Seed a streak so the test proves cancellation neither resets nor bumps it.
	a.AutoLockWait = 0
	if _, exit := a.Run(Request{Command: "storage.auto", ConfigPath: fixture.configDir}); exit != contract.ExitOK {
		t.Fatal(exit)
	}
	a.AutoLockWait = time.Hour
	clock.now = clock.now.Add(time.Minute)
	ctx, cancel := context.WithCancel(context.Background())
	a.Context = ctx
	clock.onWake = func(pause int) {
		if pause == 2 {
			cancel()
		}
	}
	envelope, exit := a.Run(Request{Command: "storage.auto", ConfigPath: fixture.configDir})
	if exit != contract.ExitOperational || envelope.OK || len(envelope.Errors) != 1 || envelope.Errors[0].Code != "storage_lock_wait_interrupted" {
		t.Fatalf("exit=%d envelope=%+v", exit, envelope)
	}
	if clock.pauses != 2 {
		t.Fatalf("wait continued after cancellation: pauses=%d", clock.pauses)
	}
	admission := readUnscopedAdmission(t)
	if admission.Outcome != "refused" || admission.Code != "storage_lock_wait_interrupted" || skipsOf(admission) != 1 {
		t.Fatalf("interrupted wait corrupted the admission record: %+v", admission)
	}
	execution, err := maintenance.DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := execution.Read(); !os.IsNotExist(err) {
		t.Fatalf("interrupted wait created execution state: %v", err)
	}
	// The holder's lock is untouched and the inode is still usable afterwards.
	if _, err := lock.AcquireExclusive("storage"); err == nil {
		t.Fatal("waiter disturbed the holder's lock")
	}
}

func writeStreak(t *testing.T, streak maintenance.LockSkipStreak) maintenance.AdmissionStore {
	t.Helper()
	store, err := maintenance.DefaultAdmissionStore()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(store.StreakPath), 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(streak)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store.StreakPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return store
}

func starvationFindings(now time.Time, scheduled bool) []finding {
	result := map[string]any{"findings": []finding{}}
	addLockStarvation(result, now, scheduled, maintenance.FreshFor)
	return result["findings"].([]finding)
}

// F3: critical only for a prescribed unit whose newest skip is current.
func TestLockStarvationSeverityFollowsScheduleAndFreshness(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	wait := &maintenance.LockWait{WaitedMS: 180000, DeadlineMS: 180000, Attempts: 9, HolderMode: "exclusive", HolderIdentity: "unknown"}
	if fs := starvationFindings(now, true); len(fs) != 0 {
		t.Fatalf("absent streak produced %+v", fs)
	}
	for _, tc := range []struct {
		name      string
		skips     int
		lastSkip  time.Time
		scheduled bool
		want      string
	}{
		{"below threshold", 2, now.Add(-time.Hour), true, ""},
		{"scheduled and current", 3, now.Add(-time.Hour), true, "critical"},
		{"not scheduled", 3, now.Add(-time.Hour), false, "information"},
		{"stale newest skip", 7, now.Add(-maintenance.FreshFor - time.Minute), true, "information"},
		{"skip in the future", 3, now.Add(time.Hour), true, "information"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeStreak(t, maintenance.LockSkipStreak{SchemaVersion: maintenance.LockSkipStreakSchemaVersion, ConsecutiveLockSkips: tc.skips, LastSkipAt: tc.lastSkip.Format(time.RFC3339Nano), LockWait: wait})
			fs := starvationFindings(now, tc.scheduled)
			got := ""
			if len(fs) == 1 && fs[0].Code == "storage_auto_lock_starved" {
				got = fs[0].Severity
			} else if len(fs) > 1 {
				t.Fatalf("findings=%+v", fs)
			}
			if got != tc.want {
				t.Fatalf("severity=%q want %q findings=%+v", got, tc.want, fs)
			}
			critical, _ := doctorVerdict(fs)
			if critical != (tc.want == "critical") {
				t.Fatalf("doctor verdict critical=%v for %q", critical, tc.want)
			}
		})
	}
}

// F4: a present but unreadable streak is a warning, never silence.
func TestLockStarvationUnreadableStreakIsAWarning(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	store := writeStreak(t, maintenance.LockSkipStreak{SchemaVersion: maintenance.LockSkipStreakSchemaVersion})
	for name, corrupt := range map[string]func(){
		"undecodable": func() { _ = os.WriteFile(store.StreakPath, []byte(`{broken`), 0o600) },
		"insecure":    func() { _ = os.Chmod(store.StreakPath, 0o644) },
	} {
		t.Run(name, func(t *testing.T) {
			corrupt()
			fs := starvationFindings(now, true)
			if len(fs) != 1 || fs[0].Code != "storage_auto_lock_streak_unreadable" || fs[0].Severity != "warning" {
				t.Fatalf("findings=%+v", fs)
			}
		})
	}
}

// Ported from the review autofix (bed4cf9), adapted to the streak file: a
// fresh execution receipt cannot hide an unreadable streak, an absent one is
// not a finding, and neither changes execution health.
func TestStorageDoctorUnreadableStreakIsNotSilent(t *testing.T) {
	fixture, _ := newMixedEligibilityFixture(t)
	provisionApplyLock(t)
	a, _ := lockWaitApp(t, fixture, 0)
	if envelope, exit := a.Run(Request{Command: "storage.auto", ConfigPath: fixture.configDir}); exit != contract.ExitOK {
		t.Fatalf("exit=%d errors=%+v", exit, envelope.Errors)
	}
	store, err := maintenance.DefaultAdmissionStore()
	if err != nil {
		t.Fatal(err)
	}
	before, _ := a.Run(Request{Command: "storage.doctor", ConfigPath: fixture.configDir})
	if doctorHasFinding(t, before, "storage_auto_lock_streak_unreadable") || doctorHasFinding(t, before, "storage_auto_lock_starved") {
		t.Fatal("a readable zero streak looked starved or unreadable")
	}
	if err := os.WriteFile(store.StreakPath, []byte("{\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	corrupt, _ := a.Run(Request{Command: "storage.doctor", ConfigPath: fixture.configDir})
	if doctorFindingSeverity(t, corrupt, "storage_auto_lock_streak_unreadable") != "warning" || doctorHasFinding(t, corrupt, "storage_auto_lock_starved") {
		t.Fatalf("corrupt streak was silent or counted: findings=%+v", corrupt.Result.(map[string]any)["findings"])
	}
	validator, err := schema.NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(corrupt.Result)
	if err != nil {
		t.Fatal(err)
	}
	if violations := validator.ValidateJSON("hostctl/storage-doctor-result/2.0", data); len(violations) > 0 {
		t.Fatalf("doctor result violates schema: %+v", violations)
	}
	if err := os.Remove(store.StreakPath); err != nil {
		t.Fatal(err)
	}
	absent, _ := a.Run(Request{Command: "storage.doctor", ConfigPath: fixture.configDir})
	if doctorHasFinding(t, absent, "storage_auto_lock_streak_unreadable") || doctorHasFinding(t, absent, "storage_auto_lock_starved") {
		t.Fatal("an absent streak was treated as unreadable or starved")
	}
}
