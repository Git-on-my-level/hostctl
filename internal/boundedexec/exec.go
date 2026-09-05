// Package boundedexec gives host authority subprocesses finite time and output
// budgets. It does not promise to interrupt a kernel call stuck in uninterruptible I/O.
package boundedexec

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"sync"
	"time"
)

const MaxOutput = 4 << 20
const DefaultTimeout = 30 * time.Second

var ErrOutputLimit = errors.New("authority output exceeded limit")

// Run captures bounded combined output. It rejects overflow rather than returning
// a successful, truncated observation. Cancellation also closes inherited pipes.
func Run(ctx context.Context, dir string, env []string, timeout time.Duration, name string, args ...string) ([]byte, error) {
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir, cmd.Env = dir, env
	cmd.WaitDelay = time.Second
	configureCancellation(cmd)
	out := &limitedWriter{cancel: cancel}
	cmd.Stdout, cmd.Stderr = out, out
	err := cmd.Run()
	if out.overflow {
		return out.data, ErrOutputLimit
	}
	if ctx.Err() != nil {
		return out.data, fmt.Errorf("authority deadline/cancellation: %w", ctx.Err())
	}
	return out.data, err
}

type limitedWriter struct {
	mu       sync.Mutex
	data     []byte
	overflow bool
	cancel   context.CancelFunc
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := MaxOutput - len(w.data)
	if n < len(p) {
		w.data = append(w.data, p[:n]...)
		w.overflow = true
		w.cancel()
		return len(p), nil
	}
	w.data = append(w.data, p...)
	return len(p), nil
}
