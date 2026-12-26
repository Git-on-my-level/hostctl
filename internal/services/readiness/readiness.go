// Package readiness evaluates one application-owned receipt. The receipt is
// data. This package does not execute it, does not parse a product-specific
// state file, and does not treat supervisor liveness as application readiness.
package readiness

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/services/procfact"
)

const (
	SchemaVersion   = "1"
	SchemaName      = "hostctl.application_readiness/v1"
	MaxReceiptBytes = 64 * 1024
	StartTolerance  = 2 * time.Second
	FutureSkew      = 2 * time.Second
	maxSignals      = 8
	maxReferences   = 8
	maxTokenLength  = 128
	maxReasonLength = 256
	maxPathLength   = 4096
)

// Spec is the prescribed receipt, not a second desired-state store.
type Spec struct {
	ReceiptPath           string
	MaxAge                time.Duration
	ExpectedApplicationID string
	ExpectedRevision      string
}

// Result is the observer verdict. Phase is the application's claim. Verdict is
// what the evidence supports. Ready is true only for verdict "ready".
type Result struct {
	Configured        bool               `json:"configured"`
	Ready             bool               `json:"ready"`
	Verdict           string             `json:"verdict"`
	Phase             *string            `json:"phase"`
	ApplicationID     Comparison         `json:"application_id"`
	Revision          Comparison         `json:"revision"`
	Freshness         Freshness          `json:"freshness"`
	Process           Process            `json:"process"`
	Receipt           Receipt            `json:"receipt"`
	Signals           []Signal           `json:"signals"`
	ClaimedReferences []ClaimedReference `json:"claimed_references"`
	Progress          *Progress          `json:"progress,omitempty"`
	ExitReason        *string            `json:"exit_reason,omitempty"`
	PhaseSince        *string            `json:"phase_since,omitempty"`
}

type Comparison struct {
	Expected *string `json:"expected"`
	Observed *string `json:"observed"`
	State    string  `json:"state"`
	Evidence string  `json:"evidence"`
}

type Freshness struct {
	UpdatedAt     *string `json:"updated_at"`
	AgeSeconds    *int    `json:"age_seconds"`
	MaxAgeSeconds int     `json:"max_age_seconds"`
	State         string  `json:"state"`
	Evidence      string  `json:"evidence"`
}

type Process struct {
	PID          *int    `json:"pid"`
	PIDStartedAt *string `json:"pid_started_at"`
	Liveness     string  `json:"liveness"`
	Evidence     string  `json:"evidence"`
}

type Receipt struct {
	Path          string  `json:"path"`
	State         string  `json:"state"`
	SchemaVersion *string `json:"schema_version"`
	Evidence      string  `json:"evidence"`
}

type Signal struct {
	Name      string `json:"name"`
	UpdatedAt string `json:"updated_at"`
	State     string `json:"state"`
}

type ClaimedReference struct {
	Role string `json:"role"`
	Path string `json:"path"`
}

type Progress struct {
	Summary    string  `json:"summary"`
	DeadlineAt *string `json:"deadline_at"`
}

type receiptDocument struct {
	SchemaVersion string              `json:"schema_version"`
	ApplicationID string              `json:"application_id"`
	Revision      string              `json:"revision"`
	Phase         string              `json:"phase"`
	PID           int                 `json:"pid"`
	PIDStartedAt  string              `json:"pid_started_at"`
	UpdatedAt     string              `json:"updated_at"`
	PhaseSince    string              `json:"phase_since"`
	ExitReason    string              `json:"exit_reason"`
	Progress      *progressDocument   `json:"progress"`
	Signals       []signalDocument    `json:"signals"`
	References    []referenceDocument `json:"references"`
}

type progressDocument struct {
	Summary    string `json:"summary"`
	DeadlineAt string `json:"deadline_at"`
}

type signalDocument struct {
	Name      string `json:"name"`
	UpdatedAt string `json:"updated_at"`
}

type referenceDocument struct {
	Role string `json:"role"`
	Path string `json:"path"`
}

