// Package maintenance records evidence of completed housekeeping, not merely
// supervisor installation. All updates require the existing storage class lock.
package maintenance

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/localstate"
	"github.com/Git-on-my-level/hostctl/internal/lock"
)

const SchemaVersion = "1.0"
const FreshFor = 26 * time.Hour

type Run struct {
	FreeBytesBefore  *int64          `json:"free_bytes_before,omitempty"`
	FreeBytesAfter   *int64          `json:"free_bytes_after,omitempty"`
	GoalFreeBytes    int64           `json:"goal_free_bytes,omitempty"`
	TargetFreeBytes  int64           `json:"target_free_bytes,omitempty"`
	NextAction       string          `json:"next_action,omitempty"`
	ID               string          `json:"id"`
	Scope            string          `json:"scope,omitempty"`
	Phase            string          `json:"phase,omitempty"`
	PhaseAt          string          `json:"phase_at,omitempty"`
	ConfigDigest     string          `json:"config_digest"`
	StartedAt        string          `json:"started_at"`
	CompletedAt      string          `json:"completed_at,omitempty"`
	Outcome          string          `json:"outcome"`
	ExitCode         *int            `json:"exit_code,omitempty"`
	BacklogKnown     bool            `json:"backlog_known"`
	BacklogRemaining bool            `json:"backlog_remaining"`
	Applied          int             `json:"applied"`
	ObservedBytes    int64           `json:"observed_bytes"`
	Details          *OutcomeDetails `json:"details,omitempty"`
}
type State struct {
	SchemaVersion         string `json:"schema_version"`
	Last                  Run    `json:"last"`
	LastSuccessAt         string `json:"last_success_at,omitempty"`
	LastProgressAt        string `json:"last_progress_at,omitempty"`
	ConsecutiveFailures   int    `json:"consecutive_failures"`
	ConsecutiveNoProgress int    `json:"consecutive_no_progress"`
	InterruptedRuns       int    `json:"interrupted_runs"`
}
type Completion struct {
	FreeBytesBefore, FreeBytesAfter *int64
	TargetFreeBytes                 int64
	GoalFreeBytes                   int64
	NextAction                      string
	ExitCode                        int
	BacklogKnown, BacklogRemaining  bool
	Applied                         int
	ObservedBytes                   int64
	Details                         *OutcomeDetails
}
type Store struct{ Path, LockPath string }

func DefaultStore() (Store, error) {
	dir, err := lock.RuntimeDir()
	if err != nil {
		return Store{}, err
	}
	lp, err := lock.LockPath("storage")
	return Store{filepath.Join(dir, "storage-auto.json"), lp}, err
}

// ScopedStore records a selected class without refreshing the whole-host receipt.
// Names are hashed so prescription data never becomes a path component.
func ScopedStore(class string) (Store, error) {
	s, err := DefaultStore()
	if err == nil && class != "" {
		s.Path = filepath.Join(filepath.Dir(s.Path), fmt.Sprintf("storage-auto-class-%x.json", sha256.Sum256([]byte(class))))
	}
	return s, err
}

// Phase records only a durable phase boundary, never an inferred heartbeat.
func (s Store) Phase(held *lock.Exclusive, id, scope, phase string, now time.Time) error {
	if err := s.guard(held); err != nil {
		return err
	}
	state, err := s.Read()
	if err != nil {
		return err
	}
	if state.Last.ID != id || state.Last.Outcome != "running" {
		return errors.New("phase does not own running maintenance")
	}
	switch phase {
	case "observe", "evaluate", "plan", "apply":
	default:
		return errors.New("unknown maintenance phase")
	}
	state.Last.Scope = scope
	state.Last.Phase = phase
	state.Last.PhaseAt = now.UTC().Format(time.RFC3339Nano)
	return localstate.Write(s.Path, state)
}

