package incumbent

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"hostctl/internal/comparison"
)

// TestParsersAreRegistered pins the id list. These strings appear in recorded
// comparison bundles, so adding or renaming one is a schema change and has to
// be a deliberate edit here rather than a side effect elsewhere.
func TestParsersAreRegistered(t *testing.T) {
	want := []string{"git_count_objects_garbage", "macctl_cleanup_plan", "tier1_worktree_artifacts", "tier2_worktrees", "tier3_scratch_tmp", "tier4_dev_bundles"}
	if got := Parsers(); !reflect.DeepEqual(got, want) {
		t.Errorf("Parsers() = %v, want %v", got, want)
	}
}

func TestParseTier2Worktrees(t *testing.T) {
	stdout := "[tier2 DRY RUN] base=/Users/operator/workspace/base root=/Volumes/scratch/worktrees/project\n" +
		"Eligible worktrees: 2\n" +
		"  feature-a  /Volumes/scratch/worktrees/project/a\n" +
		"  (detached)  /Volumes/scratch/worktrees/project/b\n" +
		"Skipped: active=1, dirty-or-untracked=3, out-of-scope=2\n" +
		"DRY RUN ONLY - no Git state changed.\n" +
		"STATS\t0\t0\t0\t\t2\n"
	got, err := Parse(IDTier2Worktrees, "worktrees", []byte(stdout))
	if err != nil {
		t.Fatal(err)
	}
	want := comparison.CandidateSet{
		Class: "worktrees", MatchedCount: 6,
		MatchedCountBasis: "excluded 2 raw registry entries reported as out-of-scope; they do not belong to the declared root population",
		EligibleCount:     2,
		MatchedPaths: comparison.PathPopulation{
			Paths:      []string{"/Volumes/scratch/worktrees/project/a", "/Volumes/scratch/worktrees/project/b"},
			Truncation: "tier2 names eligible worktrees but not 4 matched worktrees withheld by in-scope gates",
			Basis:      "excluded 2 raw registry entries reported as out-of-scope; they do not belong to the declared root population",
		},
		EligiblePaths: comparison.PathPopulation{Paths: []string{"/Volumes/scratch/worktrees/project/a", "/Volumes/scratch/worktrees/project/b"}, Complete: true},
		SkipReasons:   map[string]int{"active": 1, "dirty-or-untracked": 3, "out-of-scope": 2},
		Notes:         []string{"excluded 2 raw registry entries reported as out-of-scope; they do not belong to the declared root population"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("tier2 set = %#v, want %#v", got, want)
	}
}

func TestParseTier2WorktreesFailsClosed(t *testing.T) {
	header := "[tier2 DRY RUN] base=/Users/operator/workspace/base root=/Volumes/scratch/worktrees/project\n"
	tests := []struct {
		name, stdout, want string
	}{
		{name: "apply output", stdout: "[tier2 APPLY] base=/Users/operator/workspace/base root=/Volumes/scratch/worktrees/project\nEligible worktrees: 0\n", want: "DRY RUN"},
		{name: "outside root", stdout: header + "Eligible worktrees: 1\n  branch  /etc/passwd\n", want: "outside declared root"},
		{name: "contradictory stats", stdout: header + "Eligible worktrees: 0\nSTATS\t0\t0\t0\t\t1\n", want: "STATS reports 1 eligible"},
		{name: "mutation in dry run", stdout: header + "Eligible worktrees: 0\nSTATS\t1\t0\t0\tremoved\t0\n", want: "dry run must report zero removals"},
		{name: "base registry unavailable", stdout: header + "Eligible worktrees: 0\nSkipped: base-registry-error=1\n", want: "registry population was not observable"},
		{name: "tick deadline leaves unknown denominator", stdout: header + "Eligible worktrees: 0\nSkipped: tick-deadline=1\n", want: "unvisited registry entries have no count or path denominator"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := Parse(IDTier2Worktrees, "worktrees", []byte(test.stdout))
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want substring %q", err, test.want)
			}
		})
	}
}

