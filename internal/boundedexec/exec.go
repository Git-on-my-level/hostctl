// Package boundedexec gives host authority subprocesses finite time and output
// budgets. It does not promise to interrupt a kernel call stuck in uninterruptible I/O.
package boundedexec

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sync"
	"time"
)

const MaxOutput = 4 << 20
const DefaultTimeout = 30 * time.Second

var ErrOutputLimit = errors.New("authority output exceeded limit")
var ErrInvalidOutputLimit = errors.New("invalid authority output limit")

// Run captures bounded combined output. It rejects overflow rather than returning
// a successful, truncated observation. Cancellation also closes inherited pipes.
func Run(ctx context.Context, dir string, env []string, timeout time.Duration, name string, args ...string) ([]byte, error) {
	return RunWithOutputLimit(ctx, dir, env, timeout, MaxOutput, name, args...)
}

// RunWithOutputLimit is Run with an adapter-specific output limit. The limit is
// never raised above the package hard ceiling and invalid limits are rejected,
// rather than silently clamped.
func RunWithOutputLimit(ctx context.Context, dir string, env []string, timeout time.Duration, maxOutput int, name string, args ...string) ([]byte, error) {
	return RunWithInput(ctx, dir, env, timeout, maxOutput, nil, name, args...)
}

// RunWithInput is RunWithOutputLimit with a bounded caller-supplied stdin.
// The input itself remains owned by the caller; cancellation stops the child
// and closes the inherited pipes just as it does for output-only probes.
func RunWithInput(ctx context.Context, dir string, env []string, timeout time.Duration, maxOutput int, input io.Reader, name string, args ...string) ([]byte, error) {
	if maxOutput <= 0 || maxOutput > MaxOutput {
		return nil, fmt.Errorf("output limit %d is outside boundedexec limit %d: %w", maxOutput, MaxOutput, ErrInvalidOutputLimit)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir, cmd.Env = dir, env
	cmd.Stdin = input
	cmd.WaitDelay = time.Second
	configureCancellation(cmd)
	out := &limitedWriter{limit: maxOutput, cancel: cancel}
	cmd.Stdout, cmd.Stderr = out, out
	err := cmd.Run()
	out.mu.Lock()
	overflow := out.overflow
	data := append([]byte(nil), out.data...)
	out.mu.Unlock()
	if overflow {
		return data, ErrOutputLimit
	}
	if ctx.Err() != nil {
		return data, fmt.Errorf("authority deadline/cancellation: %w", ctx.Err())
	}
	return data, err
}

// RunSeparate is the bounded runner for adapters whose protocol keeps stdout
// and stderr distinct. Both streams share one total output budget; diagnostics
// cannot evade the bound through stderr.
func RunSeparate(ctx context.Context, dir string, env []string, timeout time.Duration, maxOutput int, name string, args ...string) ([]byte, []byte, error) {
	if maxOutput <= 0 || maxOutput > MaxOutput {
		return nil, nil, fmt.Errorf("output limit %d is outside boundedexec limit %d: %w", maxOutput, MaxOutput, ErrInvalidOutputLimit)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir, cmd.Env = dir, env
	cmd.WaitDelay = time.Second
	configureCancellation(cmd)
	output := &separateOutput{limit: maxOutput, cancel: cancel}
	cmd.Stdout = separateStream{output: output, stderr: false}
	cmd.Stderr = separateStream{output: output, stderr: true}
	err := cmd.Run()
	output.mu.Lock()
	overflow := output.overflow
	stdout := append([]byte(nil), output.stdout.Bytes()...)
	stderr := append([]byte(nil), output.stderr.Bytes()...)
	output.mu.Unlock()
	if overflow {
		return stdout, stderr, ErrOutputLimit
	}
	if ctx.Err() != nil {
		return stdout, stderr, fmt.Errorf("authority deadline/cancellation: %w", ctx.Err())
	}
	return stdout, stderr, err
}

type separateOutput struct {
	mu       sync.Mutex
	stdout   bytes.Buffer
	stderr   bytes.Buffer
	used     int
	limit    int
	overflow bool
	cancel   context.CancelFunc
}

type separateStream struct {
	output *separateOutput
	stderr bool
}

func (stream separateStream) Write(p []byte) (int, error) {
	output := stream.output
	originalLen := len(p)
	output.mu.Lock()
	defer output.mu.Unlock()
	remaining := output.limit - output.used
	if remaining <= 0 {
		output.overflow = true
		output.cancel()
		return originalLen, nil
	}
	if len(p) > remaining {
		p = p[:remaining]
		output.overflow = true
	}
	if stream.stderr {
		_, _ = output.stderr.Write(p)
	} else {
		_, _ = output.stdout.Write(p)
	}
	output.used += len(p)
	if output.overflow {
		output.cancel()
	}
	return originalLen, nil
}

type limitedWriter struct {
	mu       sync.Mutex
	data     []byte
	overflow bool
	limit    int
	cancel   context.CancelFunc
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := w.limit - len(w.data)
	if n < len(p) {
		w.data = append(w.data, p[:n]...)
		w.overflow = true
		w.cancel()
		return len(p), nil
	}
	w.data = append(w.data, p...)
	return len(p), nil
}