// Evaluate reads at most one bounded receipt and checks its pid against the
// kernel. lookup nil uses procfact.Lookup.
func Evaluate(spec Spec, now time.Time, lookup procfact.Inspector) Result {
	if lookup == nil {
		lookup = procfact.Lookup
	}
	now = now.UTC()
	result := Result{
		Configured:        true,
		Verdict:           "indeterminate",
		Signals:           []Signal{},
		ClaimedReferences: []ClaimedReference{},
		Freshness:         Freshness{MaxAgeSeconds: int(spec.MaxAge / time.Second), State: "unavailable", Evidence: "receipt freshness was not established"},
		Process:           Process{Liveness: "unavailable", Evidence: "application pid was not established"},
		Receipt:           Receipt{Path: spec.ReceiptPath, State: "indeterminate", Evidence: "receipt was not read"},
		ApplicationID:     Comparison{State: "unavailable", Evidence: "application identity was not established"},
		Revision:          Comparison{State: "not_configured", Evidence: "application revision expectation was not configured"},
	}
	if spec.ExpectedApplicationID != "" {
		result.ApplicationID.Expected = stringPointer(spec.ExpectedApplicationID)
	} else {
		result.ApplicationID.State = "not_configured"
		result.ApplicationID.Evidence = "application identity expectation was not configured"
	}
	if spec.ExpectedRevision != "" {
		result.Revision.Expected = stringPointer(spec.ExpectedRevision)
		result.Revision.State = "unavailable"
		result.Revision.Evidence = "application revision was not established"
	}
	body, failure := readReceipt(spec.ReceiptPath)
	if failure != nil {
		result.Receipt.State = failure.State
		result.Receipt.Evidence = failure.Evidence
		result.Verdict = failure.State
		return result
	}
	var document receiptDocument
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&document); err != nil || decoder.Decode(&struct{}{}) != io.EOF {
		return malformed(result, "receipt JSON is malformed or contains unknown fields")
	}
	if document.SchemaVersion != SchemaVersion {
		return malformed(result, "receipt schema_version is not "+SchemaVersion)
	}
	version := document.SchemaVersion
	result.Receipt.SchemaVersion = &version
	result.Receipt.State = "present"
	result.Receipt.Evidence = "application-owned " + SchemaName + " receipt read without executing it"
	if !token(document.ApplicationID) || !validPhase(document.Phase) || document.PID <= 1 {
		return malformed(result, "receipt application_id, phase, or pid is outside the contract")
	}
	started, startedOK := parseTime(document.PIDStartedAt)
	updated, updatedOK := parseTime(document.UpdatedAt)
	if !startedOK || !updatedOK {
		return malformed(result, "receipt pid_started_at and updated_at must be UTC RFC3339 timestamps")
	}
	if document.Revision != "" && !token(document.Revision) {
		return malformed(result, "receipt revision is outside the token contract")
	}
	if document.PhaseSince != "" {
		if _, ok := parseTime(document.PhaseSince); !ok {
			return malformed(result, "receipt phase_since must be a UTC RFC3339 timestamp")
		}
		result.PhaseSince = stringPointer(document.PhaseSince)
	}
	if document.ExitReason != "" {
		if !reason(document.ExitReason) {
			return malformed(result, "receipt exit_reason is outside the non-secret text contract")
		}
		result.ExitReason = stringPointer(document.ExitReason)
	}
	progress, progressErr := projectProgress(document.Progress)
	if progressErr != nil {
		return malformed(result, progressErr.Error())
	}
	result.Progress = progress
	signals, signalErr := projectSignals(document.Signals, now, spec.MaxAge)
	if signalErr != nil {
		return malformed(result, signalErr.Error())
	}
	result.Signals = signals
	claimed, claimErr := projectReferences(document.References)
	if claimErr != nil {
		return malformed(result, claimErr.Error())
	}
	result.ClaimedReferences = claimed
	phase := document.Phase
	result.Phase = &phase
	result.ApplicationID = compareToken(spec.ExpectedApplicationID, document.ApplicationID, "application identity")
	result.Revision = compareToken(spec.ExpectedRevision, document.Revision, "application revision")
	pid := document.PID
	result.Process.PID = &pid
	startedText := started.UTC().Format(time.RFC3339Nano)
	result.Process.PIDStartedAt = &startedText
	result.Freshness = freshness(updated, now, spec.MaxAge, signals)
	fact, lookErr := lookup(document.PID)
	switch {
	case lookErr != nil:
		result.Process.Liveness = "indeterminate"
		result.Process.Evidence = "kernel process identity could not be read"
	case !fact.Alive:
		result.Process.Liveness = "dead"
		result.Process.Evidence = "receipt pid is not alive"
	case !fact.StartKnown:
		result.Process.Liveness = "indeterminate"
		result.Process.Evidence = "receipt pid is alive but its kernel start time is unavailable"
	case fact.StartedAt.UTC().Sub(started) > StartTolerance || started.Sub(fact.StartedAt.UTC()) > StartTolerance:
		result.Process.Liveness = "reused"
		result.Process.Evidence = "receipt pid is alive with a different kernel start time"
	default:
		result.Process.Liveness = "alive"
		result.Process.Evidence = "receipt pid is alive and its kernel start time matches"
	}
	result.Verdict = verdict(phase, result)
	result.Ready = result.Verdict == "ready"
	return result
}

