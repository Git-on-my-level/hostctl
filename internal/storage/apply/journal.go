package apply

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/canonical"
	storageplan "github.com/Git-on-my-level/hostctl/internal/storage/plan"
)

// The write-ahead operational journal of SPEC section 6.
//
// The journal is NOT desired state, and it is not a log. It exists to answer one
// question after a crash: "did this exact destructive syscall run?" -- and to
// answer it conservatively. Before the syscall, a `started` record is durably
// written; after it, an outcome record. A started record with no outcome replays
// as `uncertain`, never as applied, and is resolved only by re-checking the
// exact target.
//
// Everything about the format follows from wanting that answer to survive a
// power cut mid-write: one canonical JSON object per line, appended with
// O_APPEND, fsynced after each record, and a replay that tolerates a torn final
// line rather than refusing to read the file that exists precisely because
// something went wrong.

// JournalSchemaVersion is the record schema version. It appears in every record
// so a replay can refuse a journal it does not understand rather than guess.
const JournalSchemaVersion = "1.0"

// Record kinds.
const (
	// KindStarted is written before the destructive syscall.
	KindStarted = "started"
	// KindOutcome is written after it, with the result and measured bytes.
	KindOutcome = "outcome"
)

// Record is one journal line. The shape is closed: apply-journal.schema.json
// pins it, and unknown members are rejected on replay.
type Record struct {
	SchemaVersion string `json:"schema_version"`
	// PlanDigest binds every record to the exact plan that authorised it. A
	// journal carrying two plan digests is a journal from two runs.
	PlanDigest string `json:"plan_digest"`
	// ActionIndex is the action's position in the plan's frozen action list,
	// and ActionDigest is the digest of the action itself. Both are recorded
	// because the index alone is meaningless against a different plan and the
	// digest alone cannot be ordered.
	ActionIndex  int    `json:"action_index"`
	ActionDigest string `json:"action_digest"`
	Path         string `json:"path"`
	Kind         string `json:"kind"`
	// Result is null on a started record and set on an outcome record.
	Result *string `json:"result"`
	// MeasuredBytes is what this action actually reclaimed, measured, not the
	// planned size. Zero on a started record.
	MeasuredBytes int64 `json:"measured_bytes"`
	// Detail carries the gate reason or the failure message.
	Detail string `json:"detail"`
	// RecordedAt is a UTC RFC 3339 timestamp.
	RecordedAt string `json:"recorded_at"`
}

// ActionDigest digests one plan action with the shared canonicalization rule, so
// a journal entry names an action by content and not only by position.
func ActionDigest(action storageplan.Action) (string, error) {
	return canonical.Digest(action)
}

// StartedRecord builds the record written before a destructive syscall.
func StartedRecord(planDigest string, index int, action storageplan.Action, now time.Time) (Record, error) {
	digest, err := ActionDigest(action)
	if err != nil {
		return Record{}, fmt.Errorf("digest action %d: %w", index, err)
	}
	return Record{
		SchemaVersion: JournalSchemaVersion, PlanDigest: planDigest,
		ActionIndex: index, ActionDigest: digest, Path: action.Path,
		Kind: KindStarted, RecordedAt: utcStamp(now),
	}, nil
}

// OutcomeRecord builds the record written after it.
func OutcomeRecord(planDigest string, index int, action storageplan.Action, result Result, measuredBytes int64, detail string, now time.Time) (Record, error) {
	digest, err := ActionDigest(action)
	if err != nil {
		return Record{}, fmt.Errorf("digest action %d: %w", index, err)
	}
	value := string(result)
	return Record{
		SchemaVersion: JournalSchemaVersion, PlanDigest: planDigest,
		ActionIndex: index, ActionDigest: digest, Path: action.Path,
		Kind: KindOutcome, Result: &value, MeasuredBytes: measuredBytes,
		Detail: detail, RecordedAt: utcStamp(now),
	}, nil
}