func (s Store) guard(held *lock.Exclusive) error {
	if held == nil || held.Path() != s.LockPath {
		return errors.New("maintenance requires the storage class lock")
	}
	return held.Verify()
}
func (s Store) Read() (State, error) {
	var state State
	if err := localstate.Read(s.Path, &state); err != nil {
		return state, err
	}
	if state.SchemaVersion != SchemaVersion || state.Last.ID == "" || state.ConsecutiveFailures < 0 || state.ConsecutiveNoProgress < 0 || state.InterruptedRuns < 0 {
		return state, errors.New("invalid maintenance state")
	}
	if state.Last.Applied < 0 {
		return state, errors.New("negative applied count")
	}
	if d := state.Last.Details; d != nil {
		if d.Failed < 0 || d.Uncertain < 0 || d.Skipped < 0 {
			return state, errors.New("negative outcome count")
		}
		count := 0
		for _, n := range d.GateReasons {
			if n < 0 || n > d.Skipped-count {
				return state, errors.New("negative gate count")
			}
			count += n
		}
		if count != d.Skipped {
			return state, errors.New("gate counts do not cover skipped actions")
		}
	}
	if state.Last.Phase != "" {
		switch state.Last.Phase {
		case "observe", "evaluate", "plan", "apply", "completed":
		default:
			return state, errors.New("unknown maintenance phase")
		}
		if _, err := time.Parse(time.RFC3339Nano, state.Last.PhaseAt); err != nil {
			return state, errors.New("invalid phase time")
		}
	}
	started, err := time.Parse(time.RFC3339Nano, state.Last.StartedAt)
	if err != nil {
		return state, errors.New("invalid maintenance start time")
	}
	switch state.Last.Outcome {
	case "running", "no_work", "succeeded", "blocked", "partial", "failed":
	default:
		return state, errors.New("unknown maintenance outcome")
	}
	if state.Last.Outcome == "running" {
		if state.Last.CompletedAt != "" || state.Last.ExitCode != nil {
			return state, errors.New("unfinished maintenance has a completion")
		}
	} else {
		completed, err := time.Parse(time.RFC3339Nano, state.Last.CompletedAt)
		if err != nil || completed.Before(started) || state.Last.ExitCode == nil {
			return state, errors.New("invalid maintenance completion")
		}
	}
	for _, value := range []string{state.LastSuccessAt, state.LastProgressAt} {
		if value != "" {
			if _, err := time.Parse(time.RFC3339Nano, value); err != nil {
				return state, err
			}
		}
	}
	return state, nil
}
func (s Store) Begin(held *lock.Exclusive, id, digest string, now time.Time) error {
	if err := s.guard(held); err != nil {
		return err
	}
	if id == "" {
		return errors.New("maintenance run requires an identity")
	}
	state, err := s.Read()
	if os.IsNotExist(err) {
		state = State{SchemaVersion: SchemaVersion}
	} else if err != nil {
		return err
	}
	// The previous process cannot still be in its critical section: we acquired
	// the very same kernel lock. An unfinished previous run is crash evidence.
	if state.Last.Outcome == "running" {
		state.InterruptedRuns++
		state.ConsecutiveFailures++
	}
	state.Last = Run{ID: id, ConfigDigest: digest, StartedAt: now.UTC().Format(time.RFC3339Nano), Outcome: "running"}
	return localstate.Write(s.Path, state)
}
func (s Store) Finish(held *lock.Exclusive, id string, c Completion, now time.Time) (State, error) {
	if err := s.guard(held); err != nil {
		return State{}, err
	}
	state, err := s.Read()
	if err != nil {
		return state, err
	}
	if state.Last.ID != id || state.Last.Outcome != "running" {
		return state, errors.New("maintenance completion does not own the running record")
	}
	if started, _ := time.Parse(time.RFC3339Nano, state.Last.StartedAt); now.Before(started) {
		return state, errors.New("maintenance clock moved backwards")
	}
	stamp := now.UTC().Format(time.RFC3339Nano)
	state.Last.CompletedAt = stamp
	state.Last.Phase = "completed"
	state.Last.PhaseAt = stamp
	state.Last.ExitCode = &c.ExitCode
	state.Last.BacklogKnown = c.BacklogKnown
	state.Last.BacklogRemaining = c.BacklogRemaining
	state.Last.Applied = c.Applied
	state.Last.ObservedBytes = c.ObservedBytes
	state.Last.FreeBytesBefore = c.FreeBytesBefore
	state.Last.FreeBytesAfter = c.FreeBytesAfter
	state.Last.TargetFreeBytes = c.TargetFreeBytes
	state.Last.GoalFreeBytes = c.GoalFreeBytes
	state.Last.NextAction = c.NextAction
	state.Last.Details = c.Details
	if d := state.Last.Details; d != nil {
		if d.GateReasons == nil {
			d.GateReasons = map[string]int{}
		}
		if d.ErrorCodes == nil {
			d.ErrorCodes = []string{}
		}
	}
	switch c.ExitCode {
	case contract.ExitOK:
		state.Last.Outcome = "succeeded"
		if c.Applied == 0 && c.BacklogKnown && !c.BacklogRemaining {
			state.Last.Outcome = "no_work"
		}
		state.LastSuccessAt = stamp
		state.ConsecutiveFailures = 0
	case contract.ExitPartial:
		state.Last.Outcome = "partial"
		if state.Last.ProgressingPartial() {
			state.ConsecutiveFailures = 0
		} else {
			state.ConsecutiveFailures++
		}
	case contract.ExitRefusal:
		state.Last.Outcome = "blocked"
		state.ConsecutiveFailures++
	default:
		state.Last.Outcome = "failed"
		state.ConsecutiveFailures++
	}
	if c.Applied > 0 && c.ObservedBytes > 0 {
		state.LastProgressAt = stamp
		state.ConsecutiveNoProgress = 0
	} else if c.ExitCode == contract.ExitOK && c.GoalFreeBytes > 0 && c.FreeBytesAfter != nil && *c.FreeBytesAfter >= c.GoalFreeBytes {
		// Goal-stop is expected inactivity, not proof that backlog is empty.
		state.ConsecutiveNoProgress = 0
	} else if c.BacklogKnown && c.BacklogRemaining {
		state.ConsecutiveNoProgress++
	} else if c.BacklogKnown {
		state.ConsecutiveNoProgress = 0
	}
	return state, localstate.Write(s.Path, state)
}