// TestParseRealCaptures asserts the whole CandidateSet for each dry run
// actually captured from m4-air. The full struct is compared, not a field at a
// time, because the failure this package guards against is a plausible-looking
// set with one wrong number in it.
func TestParseRealCaptures(t *testing.T) {
	tests := []struct {
		name    string
		id      string
		fixture string
		want    comparison.CandidateSet
	}{
		{
			name:    "tier1 finds nothing and says why",
			id:      IDTier1WorktreeArtifacts,
			fixture: "tier1_worktree_artifacts_dryrun.out",
			want: comparison.CandidateSet{
				Class:         "worktree-artifacts",
				MatchedCount:  10,
				EligibleCount: 0,
				MatchedPaths: comparison.PathPopulation{
					Paths: []string{}, Truncation: "tier1 names eligible entries but not 10 matched entries withheld by gates",
				},
				EligiblePaths: comparison.PathPopulation{Paths: []string{}, Complete: true},
				SkipReasons:   map[string]int{"recent": 10},
				Notes: []string{
					"tier1's STATS names field is filled only under --apply, so a dry run offers no machine-readable path list; Paths come from the printed lines alone",
				},
			},
		},
		{
			name:    "tier3 names 40 of 71 and admits the rest are unobservable",
			id:      IDTier3ScratchTmp,
			fixture: "tier3_scratch_tmp_dryrun.out",
			want: comparison.CandidateSet{
				Class:         "scratch-tmp",
				MatchedCount:  6954,
				EligibleCount: 71,
				EligiblePaths: comparison.PathPopulation{Paths: []string{
					"/Volumes/scratch/tmp/.tmp4rAwDj",
					"/Volumes/scratch/tmp/.tmpFokpEM",
					"/Volumes/scratch/tmp/.tmpeAIY9C",
					"/Volumes/scratch/tmp/.tmpkSxi2e",
					"/Volumes/scratch/tmp/.tmplxIfsQ",
					"/Volumes/scratch/tmp/TemporaryDirectory.1KJcHw",
					"/Volumes/scratch/tmp/TemporaryDirectory.1uexdE",
					"/Volumes/scratch/tmp/TemporaryDirectory.2XcZxz",
					"/Volumes/scratch/tmp/TemporaryDirectory.3DAaVD",
					"/Volumes/scratch/tmp/TemporaryDirectory.3hHUcs",
					"/Volumes/scratch/tmp/TemporaryDirectory.6vqzEg",
					"/Volumes/scratch/tmp/TemporaryDirectory.89oWM6",
					"/Volumes/scratch/tmp/TemporaryDirectory.DujBvp",
					"/Volumes/scratch/tmp/TemporaryDirectory.GV6AvI",
					"/Volumes/scratch/tmp/TemporaryDirectory.H0pF8Q",
					"/Volumes/scratch/tmp/TemporaryDirectory.K49wAT",
					"/Volumes/scratch/tmp/TemporaryDirectory.KKnsA5",
					"/Volumes/scratch/tmp/TemporaryDirectory.LZtAS5",
					"/Volumes/scratch/tmp/TemporaryDirectory.MZcjok",
					"/Volumes/scratch/tmp/TemporaryDirectory.OKzEf6",
					"/Volumes/scratch/tmp/TemporaryDirectory.OTQXKN",
					"/Volumes/scratch/tmp/TemporaryDirectory.QM2Ljt",
					"/Volumes/scratch/tmp/TemporaryDirectory.T6liPE",
					"/Volumes/scratch/tmp/TemporaryDirectory.TsZO5R",
					"/Volumes/scratch/tmp/TemporaryDirectory.UPXq3s",
					"/Volumes/scratch/tmp/TemporaryDirectory.Uj85XQ",
					"/Volumes/scratch/tmp/TemporaryDirectory.VBdTEW",
					"/Volumes/scratch/tmp/TemporaryDirectory.XaAwzZ",
					"/Volumes/scratch/tmp/TemporaryDirectory.aF4h7g",
					"/Volumes/scratch/tmp/TemporaryDirectory.aIrPvh",
					"/Volumes/scratch/tmp/TemporaryDirectory.aYpWr0",
					"/Volumes/scratch/tmp/TemporaryDirectory.fctBvx",
					"/Volumes/scratch/tmp/TemporaryDirectory.gs1STF",
					"/Volumes/scratch/tmp/TemporaryDirectory.gvFmsb",
					"/Volumes/scratch/tmp/TemporaryDirectory.kq7YjG",
					"/Volumes/scratch/tmp/TemporaryDirectory.pnWjX1",
					"/Volumes/scratch/tmp/TemporaryDirectory.ruPeKV",
					"/Volumes/scratch/tmp/TemporaryDirectory.upa0uK",
					"/Volumes/scratch/tmp/TemporaryDirectory.wCh6e7",
					"/Volumes/scratch/tmp/TemporaryDirectory.yUIQjN",
				}, Truncation: "tier3 prints at most 40 of its eligible entries; 31 of 71 were not named"},
				MatchedPaths: comparison.PathPopulation{Truncation: "tier3 names eligible entries but not 6883 matched entries withheld by gates"},
				SkipReasons: map[string]int{
					"excluded-name":           1,
					"in-use":                  3,
					"recent":                  6878,
					"symlink-or-noncanonical": 1,
				},
				Notes: []string{
					"tier3 caps its STATS names field at 40 as well, so the identity of the un-named eligible entries is not observable from this run's stdout at any flag setting",
				},
			},
		},
		{
			name:    "tier4 finds nothing across 23 looked at",
			id:      IDTier4DevBundles,
			fixture: "tier4_dev_bundles_dryrun.out",
			want: comparison.CandidateSet{
				Class:         "dev-bundles",
				MatchedCount:  23,
				EligibleCount: 0,
				MatchedPaths:  comparison.PathPopulation{Paths: []string{}, Truncation: "tier4 names eligible entries but not 23 matched entries withheld by gates"},
				EligiblePaths: comparison.PathPopulation{Paths: []string{}, Complete: true},
				SkipReasons: map[string]int{
					"live-process":        1,
					"recent":              4,
					"stub-not-old-enough": 18,
				},
			},
		},
		{
			name:    "tier1 with a truncated list",
			id:      IDTier1WorktreeArtifacts,
			fixture: "tier1_worktree_artifacts_truncated.out",
			want: comparison.CandidateSet{
				Class:         "worktree-artifacts",
				MatchedCount:  14,
				EligibleCount: 5,
				EligiblePaths: comparison.PathPopulation{Paths: []string{
					"/Volumes/scratch/worktrees/omi/pr-1234/.dart_tool",
					"/Volumes/scratch/worktrees/omi/pr-1234/build",
				}, Truncation: "tier1 stopped at its --limit after 2 entries; 3 of 5 were not named. The limit is not echoed in stdout, so the cap's value is not observable here"},
				MatchedPaths: comparison.PathPopulation{Truncation: "tier1 names eligible entries but not 9 matched entries withheld by gates"},
				SkipReasons:  map[string]int{"in-use": 2, "recent": 7},
				Notes: []string{
					"tier1's STATS names field is filled only under --apply, so a dry run offers no machine-readable path list; Paths come from the printed lines alone",
				},
			},
		},
	}
	for index := range tests {
		tests[index].want.MatchedPaths.Paths = append([]string{}, tests[index].want.EligiblePaths.Paths...)
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := Parse(test.id, "", readFixture(t, test.fixture))
			if err != nil {
				t.Fatalf("Parse(%q) returned an error: %v", test.id, err)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Errorf("Parse(%q) mismatch\n got: %#v\nwant: %#v", test.id, got, test.want)
			}
		})
	}
}