// Validate checks a record is internally coherent. Replay applies it to every
// record it reads, so a hand-edited or foreign journal cannot be replayed as if
// hostctl had written it.
func (r Record) Validate() error {
	if r.SchemaVersion != JournalSchemaVersion {
		return fmt.Errorf("journal schema_version %q is not the supported %q", r.SchemaVersion, JournalSchemaVersion)
	}
	if r.PlanDigest == "" || !strings.HasPrefix(r.PlanDigest, "sha256:") {
		return fmt.Errorf("journal record has no plan digest")
	}
	if r.ActionDigest == "" || !strings.HasPrefix(r.ActionDigest, "sha256:") {
		return fmt.Errorf("journal record has no action digest")
	}
	if r.ActionIndex < 0 {
		return fmt.Errorf("journal record has a negative action index")
	}
	if r.Path == "" {
		return fmt.Errorf("journal record names no path")
	}
	if _, err := parseUTC(r.RecordedAt); err != nil {
		return fmt.Errorf("journal record time %q is not a UTC RFC 3339 timestamp", r.RecordedAt)
	}
	switch r.Kind {
	case KindStarted:
		if r.Result != nil {
			return fmt.Errorf("started record carries a result")
		}
		if r.MeasuredBytes != 0 {
			return fmt.Errorf("started record carries measured bytes")
		}
	case KindOutcome:
		if r.Result == nil {
			return fmt.Errorf("outcome record carries no result")
		}
		switch Result(*r.Result) {
		case ResultApplied, ResultAlreadyAbsent, ResultSkippedGate, ResultSkippedInUse, ResultUncertain, ResultFailed:
		default:
			return fmt.Errorf("outcome record result %q is not a known result", *r.Result)
		}
		if r.MeasuredBytes < 0 {
			return fmt.Errorf("outcome record measured bytes is negative")
		}
	default:
		return fmt.Errorf("journal record kind %q is not %q or %q", r.Kind, KindStarted, KindOutcome)
	}
	return nil
}

// Journal is the append-only writer. Every Append is durable before it returns:
// a write or sync failure is returned as an error, and SPEC section 6 makes that
// error blocking -- the caller MUST NOT perform the destructive syscall it was
// about to record. An undurable journal makes every later recovery a guess.
type Journal struct {
	file *os.File
	path string
	// sync is indirected so a test can inject the failure that matters most and
	// is otherwise nearly impossible to provoke.
	sync func(*os.File) error
}

// ErrJournalInodeInsecure reports a journal file that is not owner-only. The
// journal names every path apply is about to touch, so a group- or
// world-readable one is an information leak and a group-writable one is a way to
// make a later recovery believe an action already happened.
var ErrJournalInodeInsecure = errors.New("journal inode is not owner-only")

