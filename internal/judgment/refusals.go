package judgment

import (
	"errors"
	"os"
	"path/filepath"
	"time"

	"hostctl/internal/localstate"
	"hostctl/internal/lock"
)

// RefusalSchema identifies the removal-refusal ledger.
const RefusalSchema = 1

// maxRefusals bounds the ledger; the oldest entries are dropped first.
const maxRefusals = 2000

// Refusal records that removal of a judged candidate failed while the
// candidate had exactly this local state. Evaluation withholds the candidate
// until its state digest changes, so an unchanged tree is not planned, and
// does not fail, on every run.
type Refusal struct {
	StateDigest string `json:"state_digest"`
	Code        string `json:"code"`
	Detail      string `json:"detail"`
	At          string `json:"at"`
}

// RefusalLedger is local operational state under the storage runtime
// directory. It is written only by apply under the storage lock.
type RefusalLedger struct {
	SchemaVersion int                `json:"schema_version"`
	Refusals      map[string]Refusal `json:"refusals"`
}

// RefusalPath is the ledger location beside the other storage runtime state.
func RefusalPath() (string, error) {
	dir, err := lock.RuntimeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "storage-removal-refusals.json"), nil
}

// ReadRefusals returns the ledger. An absent ledger is empty; any other read
// failure is returned so callers can fail closed.
func ReadRefusals() (RefusalLedger, error) {
	ledger := RefusalLedger{SchemaVersion: RefusalSchema, Refusals: map[string]Refusal{}}
	path, err := RefusalPath()
	if err != nil {
		return ledger, err
	}
	if err := localstate.Read(path, &ledger); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return RefusalLedger{SchemaVersion: RefusalSchema, Refusals: map[string]Refusal{}}, nil
		}
		return ledger, err
	}
	if ledger.SchemaVersion != RefusalSchema {
		return ledger, errors.New("removal refusal ledger has an unknown schema version")
	}
	if ledger.Refusals == nil {
		ledger.Refusals = map[string]Refusal{}
	}
	return ledger, nil
}

// UpdateRefusal records (refusal non-nil) or clears (nil) the entry for path.
// The caller must hold the exclusive storage lock.
func UpdateRefusal(path string, refusal *Refusal) error {
	ledger, err := ReadRefusals()
	if err != nil {
		return err
	}
	if refusal == nil {
		if _, ok := ledger.Refusals[path]; !ok {
			return nil
		}
		delete(ledger.Refusals, path)
	} else {
		ledger.Refusals[path] = *refusal
		for len(ledger.Refusals) > maxRefusals {
			oldest, oldestAt := "", time.Time{}
			for p, r := range ledger.Refusals {
				at, _ := time.Parse(time.RFC3339Nano, r.At)
				if oldest == "" || at.Before(oldestAt) {
					oldest, oldestAt = p, at
				}
			}
			delete(ledger.Refusals, oldest)
		}
	}
	file, err := RefusalPath()
	if err != nil {
		return err
	}
	return localstate.Write(file, ledger)
}