func verdict(phase string, result Result) string {
	if result.Freshness.State == "indeterminate" || result.Process.Liveness == "indeterminate" {
		return "indeterminate"
	}
	if result.Freshness.State == "stale" || result.Process.Liveness == "reused" {
		return "stale"
	}
	// A dead pid still saying it is active is stale evidence. A fresh stopped
	// receipt whose pid has exited is the stopped claim, not a healthy process.
	if result.Process.Liveness == "dead" && phase != "stopped" {
		return "stale"
	}
	if result.ApplicationID.State == "mismatch" || result.Revision.State == "mismatch" {
		return "mismatch"
	}
	if result.ApplicationID.State == "unavailable" || result.Revision.State == "unavailable" {
		return "indeterminate"
	}
	return phase
}

func freshness(updated, now time.Time, maxAge time.Duration, signals []Signal) Freshness {
	out := Freshness{MaxAgeSeconds: int(maxAge / time.Second)}
	text := updated.UTC().Format(time.RFC3339Nano)
	out.UpdatedAt = &text
	delta := now.Sub(updated)
	if delta < -FutureSkew {
		out.State = "indeterminate"
		out.Evidence = "receipt updated_at is in the future"
		return out
	}
	if delta < 0 {
		delta = 0
	}
	age := int(delta / time.Second)
	out.AgeSeconds = &age
	if delta > maxAge {
		out.State = "stale"
		out.Evidence = "receipt updated_at is older than the prescribed maximum age"
		return out
	}
	var staleSignal string
	for _, signal := range signals {
		if signal.State == "indeterminate" {
			out.State = "indeterminate"
			out.Evidence = "receipt signal " + signal.Name + " timestamp could not be trusted"
			return out
		}
		if signal.State == "stale" && staleSignal == "" {
			staleSignal = signal.Name
		}
	}
	if staleSignal != "" {
		out.State = "stale"
		out.Evidence = "receipt signal " + staleSignal + " is older than the prescribed maximum age"
		return out
	}
	out.State = "fresh"
	out.Evidence = "receipt updated_at and signals are within the prescribed maximum age"
	return out
}

func compareToken(expected, observed, kind string) Comparison {
	result := Comparison{}
	if observed != "" {
		result.Observed = stringPointer(observed)
	}
	if expected == "" {
		result.State = "not_configured"
		result.Evidence = kind + " expectation was not configured"
		return result
	}
	result.Expected = stringPointer(expected)
	if observed == "" {
		result.State = "unavailable"
		result.Evidence = kind + " was not present in the receipt"
		return result
	}
	if observed == expected {
		result.State = "match"
		result.Evidence = kind + " matched the prescribed expectation"
		return result
	}
	result.State = "mismatch"
	result.Evidence = kind + " did not match the prescribed expectation"
	return result
}

func projectSignals(signals []signalDocument, now time.Time, maxAge time.Duration) ([]Signal, error) {
	if len(signals) > maxSignals {
		return nil, errors.New("receipt has too many signals")
	}
	out := make([]Signal, 0, len(signals))
	seen := map[string]bool{}
	for _, signal := range signals {
		if !token(signal.Name) || seen[signal.Name] {
			return nil, errors.New("receipt signal name is invalid or duplicated")
		}
		seen[signal.Name] = true
		updated, ok := parseTime(signal.UpdatedAt)
		if !ok {
			return nil, errors.New("receipt signal updated_at must be a UTC RFC3339 timestamp")
		}
		state := "fresh"
		delta := now.Sub(updated)
		if delta < -FutureSkew {
			state = "indeterminate"
		} else if delta > maxAge {
			state = "stale"
		}
		out = append(out, Signal{Name: signal.Name, UpdatedAt: updated.UTC().Format(time.RFC3339Nano), State: state})
	}
	return out, nil
}

func projectReferences(references []referenceDocument) ([]ClaimedReference, error) {
	if len(references) > maxReferences {
		return nil, errors.New("receipt has too many references")
	}
	out := make([]ClaimedReference, 0, len(references))
	for _, reference := range references {
		switch reference.Role {
		case "log", "heartbeat", "state", "receipt":
		default:
			return nil, errors.New("receipt reference role is invalid")
		}
		if err := ValidateDataPath(reference.Path); err != nil {
			return nil, errors.New("receipt reference path is not an absolute data path")
		}
		out = append(out, ClaimedReference(reference))
	}
	return out, nil
}

