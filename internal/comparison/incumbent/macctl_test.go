package incumbent

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"hostctl/internal/comparison"
)

const (
	macctlBytesKindNote = `macctl candidate_bytes_kind="allocated-by-path; APFS physical reclaim may be lower" (document-wide, not a per-class total); CandidateSet has no byte field, so the kind is recorded here rather than treated as reclaimable allocated bytes`
	macctlDeferredNote  = `macctl reports deferred_bytes=4096 at document scope; those bytes are a measurement of reclaim that may not land, not a named skip path, unless a candidate itself is marked deferred`
	macctlNoWalkNote    = `macctl's plan lists reclaim candidates for the requested classes; it does not publish a wider discovery walk, so MatchedCount equals EligibleCount for this class`
)

// TestParseMacctlCleanupPlanFixture is the trimmed, anonymised capture: one
// document covering three classes, with a normal eligible path, a deferred
// skip, a review-eligibility path (still a reclaim candidate), and an empty
// class. The live Host B document uses the same member names; user paths and
// inodes were replaced before this file was committed.
func TestParseMacctlCleanupPlanFixture(t *testing.T) {
	stdout := readFixture(t, "macctl_cleanup_plan.json")

	tests := []struct {
		class string
		want  comparison.CandidateSet
	}{
		{
			class: "os-temp-omi",
			want: comparison.CandidateSet{
				Class:         "os-temp-omi",
				MatchedCount:  2,
				EligibleCount: 1,
				MatchedPaths: comparison.PathPopulation{Paths: []string{
					"/private/tmp/omi-held-by-process", "/private/tmp/omi-temp-run",
				}, Complete: true},
				EligiblePaths: comparison.PathPopulation{Paths: []string{"/private/tmp/omi-temp-run"}, Complete: true},
				SkipReasons:   map[string]int{"in-use": 1},
				Notes:         []string{macctlBytesKindNote, macctlDeferredNote},
			},
		},
		{
			// A review class is discovered and matched but never acted on
			// without a human. hostctl's review classes report zero eligible
			// by construction (SPEC 11: candidates are retained with reason
			// eligibility_review and the class contributes no plan actions),
			// so counting the incumbent's review-listed entries as eligible
			// made the two sides answer different questions and no review
			// class could compare equal on any host. The entries still appear
			// in the discovered total; they are simply not eligible.
			class: "xcode-derived",
			want: comparison.CandidateSet{
				Class:         "xcode-derived",
				MatchedCount:  2,
				EligibleCount: 0,
				MatchedPaths: comparison.PathPopulation{Paths: []string{
					"/Users/operator/Library/Developer/Xcode/DerivedData/ExampleApp-hash", "/Users/operator/Library/Developer/Xcode/DerivedData/OtherApp-hash",
				}, Complete: true},
				EligiblePaths: comparison.PathPopulation{Paths: []string{}, Complete: true},
				Notes:         []string{macctlBytesKindNote, macctlDeferredNote},
			},
		},
		{
			class: "labelled-trash",
			want: comparison.CandidateSet{
				Class:         "labelled-trash",
				MatchedCount:  0,
				EligibleCount: 0,
				MatchedPaths:  comparison.PathPopulation{Paths: []string{}, Complete: true},
				EligiblePaths: comparison.PathPopulation{Paths: []string{}, Complete: true},
				Notes:         []string{macctlBytesKindNote, macctlDeferredNote, macctlNoWalkNote},
			},
		},
	}

	for _, test := range tests {
		t.Run(test.class, func(t *testing.T) {
			got, err := Parse(IDMacctlCleanupPlan, test.class, stdout)
			if err != nil {
				t.Fatalf("Parse(%q, %q) returned an error: %v", IDMacctlCleanupPlan, test.class, err)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Errorf("Parse(%q, %q) mismatch\n got: %#v\nwant: %#v", IDMacctlCleanupPlan, test.class, got, test.want)
			}
		})
	}
}

// TestParseMacctlCleanupPlanSelectsOneClass proves a document covering several
// classes cannot leak another class's paths into the observation under test.
func TestParseMacctlCleanupPlanSelectsOneClass(t *testing.T) {
	got, err := Parse(IDMacctlCleanupPlan, "os-temp-omi", readFixture(t, "macctl_cleanup_plan.json"))
	if err != nil {
		t.Fatalf("Parse returned an error: %v", err)
	}
	for _, path := range got.MatchedPaths.Paths {
		if strings.Contains(path, "DerivedData") || strings.Contains(path, "apc-trashed") {
			t.Errorf("os-temp-omi observation contains path %q from another class", path)
		}
	}
}

// TestParseMacctlNonAutoReviewEligibilityIsASkip covers a candidate macctl
// listed but marked with an eligibility that is not a reclaim disposition.
// Live Host B samples used auto and (in the prescription) review; anything
// else is not eligible, and its reason is the skip tally's key.
func TestParseMacctlNonAutoReviewEligibilityIsASkip(t *testing.T) {
	document := macctlFixtureDocument(t)
	candidates := document["candidates"].([]any)
	first := candidates[0].(map[string]any)
	first["eligibility"] = "hold"
	first["reason"] = "open-file"
	first["deferred"] = false
	stdout := marshalJSON(t, document)

	got, err := Parse(IDMacctlCleanupPlan, "os-temp-omi", stdout)
	if err != nil {
		t.Fatalf("Parse returned an error: %v", err)
	}
	if got.EligibleCount != 0 || got.MatchedCount != 2 {
		t.Errorf("counts = %d discovered / %d eligible, want 2 / 0", got.MatchedCount, got.EligibleCount)
	}
	if got.SkipReasons["open-file"] != 1 || got.SkipReasons["in-use"] != 1 {
		t.Errorf("SkipReasons = %v, want open-file=1 and in-use=1", got.SkipReasons)
	}
	if len(got.EligiblePaths.Paths) != 0 {
		t.Errorf("EligiblePaths = %q, want none", got.EligiblePaths.Paths)
	}
}

