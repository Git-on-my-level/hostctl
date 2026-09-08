package configsource

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestUpdateDoesNotFetchWhenUnenrolled(t *testing.T) {
	orig := gitExec
	t.Cleanup(func() { gitExec = orig })
	var calls [][]string
	gitExec = func(ctx context.Context, dir string, args ...string) (string, error) {
		copied := append([]string{}, args...)
		calls = append(calls, copied)
		return orig(ctx, dir, args...)
	}
	_, err := Update(testPaths(filepath.Join(t.TempDir(), "missing")), time.Now())
	if err == nil {
		t.Fatal("unenrolled update succeeded")
	}
	for _, call := range calls {
		for _, arg := range call {
			if arg == "fetch" {
				t.Fatalf("unenrolled update fetched: %v", calls)
			}
		}
	}
	if len(calls) != 0 {
		t.Fatalf("unenrolled update invoked git: %v", calls)
	}
}

func TestUpdatePlanDoesNotFetchOrLock(t *testing.T) {
	orig := gitExec
	t.Cleanup(func() { gitExec = orig })
	gitExec = func(ctx context.Context, dir string, args ...string) (string, error) {
		t.Fatalf("update plan invoked git %v", args)
		return "", nil
	}
	root := filepath.Join(t.TempDir(), "managed")
	paths := testPaths(root)
	plan := UpdatePlan(paths, State{Remote: "example.invalid/repo", Ref: "main"})
	if plan.Operation != "update" {
		t.Fatalf("plan=%+v", plan)
	}
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("plan created cache: %v", err)
	}
}

func TestUpdateRefusesOverlapWithoutFetch(t *testing.T) {
	orig := gitExec
	t.Cleanup(func() { gitExec = orig })
	var calls [][]string
	gitExec = func(ctx context.Context, dir string, args ...string) (string, error) {
		calls = append(calls, append([]string{}, args...))
		return orig(ctx, dir, args...)
	}
	now := time.Date(2026, 9, 7, 12, 0, 0, 0, time.UTC)
	remote := newRemote(t, "linux:ONE")
	paths := testPaths(filepath.Join(t.TempDir(), "managed"))
	if _, err := Init(paths, remote, "main", now); err != nil {
		t.Fatal(err)
	}
	held, err := holdUpdateLock(t, paths)
	if err != nil {
		t.Fatal(err)
	}
	defer held()
	calls = nil
	_, err = Update(paths, now.Add(time.Hour))
	var sourceErr *Error
	if !errors.As(err, &sourceErr) || sourceErr.Code != "config_source_update_in_progress" || !sourceErr.Refusal {
		t.Fatalf("overlap err=%T %v", err, err)
	}
	for _, call := range calls {
		for _, arg := range call {
			if arg == "fetch" {
				t.Fatalf("overlapped update fetched: %v", calls)
			}
		}
	}
}

func TestUpdateTimeoutDoesNotFetch(t *testing.T) {
	orig := gitExec
	t.Cleanup(func() { gitExec = orig })
	var calls [][]string
	gitExec = func(ctx context.Context, dir string, args ...string) (string, error) {
		calls = append(calls, append([]string{}, args...))
		return orig(ctx, dir, args...)
	}
	now := time.Date(2026, 9, 7, 12, 0, 0, 0, time.UTC)
	remote := newRemote(t, "linux:ONE")
	paths := testPaths(filepath.Join(t.TempDir(), "managed"))
	if _, err := Init(paths, remote, "main", now); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	calls = nil
	_, err := UpdateContext(ctx, paths, now.Add(time.Hour))
	var sourceErr *Error
	if !errors.As(err, &sourceErr) || sourceErr.Code != "config_source_update_timeout" {
		t.Fatalf("timeout err=%T %v", err, err)
	}
	for _, call := range calls {
		for _, arg := range call {
			if arg == "fetch" {
				t.Fatalf("timed-out update fetched: %v", calls)
			}
		}
	}
}

func holdUpdateLock(t *testing.T, paths Paths) (func(), error) {
	t.Helper()
	if err := os.MkdirAll(paths.Base, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(paths.Base, updateLockName)
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_CREAT|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		syscall.Close(fd)
		return nil, err
	}
	return func() {
		syscall.Flock(fd, syscall.LOCK_UN)
		syscall.Close(fd)
	}, nil
}

func TestUpdateDeadlineIncludesInitialStateRefValidation(t *testing.T) {
	now := time.Now().UTC()
	paths := testPaths(filepath.Join(t.TempDir(), "managed"))
	if _, err := Init(paths, newRemote(t, "linux:ONE"), "main", now); err != nil {
		t.Fatal(err)
	}
	orig := gitExec
	t.Cleanup(func() { gitExec = orig })
	gitExec = func(ctx context.Context, dir string, args ...string) (string, error) {
		if len(args) > 0 && args[0] == "check-ref-format" {
			if _, ok := ctx.Deadline(); !ok {
				t.Fatal("state validation escaped shared deadline")
			}
			<-ctx.Done()
			return "", ctx.Err()
		}
		t.Fatalf("unexpected Git operation after state validation: %v", args)
		return "", nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err := UpdateContext(ctx, paths, now)
	var e *Error
	if !errors.As(err, &e) || e.Code != "config_source_update_timeout" {
		t.Fatalf("error=%v", err)
	}
}

func TestUpdateFinalObservationFailureNeverReportsSuccess(t *testing.T) {
	for _, timeout := range []bool{false, true} {
		t.Run(map[bool]string{false: "probe_failure", true: "deadline"}[timeout], func(t *testing.T) {
			now := time.Now().UTC()
			paths := testPaths(filepath.Join(t.TempDir(), "managed"))
			if _, err := Init(paths, newRemote(t, "linux:ONE"), "main", now); err != nil {
				t.Fatal(err)
			}
			orig := gitExec
			t.Cleanup(func() { gitExec = orig })
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			observations := 0
			gitExec = func(callCtx context.Context, dir string, args ...string) (string, error) {
				if len(args) > 0 && args[0] == "status" {
					observations++
					if observations == 2 {
						if timeout {
							cancel()
							return "", callCtx.Err()
						}
						return "", errors.New("final observation unavailable")
					}
				}
				return orig(callCtx, dir, args...)
			}
			_, err := UpdateContext(ctx, paths, now.Add(time.Hour))
			var e *Error
			want := "config_source_checkout_untrusted"
			if timeout {
				want = "config_source_update_timeout"
			}
			if !errors.As(err, &e) || e.Code != want {
				t.Fatalf("error=%v want=%s", err, want)
			}
		})
	}
}

func TestUpdateLockRejectsSharedPermissions(t *testing.T) {
	paths := testPaths(filepath.Join(t.TempDir(), "managed"))
	if err := os.MkdirAll(paths.Base, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(paths.Base, updateLockName)
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	release, err := acquireUpdateLock(paths)
	if err == nil {
		release()
		t.Fatal("group-readable lock admitted")
	}
}