// OpenJournal opens (creating if needed) an owner-only append-only journal.
func OpenJournal(path string) (*Journal, error) {
	fd, err := syscall.Open(path, syscall.O_WRONLY|syscall.O_CREAT|syscall.O_APPEND|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open apply journal %s: %w", path, err)
	}
	file := os.NewFile(uintptr(fd), path)
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("stat apply journal %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		_ = file.Close()
		return nil, fmt.Errorf("apply journal %s is not a regular file", path)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if info.Mode().Perm()&^fs.FileMode(0o600) != 0 || !ok || int(st.Uid) != os.Geteuid() {
		_ = file.Close()
		return nil, fmt.Errorf("apply journal %s has mode %#o: %w", path, info.Mode().Perm(), ErrJournalInodeInsecure)
	}
	return &Journal{file: file, path: path, sync: (*os.File).Sync}, nil
}

// Path returns the journal's path.
func (j *Journal) Path() string { return j.path }

// Append writes one record durably. The record is serialized with the shared
// canonical rule, so two hosts replaying the same journal read the same bytes,
// and a record's own digest is reproducible.
//
// A returned error is blocking. There is no "best effort" mode: an action whose
// started record did not reach stable storage must not be attempted.
func (j *Journal) Append(record Record) error {
	if j == nil || j.file == nil {
		return fmt.Errorf("apply journal is not open")
	}
	if err := record.Validate(); err != nil {
		return fmt.Errorf("refusing to journal an invalid record: %w", err)
	}
	data, err := canonical.Bytes(record)
	if err != nil {
		return fmt.Errorf("canonicalize journal record: %w", err)
	}
	if _, err := j.file.Write(append(data, '\n')); err != nil {
		return fmt.Errorf("write journal record: %w", err)
	}
	if err := j.sync(j.file); err != nil {
		return fmt.Errorf("sync journal record: %w", err)
	}
	return nil
}

// Close syncs and closes the journal.
func (j *Journal) Close() error {
	if j == nil || j.file == nil {
		return nil
	}
	syncErr := j.sync(j.file)
	closeErr := j.file.Close()
	j.file = nil
	if syncErr != nil {
		return fmt.Errorf("sync journal: %w", syncErr)
	}
	return closeErr
}

// ActionState is what a replay concluded about one action.
type ActionState struct {
	Index         int    `json:"index"`
	Path          string `json:"path"`
	ActionDigest  string `json:"action_digest"`
	Result        Result `json:"result"`
	MeasuredBytes int64  `json:"measured_bytes"`
	Detail        string `json:"detail"`
}

// Replay is the reconstruction of a run from its journal.
type Replay struct {
	// PlanDigest is the plan every record in this journal names.
	PlanDigest string
	// Records are the intact records, in file order.
	Records []Record
	// Actions is the per-action conclusion, ordered by action index.
	Actions []ActionState
	// TornFinalRecord is true when the file ends in a partial record: the
	// expected signature of a crash during the very write that the journal
	// exists to survive. The affected action stays uncertain.
	TornFinalRecord bool
	// TornTail is the partial text, kept verbatim for diagnosis.
	TornTail string
}

// Uncertain returns the actions that must be resolved by re-checking their exact
// target before anything else happens.
func (r Replay) Uncertain() []ActionState {
	var out []ActionState
	for _, action := range r.Actions {
		if action.Result == ResultUncertain {
			out = append(out, action)
		}
	}
	return out
}

// ReplayJournal reads a journal and classifies every action it mentions.
//
// The one rule that matters: a `started` record with no matching outcome is
// ResultUncertain. Not applied, not failed. The process died between recording
// the intent and recording what happened, so the only honest statement is that
// nobody knows, and the only way to find out is to look at the exact target
// again.
//
// A truncated final line is tolerated, because the crash this journal exists to
// survive can land in the middle of a write. Truncation anywhere else is
// corruption and fails closed.
func ReplayJournal(path string) (Replay, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return Replay{}, fmt.Errorf("open apply journal %s: %w", path, err)
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return Replay{}, fmt.Errorf("stat apply journal %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return Replay{}, fmt.Errorf("apply journal %s is not a regular file", path)
	}

	var replay Replay
	states := map[int]*ActionState{}
	reader := bufio.NewReader(file)
	line := 0
	for {
		text, readErr := reader.ReadString('\n')
		complete := strings.HasSuffix(text, "\n")
		text = strings.TrimSuffix(text, "\n")
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return replay, fmt.Errorf("read apply journal %s: %w", path, readErr)
		}
		if !complete && strings.TrimSpace(text) != "" {
			// A final line with no terminating newline is a torn write.
			replay.TornFinalRecord, replay.TornTail = true, text
			break
		}
		if readErr != nil {
			break
		}
		line++
		if strings.TrimSpace(text) == "" {
			continue
		}
		var record Record
		decoder := json.NewDecoder(strings.NewReader(text))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&record); err != nil {
			return replay, fmt.Errorf("apply journal %s line %d is corrupt: %w", path, line, err)
		}
		if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
			return replay, fmt.Errorf("apply journal %s line %d has trailing data", path, line)
		}
		if err := record.Validate(); err != nil {
			return replay, fmt.Errorf("apply journal %s line %d: %w", path, line, err)
		}
		if replay.PlanDigest == "" {
			replay.PlanDigest = record.PlanDigest
		} else if record.PlanDigest != replay.PlanDigest {
			return replay, fmt.Errorf("apply journal %s line %d names plan %s, the journal names %s", path, line, record.PlanDigest, replay.PlanDigest)
		}
		replay.Records = append(replay.Records, record)
		state, known := states[record.ActionIndex]
		if !known {
			state = &ActionState{Index: record.ActionIndex, Path: record.Path, ActionDigest: record.ActionDigest}
			states[record.ActionIndex] = state
		}
		if state.ActionDigest != record.ActionDigest {
			return replay, fmt.Errorf("apply journal %s line %d gives action %d a second identity %s", path, line, record.ActionIndex, record.ActionDigest)
		}
		switch record.Kind {
		case KindStarted:
			// Started, outcome unknown until proven otherwise.
			state.Result = ResultUncertain
			state.Detail = "started with no recorded outcome"
		case KindOutcome:
			state.Result = Result(*record.Result)
			state.MeasuredBytes = record.MeasuredBytes
			state.Detail = record.Detail
		}
	}
	for _, state := range states {
		replay.Actions = append(replay.Actions, *state)
	}
	sort.Slice(replay.Actions, func(i, j int) bool { return replay.Actions[i].Index < replay.Actions[j].Index })
	return replay, nil
}

func utcStamp(now time.Time) string { return now.UTC().Truncate(time.Second).Format(time.RFC3339) }
