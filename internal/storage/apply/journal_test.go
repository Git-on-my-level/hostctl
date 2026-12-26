package apply

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/canonical"
	"github.com/Git-on-my-level/hostctl/internal/schema"
	storageplan "github.com/Git-on-my-level/hostctl/internal/storage/plan"
)

const testPlanDigest = "sha256:77cc7094a1698564951d79ca618c8ec95a5fd44aa008fe57aa13faf8a19d3fdb"

func journalPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "apply.journal")
}

// TestJournalRoundTripsARun writes the record sequence a complete run produces
// and replays it, proving the replay reconstructs every outcome and the measured
// bytes that go with it.
func TestJournalRoundTripsARun(t *testing.T) {
	path := journalPath(t)
	journal, err := OpenJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 8, 19, 12, 15, 0, 0, time.UTC)
	actions := []storageplan.Action{plannedFile(), plannedDirectory()}
	for index, action := range actions {
		started, err := StartedRecord(testPlanDigest, index, action, now)
		if err != nil {
			t.Fatal(err)
		}
		if err := journal.Append(started); err != nil {
			t.Fatal(err)
		}
		outcome, err := OutcomeRecord(testPlanDigest, index, action, ResultApplied, int64(7*(index+1)), "removed", now.Add(time.Second))
		if err != nil {
			t.Fatal(err)
		}
		if err := journal.Append(outcome); err != nil {
			t.Fatal(err)
		}
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("journal mode is %#o, want 0600: it names every path apply is about to touch", info.Mode().Perm())
	}

	replay, err := ReplayJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	if replay.TornFinalRecord {
		t.Fatal("a cleanly closed journal was replayed as torn")
	}
	if replay.PlanDigest != testPlanDigest {
		t.Fatalf("replay plan digest=%q", replay.PlanDigest)
	}
	if len(replay.Records) != 4 || len(replay.Actions) != 2 {
		t.Fatalf("replay read %d records and %d actions", len(replay.Records), len(replay.Actions))
	}
	for index, action := range replay.Actions {
		if action.Index != index {
			t.Fatalf("actions are not in index order: %+v", replay.Actions)
		}
		if action.Result != ResultApplied {
			t.Fatalf("action %d replayed as %q", index, action.Result)
		}
		if action.MeasuredBytes != int64(7*(index+1)) {
			t.Fatalf("action %d measured %d bytes", index, action.MeasuredBytes)
		}
		digest, err := ActionDigest(actions[index])
		if err != nil {
			t.Fatal(err)
		}
		if action.ActionDigest != digest {
			t.Fatalf("action %d is journalled as %s, want %s", index, action.ActionDigest, digest)
		}
	}
	if len(replay.Uncertain()) != 0 {
		t.Fatalf("a complete run left uncertain actions: %+v", replay.Uncertain())
	}
}

// TestStartedWithoutOutcomeReplaysAsUncertain is the recovery rule of SPEC
// section 6. The process died between recording the intent and recording what
// happened; the only honest reading is "nobody knows", and the only resolution
// is the exact-target re-check.
func TestStartedWithoutOutcomeReplaysAsUncertain(t *testing.T) {
	path := journalPath(t)
	journal, err := OpenJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 8, 19, 12, 15, 0, 0, time.UTC)

	done, err := StartedRecord(testPlanDigest, 0, plannedFile(), now)
	if err != nil {
		t.Fatal(err)
	}
	if err := journal.Append(done); err != nil {
		t.Fatal(err)
	}
	outcome, err := OutcomeRecord(testPlanDigest, 0, plannedFile(), ResultApplied, 7, "removed", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := journal.Append(outcome); err != nil {
		t.Fatal(err)
	}
	// The second action started and the process never came back.
	interrupted, err := StartedRecord(testPlanDigest, 1, plannedDirectory(), now)
	if err != nil {
		t.Fatal(err)
	}
	if err := journal.Append(interrupted); err != nil {
		t.Fatal(err)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}

	replay, err := ReplayJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := replay.Actions[0].Result; got != ResultApplied {
		t.Fatalf("completed action replayed as %q", got)
	}
	if got := replay.Actions[1].Result; got != ResultUncertain {
		t.Fatalf("interrupted action replayed as %q; a started action with no outcome is never assumed applied", got)
	}
	uncertain := replay.Uncertain()
	if len(uncertain) != 1 || uncertain[0].Index != 1 || uncertain[0].Path != plannedDirectory().Path {
		t.Fatalf("uncertain set=%+v", uncertain)
	}
}

