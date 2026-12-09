package maintenance

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"hostctl/internal/localstate"
	"hostctl/internal/lock"
)

const AdmissionSchemaVersion = "1.0"

// LockStarvedAfter is how many consecutive storage-lock contention skips make
// a scope's unattended maintenance unhealthy. It matches the existing
// three-run no-progress streak: one or two contended hours are a normal race;
// a third means nothing has been admitted for three cadences.
const LockStarvedAfter = 3

// AdmissionLockContendedCode is the admission code of a skip caused by the
// storage lock remaining held past storage auto's bounded wait.
const AdmissionLockContendedCode = "storage_auto_lock_contended"

// LockWait is the recorded evidence of a bounded storage-lock wait that ended
// with the lock still held. HolderIdentity is always "unknown": flock exposes
// no holder identity, and hostctl does not guess one.
type LockWait struct {
	WaitedMS       int64  `json:"waited_ms"`
	DeadlineMS     int64  `json:"deadline_ms"`
	Attempts       int    `json:"attempts"`
	HolderMode     string `json:"holder_mode"`
	HolderIdentity string `json:"holder_identity"`
}

// Admission is the bounded latest-attempt receipt for one storage-auto scope.
// It records whether an eligible invocation reached the storage lock. It is
// deliberately separate from State: an invocation refused by the storage lock
// cannot create a maintenance State. The receipt is latest-only; a newer
// attempt may supersede an older refusal, but an older terminal update can
// never overwrite that newer attempt.
type Admission struct {
	SchemaVersion   string `json:"schema_version"`
	ID              string `json:"id"`
	Scope           string `json:"scope,omitempty"`
	ConfigDigest    string `json:"config_digest,omitempty"`
	StartedAt       string `json:"started_at"`
	CompletedAt     string `json:"completed_at,omitempty"`
	Outcome         string `json:"outcome"`
	ExitCode        *int   `json:"exit_code,omitempty"`
	Code            string `json:"code,omitempty"`
	StorageLockPath string `json:"storage_lock_path"`
	// ConsecutiveLockSkips counts completed contention skips since the last
	// admitted run for this scope. Begin carries it forward; only an admitted
	// completion resets it, including when a newer attempt already replaced
	// the receipt. Other refusals and interruptions leave it as is.
	ConsecutiveLockSkips int `json:"consecutive_lock_skips"`
	// LastAdmittedAt is the completion time of the last admitted run, carried
	// forward. Absent means none has been recorded by this receipt.
	LastAdmittedAt string `json:"last_admitted_at,omitempty"`
	// LockWait is present only on a contention skip.
	LockWait *LockWait `json:"lock_wait,omitempty"`
}

// AdmissionStore owns one latest-attempt receipt. The receipt lock is shared
// across scopes so the write transaction stays bounded and there is no lock
// ordering involving the storage lock. Names are hashed so prescription data
// never becomes a path component.
type AdmissionStore struct {
	Path          string
	AdmissionLock string
}

func DefaultAdmissionStore() (AdmissionStore, error) {
	dir, err := lock.RuntimeDir()
	if err != nil {
		return AdmissionStore{}, err
	}
	lockPath, err := lock.AdmissionLockPath()
	if err != nil {
		return AdmissionStore{}, err
	}
	return AdmissionStore{Path: filepath.Join(dir, "storage-admission.json"), AdmissionLock: lockPath}, nil
}

func ScopedAdmissionStore(scope string) (AdmissionStore, error) {
	s, err := DefaultAdmissionStore()
	if err == nil && scope != "" {
		s.Path = filepath.Join(filepath.Dir(s.Path), fmt.Sprintf("storage-admission-class-%x.json", sha256.Sum256([]byte(scope))))
	}
	return s, err
}

// Read is lock-free. Callers use it only for observation; the writer's atomic
// replace means they either see the prior complete receipt or the next one.
func (s AdmissionStore) Read() (Admission, error) {
	var attempt Admission
	if err := localstate.Read(s.Path, &attempt); err != nil {
		return attempt, err
	}
	if err := validateAdmission(attempt); err != nil {
		return attempt, err
	}
	return attempt, nil
}

// ReadForScope adds the identity check that an observer needs when a receipt
// path is supplied by a caller or replaced by an unexpected file. The hashed
// path is an addressing aid, never the scope authority by itself.
func (s AdmissionStore) ReadForScope(scope string) (Admission, error) {
	attempt, err := s.Read()
	if err != nil {
		return attempt, err
	}
	if attempt.Scope != scope {
		return attempt, fmt.Errorf("admission receipt scope %q does not match selected scope %q", attempt.Scope, scope)
	}
	return attempt, nil
}