// TestParseFailsClosed proves every path by which a malformed capture could
// otherwise become a confident zero. Each case must return an error and the
// zero CandidateSet, never a set that reads as "nothing to clean".
func TestParseFailsClosed(t *testing.T) {
	const tier1Header = "[tier1 DRY RUN] root=/Volumes/scratch/worktrees/omi min_idle=18.0h\n"

	tests := []struct {
		name    string
		id      string
		stdout  string
		wantErr string
	}{
		{
			name:    "unknown id",
			id:      "tier2_something",
			stdout:  tier1Header + "Eligible artifacts: 0  reclaimable=0.0 B\n",
			wantErr: "unknown parser id",
		},
		{
			name:    "empty input",
			id:      IDTier1WorktreeArtifacts,
			stdout:  "",
			wantErr: "empty stdout",
		},
		{
			name:    "whitespace-only input",
			id:      IDTier3ScratchTmp,
			stdout:  "\n\n   \n",
			wantErr: "empty stdout",
		},
		{
			name:    "missing header line",
			id:      IDTier1WorktreeArtifacts,
			stdout:  "Eligible artifacts: 0  reclaimable=0.0 B\nDRY RUN ONLY - nothing deleted.\n",
			wantErr: "no \"[tier1 DRY RUN] root=\" header line",
		},
		{
			name:    "header without its min_idle trailer cannot delimit a root with spaces",
			id:      IDTier4DevBundles,
			stdout:  "[tier4 DRY RUN] root=/Users/dazheng/Library/Application Support/Omi Dev Bundles keep=5\nEligible identities: 0  reclaimable=0.0 B\n",
			wantErr: "missing its trailing min_idle= field",
		},
		{
			name:    "header for the wrong tier",
			id:      IDTier1WorktreeArtifacts,
			stdout:  "[tier3 DRY RUN] root=/Volumes/scratch/tmp min_idle=168.0h\nEligible artifacts: 0  reclaimable=0.0 B\n",
			wantErr: "this parser reads tier1 output",
		},
		{
			name:    "an apply run is not a candidate set",
			id:      IDTier1WorktreeArtifacts,
			stdout:  "[tier1 APPLY] root=/Volumes/scratch/worktrees/omi min_idle=18.0h\nEligible artifacts: 0  reclaimable=0.0 B\n",
			wantErr: "may only be built from a dry run",
		},
		{
			name:    "missing eligible header",
			id:      IDTier1WorktreeArtifacts,
			stdout:  tier1Header + "Skipped: recent=10\nDRY RUN ONLY - nothing deleted.\n",
			wantErr: "no \"Eligible artifacts\" line",
		},
		{
			name:    "STATS contradicts the eligible header",
			id:      IDTier1WorktreeArtifacts,
			stdout:  tier1Header + "Eligible artifacts: 0  reclaimable=0.0 B\nSTATS\t0\t0\t0\t\t7\t0\n",
			wantErr: "STATS reports 7 eligible but the header line reports 0",
		},
		{
			name:    "STATS with the wrong field count",
			id:      IDTier1WorktreeArtifacts,
			stdout:  tier1Header + "Eligible artifacts: 0  reclaimable=0.0 B\nSTATS\t0\t0\t0\t\t0\n",
			wantErr: "STATS trailer has 6 tab-separated fields, want 7",
		},
		{
			name:    "STATS with a non-numeric eligible field",
			id:      IDTier1WorktreeArtifacts,
			stdout:  tier1Header + "Eligible artifacts: 0  reclaimable=0.0 B\nSTATS\t0\t0\t0\t\tmany\t0\n",
			wantErr: "STATS eligible field",
		},
		{
			name:    "unparseable skip line",
			id:      IDTier1WorktreeArtifacts,
			stdout:  tier1Header + "Eligible artifacts: 0  reclaimable=0.0 B\nSkipped: recent\n",
			wantErr: "does not parse as reason=count",
		},
		{
			name:    "empty skip line",
			id:      IDTier1WorktreeArtifacts,
			stdout:  tier1Header + "Eligible artifacts: 0  reclaimable=0.0 B\nSkipped: \n",
			wantErr: "Skipped line has no reasons",
		},
		{
			name:    "eligible count exceeds the enumeration with no truncation marker",
			id:      IDTier4DevBundles,
			stdout:  "[tier4 DRY RUN] root=/Users/dazheng/Library/Application Support/Omi Dev Bundles keep=5 min_idle=48.0h\nEligible identities: 3  reclaimable=0.0 B\n       0.0 B  idle=    1.0h  bundle-a\n",
			wantErr: "enumerated 1 entries but reports 3 eligible",
		},
		{
			name:    "truncation marker that does not add up",
			id:      IDTier1WorktreeArtifacts,
			stdout:  tier1Header + "Eligible artifacts: 9  reclaimable=0.0 B\n     0.0 B  idle=   1.0h  /Volumes/scratch/worktrees/omi/a/build\n  ... 3 more\n",
			wantErr: "which is 4, but reports 9 eligible",
		},
		{
			name:    "tier3 truncating somewhere other than its print cap",
			id:      IDTier3ScratchTmp,
			stdout:  "[tier3 DRY RUN] root=/Volumes/scratch/tmp min_idle=168.0h\nEligible entries: 3  reclaimable=0.0 B\n     0.0 B  a\n  ... and 2 more\n",
			wantErr: "truncated after 1 entries but its print cap is 40",
		},
		{
			name:    "a printed path outside the declared root",
			id:      IDTier1WorktreeArtifacts,
			stdout:  tier1Header + "Eligible artifacts: 1  reclaimable=0.0 B\n     0.0 B  idle=   1.0h  /etc/passwd\n",
			wantErr: "lies outside the declared root",
		},
		{
			name:    "a basename that would escape the root",
			id:      IDTier3ScratchTmp,
			stdout:  "[tier3 DRY RUN] root=/Volumes/scratch/tmp min_idle=168.0h\nEligible entries: 1  reclaimable=0.0 B\n     0.0 B  ..\n",
			wantErr: "cannot be joined onto the root safely",
		},
		{
			name:    "tier4 STATS names disagreeing with what it printed",
			id:      IDTier4DevBundles,
			stdout:  "[tier4 DRY RUN] root=/Users/dazheng/Library/Application Support/Omi Dev Bundles keep=5 min_idle=48.0h\nEligible identities: 1  reclaimable=0.0 B\n       0.0 B  idle=    1.0h  bundle-a\nSTATS\t0\t0\t0\tbundle-b\t1\t0\n",
			wantErr: "printed \"bundle-a\" at position 0 but its STATS names field has \"bundle-b\"",
		},
		{
			name:    "tier1 claiming removed names under a dry run",
			id:      IDTier1WorktreeArtifacts,
			stdout:  tier1Header + "Eligible artifacts: 0  reclaimable=0.0 B\nSTATS\t0\t0\t0\tgone\t0\t0\n",
			wantErr: "under a dry run, which it only does when it deleted something",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := Parse(test.id, "", []byte(test.stdout))
			if err == nil {
				t.Fatalf("Parse(%q) succeeded with %#v, want an error", test.id, got)
			}
			if !strings.Contains(err.Error(), test.wantErr) {
				t.Errorf("Parse(%q) error = %v, want it to mention %q", test.id, err, test.wantErr)
			}
			if !reflect.DeepEqual(got, comparison.CandidateSet{}) {
				t.Errorf("Parse(%q) returned %#v alongside its error, want the zero set", test.id, got)
			}
		})
	}
}