type Health struct {
	Status          string      `json:"status"`
	Reason          string      `json:"reason"`
	Healthy         bool        `json:"healthy"`
	FreshForSeconds int64       `json:"fresh_for_seconds"`
	State           *State      `json:"state,omitempty"`
	Assessment      *Assessment `json:"assessment,omitempty"`
}

func (s Store) Health(now time.Time) Health {
	return s.HealthAt(now, FreshFor)
}

// HealthAt evaluates the existing receipt against a caller-selected freshness
// expectation. A non-positive expectation is invalid input and falls back to
// the historical 26-hour default, so an accidental zero never disables a gate.
func (s Store) HealthAt(now time.Time, freshFor time.Duration) Health {
	if freshFor <= 0 {
		freshFor = FreshFor
	}
	h := Health{Status: "unavailable", Reason: "no completed storage auto run has been recorded for this scope", FreshForSeconds: int64(freshFor / time.Second)}
	state, err := s.Read()
	if os.IsNotExist(err) {
		return h
	}
	if err != nil {
		h.Status = "indeterminate"
		h.Reason = err.Error()
		return h
	}
	h.State = &state
	h.Assessment = state.Last.Assess()
	if state.Last.Outcome == "running" {
		h.Status = "unfinished"
		h.Reason = "the last invocation has no durable completion; it may be running or interrupted"
		return h
	}
	completed, _ := time.Parse(time.RFC3339Nano, state.Last.CompletedAt)
	if now.Before(completed) || now.Sub(completed) > freshFor {
		h.Status = "stale"
		h.Reason = "the last completion is outside the freshness window or clock is inconsistent"
		return h
	}
	if state.ConsecutiveNoProgress >= 3 {
		h.Status = "no_progress"
		h.Reason = "known backlog persisted across at least three runs without observed reclaim progress"
		return h
	}
	// A bounded automatic run is allowed to finish partially when its safety
	// budget stops it before the backlog is exhausted. Treat that state as
	// healthy while it is making verified physical progress; otherwise every
	// healthy bounded batch would raise the same critical maintenance finding as
	// a run that is actually stuck. The explicit no-progress streak above still
	// fails closed after three such runs.
	if state.Last.ProgressingPartial() {
		h.Status = "partial"
		h.Healthy = true
		h.Reason = "the last bounded invocation made observed reclaim progress while backlog remains"
		return h
	}
	if state.Last.Outcome != "succeeded" && state.Last.Outcome != "no_work" {
		h.Status = state.Last.Outcome
		h.Reason = "the last maintenance invocation did not complete successfully"
		return h
	}
	h.Status = "healthy"
	h.Healthy = true
	h.Reason = "the last invocation for this scope completed within the freshness window"
	return h
}
