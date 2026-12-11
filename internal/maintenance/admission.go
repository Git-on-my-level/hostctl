package maintenance

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/localstate"
	"github.com/Git-on-my-level/hostctl/internal/lock"
)

const AdmissionSchemaVersion = "1.0"

// LockSkipStreakSchemaVersion versions the lock-skip streak file.
const LockSkipStreakSchemaVersion = "1.0"

// LockStarvedAfter is how many consecutive storage-lock contention skips make
// a scope's unattended maintenance unhealthy. It matches the existing
// three-run no-progress streak: one or two contended runs are a normal race;
// a third means nothing has been admitted for three cadences.
const LockStarvedAfter = 3

// AdmissionLockContendedCode is the admission code of a skip caused by the
// storage lock remaining held past storage auto's bounded wait.
const AdmissionLockContendedCode = "storage_auto_lock_contended"

// errAdmissionShape marks a receipt that was read but is not a valid receipt
// of this build's shape. Like localstate.ErrUndecodable it means "no readable
// latest evidence", never an I/O or ownership failure.
var errAdmissionShape = errors.New("invalid admission receipt")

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

// admissionReceipt is the on-disk latest-attempt receipt. Its shape is frozen
// to what earlier releases decode strictly: adding a key here makes a rolled
// back binary refuse every unattended run. Aggregates live in LockSkipStreak.
type admissionReceipt struct {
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
}

// Admission is the bounded latest-attempt receipt for one storage-auto scope.
// It records whether an eligible invocation reached the storage lock. It is
// deliberately separate from State: an invocation refused by the storage lock
// cannot create a maintenance State. The receipt is latest-only; a newer
// attempt may supersede an older refusal, but an older terminal update can
// never overwrite that newer attempt.
//
// The last three members are never stored in the receipt. Readers overlay
// them from the scope's LockSkipStreak (WithStreak) so observers see one row.
type Admission struct {
	SchemaVersion        string    `json:"schema_version"`
	ID                   string    `json:"id"`
	Scope                string    `json:"scope,omitempty"`
	ConfigDigest         string    `json:"config_digest,omitempty"`
	StartedAt            string    `json:"started_at"`
	CompletedAt          string    `json:"completed_at,omitempty"`
	Outcome              string    `json:"outcome"`
	ExitCode             *int      `json:"exit_code,omitempty"`
	Code                 string    `json:"code,omitempty"`
	StorageLockPath      string    `json:"storage_lock_path"`
	ConsecutiveLockSkips *int      `json:"consecutive_lock_skips,omitempty"`
	LastAdmittedAt       string    `json:"last_admitted_at,omitempty"`
	LockWait             *LockWait `json:"lock_wait,omitempty"`
}

func (a Admission) receipt() admissionReceipt {
	return admissionReceipt{SchemaVersion: a.SchemaVersion, ID: a.ID, Scope: a.Scope, ConfigDigest: a.ConfigDigest, StartedAt: a.StartedAt, CompletedAt: a.CompletedAt, Outcome: a.Outcome, ExitCode: a.ExitCode, Code: a.Code, StorageLockPath: a.StorageLockPath}
}

func (r admissionReceipt) admission() Admission {
	return Admission{SchemaVersion: r.SchemaVersion, ID: r.ID, Scope: r.Scope, ConfigDigest: r.ConfigDigest, StartedAt: r.StartedAt, CompletedAt: r.CompletedAt, Outcome: r.Outcome, ExitCode: r.ExitCode, Code: r.Code, StorageLockPath: r.StorageLockPath}
}

// WithStreak overlays the scope's streak aggregate onto a receipt for
// observers. The receipt on disk is unchanged.
func (a Admission) WithStreak(s LockSkipStreak) Admission {
	count := s.ConsecutiveLockSkips
	a.ConsecutiveLockSkips = &count
	a.LastAdmittedAt = s.LastAdmittedAt
	a.LockWait = s.LockWait
	return a
}