// TestParseCompleteByLuckIsDistinguishable holds the line between a list that
// happens to fit and a list that was cut off. Both look like "everything the
// reaper printed", and conflating them is how a capped enumeration gets
// compared as if it were a full set.
func TestParseCompleteByLuckIsDistinguishable(t *testing.T) {
	var builder strings.Builder
	var names []string
	builder.WriteString("[tier3 DRY RUN] root=/Volumes/scratch/tmp min_idle=168.0h\n")
	builder.WriteString("Eligible entries: 40  reclaimable=0.0 B\n")
	for index := 0; index < 40; index++ {
		name := string(rune('a'+index/10)) + string(rune('0'+index%10))
		names = append(names, name)
		builder.WriteString("       0.0 B  " + name + "\n")
	}
	builder.WriteString("DRY RUN ONLY - nothing deleted.\n")
	builder.WriteString("STATS\t0\t0\t0\t" + strings.Join(names, ";") + "\t40\t0\n")

	got, err := Parse(IDTier3ScratchTmp, "", []byte(builder.String()))
	if err != nil {
		t.Fatalf("Parse returned an error: %v", err)
	}
	if !got.EligiblePaths.Complete || got.EligiblePaths.Truncation != "" {
		t.Errorf("a list sitting exactly on the cap with no marker must be complete; got EligiblePaths.Complete=%v Truncation=%q", got.EligiblePaths.Complete, got.EligiblePaths.Truncation)
	}
	if !hasNote(got.Notes, "exactly on tier3's print cap of 40") {
		t.Errorf("complete-by-luck must say so; got notes %q", got.Notes)
	}
	if got.MatchedCount != 40 || got.EligibleCount != 40 {
		t.Errorf("counts = %d discovered / %d eligible, want 40 / 40", got.MatchedCount, got.EligibleCount)
	}
}

