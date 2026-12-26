package judgment

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/localstate"
	"github.com/Git-on-my-level/hostctl/internal/lock"
	"github.com/Git-on-my-level/hostctl/internal/removalrefusal"
)

// RefusalSchema identifies the removal-refusal ledger. Version 3 is the first
// written by a remover that discards ignored disposable leaves before a
// whole-tree recovery transfer instead of refusing it.
const RefusalSchema = 3

// obsoleteRecoveryTransferRefusal is the detail of the refusal earlier
// removers recorded, without attempting removal, for every judged tree with
// unique work under ignored disposal. Current removers no longer refuse that
// state, so such a record says nothing about whether removal would fail.
const obsoleteRecoveryTransferRefusal = "ignored disposal forbids whole-tree recovery transfer; unique work kept in place"

// maxRefusals bounds the ledger; the oldest entries are dropped first.
const maxRefusals = 2000

// Refusal records a content-based removal refusal for a judged candidate while the
// candidate had exactly this local state. Evaluation withholds the candidate
// until its state digest changes or the six-hour retry window expires, so an
// unchanged tree does not fail on every run.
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
	if ledger.SchemaVersion < 1 || ledger.SchemaVersion > RefusalSchema {
		return ledger, errors.New("removal refusal ledger has an unknown schema version")
	}
	if ledger.Refusals == nil {
		ledger.Refusals = map[string]Refusal{}
	}
	// Old writers stored volatile host gates and operational failures against a
	// content digest. Reading must not mutate runtime state, but those records
	// must no longer veto an unchanged candidate after upgrading.
	for path, refusal := range ledger.Refusals {
		if (ledger.SchemaVersion == 1 && (refusal.Code == "" || refusal.Code == "git_worktree_remove_refused") && legacyTransient(refusal.Detail)) || removalrefusal.Transient(refusal.Code) {
			delete(ledger.Refusals, path)
		}
		if ledger.SchemaVersion < 3 && refusal.Code == "ignored_content_not_allowlisted" && refusal.Detail == obsoleteRecoveryTransferRefusal {
			delete(ledger.Refusals, path)
		}
	}
	ledger.SchemaVersion = RefusalSchema
	return ledger, nil
}

// UpdateRefusal records (refusal non-nil) or clears (nil) the entry for path.
// The caller must hold the exclusive storage lock.
func UpdateRefusal(path string, refusal *Refusal) error {
	ledger, err := ReadRefusals()
	if err != nil {
		return err
	}
	if refusal == nil || removalrefusal.Transient(refusal.Code) {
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
				if oldest == "" || at.Before(oldestAt) || (at.Equal(oldestAt) && p < oldest) {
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

// legacyTransient is migration only. Diagnostics are not a classification
// source for schema 2. Ambiguous old records remain sticky.
func legacyTransient(detail string) bool {
	for _, phrase := range []string{
		"ignored_credential_marker", "ignored_content_not_allowlisted", "ignored_secret_pattern", "credential_probe_",
		"not a regular file", "contains modified", "contains untracked", "unique local content",
		"tracked index flags", "distinct staged and unstaged", "tracked content filter",
	} {
		if strings.Contains(detail, phrase) {
			return false
		}
	}
	for _, wrapper := range []string{"salvage before removal failed; worktree kept: ", "final worktree gates refused; worktree kept: ", "worktree_candidate_recheck: "} {
		detail = strings.TrimPrefix(detail, wrapper)
	}
	if strings.HasPrefix(detail, "apply_time_active_claim_") || strings.HasPrefix(detail, "active_claim:") {
		return true
	}
	code := removalrefusal.GateCode(detail)
	if removalrefusal.Transient(code) {
		return true
	}
	if detail == "context deadline exceeded" || detail == "context canceled" {
		return true
	}
	return strings.Contains(detail, "directory measurement exceeded traversal limit") &&
		(strings.HasPrefix(detail, "path ") || strings.HasPrefix(detail, "measure directory unit ") || strings.HasPrefix(detail, "directory measurement exceeded traversal limit"))
}

// RefusalActive reports whether removal failed on this exact state within the
// retry window. Invalid timestamps and clocks before the refusal fail closed.
func (p Probe) RefusalActive(path, digest string) bool {
	r, ok := p.Refusals[path]
	if !ok || digest == "" || r.StateDigest != digest {
		return false
	}
	at, err := time.Parse(time.RFC3339Nano, r.At)
	return err != nil || p.now.IsZero() || !p.now.After(at.Add(6*time.Hour))
}