func projectProgress(progress *progressDocument) (*Progress, error) {
	if progress == nil {
		return nil, nil
	}
	if !reason(progress.Summary) {
		return nil, errors.New("receipt progress summary is outside the non-secret text contract")
	}
	out := &Progress{Summary: progress.Summary}
	if progress.DeadlineAt != "" {
		if _, ok := parseTime(progress.DeadlineAt); !ok {
			return nil, errors.New("receipt progress deadline_at must be a UTC RFC3339 timestamp")
		}
		out.DeadlineAt = stringPointer(progress.DeadlineAt)
	}
	return out, nil
}

func malformed(result Result, evidence string) Result {
	result.Receipt.State = "malformed"
	result.Receipt.Evidence = evidence
	result.Verdict = "malformed"
	result.Ready = false
	result.Phase = nil
	return result
}

type readFailure struct {
	State    string
	Evidence string
}

func readReceipt(path string) ([]byte, *readFailure) {
	if err := ValidateDataPath(path); err != nil {
		return nil, &readFailure{State: "malformed", Evidence: "receipt path is not an absolute data path"}
	}
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, &readFailure{State: "missing", Evidence: "receipt file is absent"}
		}
		return nil, &readFailure{State: "indeterminate", Evidence: "receipt path could not be inspected"}
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, &readFailure{State: "malformed", Evidence: "receipt path final component is a symlink"}
	}
	if !info.Mode().IsRegular() {
		return nil, &readFailure{State: "malformed", Evidence: "receipt path is not a regular file"}
	}
	if info.Size() > MaxReceiptBytes {
		return nil, &readFailure{State: "malformed", Evidence: "receipt file exceeds the bounded read"}
	}
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		switch {
		case errors.Is(err, syscall.ENOENT):
			return nil, &readFailure{State: "missing", Evidence: "receipt file is absent"}
		case errors.Is(err, syscall.ELOOP):
			return nil, &readFailure{State: "malformed", Evidence: "receipt path final component is a symlink"}
		default:
			return nil, &readFailure{State: "indeterminate", Evidence: "receipt file could not be read"}
		}
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return nil, &readFailure{State: "indeterminate", Evidence: "receipt file identity could not be checked"}
	}
	if !opened.Mode().IsRegular() || opened.Size() > MaxReceiptBytes {
		return nil, &readFailure{State: "malformed", Evidence: "receipt path is not a bounded regular file"}
	}
	body, err := io.ReadAll(io.LimitReader(file, MaxReceiptBytes+1))
	if err != nil {
		return nil, &readFailure{State: "indeterminate", Evidence: "receipt file could not be read"}
	}
	if len(body) > MaxReceiptBytes {
		return nil, &readFailure{State: "malformed", Evidence: "receipt file exceeds the bounded read"}
	}
	return body, nil
}

// ValidateDataPath accepts one absolute path with no control characters and no
// "." or ".." segments. It does not resolve symlinks.
func ValidateDataPath(path string) error {
	if path == "" || len(path) > maxPathLength || strings.Contains(path, "\x00") || !strings.HasPrefix(path, "/") || strings.HasSuffix(path, "/") {
		return errors.New("path must be absolute and must not end with a slash")
	}
	for _, r := range path {
		if r < 0x20 || r == 0x7f {
			return errors.New("path contains a control character")
		}
	}
	if path != cleanPreserve(path) {
		return fmt.Errorf("path %s is not in canonical form", path)
	}
	return nil
}

func cleanPreserve(path string) string {
	if path == "/" {
		return path
	}
	return strings.TrimSuffix(unixClean(path), "/")
}

func unixClean(path string) string {
	parts := strings.Split(path, "/")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		switch part {
		case "", ".":
			continue
		case "..":
			return path + "/.."
		default:
			out = append(out, part)
		}
	}
	return "/" + strings.Join(out, "/")
}

func parseTime(value string) (time.Time, bool) {
	if !strings.HasSuffix(value, "Z") {
		return time.Time{}, false
	}
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}, false
	}
	return parsed.UTC(), true
}

func validPhase(value string) bool {
	switch value {
	case "starting", "maintenance", "ready", "degraded", "stopped":
		return true
	default:
		return false
	}
}

func token(value string) bool {
	if value == "" || len(value) > maxTokenLength || strings.TrimSpace(value) != value {
		return false
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func reason(value string) bool {
	if value == "" || len(value) > maxReasonLength || strings.TrimSpace(value) != value {
		return false
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func stringPointer(value string) *string { return &value }
