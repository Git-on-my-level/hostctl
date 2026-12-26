package configsource

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	LastAttemptSchemaVersion = "1.0"
	lastAttemptFileName      = "last-attempt.json"
	lastAttemptMaxBytes      = 4096
	lastAttemptMaxCodes      = 8
)

// LastAttempt is the closed outcome of one mutating config source update that
// held the overlap lock. It is operational provenance, not desired state.
type LastAttempt struct {
	SchemaVersion string   `json:"schema_version"`
	StartedAt     string   `json:"started_at"`
	FinishedAt    string   `json:"finished_at"`
	OK            bool     `json:"ok"`
	Outcome       string   `json:"outcome"`
	Codes         []string `json:"codes"`
	AppliedCommit *string  `json:"applied_commit,omitempty"`
}

func LastAttemptPath(paths Paths) string {
	return filepath.Join(paths.Base, lastAttemptFileName)
}

func writeClosedAttempt(paths Paths, startedAt string, now time.Time, status Status, result error) error {
	attempt := LastAttempt{
		SchemaVersion: LastAttemptSchemaVersion,
		StartedAt:     startedAt,
		FinishedAt:    now.UTC().Format(time.RFC3339Nano),
		Codes:         []string{},
	}
	if result == nil {
		if status.AppliedCommit == nil || !isHexCommit(*status.AppliedCommit) {
			return fmt.Errorf("successful update did not prove an applied commit")
		}
		attempt.OK = true
		attempt.Outcome = "succeeded"
		attempt.AppliedCommit = status.AppliedCommit
	} else {
		code, refusal := closedAttemptCode(result)
		attempt.Codes = []string{code}
		if refusal {
			attempt.Outcome = "refused"
		} else {
			attempt.Outcome = "failed"
		}
	}
	return writeLastAttempt(paths, attempt)
}

func closedAttemptCode(err error) (string, bool) {
	var sourceErr *Error
	if errors.As(err, &sourceErr) && validReceiptCode(sourceErr.Code) {
		return sourceErr.Code, sourceErr.Refusal
	}
	return "config_source_operation_failed", false
}

func validReceiptCode(code string) bool {
	if code == "" || len(code) > 64 {
		return false
	}
	for i := 0; i < len(code); i++ {
		c := code[i]
		if c != '_' && (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

func writeLastAttempt(paths Paths, attempt LastAttempt) error {
	if paths.Base == "" {
		return fmt.Errorf("config source base path is empty")
	}
	if err := validateLastAttempt(attempt); err != nil {
		return err
	}
	data, err := json.MarshalIndent(attempt, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if len(data) > lastAttemptMaxBytes {
		return fmt.Errorf("config source last-attempt receipt exceeds byte bound")
	}
	dest := LastAttemptPath(paths)
	if info, err := os.Lstat(dest); err == nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("config source last-attempt receipt is not a regular file")
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	tmp, err := os.CreateTemp(paths.Base, ".last-attempt-")
	if err != nil {
		return fmt.Errorf("stage config source last-attempt receipt: %w", err)
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, dest); err != nil {
		return fmt.Errorf("activate config source last-attempt receipt: %w", err)
	}
	syncDirBestEffort(paths.Base)
	return nil
}

func validateLastAttempt(attempt LastAttempt) error {
	if attempt.SchemaVersion != LastAttemptSchemaVersion {
		return fmt.Errorf("config source last-attempt schema is unsupported")
	}
	if err := parseAttemptTime(attempt.StartedAt, "started_at"); err != nil {
		return err
	}
	if err := parseAttemptTime(attempt.FinishedAt, "finished_at"); err != nil {
		return err
	}
	started, _ := time.Parse(time.RFC3339Nano, attempt.StartedAt)
	finished, _ := time.Parse(time.RFC3339Nano, attempt.FinishedAt)
	if finished.Before(started) {
		return fmt.Errorf("config source last-attempt finished before it started")
	}
	if attempt.Codes == nil || len(attempt.Codes) > lastAttemptMaxCodes {
		return fmt.Errorf("config source last-attempt codes are missing or unbounded")
	}
	for _, code := range attempt.Codes {
		if !validReceiptCode(code) {
			return fmt.Errorf("config source last-attempt code is invalid")
		}
	}
	switch attempt.Outcome {
	case "succeeded":
		if !attempt.OK || len(attempt.Codes) != 0 || attempt.AppliedCommit == nil || !isHexCommit(*attempt.AppliedCommit) {
			return fmt.Errorf("config source last-attempt success is unproven")
		}
	case "refused", "failed":
		if attempt.OK || attempt.AppliedCommit != nil || len(attempt.Codes) != 1 {
			return fmt.Errorf("config source last-attempt failure is malformed")
		}
	default:
		return fmt.Errorf("config source last-attempt outcome is unsupported")
	}
	return nil
}

func parseAttemptTime(value, name string) error {
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil || !strings.HasSuffix(value, "Z") || parsed.Location() != time.UTC {
		return fmt.Errorf("config source last-attempt %s is not UTC RFC 3339", name)
	}
	return nil
}
