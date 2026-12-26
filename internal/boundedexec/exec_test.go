package boundedexec

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func TestTimeout(t *testing.T) {
	start := time.Now()
	_, err := Run(context.Background(), "", nil, 50*time.Millisecond, "sh", "-c", "sleep 10 & wait")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("inherited pipe or descendant escaped deadline")
	}
}
func TestOverflow(t *testing.T) {
	_, err := Run(context.Background(), "", nil, 5*time.Second, "sh", "-c", "yes x")
	if !errors.Is(err, ErrOutputLimit) {
		t.Fatalf("got %v", err)
	}
}
func TestOutput(t *testing.T) {
	b, err := Run(context.Background(), "", os.Environ(), time.Second, "sh", "-c", "printf ok")
	if err != nil || string(b) != "ok" {
		t.Fatalf("%q %v", b, err)
	}
}

func TestRunSeparatePreservesPartialStreamsAndExit(t *testing.T) {
	stdout, stderr, err := RunSeparate(context.Background(), "", nil, time.Second, 1024, "sh", "-c", "printf out; printf err >&2; exit 7")
	if string(stdout) != "out" || string(stderr) != "err" {
		t.Fatalf("stdout=%q stderr=%q", stdout, stderr)
	}
	var exitErr interface{ ExitCode() int }
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 7 {
		t.Fatalf("error=%v", err)
	}
}

func TestRunSeparateDeadlineReturnsPartialOutput(t *testing.T) {
	stdout, _, err := RunSeparate(context.Background(), "", nil, 50*time.Millisecond, 1024, "sh", "-c", "printf partial; sleep 10")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v", err)
	}
	if string(stdout) != "partial" {
		t.Fatalf("partial stdout=%q", stdout)
	}
}

func TestRunSeparateOverflowReturnsPartialOutput(t *testing.T) {
	stdout, stderr, err := RunSeparate(context.Background(), "", nil, time.Second, 16, "sh", "-c", "printf 1234567890; printf abcdefghij >&2")
	if !errors.Is(err, ErrOutputLimit) {
		t.Fatalf("got %v", err)
	}
	if len(stdout)+len(stderr) != 16 {
		t.Fatalf("partial output lengths stdout=%d stderr=%d", len(stdout), len(stderr))
	}
}

func TestRunRejectsInvalidOutputLimit(t *testing.T) {
	for _, limit := range []int{0, MaxOutput + 1} {
		if _, err := RunWithOutputLimit(context.Background(), "", nil, time.Second, limit, "true"); !errors.Is(err, ErrInvalidOutputLimit) {
			t.Fatalf("limit %d error=%v", limit, err)
		}
	}
}

func TestWaitDelayDetachedPipeWriterSnapshotIsRaceFree(t *testing.T) {
	// A descendant in its own session keeps stdout/stderr open past cmd.WaitDelay
	// while writing, exercising synchronized snapshot reads in both RunWithInput
	// and RunSeparate under -race.
	script := `setsid sh -c 'sleep 0.05; printf late-out; printf late-err >&2; sleep 0.5' </dev/null & printf early`
	out, err := RunWithInput(context.Background(), "", nil, 150*time.Millisecond, 1024, strings.NewReader("in"), "sh", "-c", script)
	if !strings.Contains(string(out), "early") {
		t.Fatalf("RunWithInput out=%q err=%v", out, err)
	}
	stdout, _, err := RunSeparate(context.Background(), "", nil, 150*time.Millisecond, 1024, "sh", "-c", script)
	if !strings.Contains(string(stdout), "early") {
		t.Fatalf("RunSeparate stdout=%q err=%v", stdout, err)
	}
}