// TestParseWithoutStatsTrailerSaysSo covers a run invoked without --stats: the
// eligible count then has no machine-readable cross-check, which is worth
// recording rather than pretending the two sources agreed.
func TestParseWithoutStatsTrailerSaysSo(t *testing.T) {
	stdout := "[tier1 DRY RUN] root=/Volumes/scratch/worktrees/omi min_idle=18.0h\n" +
		"Eligible artifacts: 0  reclaimable=0.0 B\n" +
		"Skipped: recent=10\n" +
		"DRY RUN ONLY - nothing deleted.\n"
	got, err := Parse(IDTier1WorktreeArtifacts, "", []byte(stdout))
	if err != nil {
		t.Fatalf("Parse returned an error: %v", err)
	}
	if !hasNote(got.Notes, "no STATS trailer") {
		t.Errorf("notes = %q, want a note about the missing STATS trailer", got.Notes)
	}
	if got.MatchedCount != 10 || got.EligibleCount != 0 {
		t.Errorf("counts = %d discovered / %d eligible, want 10 / 0", got.MatchedCount, got.EligibleCount)
	}
}

// TestParseTier4CrashSnapshotsAreRecordedAsUnobservable covers tier4's second
// job: it prunes crash snapshots that appear in neither its eligible list nor
// its skip tally and that it never names. That gap is evidence about the
// incumbent, so the parser has to surface it.
func TestParseTier4CrashSnapshotsAreRecordedAsUnobservable(t *testing.T) {
	stdout := "[tier4 DRY RUN] root=/Users/dazheng/Library/Application Support/Omi Dev Bundles keep=5 min_idle=48.0h\n" +
		"Eligible identities: 0  reclaimable=0.0 B\n" +
		"Would prune 6 crash snapshots; 1.2 GiB.\n" +
		"DRY RUN ONLY - nothing deleted.\n" +
		"Skipped: recent=4\n"
	got, err := Parse(IDTier4DevBundles, "", []byte(stdout))
	if err != nil {
		t.Fatalf("Parse returned an error: %v", err)
	}
	if !hasNote(got.Notes, "would prune 6 crash snapshots") {
		t.Errorf("notes = %q, want one recording the 6 unnamed crash snapshots", got.Notes)
	}
	if got.MatchedCount != 4 {
		t.Errorf("MatchedCount = %d, want 4; crash snapshots are not part of the identity tally", got.MatchedCount)
	}
}