// LockSkipStreak is the per-scope aggregate of storage-lock contention. It is
// a sibling file of the admission receipt, written only under the admission
// lock, and is independent of which attempt owns the latest receipt.
//
// Rules: an admission (the moment an attempt actually acquires the storage
// lock) resets the count. A contention skip increments it unless an admission
// was recorded at or after that skip's own attempt began: then the host was
// not starved during that wait and the skip is not counted. Interruptions and
// other refusals leave it unchanged.
type LockSkipStreak struct {
	SchemaVersion        string    `json:"schema_version"`
	Scope                string    `json:"scope"`
	ConsecutiveLockSkips int       `json:"consecutive_lock_skips"`
	LastAdmittedAt       string    `json:"last_admitted_at,omitempty"`
	LastAdmittedID       string    `json:"last_admitted_id,omitempty"`
	LastSkipAt           string    `json:"last_skip_at,omitempty"`
	LastSkipID           string    `json:"last_skip_id,omitempty"`
	LockWait             *LockWait `json:"lock_wait,omitempty"`
	// ReplacedUnreadableAt says this record replaced one that did not decode,
	// so the count restarted rather than continuing unseen evidence.
	ReplacedUnreadableAt string `json:"replaced_unreadable_at,omitempty"`
}

// AdmissionStore owns one latest-attempt receipt and its streak sibling. The
// receipt lock is shared across scopes so each write transaction stays
// bounded. Names are hashed so prescription data never becomes a path
// component.
type AdmissionStore struct {
	Path          string
	StreakPath    string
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
	return AdmissionStore{Path: filepath.Join(dir, "storage-admission.json"), StreakPath: filepath.Join(dir, "storage-admission-streak.json"), AdmissionLock: lockPath}, nil
}

func ScopedAdmissionStore(scope string) (AdmissionStore, error) {
	s, err := DefaultAdmissionStore()
	if err == nil && scope != "" {
		hash := sha256.Sum256([]byte(scope))
		s.Path = filepath.Join(filepath.Dir(s.Path), fmt.Sprintf("storage-admission-class-%x.json", hash))
		s.StreakPath = filepath.Join(filepath.Dir(s.Path), fmt.Sprintf("storage-admission-streak-class-%x.json", hash))
	}
	return s, err
}

