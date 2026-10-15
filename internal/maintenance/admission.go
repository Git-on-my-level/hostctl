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
	if err := s.writeLatest(attempt); err != nil {
		return Admission{}, err
	}
	return attempt, nil
}

// Complete records the admission verdict after the attempt has finished. A
// newer attempt wins: an older invocation's terminal update becomes a no-op.
// The caller must invoke this after releasing the storage lock, so no path can
// acquire the short admission lock while holding the storage lock.
func (s AdmissionStore) Complete(attempt Admission, outcome string, exitCode int, code string, completed time.Time) error {
	if attempt.ID == "" || attempt.StartedAt == "" {
		return errors.New("admission completion requires its original identity")
	}
	if err := validateAdmission(attempt); err != nil {
		return err
	}
	if outcome != "admitted" && outcome != "refused" && outcome != "skipped" {
		return fmt.Errorf("unknown admission outcome %q", outcome)
	}
	if completed.Before(parseAdmissionTime(attempt.StartedAt)) {
		return errors.New("admission clock moved backwards")
	}
	held, err := lock.AcquireAdmission()
	if err != nil {
		return err
	}
	current, readErr := s.Read()
	if readErr != nil {
		_ = held.Close()
		return readErr
	}
	// A later Begin has replaced this receipt. It owns the latest evidence and
	// this older invocation must not overwrite it.
	if current.ID != attempt.ID || current.StartedAt != attempt.StartedAt || current.Outcome != "attempted" {
		return held.Close()
	}
	current.Outcome = outcome
	current.CompletedAt = completed.UTC().Format(time.RFC3339Nano)
	current.ExitCode = &exitCode
	current.Code = code
	if err := validateAdmission(current); err != nil {
		_ = held.Close()
		return err
	}
	if err := localstate.Write(s.Path, current); err != nil {
		_ = held.Close()
		return err
	}
	return held.Close()
}

func (s AdmissionStore) writeLatest(attempt Admission) error {
	held, err := lock.AcquireAdmission()
	if err != nil {
		return err
	}
	current, readErr := s.Read()
	if readErr != nil && !os.IsNotExist(readErr) {
		_ = held.Close()
		return readErr
	}
	if readErr == nil && admissionAfter(current, attempt) {
		return held.Close()
	}
	if err := localstate.Write(s.Path, attempt); err != nil {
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
		return errors.New("invalid admission receipt")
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
