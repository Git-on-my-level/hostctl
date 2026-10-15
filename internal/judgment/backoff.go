package judgment

import (
	"errors"
	"os"
	"path/filepath"
	"time"

	"hostctl/internal/localstate"
	"hostctl/internal/lock"
)

// RateLimitState is operational evidence shared by all judgment classes using
// the pinned publisher. Config changes do not reset a provider's quota.
type RateLimitState struct {
	ResetAt string `json:"reset_at"`
}

func (s RateLimitState) Active(now time.Time) bool {
	reset, err := time.Parse(time.RFC3339, s.ResetAt)
	return err == nil && now.Before(reset)
}

// PublisherBackoff uses the existing short admission lock for state transactions;
// it never holds the storage cleanup lock across a model request.
func PublisherBackoff(now time.Time, failure *ProviderError) (RateLimitState, error) {
	held, err := lock.AcquireAdmission()
	if err != nil {
		return RateLimitState{}, err
	}
	defer held.Close()
	dir, err := lock.RuntimeDir()
	if err != nil {
		return RateLimitState{}, err
	}
	path := filepath.Join(dir, "judgment-publisher.json")
	state := RateLimitState{}
	readErr := localstate.Read(path, &state)
	if readErr != nil && !os.IsNotExist(readErr) {
		return state, readErr
	}
	if readErr == nil {
		if _, err := time.Parse(time.RFC3339, state.ResetAt); err != nil {
			return state, errors.New("invalid judgment publisher reset time")
		}
	}
	if failure != nil && failure.RateLimited {
		reset, err := time.Parse(time.RFC3339, failure.ResetAt)
		// A provider without a usable future reset still must not be polled every
		// scheduler tick. Retry after one hour, explicitly reporting that deadline.
		if err != nil || !reset.After(now) {
			reset = now.Add(time.Hour)
		}
		old, _ := time.Parse(time.RFC3339, state.ResetAt)
		if reset.After(old) {
			state.ResetAt = reset.Format(time.RFC3339)
			if err := held.Verify(); err != nil {
				return state, err
			}
			if err := localstate.Write(path, state); err != nil {
				return state, err
			}
		}
	}
	return state, nil
}

// PublishOptions records a deliberate model skip in the publication receipt.
type PublishOptions struct {
	RateLimitResetAt string
	OnRateLimit      func(*ProviderError)
}