// Read is lock-free. Callers use it only for observation; the writer's atomic
// replace means they either see the prior complete receipt or the next one.
func (s AdmissionStore) Read() (Admission, error) {
	var stored admissionReceipt
	if err := localstate.Read(s.Path, &stored); err != nil {
		return stored.admission(), err
	}
	attempt := stored.admission()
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

// ReadStreak is lock-free observation of the scope's streak aggregate.
func (s AdmissionStore) ReadStreak(scope string) (LockSkipStreak, error) {
	var streak LockSkipStreak
	if err := localstate.Read(s.StreakPath, &streak); err != nil {
		return streak, err
	}
	if err := validateStreak(streak); err != nil {
		return streak, err
	}
	if streak.Scope != scope {
		return streak, fmt.Errorf("lock-skip streak scope %q does not match selected scope %q", streak.Scope, scope)
	}
	return streak, nil
}

// unreadableEvidence reports a present record whose bytes or shape are not
// this build's: replaceable latest-wins evidence, unlike an I/O, ownership,
// permission, or size failure, which stays fatal.
func unreadableEvidence(err error) bool {
	return errors.Is(err, localstate.ErrUndecodable) || errors.Is(err, errAdmissionShape)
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
	if err := s.writeLatest(attempt); err != nil {
		return Admission{}, err
	}
	return attempt, nil
}

// Complete records the admission verdict after the attempt has finished. A
// newer attempt wins: an older invocation's terminal update becomes a no-op.
// The caller must invoke this after releasing the storage lock.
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

// CompleteWith records the verdict and returns the receipt with the scope's
// streak overlaid. A contention skip updates the streak whether or not a newer
// attempt has superseded this receipt, because the streak is an aggregate over
// every attempt. When superseded, the receipt is not written and the returned
// receipt is the newer one with superseded=true. Every write holds only the
// short admission lock, never the storage lock, so it is safe while another
// process holds the storage lock, and never touches the execution receipt.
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
	contended := c.Outcome == "skipped" && c.Code == AdmissionLockContendedCode
	if (c.LockWait != nil) != contended {
		return Admission{}, false, errors.New("lock-wait evidence belongs only to a contention skip")
	}
	if c.LockWait != nil {
		if err := validateLockWait(*c.LockWait); err != nil {
			return Admission{}, false, err
		}
	}
	started := parseAdmissionTime(attempt.StartedAt)
	if c.At.Before(started) {
		return Admission{}, false, errors.New("admission clock moved backwards")
	}
	held, err := lock.AcquireAdmission()
	if err != nil {
		return Admission{}, false, err
	}
	defer held.Close()
	stamp := c.At.UTC().Format(time.RFC3339Nano)
	var streak LockSkipStreak
	if contended {
		streak, err = s.updateStreak(attempt.Scope, stamp, func(st *LockSkipStreak) {
			if parseAdmissionTime(st.LastAdmittedAt).Before(started) {
				st.ConsecutiveLockSkips++
			}
			st.LastSkipAt, st.LastSkipID = stamp, attempt.ID
			wait := *c.LockWait
			st.LockWait = &wait
		})
		if err != nil {
			return Admission{}, false, err
		}
	} else if streak, err = s.readStreakLocked(attempt.Scope); err != nil {
		return Admission{}, false, err
	}
	current, readErr := s.Read()
	if readErr != nil && !unreadableEvidence(readErr) {
		return Admission{}, false, readErr
	}
	// A later Begin has replaced this receipt (or replaced it with something
	// this build cannot read). It owns the latest evidence and this older
	// invocation must not overwrite it.
	if readErr != nil || current.ID != attempt.ID || current.StartedAt != attempt.StartedAt || current.Outcome != "attempted" {
		if readErr != nil {
			return attempt.WithStreak(streak), true, nil
		}
		return current.WithStreak(streak), true, nil
	}
	exitCode := c.ExitCode
	current.Outcome = c.Outcome
	current.CompletedAt = stamp
	current.ExitCode = &exitCode
	current.Code = c.Code
	if err := validateAdmission(current); err != nil {
		return Admission{}, false, err
	}
	if err := localstate.Write(s.Path, current.receipt()); err != nil {
		return Admission{}, false, err
	}
	return current.WithStreak(streak), false, nil
}

// RecordAdmitted resets the scope's streak at the moment the attempt acquired
// the storage lock. It is the one admission write made while the storage lock
// is held: the admission lock it takes is bounded and is never held while
// anyone waits for the storage lock, so there is no lock-order cycle. Callers
// must not start cleanup if it fails.
func (s AdmissionStore) RecordAdmitted(attempt Admission, at time.Time) (LockSkipStreak, error) {
	if attempt.ID == "" {
		return LockSkipStreak{}, errors.New("admission requires its attempt identity")
	}
	held, err := lock.AcquireAdmission()
	if err != nil {
		return LockSkipStreak{}, err
	}
	defer held.Close()
	stamp := at.UTC().Format(time.RFC3339Nano)
	return s.updateStreak(attempt.Scope, stamp, func(st *LockSkipStreak) {
		st.ConsecutiveLockSkips = 0
		// Admissions are serialized by the storage lock, but a wall clock can
		// step back: never move last_admitted_at earlier than one recorded.
		if st.LastAdmittedAt == "" || parseAdmissionTime(st.LastAdmittedAt).Before(at.UTC()) {
			st.LastAdmittedAt, st.LastAdmittedID = stamp, attempt.ID
		}
	})
}

// readStreakLocked returns the streak, an empty one when absent, and an empty
// one when present but unreadable (observers see that through ReadStreak).
// Callers hold the admission lock.
func (s AdmissionStore) readStreakLocked(scope string) (LockSkipStreak, error) {
	streak, err := s.ReadStreak(scope)
	switch {
	case err == nil:
		return streak, nil
	case os.IsNotExist(err), unreadableEvidence(err):
		return LockSkipStreak{SchemaVersion: LockSkipStreakSchemaVersion, Scope: scope}, nil
	default:
		return LockSkipStreak{}, err
	}
}