// TestTornFinalRecordIsToleratedNotFatal: the crash the journal exists to
// survive can land mid-write, so a truncated final line must leave the affected
// action uncertain rather than making the whole journal unreadable. A journal
// that cannot be read after a crash is worth nothing.
func TestTornFinalRecordIsToleratedNotFatal(t *testing.T) {
	path := journalPath(t)
	journal, err := OpenJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 8, 19, 12, 15, 0, 0, time.UTC)
	started, err := StartedRecord(testPlanDigest, 0, plannedFile(), now)
	if err != nil {
		t.Fatal(err)
	}
	if err := journal.Append(started); err != nil {
		t.Fatal(err)
	}
	outcome, err := OutcomeRecord(testPlanDigest, 0, plannedFile(), ResultApplied, 7, "removed", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := journal.Append(outcome); err != nil {
		t.Fatal(err)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}

	// Cut the file in the middle of its final (outcome) record.
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	firstLineEnd := strings.IndexByte(string(data), '\n') + 1
	torn := data[:firstLineEnd+len(data[firstLineEnd:])/2]
	if err := os.WriteFile(path, torn, 0o600); err != nil {
		t.Fatal(err)
	}

	replay, err := ReplayJournal(path)
	if err != nil {
		t.Fatalf("a torn final record made the journal unreadable: %v", err)
	}
	if !replay.TornFinalRecord {
		t.Fatal("the torn tail was not reported")
	}
	if replay.TornTail == "" {
		t.Fatal("the torn tail was not preserved for diagnosis")
	}
	if len(replay.Actions) != 1 || replay.Actions[0].Result != ResultUncertain {
		t.Fatalf("actions after a torn outcome=%+v; the action must stay uncertain", replay.Actions)
	}
}