// TestParseMacctlClassesAsNameList accepts the other observed-plausible shape
// of `classes`: a list of names rather than an object of per-class counts.
func TestParseMacctlClassesAsNameList(t *testing.T) {
	document := macctlFixtureDocument(t)
	document["classes"] = []any{"labelled-trash", "os-temp-omi", "xcode-derived"}
	got, err := Parse(IDMacctlCleanupPlan, "labelled-trash", marshalJSON(t, document))
	if err != nil {
		t.Fatalf("Parse returned an error: %v", err)
	}
	if got.MatchedCount != 0 || got.EligibleCount != 0 {
		t.Errorf("empty class counts = %d / %d, want 0 / 0", got.MatchedCount, got.EligibleCount)
	}
}

func TestParseMacctlCleanupPlanFailsClosed(t *testing.T) {
	valid := string(readFixture(t, "macctl_cleanup_plan.json"))

	tests := []struct {
		name    string
		class   string
		stdout  string
		wantErr string
	}{
		{
			name:    "empty class argument",
			class:   "",
			stdout:  valid,
			wantErr: "class is empty",
		},
		{
			name:    "empty stdout",
			class:   "os-temp-omi",
			stdout:  "",
			wantErr: "empty stdout",
		},
		{
			name:    "not JSON",
			class:   "os-temp-omi",
			stdout:  "Eligible artifacts: 0",
			wantErr: "not a macctl cleanup plan document",
		},
		{
			name:    "missing candidates array",
			class:   "os-temp-omi",
			stdout:  `{"candidate_bytes_kind":"allocated-by-path; APFS physical reclaim may be lower","candidate_count":0}`,
			wantErr: "no candidates array",
		},
		{
			name:    "candidate_count disagrees with the array",
			class:   "os-temp-omi",
			stdout:  mutateFixture(t, func(document map[string]any) { document["candidate_count"] = 99 }),
			wantErr: "candidate_count is 99",
		},
		{
			name:    "empty candidate_bytes_kind",
			class:   "os-temp-omi",
			stdout:  mutateFixture(t, func(document map[string]any) { document["candidate_bytes_kind"] = "  " }),
			wantErr: "candidate_bytes_kind is empty",
		},
		{
			name:    "class the document did not look at",
			class:   "worktrees",
			stdout:  valid,
			wantErr: "did not look at this class",
		},
		{
			name:    "candidate with no path",
			class:   "os-temp-omi",
			stdout:  mutateFirstCandidate(t, func(candidate map[string]any) { candidate["path"] = "" }),
			wantErr: "has no path",
		},
		{
			name:    "relative candidate path",
			class:   "os-temp-omi",
			stdout:  mutateFirstCandidate(t, func(candidate map[string]any) { candidate["path"] = "tmp/omi-temp-run" }),
			wantErr: "is not absolute",
		},
		{
			name:    "candidate with no eligibility",
			class:   "os-temp-omi",
			stdout:  mutateFirstCandidate(t, func(candidate map[string]any) { candidate["eligibility"] = "" }),
			wantErr: "has no eligibility",
		},
		{
			name:    "candidate with no class",
			class:   "os-temp-omi",
			stdout:  mutateFirstCandidate(t, func(candidate map[string]any) { candidate["class"] = "" }),
			wantErr: "has no class",
		},
		{
			name:  "per-class count disagrees with the array",
			class: "os-temp-omi",
			stdout: mutateFixture(t, func(document map[string]any) {
				classes := document["classes"].(map[string]any)
				classes["os-temp-omi"] = map[string]any{"candidate_count": 99}
			}),
			wantErr: "declares 99 candidates",
		},
		{
			name:    "trailing data after the document",
			class:   "os-temp-omi",
			stdout:  valid + "\n{}",
			wantErr: "trailing data",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := Parse(IDMacctlCleanupPlan, test.class, []byte(test.stdout))
			if err == nil {
				t.Fatalf("Parse succeeded with %#v, want an error", got)
			}
			if !strings.Contains(err.Error(), test.wantErr) {
				t.Errorf("error = %v, want it to mention %q", err, test.wantErr)
			}
			if !reflect.DeepEqual(got, comparison.CandidateSet{}) {
				t.Errorf("got %#v alongside its error, want the zero set", got)
			}
		})
	}
}

func macctlFixtureDocument(t *testing.T) map[string]any {
	t.Helper()
	var document map[string]any
	if err := json.Unmarshal(readFixture(t, "macctl_cleanup_plan.json"), &document); err != nil {
		t.Fatalf("decode fixture: %v", err)
	}
	return document
}

func mutateFixture(t *testing.T, edit func(map[string]any)) string {
	t.Helper()
	document := macctlFixtureDocument(t)
	edit(document)
	return string(marshalJSON(t, document))
}

func mutateFirstCandidate(t *testing.T, edit func(map[string]any)) string {
	t.Helper()
	return mutateFixture(t, func(document map[string]any) {
		candidates := document["candidates"].([]any)
		edit(candidates[0].(map[string]any))
	})
}

func marshalJSON(t *testing.T, document map[string]any) []byte {
	t.Helper()
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	if err := encoder.Encode(document); err != nil {
		t.Fatalf("encode document: %v", err)
	}
	return buf.Bytes()
}