// Begin publishes an attempted invocation before it tries to acquire the
// storage lock. If this write cannot be recorded, callers must not proceed to
// cleanup because the resulting refusal would be invisible to observers.
func (s AdmissionStore) Begin(id, scope, digest string, started time.Time) (Admission, error) {
	if id == "" {
		return Admission{}, errors.New("admission attempt requires an identity")
	}
	storageLock, err := lock.LockPath("storage")
	if err != nil {
		return Admission{}, err
	}
	attempt := Admission{
		SchemaVersion:   AdmissionSchemaVersion,
		ID:              id,
		Scope:           scope,
		ConfigDigest:    digest,
		StartedAt:       started.UTC().Format(time.RFC3339Nano),
		Outcome:         "attempted",
		StorageLockPath: storageLock,
	}
	if err := validateAdmission(attempt); err != nil {
		return Admission{}, err
	}
	if err := s.writeLatest(&attempt); err != nil {
		return Admission{}, err
	}
	return attempt, nil
}

// Complete records the admission verdict after the attempt has finished. A
// newer attempt wins: an older invocation's terminal update becomes a no-op.
// The caller must invoke this after releasing the storage lock, so no path can
// acquire the short admission lock while holding the storage lock.
func (s AdmissionStore) Complete(attempt Admission, outcome string, exitCode int, code string, completed time.Time) error {
	_, _, err := s.CompleteWith(attempt, AdmissionCompletion{Outcome: outcome, ExitCode: exitCode, Code: code, At: completed})
	return err
}

// AdmissionCompletion is the terminal verdict of one attempt. LockWait is
// required for, and only allowed on, a contention skip.
type AdmissionCompletion struct {
	Outcome  string
	ExitCode int
	Code     string
	LockWait *LockWait
	At       time.Time
}

// CompleteWith records the verdict and returns the receipt as stored. When a
// newer attempt has superseded this one, the newer attempt keeps the receipt
// identity and this method returns that receipt with superseded=true. An
// admitted completion still resets the carried streak on that receipt; every
// other superseded verdict writes nothing. The write holds only the short
// admission lock, never the storage lock, so it is safe while another
// process holds the storage lock and never touches the execution receipt.
func (s AdmissionStore) CompleteWith(attempt Admission, c AdmissionCompletion) (stored Admission, superseded bool, err error) {
	if attempt.ID == "" || attempt.StartedAt == "" {
		return Admission{}, false, errors.New("admission completion requires its original identity")
	}
	if err := validateAdmission(attempt); err != nil {
		return Admission{}, false, err
	}
	if c.Outcome != "admitted" && c.Outcome != "refused" && c.Outcome != "skipped" {
		return Admission{}, false, fmt.Errorf("unknown admission outcome %q", c.Outcome)
	}
	if (c.LockWait != nil) != (c.Outcome == "skipped" && c.Code == AdmissionLockContendedCode) {
		return Admission{}, false, errors.New("lock-wait evidence belongs only to a contention skip")
	}
	if c.At.Before(parseAdmissionTime(attempt.StartedAt)) {
		return Admission{}, false, errors.New("admission clock moved backwards")
	}
	held, err := lock.AcquireAdmission()
	if err != nil {
		return Admission{}, false, err
	}
	current, readErr := s.Read()
	if readErr != nil {
		_ = held.Close()
		return Admission{}, false, readErr
	}
	// A later Begin has replaced this receipt. It owns the latest attempt
	// identity and this older invocation must not overwrite that identity.
	// An admitted run still has to clear the streak Begin copied forward:
	// otherwise the cleanup that already held the storage lock never resets
	// storage_auto_lock_starved, and the next skip counts from that stale total.
	if current.ID != attempt.ID || current.StartedAt != attempt.StartedAt || current.Outcome != "attempted" {
		if c.Outcome == "admitted" {
			if err := s.recordSupersededAdmission(&current, c.At); err != nil {
				_ = held.Close()
				return Admission{}, false, err
			}
		}
		return current, true, held.Close()
	}
	stamp := c.At.UTC().Format(time.RFC3339Nano)
	exitCode := c.ExitCode
	current.Outcome = c.Outcome
	current.CompletedAt = stamp
	current.ExitCode = &exitCode
	current.Code = c.Code
	current.LockWait = c.LockWait
	switch {
	case c.Outcome == "admitted":
		current.ConsecutiveLockSkips = 0
		current.LastAdmittedAt = stamp
	case c.LockWait != nil:
		current.ConsecutiveLockSkips++
	}
	if err := validateAdmission(current); err != nil {
		_ = held.Close()
		return Admission{}, false, err
	}
	if err := localstate.Write(s.Path, current); err != nil {
		_ = held.Close()
		return Admission{}, false, err
	}
	return current, false, held.Close()
}

