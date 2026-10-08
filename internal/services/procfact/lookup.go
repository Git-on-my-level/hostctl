// Package procfact checks whether a pid is alive and, when the kernel still
// has that process, what time it started. A missing pid is a completed look.
// An error means the look itself failed and must not be treated as death or
// as a matching start identity.
package procfact

import (
	"errors"
	"fmt"
	"syscall"
	"time"
)

// Fact is one process-table observation. StartKnown is false when the process
// is alive but its kernel start time could not be read. Callers must not treat
// that as a start-time match.
type Fact struct {
	Alive      bool
	StartedAt  time.Time
	StartKnown bool
}

// Inspector is the test seam for receipt evaluation. Production uses Lookup.
type Inspector func(pid int) (Fact, error)

// signalAlive reports whether pid exists. EPERM means it exists but this
// process may not signal it. ESRCH means it does not exist.
func signalAlive(pid int) (bool, error) {
	if pid <= 0 {
		return false, fmt.Errorf("pid out of range")
	}
	err := syscall.Kill(pid, 0)
	if err == nil || errors.Is(err, syscall.EPERM) {
		return true, nil
	}
	if errors.Is(err, syscall.ESRCH) {
		return false, nil
	}
	return false, err
}
