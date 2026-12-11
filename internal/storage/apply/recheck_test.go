package apply

import (
	"io/fs"
	"strings"
	"testing"
	"time"

	storageplan "github.com/Git-on-my-level/hostctl/internal/storage/plan"
)

func plannedFile() storageplan.Action {
	return storageplan.Action{
		Class: "cache", CandidateRoot: "/var/tmp/hostctl-cache/cache-a", Path: "/var/tmp/hostctl-cache/cache-a/leaf", Operation: "remove_file",
		FilesystemIdentity: "16777232", TargetIdentity: storageplan.Identity{Device: "16777232", Inode: "1001"},
		Metadata: storageplan.Metadata{Mode: 0o600, SizeBytes: 7, ModifiedAt: "2026-08-18T09:15:00Z"},
	}
}

func plannedDirectory() storageplan.Action {
	return storageplan.Action{
		Class: "cache", CandidateRoot: "/var/tmp/hostctl-cache/cache-a", Path: "/var/tmp/hostctl-cache/cache-a", Operation: "remove_directory",
		FilesystemIdentity: "16777232", TargetIdentity: storageplan.Identity{Device: "16777232", Inode: "1000"},
		Metadata: storageplan.Metadata{Mode: modeDir | 0o755, SizeBytes: 96, ModifiedAt: "2026-08-18T09:15:00Z"},
	}
}

func plannedSymlink() storageplan.Action {
	return storageplan.Action{
		Class: "cache", CandidateRoot: "/var/tmp/hostctl-cache/cache-a", Path: "/var/tmp/hostctl-cache/cache-a/link", Operation: "remove_file",
		FilesystemIdentity: "16777232", TargetIdentity: storageplan.Identity{Device: "16777232", Inode: "1002"},
		Metadata: storageplan.Metadata{Mode: modeSymlink | 0o777, SizeBytes: 7, ModifiedAt: "2026-08-18T09:15:00Z"},
	}
}

// TestRecheckClassification enumerates what can have happened to a path between
// planning and acting. Every row that is not an exact identity match must
// classify as already_absent or skipped_gate: SPEC section 6 says a target
// resolving to a different object is never a deletion, and this is where that
// promise is kept.
func TestRecheckClassification(t *testing.T) {
	cases := map[string]struct {
		action   storageplan.Action
		observed Observed
		want     Decision
	}{
		"exact planned file": {
			plannedFile(),
			Observed{Exists: true, Device: "16777232", Inode: "1001", Mode: 0o600},
			DecisionAct,
		},
		"exact planned directory": {
			plannedDirectory(),
			Observed{Exists: true, Device: "16777232", Inode: "1000", Mode: modeDir | 0o755},
			DecisionAct,
		},
		"exact planned symlink": {
			plannedSymlink(),
			Observed{Exists: true, Device: "16777232", Inode: "1002", Mode: modeSymlink | 0o777},
			DecisionAct,
		},
		"target already absent": {
			plannedFile(),
			Observed{Exists: false},
			DecisionAlreadyAbsent,
		},
		"inode replaced at the same path": {
			plannedFile(),
			Observed{Exists: true, Device: "16777232", Inode: "9999", Mode: 0o600},
			DecisionSkipGate,
		},
		"device changed under the path": {
			plannedFile(),
			Observed{Exists: true, Device: "16777240", Inode: "1001", Mode: 0o600},
			DecisionSkipGate,
		},
		"permission bits changed": {
			plannedFile(),
			Observed{Exists: true, Device: "16777232", Inode: "1001", Mode: 0o644},
			DecisionSkipGate,
		},
		"symlink where a file was planned": {
			plannedFile(),
			Observed{Exists: true, Device: "16777232", Inode: "1001", Mode: modeSymlink | 0o777},
			DecisionSkipGate,
		},
		"directory where a file was planned": {
			plannedFile(),
			Observed{Exists: true, Device: "16777232", Inode: "1001", Mode: modeDir | 0o600},
			DecisionSkipGate,
		},
		"file where a directory was planned": {
			plannedDirectory(),
			Observed{Exists: true, Device: "16777232", Inode: "1000", Mode: 0o755},
			DecisionSkipGate,
		},
		"symlink where a directory was planned": {
			plannedDirectory(),
			Observed{Exists: true, Device: "16777232", Inode: "1000", Mode: modeSymlink | 0o755},
			DecisionSkipGate,
		},
		"planned type disagrees with the operation": {
			// A plan whose metadata says directory but whose operation says
			// remove_file cannot be acted on even if the object matches the
			// metadata exactly.
			func() storageplan.Action {
				action := plannedFile()
				action.Metadata.Mode = modeDir | 0o755
				return action
			}(),
			Observed{Exists: true, Device: "16777232", Inode: "1001", Mode: modeDir | 0o755},
			DecisionSkipGate,
		},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			decision, reason := Recheck(testCase.action, testCase.observed)
			if decision != testCase.want {
				t.Fatalf("decision=%q want=%q (%s)", decision, testCase.want, reason)
			}
			if reason == "" {
				t.Fatal("re-check gave no reason; a skipped action that cannot say why is not a reportable refusal")
			}
			if decision != DecisionAlreadyAbsent && !strings.Contains(reason, testCase.action.Path) {
				t.Fatalf("reason %q does not name the exact path it is about", reason)
			}
		})
	}
}

