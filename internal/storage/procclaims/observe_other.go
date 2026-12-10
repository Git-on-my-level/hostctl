//go:build !darwin && !linux

package procclaims

import (
	"context"
	"errors"
)

// Observe has no process-table reader on this platform, so it always fails:
// an observer that cannot look must never report that it found nothing.
func Observe(context.Context) (Observation, error) {
	return Observation{Processes: []Observed{}}, errors.New("process observation is unavailable on this platform")
}
