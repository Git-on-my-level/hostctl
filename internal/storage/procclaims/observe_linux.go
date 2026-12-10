//go:build linux

package procclaims

import (
	"context"
	"os"
)

// Observe reads every process visible in /proc. See ObserveProcFS.
func Observe(ctx context.Context) (Observation, error) {
	return ObserveProcFS(ctx, "/proc", os.Geteuid())
}
