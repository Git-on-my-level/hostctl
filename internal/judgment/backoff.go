package judgment

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/localstate"
	"github.com/Git-on-my-level/hostctl/internal/lock"
)

const maxPublisherBackoff = 6 * time.Hour

// RateLimitState is quota evidence, shared across judgment classes. AttemptID
// marks a write-ahead fallback: a failed reset write or crashed publisher leaves
// this bounded deadline in place for the next process.
type RateLimitState struct {
	ResetAt   string `json:"reset_at"`
	AttemptID string `json:"attempt_id,omitempty"`
	Recovered bool   `json:"-"`
}

func (s RateLimitState) Active(now time.Time) bool {
	reset, err := time.Parse(time.RFC3339, s.ResetAt)
	return err == nil && now.Before(reset)
}
func fallbackBackoff(now time.Time) RateLimitState {
	return RateLimitState{ResetAt: now.Add(time.Hour).Format(time.RFC3339)}
}
func PublisherBackoff(now time.Time, failure *ProviderError) (RateLimitState, error) {
	s, _, err := publisherBackoff(now, failure, false, "", localstate.Write)
	return s, err
}

// BeginPublisherAttempt atomically checks backoff and durably arms a one-hour
// fallback before allowing any model call. Contenders see that fallback.
func BeginPublisherAttempt(now time.Time) (RateLimitState, bool, error) {
	return publisherBackoff(now, nil, true, "", localstate.Write)
}

// FinishPublisherAttempt clears only its own fallback. A provider reset, recovery,
// or another attempt must never be cleared by an older invocation.
func FinishPublisherAttempt(now time.Time, id string) error {
	_, _, err := publisherBackoff(now, nil, false, id, localstate.Write)
	return err
}
func publisherBackoff(now time.Time, failure *ProviderError, begin bool, finish string, write func(string, any) error) (RateLimitState, bool, error) {
	safe := fallbackBackoff(now)
	held, err := lock.AcquireAdmission()
	if err != nil {
		return safe, false, err
	}
	defer held.Close()
	dir, err := lock.RuntimeDir()
	if err != nil {
		return safe, false, err
	}
	path := filepath.Join(dir, "judgment-publisher.json")
	state := RateLimitState{}
	readErr := localstate.Read(path, &state)
	changed := false
	if readErr != nil && !os.IsNotExist(readErr) {
		state = safe
		state.Recovered = true
		changed = true
	} else if readErr == nil {
		reset, err := time.Parse(time.RFC3339, state.ResetAt)
		if err != nil {
			state = safe
			state.Recovered = true
			changed = true
		} else if reset.After(now.Add(maxPublisherBackoff)) {
			state.ResetAt = now.Add(maxPublisherBackoff).Format(time.RFC3339)
			state.AttemptID = ""
			state.Recovered = true
			changed = true
		}
	}
	previous := state
	allowed := false
	switch {
	case failure != nil && failure.RateLimited:
		reset, err := time.Parse(time.RFC3339, failure.ResetAt)
		if err != nil || !reset.After(now) {
			reset = now.Add(time.Hour)
		}
		if reset.After(now.Add(maxPublisherBackoff)) {
			reset = now.Add(maxPublisherBackoff)
		}
		// New provider evidence supersedes old quota evidence, including an
		// erroneously long deadline. Never require a newer reset to be later.
		state.ResetAt = reset.Format(time.RFC3339)
		state.AttemptID = ""
		changed = true
	case finish != "" && state.AttemptID == finish:
		state.ResetAt = now.Format(time.RFC3339)
		state.AttemptID = ""
		changed = true
	case begin && !state.Active(now):
		state = safe
		state.AttemptID = rand.Text()
		changed = true
		allowed = true
	}
	if changed {
		if err := held.Verify(); err != nil {
			return state, false, err
		}
		if err := write(path, state); err != nil {
			if previous.Active(now) {
				return previous, false, err
			}
			return safe, false, err
		}
	}
	return state, allowed, nil
}

// BackoffPersistenceFailure stops model processing while permitting host receipts.
type BackoffPersistenceFailure struct{ Err error }

func (*BackoffPersistenceFailure) Error() string {
	return "judgment publisher backoff could not be persisted"
}
func (e *BackoffPersistenceFailure) Unwrap() error { return e.Err }

// PublishOptions records a deliberate model skip and propagates reset write errors.
type PublishOptions struct {
	// Contract selects the publisher adapter; the zero value is legacy omp.
	Contract         Contract
	RateLimitResetAt string
	OnRateLimit      func(*ProviderError) error
}

var _ error = (*BackoffPersistenceFailure)(nil)