// TestRecheckNeverDeletesOnAmbiguity is the property, stated as a property
// rather than as rows: for any observation that is not the exact planned
// identity, Recheck must not permit acting.
func TestRecheckNeverDeletesOnAmbiguity(t *testing.T) {
	action := plannedFile()
	for _, observed := range []Observed{
		{Exists: true, Device: "0", Inode: "1001", Mode: 0o600},
		{Exists: true, Device: "16777232", Inode: "0", Mode: 0o600},
		{Exists: true, Device: "", Inode: "", Mode: 0o600},
		{Exists: true, Device: "16777232", Inode: "1001", Mode: 0},
		{Exists: true, Device: "16777232", Inode: "1001", Mode: modeDevice | 0o600},
		{Exists: true, Device: "16777232", Inode: "1001", Mode: modeSocket | 0o600},
		{Exists: true, Device: "16777232", Inode: "1001", Mode: modeNamedPipe | 0o600},
	} {
		if decision, reason := Recheck(action, observed); decision == DecisionAct {
			t.Fatalf("acting was permitted on a non-matching object %+v: %s", observed, reason)
		}
	}
}

// TestDecisionResultsAreNeverOptimistic pins the mapping from decision to
// reported result. The dangerous cell is DecisionAct: an action decided but not
// carried out is uncertain, never applied.
func TestDecisionResultsAreNeverOptimistic(t *testing.T) {
	cases := map[Decision]Result{
		DecisionAlreadyAbsent: ResultAlreadyAbsent,
		DecisionSkipGate:      ResultSkippedGate,
		DecisionAct:           ResultUncertain,
		Decision("nonsense"):  ResultUncertain,
	}
	for decision, want := range cases {
		if got := decision.Result(); got != want {
			t.Fatalf("decision %q maps to result %q, want %q", decision, got, want)
		}
	}
}

// TestObservedFromFileInfoUsesPlanEncoding proves the observation helper
// produces exactly the identity encoding the plan schema uses, so a comparison
// never fails on formatting.
func TestObservedFromFileInfoUsesPlanEncoding(t *testing.T) {
	info := stubFileInfo{mode: 0o600}
	observed := ObservedFromFileInfo(info, 16777232, 1001)
	if !observed.Exists || observed.Device != "16777232" || observed.Inode != "1001" || observed.Mode != 0o600 {
		t.Fatalf("observation=%+v does not use the plan's identity encoding", observed)
	}
	if decision, _ := Recheck(plannedFile(), observed); decision != DecisionAct {
		t.Fatalf("an observation of the exact planned target decided %q", decision)
	}
}

// Mode bit aliases, so a test row reads as the thing it is testing rather than
// as an fs.FileMode expression.
const (
	modeDir       = uint32(fs.ModeDir)
	modeSymlink   = uint32(fs.ModeSymlink)
	modeDevice    = uint32(fs.ModeDevice)
	modeSocket    = uint32(fs.ModeSocket)
	modeNamedPipe = uint32(fs.ModeNamedPipe)
)

// stubFileInfo is the minimum fs.FileInfo ObservedFromFileInfo reads.
type stubFileInfo struct {
	mode fs.FileMode
}

func (s stubFileInfo) Name() string       { return "stub" }
func (s stubFileInfo) Size() int64        { return 0 }
func (s stubFileInfo) Mode() fs.FileMode  { return s.mode }
func (s stubFileInfo) ModTime() time.Time { return time.Time{} }
func (s stubFileInfo) IsDir() bool        { return s.mode.IsDir() }
func (s stubFileInfo) Sys() any           { return nil }
