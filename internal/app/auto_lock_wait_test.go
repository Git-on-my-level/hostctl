package app

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"hostctl/internal/contract"
	"hostctl/internal/lock"
	"hostctl/internal/maintenance"
	"hostctl/internal/schema"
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
	return admission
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
	if admission.Outcome != "admitted" || admission.ConsecutiveLockSkips != 0 || admission.LastAdmittedAt == "" || admission.LockWait != nil {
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
		if admission.Outcome != "skipped" || admission.Code != maintenance.AdmissionLockContendedCode || admission.ConsecutiveLockSkips != run || admission.LockWait == nil || admission.LockWait.WaitedMS != 180000 {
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
	if got := readUnscopedAdmission(t).ConsecutiveLockSkips; got != 2 {
		t.Fatalf("streak=%d", got)
	}
	_ = holder.Close()
	clock.now = clock.now.Add(time.Minute)
	if envelope, exit := a.Run(Request{Command: "storage.auto", ConfigPath: fixture.configDir}); exit != contract.ExitOK {
		t.Fatalf("exit=%d errors=%+v", exit, envelope.Errors)
	}
	if admission := readUnscopedAdmission(t); admission.Outcome != "admitted" || admission.ConsecutiveLockSkips != 0 {
		t.Fatalf("admitted run did not reset the streak: %+v", admission)
	}
}

func doctorHasFinding(t *testing.T, envelope contract.Envelope, code string) bool {
	t.Helper()
	result, ok := envelope.Result.(map[string]any)
	if !ok {
		t.Fatalf("doctor result=%T", envelope.Result)
	}
	for _, f := range result["findings"].([]finding) {
		if f.Code == code {
			return true
		}
	}
	return false
}

func TestStorageDoctorFlagsSustainedLockContentionWithoutRefreshingFreshness(t *testing.T) {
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

	envelope, exit := a.Run(Request{Command: "storage.doctor", ConfigPath: fixture.configDir})
	if exit != contract.ExitRefusal || envelope.OK || !doctorHasFinding(t, envelope, "storage_auto_lock_starved") {
		t.Fatalf("doctor did not flag sustained contention: exit=%d errors=%+v", exit, envelope.Errors)
	}
	if healthy, _ := envelope.Result.(map[string]any)["healthy"].(bool); healthy {
		t.Fatal("starved maintenance reported healthy")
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
	if admission := readUnscopedAdmission(t); admission.Outcome != "admitted" || admission.ConsecutiveLockSkips != 0 {
		t.Fatalf("admission=%+v", admission)
	}
	envelope, _ = a.Run(Request{Command: "storage.doctor", ConfigPath: fixture.configDir})
	if doctorHasFinding(t, envelope, "storage_auto_lock_starved") {
		t.Fatal("finding survived an admitted run")
	}
}

func TestStorageDoctorUnreadableAdmissionFailsClosed(t *testing.T) {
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
	if doctorHasFinding(t, before, "storage_auto_admission_unreadable") || doctorHasFinding(t, before, "storage_auto_lock_starved") {
		t.Fatal("a readable zero streak looked starved or unreadable")
	}
	health, ok := before.Result.(map[string]any)["maintenance"].(maintenance.Health)
	if !ok || !health.Healthy {
		t.Fatalf("execution receipt was not fresh, so this does not show freshness hiding an unreadable admission: %+v", before.Result.(map[string]any)["maintenance"])
	}

	if err := os.WriteFile(store.Path, []byte("{\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	corrupt, corruptExit := a.Run(Request{Command: "storage.doctor", ConfigPath: fixture.configDir})
	if corruptExit != contract.ExitRefusal || corrupt.OK || !doctorHasFinding(t, corrupt, "storage_auto_admission_unreadable") || doctorHasFinding(t, corrupt, "storage_auto_lock_starved") {
		t.Fatalf("corrupt admission stayed healthy or was counted as a streak: exit=%d ok=%v", corruptExit, corrupt.OK)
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
	if got, ok := corrupt.Result.(map[string]any)["maintenance"].(maintenance.Health); !ok || !got.Healthy {
		t.Fatalf("corrupt admission changed execution health: %+v", corrupt.Result.(map[string]any)["maintenance"])
	}

	if err := os.Remove(store.Path); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Begin("wrong-scope", "targets", "digest", fixture.now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	mismatch, mismatchExit := a.Run(Request{Command: "storage.doctor", ConfigPath: fixture.configDir})
	if mismatchExit != contract.ExitRefusal || mismatch.OK || !doctorHasFinding(t, mismatch, "storage_auto_admission_unreadable") {
		t.Fatalf("scope mismatch looked like a zero streak: exit=%d ok=%v", mismatchExit, mismatch.OK)
	}

	if err := os.Remove(store.Path); err != nil {
		t.Fatal(err)
	}
	absent, _ := a.Run(Request{Command: "storage.doctor", ConfigPath: fixture.configDir})
	if doctorHasFinding(t, absent, "storage_auto_admission_unreadable") || doctorHasFinding(t, absent, "storage_auto_lock_starved") {
		t.Fatal("an absent admission receipt was treated as unreadable or starved")
	}
}

func TestUnresolvedAdmissionStoreIsCritical(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("XDG_STATE_HOME", "relative")
	result := map[string]any{"findings": []finding{}}
	addMaintenanceHealth(result, time.Now().UTC(), false, maintenance.FreshFor)
	findings := result["findings"].([]finding)
	if len(findings) != 1 || findings[0].Code != "storage_auto_admission_unreadable" || findings[0].Severity != "critical" {
		t.Fatalf("findings=%+v", findings)
	}
	if text, ok := findings[0].Evidence["error"].(string); !ok || text == "" {
		t.Fatalf("unreadable finding named no error: %+v", findings[0])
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
	if admission.Outcome != "refused" || admission.Code != "storage_lock_wait_interrupted" || admission.ConsecutiveLockSkips != 1 || admission.LockWait != nil {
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