// TestCorruptRecordMidJournalFailsClosed: tolerance is for the LAST line only.
// A garbled record in the middle cannot be a torn write, so it is corruption and
// the journal is refused rather than partially believed.
func TestCorruptRecordMidJournalFailsClosed(t *testing.T) {
	path := journalPath(t)
	journal, err := OpenJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 8, 19, 12, 15, 0, 0, time.UTC)
	for index, action := range []storageplan.Action{plannedFile(), plannedDirectory()} {
		record, err := StartedRecord(testPlanDigest, index, action, now)
		if err != nil {
			t.Fatal(err)
		}
		if err := journal.Append(record); err != nil {
			t.Fatal(err)
		}
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.SplitN(string(data), "\n", 2)
	if err := os.WriteFile(path, []byte("{not json\n"+lines[1]), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReplayJournal(path); err == nil {
		t.Fatal("a corrupt mid-journal record was replayed as if it were readable")
	}

	// Records naming a second plan are the same class of problem: a journal is
	// the record of one run against one approved plan.
	journal, err = OpenJournal(journalPath(t))
	if err != nil {
		t.Fatal(err)
	}
	mixed := journal.Path()
	first, err := StartedRecord(testPlanDigest, 0, plannedFile(), now)
	if err != nil {
		t.Fatal(err)
	}
	second, err := StartedRecord(strings.Replace(testPlanDigest, "77cc", "88dd", 1), 1, plannedDirectory(), now)
	if err != nil {
		t.Fatal(err)
	}
	if err := journal.Append(first); err != nil {
		t.Fatal(err)
	}
	if err := journal.Append(second); err != nil {
		t.Fatal(err)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := ReplayJournal(mixed); err == nil {
		t.Fatal("a journal naming two plans was replayed as one run")
	}
}

// TestSyncFailureIsSurfaced is the gate that makes the journal a write-ahead log
// rather than a diary: if the record did not reach stable storage, Append must
// say so, because the caller is required to treat that as blocking and skip the
// destructive syscall it was about to make.
func TestSyncFailureIsSurfaced(t *testing.T) {
	path := journalPath(t)
	journal, err := OpenJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	failure := errors.New("simulated fsync failure")
	journal.sync = func(*os.File) error { return failure }

	record, err := StartedRecord(testPlanDigest, 0, plannedFile(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	err = journal.Append(record)
	if err == nil {
		t.Fatal("an unsynced record was reported as durably written")
	}
	if !errors.Is(err, failure) {
		t.Fatalf("sync failure was not surfaced to the caller: %v", err)
	}

	// A write failure must be equally blocking.
	journal.sync = (*os.File).Sync
	if err := journal.file.Close(); err != nil {
		t.Fatal(err)
	}
	if err := journal.Append(record); err == nil {
		t.Fatal("a failed write was reported as durably written")
	}
}

// TestJournalRefusesIncoherentRecords keeps the record shape closed from the
// writing side, so a malformed record can never be produced and then have to be
// interpreted on replay.
func TestJournalRefusesIncoherentRecords(t *testing.T) {
	now := time.Date(2026, 8, 19, 12, 15, 0, 0, time.UTC)
	valid, err := OutcomeRecord(testPlanDigest, 0, plannedFile(), ResultApplied, 7, "removed", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("a well-formed record was refused: %v", err)
	}

	applied := string(ResultApplied)
	cases := map[string]func(*Record){
		"unknown schema version": func(r *Record) { r.SchemaVersion = "9.9" },
		"no plan digest":         func(r *Record) { r.PlanDigest = "" },
		"unprefixed plan digest": func(r *Record) { r.PlanDigest = "77cc" },
		"no action digest":       func(r *Record) { r.ActionDigest = "" },
		"negative index":         func(r *Record) { r.ActionIndex = -1 },
		"no path":                func(r *Record) { r.Path = "" },
		"unknown kind":           func(r *Record) { r.Kind = "note" },
		"unknown result":         func(r *Record) { value := "probably"; r.Result = &value },
		"outcome with no result": func(r *Record) { r.Result = nil },
		"started with a result":  func(r *Record) { r.Kind = KindStarted },
		"negative bytes":         func(r *Record) { r.MeasuredBytes = -1 },
		"local timestamp":        func(r *Record) { r.RecordedAt = "2026-08-19T14:15:00+02:00" },
		"unparseable timestamp":  func(r *Record) { r.RecordedAt = "yesterday" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			record := valid
			record.Result = &applied
			mutate(&record)
			if err := record.Validate(); err == nil {
				t.Fatalf("an incoherent record was accepted: %+v", record)
			}
			path := journalPath(t)
			journal, err := OpenJournal(path)
			if err != nil {
				t.Fatal(err)
			}
			defer journal.Close()
			if err := journal.Append(record); err == nil {
				t.Fatal("an incoherent record was written to the journal")
			}
			written, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if len(written) != 0 {
				t.Fatalf("a refused record still reached the journal: %s", written)
			}
		})
	}
}

// TestJournalRefusesAnUntrustworthyInode: a journal anyone can write is a way to
// convince a later recovery that an action already happened.
func TestJournalRefusesAnUntrustworthyInode(t *testing.T) {
	path := journalPath(t)
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenJournal(path); !errors.Is(err, ErrJournalInodeInsecure) {
		t.Fatalf("group-readable journal gave err=%v, want ErrJournalInodeInsecure", err)
	}
}

// TestJournalAppendsRatherThanRewrites proves reopening an existing journal
// continues it. A recovery run that truncated the record of the run it is
// recovering from would erase the only evidence of what happened.
func TestJournalAppendsRatherThanRewrites(t *testing.T) {
	path := journalPath(t)
	now := time.Date(2026, 8, 19, 12, 15, 0, 0, time.UTC)
	for index := 0; index < 2; index++ {
		journal, err := OpenJournal(path)
		if err != nil {
			t.Fatal(err)
		}
		record, err := StartedRecord(testPlanDigest, index, actionAt(index), now)
		if err != nil {
			t.Fatal(err)
		}
		if err := journal.Append(record); err != nil {
			t.Fatal(err)
		}
		if err := journal.Close(); err != nil {
			t.Fatal(err)
		}
	}
	replay, err := ReplayJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(replay.Records) != 2 {
		t.Fatalf("reopening the journal did not append: %d records", len(replay.Records))
	}
}

func actionAt(index int) storageplan.Action {
	if index == 0 {
		return plannedFile()
	}
	action := plannedDirectory()
	action.Path = fmt.Sprintf("%s-%d", action.Path, index)
	return action
}

// TestJournalRecordsMatchTheBundledSchema closes the loop between the Go record
// type and apply-journal.schema.json. Two descriptions of the same shape that
// nothing compares will diverge; this makes the writer prove itself against the
// normative document on every run.
func TestJournalRecordsMatchTheBundledSchema(t *testing.T) {
	validator, err := schema.NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	if findings := validator.UnsupportedKeywords(); len(findings) != 0 {
		for _, finding := range findings {
			if strings.Contains(finding, "apply-journal") {
				t.Fatalf("apply-journal.schema.json uses a keyword the validator cannot assert: %s", finding)
			}
		}
	}
	now := time.Date(2026, 8, 19, 12, 15, 0, 0, time.UTC)
	started, err := StartedRecord(testPlanDigest, 0, plannedFile(), now)
	if err != nil {
		t.Fatal(err)
	}
	outcome, err := OutcomeRecord(testPlanDigest, 0, plannedFile(), ResultSkippedGate, 0, "inode replaced", now)
	if err != nil {
		t.Fatal(err)
	}
	for name, record := range map[string]Record{"started": started, "outcome": outcome} {
		data, err := canonical.Bytes(record)
		if err != nil {
			t.Fatal(err)
		}
		if violations := validator.ValidateJSON(journalSchemaID, data); len(violations) != 0 {
			t.Fatalf("%s record violates the bundled schema: %v\n%s", name, violations, data)
		}
	}

	// The schema must also reject what the writer refuses, or it is not the
	// normative document it claims to be.
	rejects := map[string]string{
		"started record carrying a result": `{"schema_version":"1.0","plan_digest":"` + testPlanDigest + `","action_index":0,"action_digest":"` + testPlanDigest + `","path":"/a","kind":"started","result":"applied","measured_bytes":0,"detail":"","recorded_at":"2026-08-19T12:15:00Z"}`,
		"outcome record with no result":    `{"schema_version":"1.0","plan_digest":"` + testPlanDigest + `","action_index":0,"action_digest":"` + testPlanDigest + `","path":"/a","kind":"outcome","result":null,"measured_bytes":0,"detail":"","recorded_at":"2026-08-19T12:15:00Z"}`,
		"unknown result":                   `{"schema_version":"1.0","plan_digest":"` + testPlanDigest + `","action_index":0,"action_digest":"` + testPlanDigest + `","path":"/a","kind":"outcome","result":"probably","measured_bytes":0,"detail":"","recorded_at":"2026-08-19T12:15:00Z"}`,
		"unknown member":                   `{"schema_version":"1.0","plan_digest":"` + testPlanDigest + `","action_index":0,"action_digest":"` + testPlanDigest + `","path":"/a","kind":"started","result":null,"measured_bytes":0,"detail":"","recorded_at":"2026-08-19T12:15:00Z","note":"x"}`,
		"relative path":                    `{"schema_version":"1.0","plan_digest":"` + testPlanDigest + `","action_index":0,"action_digest":"` + testPlanDigest + `","path":"a","kind":"started","result":null,"measured_bytes":0,"detail":"","recorded_at":"2026-08-19T12:15:00Z"}`,
		"local timestamp":                  `{"schema_version":"1.0","plan_digest":"` + testPlanDigest + `","action_index":0,"action_digest":"` + testPlanDigest + `","path":"/a","kind":"started","result":null,"measured_bytes":0,"detail":"","recorded_at":"2026-08-19T14:15:00+02:00"}`,
		"negative measured bytes":          `{"schema_version":"1.0","plan_digest":"` + testPlanDigest + `","action_index":0,"action_digest":"` + testPlanDigest + `","path":"/a","kind":"outcome","result":"applied","measured_bytes":-1,"detail":"","recorded_at":"2026-08-19T12:15:00Z"}`,
	}
	for name, document := range rejects {
		t.Run(name, func(t *testing.T) {
			if violations := validator.ValidateJSON(journalSchemaID, []byte(document)); len(violations) == 0 {
				t.Fatalf("the schema accepted a record the writer would refuse: %s", document)
			}
		})
	}
}

const journalSchemaID = "hostctl/apply-journal/1.0"

func TestJournalRefusesSymlinkAndTrailingJSONTokens(t *testing.T) {
	dir := t.TempDir()
	realPath := filepath.Join(dir, "real.journal")
	j, err := OpenJournal(realPath)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 8, 19, 12, 15, 0, 0, time.UTC)
	started, err := StartedRecord(testPlanDigest, 0, plannedFile(), now)
	if err != nil {
		t.Fatal(err)
	}
	if err := j.Append(started); err != nil {
		t.Fatal(err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}

	linkPath := filepath.Join(dir, "link.journal")
	if err := os.Symlink(realPath, linkPath); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenJournal(linkPath); err == nil {
		t.Fatal("OpenJournal followed symlink")
	}
	if _, err := ReplayJournal(linkPath); err == nil {
		t.Fatal("ReplayJournal followed symlink")
	}

	// Trailing JSON tokens on a journal line must fail closed.
	raw, err := os.ReadFile(realPath)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSuffix(string(raw), "\n")
	if err := os.WriteFile(realPath, []byte(line+" {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReplayJournal(realPath); err == nil {
		t.Fatal("ReplayJournal accepted trailing JSON tokens on a record line")
	}
}