// recordSupersededAdmission applies an admitted completion's streak reset to a
// newer receipt without replacing that receipt's attempt. A later admission
// already recorded there is left untouched, so an older completion cannot
// move last_admitted_at backwards.
func (s AdmissionStore) recordSupersededAdmission(current *Admission, at time.Time) error {
	stamp := at.UTC()
	if current.LastAdmittedAt != "" && !parseAdmissionTime(current.LastAdmittedAt).Before(stamp) {
		return nil
	}
	current.ConsecutiveLockSkips = 0
	current.LastAdmittedAt = stamp.Format(time.RFC3339Nano)
	if err := validateAdmission(*current); err != nil {
		return err
	}
	return localstate.Write(s.Path, *current)
}

func (s AdmissionStore) writeLatest(attempt *Admission) error {
	held, err := lock.AcquireAdmission()
	if err != nil {
		return err
	}
	current, readErr := s.Read()
	if readErr != nil && !os.IsNotExist(readErr) {
		_ = held.Close()
		return readErr
	}
	if readErr == nil && admissionAfter(current, *attempt) {
		return held.Close()
	}
	if readErr == nil {
		// The streak and the last admission outlive any single attempt,
		// including one that was interrupted before it completed.
		attempt.ConsecutiveLockSkips = current.ConsecutiveLockSkips
		attempt.LastAdmittedAt = current.LastAdmittedAt
	}
	if err := localstate.Write(s.Path, *attempt); err != nil {
		_ = held.Close()
		return err
	}
	return held.Close()
}

func admissionAfter(existing, candidate Admission) bool {
	oldAt := parseAdmissionTime(existing.StartedAt)
	newAt := parseAdmissionTime(candidate.StartedAt)
	if oldAt.After(newAt) {
		return true
	}
	return oldAt.Equal(newAt) && existing.ID >= candidate.ID
}

func parseAdmissionTime(value string) time.Time {
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}
	}
	return parsed
}

func validateAdmission(attempt Admission) error {
	if attempt.SchemaVersion != AdmissionSchemaVersion || attempt.ID == "" || attempt.StorageLockPath == "" || attempt.ConsecutiveLockSkips < 0 {
		return errors.New("invalid admission receipt")
	}
	if attempt.LastAdmittedAt != "" {
		if _, err := time.Parse(time.RFC3339Nano, attempt.LastAdmittedAt); err != nil {
			return errors.New("invalid last admission time")
		}
	}
	if w := attempt.LockWait; w != nil {
		if attempt.Outcome != "skipped" || attempt.Code != AdmissionLockContendedCode || w.WaitedMS < 0 || w.DeadlineMS < 0 || w.Attempts < 1 || w.HolderIdentity != "unknown" {
			return errors.New("invalid lock-wait evidence")
		}
		switch w.HolderMode {
		case lock.HolderExclusive, lock.HolderSharedOrReleased, lock.HolderUnknown:
		default:
			return errors.New("invalid lock holder mode")
		}
	}
	started, err := time.Parse(time.RFC3339Nano, attempt.StartedAt)
	if err != nil {
		return errors.New("invalid admission start time")
	}
	switch attempt.Outcome {
	case "attempted":
		if attempt.CompletedAt != "" || attempt.ExitCode != nil {
			return errors.New("unfinished admission has a completion")
		}
	case "admitted", "refused", "skipped":
		if attempt.CompletedAt == "" || attempt.ExitCode == nil {
			return errors.New("completed admission has no completion")
		}
		completed, parseErr := time.Parse(time.RFC3339Nano, attempt.CompletedAt)
		if parseErr != nil || completed.Before(started) {
			return errors.New("invalid admission completion")
		}
	default:
		return fmt.Errorf("unknown admission outcome %q", attempt.Outcome)
	}
	return nil
}