// TestParseReaperClassMustAgree holds the reaper parsers to the class they
// already own: a non-empty class that disagrees is an error, not a silent
// override of the header the reaper printed.
func TestParseReaperClassMustAgree(t *testing.T) {
	stdout := "[tier1 DRY RUN] root=/Volumes/scratch/worktrees/omi min_idle=18.0h\n" +
		"Eligible artifacts: 0  reclaimable=0.0 B\n"
	got, err := Parse(IDTier1WorktreeArtifacts, "scratch-tmp", []byte(stdout))
	if err == nil {
		t.Fatalf("Parse succeeded with %#v, want an error", got)
	}
	if !strings.Contains(err.Error(), "does not match this parser's class") {
		t.Errorf("error = %v, want it to mention the class mismatch", err)
	}
	if !reflect.DeepEqual(got, comparison.CandidateSet{}) {
		t.Errorf("got %#v alongside the error, want the zero set", got)
	}
}

// TestParseRootWithSpaces pins the tier4 root, which contains two spaces and is
// the reason the header is parsed by trimming its known trailers rather than by
// splitting on whitespace.
func TestParseRootWithSpaces(t *testing.T) {
	stdout := "[tier4 DRY RUN] root=/Users/dazheng/Library/Application Support/Omi Dev Bundles keep=5 min_idle=48.0h\n" +
		"Eligible identities: 1  reclaimable=0.0 B\n" +
		"       0.0 B  idle=   96.0h  omi dev 42\n" +
		"DRY RUN ONLY - nothing deleted.\n"
	got, err := Parse(IDTier4DevBundles, "", []byte(stdout))
	if err != nil {
		t.Fatalf("Parse returned an error: %v", err)
	}
	want := []string{"/Users/dazheng/Library/Application Support/Omi Dev Bundles/omi dev 42"}
	if !reflect.DeepEqual(got.EligiblePaths.Paths, want) {
		t.Errorf("EligiblePaths = %q, want %q", got.EligiblePaths.Paths, want)
	}
}