func (s AdmissionStore) updateStreak(scope, stamp string, change func(*LockSkipStreak)) (LockSkipStreak, error) {
	streak, err := s.ReadStreak(scope)
	switch {
	case err == nil:
	case os.IsNotExist(err):
		streak = LockSkipStreak{SchemaVersion: LockSkipStreakSchemaVersion, Scope: scope}
	case unreadableEvidence(err):
		streak = LockSkipStreak{SchemaVersion: LockSkipStreakSchemaVersion, Scope: scope, ReplacedUnreadableAt: stamp}
	default:
		return LockSkipStreak{}, err
	}
	change(&streak)
	if err := validateStreak(streak); err != nil {
		return LockSkipStreak{}, err
	}
	if err := localstate.Write(s.StreakPath, streak); err != nil {
		return LockSkipStreak{}, err
	}
	return streak, nil
}

func (s AdmissionStore) writeLatest(attempt Admission) error {
	held, err := lock.AcquireAdmission()
	if err != nil {
		return err
	}
	current, readErr := s.Read()
	// A present receipt this build cannot decode (for example one written by
	// a different release) is not latest evidence; replace it. I/O, ownership,
	// permission and size failures stay fatal.
	if readErr != nil && !os.IsNotExist(readErr) && !unreadableEvidence(readErr) {
		_ = held.Close()
		return readErr
	}
	if readErr == nil && admissionAfter(current, attempt) {
		return held.Close()
	}
	if err := localstate.Write(s.Path, attempt.receipt()); err != nil {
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
	if attempt.SchemaVersion != AdmissionSchemaVersion || attempt.ID == "" || attempt.StorageLockPath == "" {
		return errAdmissionShape
	}
	started, err := time.Parse(time.RFC3339Nano, attempt.StartedAt)
	if err != nil {
		return fmt.Errorf("%w: invalid admission start time", errAdmissionShape)
	}
	switch attempt.Outcome {
	case "attempted":
		if attempt.CompletedAt != "" || attempt.ExitCode != nil {
			return fmt.Errorf("%w: unfinished admission has a completion", errAdmissionShape)
		}
	case "admitted", "refused", "skipped":
		if attempt.CompletedAt == "" || attempt.ExitCode == nil {
			return fmt.Errorf("%w: completed admission has no completion", errAdmissionShape)
		}
		completed, parseErr := time.Parse(time.RFC3339Nano, attempt.CompletedAt)
		if parseErr != nil || completed.Before(started) {
			return fmt.Errorf("%w: invalid admission completion", errAdmissionShape)
		}
	default:
		return fmt.Errorf("%w: unknown admission outcome %q", errAdmissionShape, attempt.Outcome)
	}
	return nil
}

func validateLockWait(w LockWait) error {
	if w.WaitedMS < 0 || w.DeadlineMS < 0 || w.Attempts < 1 || w.HolderIdentity != "unknown" {
		return fmt.Errorf("%w: invalid lock-wait evidence", errAdmissionShape)
	}
	switch w.HolderMode {
	case lock.HolderExclusive, lock.HolderSharedOrReleased, lock.HolderUnknown:
		return nil
	}
	return fmt.Errorf("%w: invalid lock holder mode", errAdmissionShape)
}

func validateStreak(s LockSkipStreak) error {
	if s.SchemaVersion != LockSkipStreakSchemaVersion || s.ConsecutiveLockSkips < 0 {
		return fmt.Errorf("%w: invalid lock-skip streak", errAdmissionShape)
	}
	for _, value := range []string{s.LastAdmittedAt, s.LastSkipAt, s.ReplacedUnreadableAt} {
		if value != "" {
			if _, err := time.Parse(time.RFC3339Nano, value); err != nil {
				return fmt.Errorf("%w: invalid lock-skip streak time", errAdmissionShape)
			}
		}
	}
	if s.LockWait != nil {
		if err := validateLockWait(*s.LockWait); err != nil {
			return err
		}
	}
	return nil
}