func TestParseFreeBytes(t *testing.T) {
	tests := []struct {
		name    string
		stdout  string
		want    int64
		wantErr string
	}{
		{name: "a measurement", stdout: "363589632\n", want: 363589632},
		{name: "no trailing newline", stdout: "12", want: 12},
		{name: "zero is a real reading", stdout: "0\n", want: 0},
		{
			name:    "an unmeasurable volume prints nothing",
			stdout:  "\n",
			wantErr: "could not be measured",
		},
		{
			name:    "non-numeric output",
			stdout:  "Traceback (most recent call last)\n",
			wantErr: "not a byte count",
		},
		{
			name:    "more than one line",
			stdout:  "1\n2\n",
			wantErr: "want one",
		},
		{
			name:   "macctl cleanup status --json",
			stdout: "{\n  \"free_bytes\": 1007103328256,\n  \"capacity_bytes\": 1995165736960\n}\n",
			want:   1007103328256,
		},
		{
			name:    "macctl status JSON without free_bytes",
			stdout:  `{"capacity_bytes": 1}`,
			wantErr: "no free_bytes member",
		},
		{
			name:    "macctl status JSON with a negative free_bytes",
			stdout:  `{"free_bytes": -1}`,
			wantErr: "negative",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := ParseFreeBytes([]byte(test.stdout))
			switch {
			case test.wantErr != "":
				if err == nil {
					t.Fatalf("ParseFreeBytes(%q) = %d, want an error", test.stdout, got)
				}
				if !strings.Contains(err.Error(), test.wantErr) {
					t.Errorf("error = %v, want it to mention %q", err, test.wantErr)
				}
			default:
				if err != nil {
					t.Fatalf("ParseFreeBytes(%q) returned an error: %v", test.stdout, err)
				}
				if got != test.want {
					t.Errorf("ParseFreeBytes(%q) = %d, want %d", test.stdout, got, test.want)
				}
			}
		})
	}
}

// hasNote reports whether any note mentions substring. Notes are prose meant
// for a human reading a bundle, so tests pin what a note has to say rather than
// its exact wording or its position in the list.
func hasNote(notes []string, substring string) bool {
	for _, note := range notes {
		if strings.Contains(note, substring) {
			return true
		}
	}
	return false
}

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("reading fixture: %v", err)
	}
	return data
}
