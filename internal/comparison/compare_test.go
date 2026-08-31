package comparison

import (
	"encoding/json"
	"strings"
	"testing"
)

// byField indexes a class's comparison entries so a test can assert one finding
// without depending on emission order.
func byField(t *testing.T, fields []Field) map[string]Field {
	t.Helper()
	indexed := map[string]Field{}
	for _, field := range fields {
		if _, duplicate := indexed[field.Field]; duplicate {
			t.Fatalf("field %q emitted twice", field.Field)
		}
		if err := field.Validate(); err != nil {
			t.Fatalf("field %q is not self-consistent: %v", field.Field, err)
		}
		indexed[field.Field] = field
	}
	return indexed
}

func set(class string, matched, eligible int, complete bool, truncation string, paths ...string) CandidateSet {
	return CandidateSet{
		Class:         class,
		MatchedCount:  matched,
		EligibleCount: eligible,
		MatchedPaths:  PathPopulation{Paths: append([]string{}, paths...), Complete: complete, Truncation: truncation},
		EligiblePaths: PathPopulation{Paths: paths, Complete: complete, Truncation: truncation},
	}
}

func TestCompareClass(t *testing.T) {
	const class = "worktree-artifacts"
	complete := func(paths ...string) CandidateSet { return set(class, 3, 2, true, "", paths...) }

	tests := []struct {
		name         string
		observation  ClassObservation
		wantFindings map[string]Finding
		wantEvidence map[string][]string
	}{
		{
			name: "equal on every field",
			observation: ClassObservation{
				Class:              class,
				HostctlA:           complete("/b", "/a"),
				HostctlB:           complete("/a", "/b"),
				HostctlAvailable:   true,
				Incumbent:          complete("/a", "/b"),
				IncumbentAvailable: true,
			},
			wantFindings: map[string]Finding{
				class + ".candidate_set_stable":             FindingEqual,
				class + ".matched_count":                    FindingEqual,
				class + ".matched_paths":                    FindingEqual,
				class + ".eligible_count":                   FindingEqual,
				class + ".eligible_paths":                   FindingEqual,
				class + ".incumbent_eligible_paths_covered": FindingEqual,
				class + ".hostctl_only_eligible_paths":      FindingEqual,
			},
		},
		{
			name: "matched discovery differs while empty eligible target sets are equal",
			observation: ClassObservation{
				Class: class,
				HostctlA: CandidateSet{Class: class, MatchedCount: 2, EligibleCount: 0,
					MatchedPaths:  PathPopulation{Paths: []string{"/a", "/hostctl-only-match"}, Complete: true},
					EligiblePaths: PathPopulation{Paths: []string{}, Complete: true}},
				HostctlB: CandidateSet{Class: class, MatchedCount: 2, EligibleCount: 0,
					MatchedPaths:  PathPopulation{Paths: []string{"/hostctl-only-match", "/a"}, Complete: true},
					EligiblePaths: PathPopulation{Paths: []string{}, Complete: true}},
				HostctlAvailable: true,
				Incumbent: CandidateSet{Class: class, MatchedCount: 1, EligibleCount: 0,
					MatchedPaths:  PathPopulation{Paths: []string{"/a"}, Complete: true},
					EligiblePaths: PathPopulation{Paths: []string{}, Complete: true}},
				IncumbentAvailable: true,
			},
			wantFindings: map[string]Finding{
				class + ".matched_count":                    FindingUnequal,
				class + ".matched_paths":                    FindingUnequal,
				class + ".eligible_count":                   FindingEqual,
				class + ".eligible_paths":                   FindingEqual,
				class + ".incumbent_eligible_paths_covered": FindingNotCompared,
				class + ".hostctl_only_eligible_paths":      FindingEqual,
			},
		},
		{
			name: "unequal counts and unequal sets",
			observation: ClassObservation{
				Class:              class,
				HostctlA:           complete("/a"),
				HostctlB:           complete("/a"),
				HostctlAvailable:   true,
				Incumbent:          set(class, 9, 7, true, "", "/a", "/z"),
				IncumbentAvailable: true,
			},
			wantFindings: map[string]Finding{
				class + ".matched_count":                    FindingUnequal,
				class + ".eligible_count":                   FindingUnequal,
				class + ".eligible_paths":                   FindingUnequal,
				class + ".incumbent_eligible_paths_covered": FindingUnequal,
				class + ".hostctl_only_eligible_paths":      FindingEqual,
			},
			wantEvidence: map[string][]string{
				class + ".incumbent_eligible_paths_covered": {"/z"},
			},
		},
		{
			name: "a hostctl-only target blocks acceptance",
			observation: ClassObservation{
				Class:              class,
				HostctlA:           complete("/a", "/only-hostctl"),
				HostctlB:           complete("/a", "/only-hostctl"),
				HostctlAvailable:   true,
				Incumbent:          set(class, 3, 2, true, "", "/a"),
				IncumbentAvailable: true,
			},
			wantFindings: map[string]Finding{
				class + ".hostctl_only_eligible_paths":      FindingHostctlOnly,
				class + ".incumbent_eligible_paths_covered": FindingEqual,
				class + ".eligible_paths":                   FindingUnequal,
			},
			wantEvidence: map[string][]string{
				class + ".hostctl_only_eligible_paths": {"/only-hostctl"},
			},
		},
		{
			name: "both sides truncated: not compared, with both caps named",
			observation: ClassObservation{
				Class:              class,
				HostctlA:           set(class, 3, 2, false, "max_action_items", "/a"),
				HostctlB:           set(class, 3, 2, false, "max_action_items", "/a"),
				HostctlAvailable:   true,
				Incumbent:          set(class, 3, 2, false, "printed list capped at 40 of 71", "/a"),
				IncumbentAvailable: true,
			},
			wantFindings: map[string]Finding{
				class + ".eligible_paths":                   FindingNotCompared,
				class + ".hostctl_only_eligible_paths":      FindingNotCompared,
				class + ".incumbent_eligible_paths_covered": FindingEqual,
			},
			wantEvidence: map[string][]string{
				class + ".eligible_paths": {"max_action_items", "printed list capped at 40 of 71"},
			},
		},
		{
			name: "incumbent truncated but every path it named is covered",
			observation: ClassObservation{
				Class:              class,
				HostctlA:           complete("/a", "/b", "/c"),
				HostctlB:           complete("/a", "/b", "/c"),
				HostctlAvailable:   true,
				Incumbent:          set(class, 3, 2, false, "printed list capped at 2 of 3", "/a", "/b"),
				IncumbentAvailable: true,
			},
			wantFindings: map[string]Finding{
				class + ".incumbent_eligible_paths_covered": FindingEqual,
				class + ".eligible_paths":                   FindingNotCompared,
				class + ".hostctl_only_eligible_paths":      FindingNotCompared,
			},
		},
		{
			name: "hostctl eligible enumeration incomplete cannot assert hostctl-only parity",
			observation: ClassObservation{
				Class: class,
				HostctlA: CandidateSet{Class: class, MatchedCount: 2, EligibleCount: 2,
					MatchedPaths:  PathPopulation{Paths: []string{"/a", "/b"}, Complete: true},
					EligiblePaths: PathPopulation{Paths: []string{"/a"}, Truncation: "hostctl stopped before naming every eligible path"}},
				HostctlB: CandidateSet{Class: class, MatchedCount: 2, EligibleCount: 2,
					MatchedPaths:  PathPopulation{Paths: []string{"/a", "/b"}, Complete: true},
					EligiblePaths: PathPopulation{Paths: []string{"/a"}, Truncation: "hostctl stopped before naming every eligible path"}},
				HostctlAvailable: true,
				Incumbent: CandidateSet{Class: class, MatchedCount: 1, EligibleCount: 1,
					MatchedPaths:  PathPopulation{Paths: []string{"/a"}, Complete: true},
					EligiblePaths: PathPopulation{Paths: []string{"/a"}, Complete: true}},
				IncumbentAvailable: true,
			},
			wantFindings: map[string]Finding{
				class + ".eligible_paths":              FindingNotCompared,
				class + ".hostctl_only_eligible_paths": FindingNotCompared,
			},
		},
		{
			name: "incumbent enumerated nothing",
			observation: ClassObservation{
				Class:              class,
				HostctlA:           complete("/a"),
				HostctlB:           complete("/a"),
				HostctlAvailable:   true,
				Incumbent:          set(class, 3, 2, false, "the reaper prints no paths in --stats mode"),
				IncumbentAvailable: true,
			},
			wantFindings: map[string]Finding{
				class + ".incumbent_eligible_paths_covered": FindingNotCompared,
			},
		},
		{
			name: "incumbent does not report counts",
			observation: ClassObservation{
				Class:              class,
				HostctlA:           complete("/a"),
				HostctlB:           complete("/a"),
				HostctlAvailable:   true,
				Incumbent:          set(class, -1, -1, true, "", "/a"),
				IncumbentAvailable: true,
			},
			wantFindings: map[string]Finding{
				class + ".matched_count":  FindingUnavailableIncumbent,
				class + ".eligible_count": FindingUnavailableIncumbent,
				class + ".eligible_paths": FindingEqual,
			},
		},
		{
			name: "plan A and plan B disagree: every field is indeterminate",
			observation: ClassObservation{
				Class:              class,
				HostctlA:           complete("/a", "/b"),
				HostctlB:           complete("/a"),
				HostctlAvailable:   true,
				Incumbent:          complete("/a", "/b"),
				IncumbentAvailable: true,
			},
			wantFindings: map[string]Finding{
				class + ".candidate_set_stable":             FindingIndeterminate,
				class + ".matched_count":                    FindingIndeterminate,
				class + ".eligible_count":                   FindingIndeterminate,
				class + ".eligible_paths":                   FindingIndeterminate,
				class + ".incumbent_eligible_paths_covered": FindingIndeterminate,
				class + ".hostctl_only_eligible_paths":      FindingIndeterminate,
			},
			wantEvidence: map[string][]string{
				class + ".eligible_paths": {"/b"},
			},
		},
		{
			name: "the incumbent could not be run",
			observation: ClassObservation{
				Class:               class,
				HostctlA:            complete("/a"),
				HostctlB:            complete("/a"),
				HostctlAvailable:    true,
				IncumbentUnavailure: "the reaper exited 3",
			},
			wantFindings: map[string]Finding{
				class + ".candidate_set_stable":             FindingEqual,
				class + ".matched_count":                    FindingUnavailableIncumbent,
				class + ".eligible_paths":                   FindingUnavailableIncumbent,
				class + ".incumbent_eligible_paths_covered": FindingUnavailableIncumbent,
				class + ".hostctl_only_eligible_paths":      FindingUnavailableIncumbent,
			},
		},
		{
			name: "hostctl produced no plan",
			observation: ClassObservation{
				Class:             class,
				HostctlUnavailure: "storage plan exited 4",
			},
			wantFindings: map[string]Finding{
				class + ".candidate_set_stable": FindingUnavailableHostctl,
				class + ".eligible_paths":       FindingUnavailableHostctl,
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fields, _ := CompareClass(test.observation)
			indexed := byField(t, fields)
			// Exhaustiveness is the point: omission is not agreement, so
			// every class field must be present whatever happened.
			for _, name := range []string{
				"candidate_set_stable", "matched_count", "matched_paths", "eligible_count",
				"eligible_paths", "incumbent_eligible_paths_covered", "hostctl_only_eligible_paths",
			} {
				if _, ok := indexed[class+"."+name]; !ok {
					t.Errorf("missing comparison entry %s.%s", class, name)
				}
			}
			for field, want := range test.wantFindings {
				got, ok := indexed[field]
				if !ok {
					t.Errorf("missing comparison entry %s", field)
					continue
				}
				if got.Finding != want {
					t.Errorf("%s: finding = %q, want %q (evidence: %s)", field, got.Finding, want, got.Evidence)
				}
			}
			for field, substrings := range test.wantEvidence {
				for _, substring := range substrings {
					if !strings.Contains(indexed[field].Evidence, substring) {
						t.Errorf("%s: evidence %q does not name %q", field, indexed[field].Evidence, substring)
					}
				}
			}
		})
	}
}

func TestComparePathsCapsAndDeclaresTheCap(t *testing.T) {
	paths := make([]string, PathValueCap+11)
	for index := range paths {
		paths[index] = "/scratch/entry-" + string(rune('a'+index%26)) + "-" + itoa(index)
	}
	observation := ClassObservation{
		Class:              "scratch-tmp",
		HostctlA:           set("scratch-tmp", len(paths), len(paths), true, "", paths...),
		HostctlB:           set("scratch-tmp", len(paths), len(paths), true, "", paths...),
		HostctlAvailable:   true,
		Incumbent:          set("scratch-tmp", len(paths), len(paths), true, "", paths...),
		IncumbentAvailable: true,
	}
	fields, redactions := CompareClass(observation)
	indexed := byField(t, fields)
	value, ok := indexed["scratch-tmp.eligible_paths"].HostctlValue.([]string)
	if !ok {
		t.Fatalf("hostctl_value is %T, want []string", indexed["scratch-tmp.eligible_paths"].HostctlValue)
	}
	if len(value) != PathValueCap {
		t.Errorf("recorded %d paths, want the cap of %d", len(value), PathValueCap)
	}
	if len(redactions) == 0 {
		t.Fatal("a capped path list produced no redaction; a silent cap is the omission this bundle exists to prevent")
	}
	for _, redaction := range redactions {
		if redaction.Method != RedactionTruncated {
			t.Errorf("redaction method = %q, want %q", redaction.Method, RedactionTruncated)
		}
	}
}

func TestMatchedNormalizationBasisIsRecorded(t *testing.T) {
	const basis = "excluded 19 raw registry entries reported as out-of-scope; they do not belong to the declared root population"
	hostctl := CandidateSet{Class: "worktrees", MatchedCount: 139, EligibleCount: 0,
		MatchedPaths: PathPopulation{Paths: []string{"/a"}, Complete: true}, EligiblePaths: PathPopulation{Paths: []string{}, Complete: true}}
	incumbent := CandidateSet{Class: "worktrees", MatchedCount: 138, MatchedCountBasis: basis, EligibleCount: 0,
		MatchedPaths: PathPopulation{Complete: false, Truncation: "incumbent names only eligible paths", Basis: basis}, EligiblePaths: PathPopulation{Paths: []string{}, Complete: true}}
	fields, _ := CompareClass(ClassObservation{Class: "worktrees", HostctlA: hostctl, HostctlB: hostctl, HostctlAvailable: true, Incumbent: incumbent, IncumbentAvailable: true})
	indexed := byField(t, fields)
	for _, field := range []string{"worktrees.matched_count", "worktrees.matched_paths"} {
		if !strings.Contains(indexed[field].Evidence, basis) {
			t.Errorf("%s evidence does not record normalization basis: %q", field, indexed[field].Evidence)
		}
	}
}

func itoa(value int) string {
	data, _ := json.Marshal(value)
	return string(data)
}

func TestCompareFreeBytes(t *testing.T) {
	const basis = "one allocation unit plus the measured intervening delta"
	tests := []struct {
		name          string
		hostctl       int64
		incumbent     int64
		available     bool
		tolerance     int64
		wantFinding   Finding
		wantTolerance bool
	}{
		{name: "identical readings", hostctl: 100, incumbent: 100, available: true, tolerance: 4096, wantFinding: FindingEqual},
		{name: "inside the tolerance", hostctl: 100, incumbent: 4000, available: true, tolerance: 4096, wantFinding: FindingWithinTolerance, wantTolerance: true},
		{name: "exactly at the tolerance", hostctl: 4096, incumbent: 0, available: true, tolerance: 4096, wantFinding: FindingWithinTolerance, wantTolerance: true},
		{name: "outside the tolerance", hostctl: 100000, incumbent: 0, available: true, tolerance: 4096, wantFinding: FindingUnequal},
		{name: "incumbent unavailable", hostctl: 100, incumbent: -1, available: false, tolerance: 4096, wantFinding: FindingUnavailableIncumbent},
		{name: "incumbent reported the -1 sentinel", hostctl: 100, incumbent: -1, available: true, tolerance: 4096, wantFinding: FindingUnavailableIncumbent},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			field := CompareFreeBytes(test.hostctl, test.incumbent, test.available, test.tolerance, basis, "the reporter exited 1")
			if err := field.Validate(); err != nil {
				t.Fatalf("field is not self-consistent: %v", err)
			}
			if field.Finding != test.wantFinding {
				t.Errorf("finding = %q, want %q (evidence: %s)", field.Finding, test.wantFinding, field.Evidence)
			}
			if test.wantTolerance {
				if field.Tolerance == nil {
					t.Fatal("within_tolerance without a tolerance object")
				}
				if !field.Tolerance.FixedBeforeRun || field.Tolerance.Basis != basis {
					t.Errorf("tolerance = %+v, want the recipe basis marked fixed before the run", *field.Tolerance)
				}
			} else if field.Tolerance != nil {
				t.Errorf("finding %q carries a tolerance object; a tolerance next to an exact match invites reading it as approximate", field.Finding)
			}
		})
	}
}

// TestWithinToleranceCannotBeMarshalledWithoutATolerance holds the invariant the
// schema states with an if/then: there must be no path from a Bundle to bytes
// that emits an agreeing tolerance finding with no tolerance to check.
func TestWithinToleranceCannotBeMarshalledWithoutATolerance(t *testing.T) {
	bundle := Bundle{
		SchemaVersion: BundleSchemaVersion,
		Comparison: []Field{{
			Field:    "free_bytes",
			Finding:  FindingWithinTolerance,
			Evidence: "readings differ by 12 bytes",
		}},
	}
	if _, err := json.Marshal(bundle); err == nil {
		t.Fatal("marshalled a within_tolerance finding with no tolerance object")
	}

	bundle.Comparison[0].Tolerance = &Tolerance{Value: 4096, Basis: "one allocation unit", FixedBeforeRun: false}
	if _, err := json.Marshal(bundle); err == nil {
		t.Fatal("marshalled a tolerance not marked fixed_before_run")
	}

	bundle.Comparison[0].Tolerance = &Tolerance{Value: 4096, Basis: "", FixedBeforeRun: true}
	if _, err := json.Marshal(bundle); err == nil {
		t.Fatal("marshalled a tolerance with no basis")
	}

	bundle.Comparison[0].Tolerance = &Tolerance{Value: 4096, Basis: "one allocation unit", FixedBeforeRun: true}
	if _, err := json.Marshal(bundle); err != nil {
		t.Fatalf("a well-formed within_tolerance finding did not marshal: %v", err)
	}
}

func TestPlanCandidateSet(t *testing.T) {
	tests := []struct {
		name          string
		plan          string
		class         string
		wantPaths     []string
		wantComplete  bool
		wantTruncated string
		wantErr       bool
	}{
		{
			name: "complete plan for one class",
			plan: `{"storage_classes":["a","b"],
				"class_counts":{"a":{"matched_candidates":4,"eligible_candidates":2,"truncated":false,"truncation_reasons":[]}},
				"actions":[{"class":"a","candidate_root":"/x","path":"/x"},{"class":"b","candidate_root":"/y","path":"/y"},{"class":"a","candidate_root":"/w","path":"/w"}],
				"limits":{"truncated":false,"reasons":[]}}`,
			class:        "a",
			wantPaths:    []string{"/w", "/x"},
			wantComplete: true,
		},
		{
			name: "a plan-level cap truncates the class too",
			plan: `{"storage_classes":["a"],
				"class_counts":{"a":{"matched_candidates":4,"eligible_candidates":2,"truncated":false,"truncation_reasons":[]}},
				"actions":[{"class":"a","candidate_root":"/x","path":"/x"}],
				"limits":{"truncated":true,"reasons":["max_action_bytes"]}}`,
			class:         "a",
			wantPaths:     []string{"/x"},
			wantComplete:  false,
			wantTruncated: "max_action_bytes",
		},
		{
			name:    "no class_counts entry is an error, not an empty set",
			plan:    `{"storage_classes":["a"],"class_counts":{},"actions":[],"limits":{"truncated":false,"reasons":[]}}`,
			class:   "a",
			wantErr: true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := PlanCandidateSet(json.RawMessage(test.plan), test.class)
			if test.wantErr {
				if err == nil {
					t.Fatal("expected an error")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if strings.Join(got.EligiblePaths.Paths, ",") != strings.Join(test.wantPaths, ",") {
				t.Errorf("eligible paths = %v, want %v", got.EligiblePaths.Paths, test.wantPaths)
			}
			if got.EligiblePaths.Complete != test.wantComplete {
				t.Errorf("eligible paths complete = %t, want %t", got.EligiblePaths.Complete, test.wantComplete)
			}
			if got.EligiblePaths.Truncation != test.wantTruncated {
				t.Errorf("eligible truncation = %q, want %q", got.EligiblePaths.Truncation, test.wantTruncated)
			}
		})
	}
}

func TestRemovePointer(t *testing.T) {
	document := func() any {
		var value any
		if err := json.Unmarshal([]byte(`{"capacity":{"free_bytes":1,"used_bytes":2,"total_bytes":3},"a~b":1}`), &value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	if _, err := RemovePointer(document(), "/capacity/free_bytes"); err != nil {
		t.Errorf("removing a present pointer failed: %v", err)
	}
	if _, err := RemovePointer(document(), "/a~0b"); err != nil {
		t.Errorf("escaped pointer token did not resolve: %v", err)
	}
	if _, err := RemovePointer(document(), "/capacity/absent"); err == nil {
		t.Error("an unresolvable pointer was silently ignored; the recipe would be describing a document hostctl no longer emits")
	}
	if _, err := RemovePointer(document(), "capacity"); err == nil {
		t.Error("accepted a string that is not an RFC 6901 pointer")
	}
}

// TestRemovePointerWildcard covers the one extension to RFC 6901: a recipe has
// to be able to declare "each volume's used_bytes moves" without asserting how
// many volumes the host has, and must not be able to use that extension to
// delete whole entries from the structural digest.
func TestRemovePointerWildcard(t *testing.T) {
	document := func(volumes string) any {
		var value any
		if err := json.Unmarshal([]byte(`{"devices":`+volumes+`,"capacity":{"free_bytes":1}}`), &value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	const two = `[{"id":"disk3s1","used_bytes":1},{"id":"disk3s2","used_bytes":2}]`

	stripped, err := RemovePointer(document(two), "/devices/*/used_bytes")
	if err != nil {
		t.Fatalf("wildcard pointer failed: %v", err)
	}
	data, err := json.Marshal(stripped)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "used_bytes") {
		t.Errorf("used_bytes survived the wildcard removal: %s", data)
	}
	if !strings.Contains(string(data), "disk3s2") {
		t.Errorf("the wildcard removed more than the named member: %s", data)
	}

	// The digest must still notice a volume appearing or disappearing: that is
	// the membership change the structural check exists to catch.
	first, err := RemovePointer(document(two), "/devices/*/used_bytes")
	if err != nil {
		t.Fatal(err)
	}
	second, err := RemovePointer(document(`[{"id":"disk3s1","used_bytes":9}]`), "/devices/*/used_bytes")
	if err != nil {
		t.Fatal(err)
	}
	firstData, _ := json.Marshal(first)
	secondData, _ := json.Marshal(second)
	if string(firstData) == string(secondData) {
		t.Error("losing a volume did not change the structure the digest is taken over")
	}

	for _, pointer := range []string{
		"/devices/*",              // would remove every element
		"/devices/0",              // would renumber siblings
		"/capacity/*/used_bytes",  // wildcard over a non-array
		"/devices/*/absent_field", // resolves to nothing
		"/devices/7/used_bytes",   // out of range
	} {
		if _, err := RemovePointer(document(two), pointer); err == nil {
			t.Errorf("pointer %q was accepted; it should fail closed", pointer)
		}
	}

	if _, err := RemovePointer(document(`[]`), "/devices/*/used_bytes"); err == nil {
		t.Error("a wildcard matching nothing was accepted; the recipe would be describing a shape hostctl no longer emits")
	}
}

// TestReadPointer holds the distinction the status comparison rests on: an
// absent member is data (it becomes an unavailable finding naming the pointer),
// while a pointer that disagrees with the document's shape is an error, because
// that means the recipe is describing a document neither tool emits.
func TestReadPointer(t *testing.T) {
	document := func() any {
		decoder := json.NewDecoder(strings.NewReader(
			`{"capacity":{"reference":"disk3","free_bytes":500,"backing_pool":null},
			  "devices":[{"id":"disk3s1"},{"id":"disk3s2"}],"a~b":7,"*":"star"}`))
		decoder.UseNumber()
		var value any
		if err := decoder.Decode(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}

	tests := []struct {
		name        string
		pointer     string
		wantValue   any
		wantPresent bool
		wantErrSub  string
	}{
		{name: "object member", pointer: "/capacity/reference", wantValue: "disk3", wantPresent: true},
		{name: "number member", pointer: "/capacity/free_bytes", wantValue: json.Number("500"), wantPresent: true},
		{
			// A member whose value is null is present. "reported as null" and
			// "not reported" are different claims about the other tool.
			name: "explicit null is present", pointer: "/capacity/backing_pool",
			wantValue: nil, wantPresent: true,
		},
		{name: "array index", pointer: "/devices/1/id", wantValue: "disk3s2", wantPresent: true},
		{name: "whole array", pointer: "/devices", wantPresent: true},
		{name: "escaped token", pointer: "/a~0b", wantValue: json.Number("7"), wantPresent: true},
		{name: "empty pointer names the document", pointer: "", wantPresent: true},
		{name: "absent object member", pointer: "/capacity/growth", wantPresent: false},
		{name: "absent under an absent parent", pointer: "/growth/bytes_per_hour", wantPresent: false},
		{name: "array index past the end", pointer: "/devices/9/id", wantPresent: false},
		{name: "not a pointer", pointer: "capacity", wantErrSub: "RFC 6901"},
		{name: "non-numeric array token", pointer: "/devices/first", wantErrSub: "does not index an array"},
		{name: "leading-zero array index", pointer: "/devices/01", wantErrSub: "leading zeros"},
		{name: "the after-last element", pointer: "/devices/-", wantErrSub: "after the last"},
		{name: "token under a scalar", pointer: "/capacity/reference/length", wantErrSub: "not inside a JSON object or array"},
		{name: "wildcard has no single value", pointer: "/devices/*/id", wantErrSub: "wildcard read has no single value"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			value, present, err := ReadPointer(document(), test.pointer)
			if test.wantErrSub != "" {
				if err == nil {
					t.Fatalf("pointer %q was accepted; expected an error mentioning %q", test.pointer, test.wantErrSub)
				}
				if !strings.Contains(err.Error(), test.wantErrSub) {
					t.Errorf("error %q does not mention %q", err, test.wantErrSub)
				}
				if present {
					t.Error("an errored read reported a present value")
				}
				return
			}
			if err != nil {
				t.Fatalf("pointer %q: %v", test.pointer, err)
			}
			if present != test.wantPresent {
				t.Fatalf("present = %t, want %t", present, test.wantPresent)
			}
			if test.wantValue != nil && value != test.wantValue {
				t.Errorf("value = %#v, want %#v", value, test.wantValue)
			}
			if !present && value != nil {
				t.Errorf("an absent member carried a value: %#v", value)
			}
		})
	}
}

// statusDocument decodes a JSON literal the way the recorder does, with
// UseNumber, so the tests compare the shapes the recorder actually hands to
// CompareStatusField.
func statusDocument(t *testing.T, literal string) any {
	t.Helper()
	decoder := json.NewDecoder(strings.NewReader(literal))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

func numericSpec(field string, tolerance, scale string) StatusField {
	spec := StatusField{
		Field: field, Kind: StatusNumeric,
		HostctlPointer: "/h", IncumbentPointer: "/i",
	}
	if tolerance != "" {
		value := json.Number(tolerance)
		spec.Tolerance = &value
		spec.ToleranceBasis = "fixed before the run from a calibration this test does not repeat"
	}
	if scale != "" {
		value := json.Number(scale)
		spec.IncumbentScale = &value
		spec.IncumbentScaleBasis = "the incumbent reports GiB; this converts to bytes"
	}
	return spec
}

func TestCompareStatusField(t *testing.T) {
	exact := StatusField{Field: "container_reference", Kind: StatusExact, HostctlPointer: "/h", IncumbentPointer: "/i"}
	count := StatusField{Field: "volume_membership_count", Kind: StatusCount, HostctlPointer: "/h", IncumbentPointer: "/i"}

	tests := []struct {
		name          string
		spec          StatusField
		hostctl       string
		incumbent     string
		want          Finding
		wantEvidence  []string
		wantTolerance bool
		check         func(*testing.T, Field)
	}{
		{
			name: "exact equal", spec: exact,
			hostctl: `{"h":"disk3"}`, incumbent: `{"i":"disk3"}`,
			want: FindingEqual,
		},
		{
			name: "exact unequal", spec: exact,
			hostctl: `{"h":"disk3"}`, incumbent: `{"i":"disk5"}`,
			want:         FindingUnequal,
			wantEvidence: []string{"different JSON values"},
			check: func(t *testing.T, field Field) {
				if field.HostctlValue != "disk3" || field.IncumbentValue != "disk5" {
					t.Errorf("values = %#v / %#v; both readings must be recorded", field.HostctlValue, field.IncumbentValue)
				}
			},
		},
		{
			// The two documents may be decoded differently; the same number
			// arriving as json.Number and as float64 is not a disagreement
			// between the two tools.
			name: "exact equal across number spellings", spec: exact,
			hostctl: `{"h":500}`, incumbent: `{"i":500.0}`,
			want: FindingEqual,
		},
		{
			name: "numeric equal", spec: numericSpec("free_bytes_status", "1073741824", ""),
			hostctl: `{"h":500000000000}`, incumbent: `{"i":500000000000}`,
			want: FindingEqual,
			check: func(t *testing.T, field Field) {
				if field.Tolerance != nil {
					t.Error("an exact match carries a tolerance, which invites reading it as approximate")
				}
			},
		},
		{
			name: "numeric within tolerance", spec: numericSpec("free_bytes_status", "1073741824", ""),
			hostctl: `{"h":500000000000}`, incumbent: `{"i":499999000000}`,
			want:          FindingWithinTolerance,
			wantTolerance: true,
			wantEvidence:  []string{"differ by 1000000", "fixed in the recipe before the run"},
			check: func(t *testing.T, field Field) {
				if field.Tolerance.Value != json.Number("1073741824") {
					t.Errorf("tolerance value = %#v, want the recipe's digits", field.Tolerance.Value)
				}
				if !field.Tolerance.FixedBeforeRun {
					t.Error("fixed_before_run is false")
				}
				if field.Tolerance.Basis == "" {
					t.Error("the attached tolerance has no basis")
				}
			},
		},
		{
			name: "numeric outside tolerance", spec: numericSpec("free_bytes_status", "1000", ""),
			hostctl: `{"h":500000000000}`, incumbent: `{"i":499999000000}`,
			want:         FindingUnequal,
			wantEvidence: []string{"beyond the 1000"},
			check: func(t *testing.T, field Field) {
				if field.Tolerance != nil {
					t.Error("an unequal finding carries a tolerance it did not meet")
				}
			},
		},
		{
			name: "numeric scaled into agreement", spec: numericSpec("growth_bytes_per_hour", "10737418240", "1073741824"),
			hostctl: `{"h":2147483648}`, incumbent: `{"i":2}`,
			want:         FindingEqual,
			wantEvidence: []string{"reported 2", "multiplied by 1073741824", "2147483648", "converts to bytes"},
			check: func(t *testing.T, field Field) {
				if field.IncumbentValue != json.Number("2147483648") {
					t.Errorf("incumbent_value = %#v, want the scaled reading that was actually compared", field.IncumbentValue)
				}
			},
		},
		{
			name: "numeric scaled and still unequal", spec: numericSpec("growth_bytes_per_hour", "", "1073741824"),
			hostctl: `{"h":0}`, incumbent: `{"i":40}`,
			want:         FindingUnequal,
			wantEvidence: []string{"42949672960"},
		},
		{
			name: "numeric declared over a string", spec: numericSpec("free_bytes_status", "1000", ""),
			hostctl: `{"h":"500 GB"}`, incumbent: `{"i":500}`,
			want:         FindingIndeterminate,
			wantEvidence: []string{"declared numeric", "is a string", "rather than coerced"},
			check: func(t *testing.T, field Field) {
				if field.HostctlValue != "500 GB" {
					t.Errorf("hostctl_value = %#v, want the value as reported", field.HostctlValue)
				}
			},
		},
		{
			name: "count equal", spec: count,
			hostctl: `{"h":["disk3s1","disk3s5"]}`, incumbent: `{"i":{"Macintosh HD":1,"Data":2}}`,
			want:         FindingEqual,
			wantEvidence: []string{"2 member(s)", "not comparable as sets"},
			check: func(t *testing.T, field Field) {
				assertMembers(t, field.HostctlValue, 2, []string{"disk3s1", "disk3s5"})
				assertMembers(t, field.IncumbentValue, 2, []string{"Data", "Macintosh HD"})
			},
		},
		{
			name: "count unequal", spec: count,
			hostctl: `{"h":["disk3s1","disk3s5","disk3s6"]}`, incumbent: `{"i":["Macintosh HD"]}`,
			want:         FindingUnequal,
			wantEvidence: []string{"hostctl reports 3 member(s)", "the incumbent 1", "not comparable as sets"},
			check: func(t *testing.T, field Field) {
				assertMembers(t, field.HostctlValue, 3, []string{"disk3s1", "disk3s5", "disk3s6"})
				assertMembers(t, field.IncumbentValue, 1, []string{"Macintosh HD"})
			},
		},
		{
			name: "count over a scalar", spec: count,
			hostctl: `{"h":3}`, incumbent: `{"i":["Macintosh HD"]}`,
			want:         FindingIndeterminate,
			wantEvidence: []string{"declared a member count", "is a number"},
		},
		{
			name: "hostctl pointer absent", spec: exact,
			hostctl: `{"other":"disk3"}`, incumbent: `{"i":"disk3"}`,
			want:         FindingUnavailableHostctl,
			wantEvidence: []string{"/h", "no member"},
			check: func(t *testing.T, field Field) {
				if field.IncumbentValue != "disk3" {
					t.Error("the incumbent's reading was dropped, so the omission reads as nothing being known")
				}
			},
		},
		{
			name: "incumbent pointer absent", spec: exact,
			hostctl: `{"h":"disk3"}`, incumbent: `{"other":"disk3"}`,
			want:         FindingUnavailableIncumbent,
			wantEvidence: []string{"/i", "no member"},
			check: func(t *testing.T, field Field) {
				if field.HostctlValue != "disk3" {
					t.Error("hostctl's reading was dropped")
				}
			},
		},
		{
			name: "both pointers absent", spec: exact,
			hostctl: `{"other":1}`, incumbent: `{"other":1}`,
			want:         FindingNotCompared,
			wantEvidence: []string{"/h", "/i"},
		},
		{
			name: "pointer disagrees with the document shape", spec: exact,
			hostctl: `{"h":{"nested":1}}`, incumbent: `{"i":"disk3"}`,
			// /i resolves; /h resolves too, so this is a plain unequal.
			want: FindingUnequal,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			field := CompareStatusField(test.spec,
				statusDocument(t, test.hostctl), statusDocument(t, test.incumbent))
			if field.Field != test.spec.Field {
				t.Errorf("field = %q, want %q; status entries carry no prefix", field.Field, test.spec.Field)
			}
			if field.Finding != test.want {
				t.Errorf("finding = %q, want %q (evidence: %s)", field.Finding, test.want, field.Evidence)
			}
			if err := field.Validate(); err != nil {
				t.Errorf("entry is not self-consistent: %v", err)
			}
			if test.wantTolerance != (field.Tolerance != nil) {
				t.Errorf("tolerance attached = %t, want %t", field.Tolerance != nil, test.wantTolerance)
			}
			for _, want := range test.wantEvidence {
				if !strings.Contains(field.Evidence, want) {
					t.Errorf("evidence %q does not mention %q", field.Evidence, want)
				}
			}
			if test.check != nil {
				test.check(t, field)
			}
		})
	}
}

// assertMembers holds the count kind's obligation: the entry records the actual
// collection next to the count, so a reader can see what was not compared.
func assertMembers(t *testing.T, value any, wantCount int, wantMembers []string) {
	t.Helper()
	recorded, isMap := value.(map[string]any)
	if !isMap {
		t.Fatalf("value = %#v, want an object carrying the count and the members", value)
	}
	if recorded["count"] != wantCount {
		t.Errorf("count = %#v, want %d", recorded["count"], wantCount)
	}
	members, isList := recorded["members"].([]string)
	if !isList {
		t.Fatalf("members = %#v, want the collection itself", recorded["members"])
	}
	if strings.Join(members, ",") != strings.Join(wantMembers, ",") {
		t.Errorf("members = %v, want %v (sorted)", members, wantMembers)
	}
}

// TestStatusFieldsUnavailable covers the case the recorder reaches when one
// side produced no readable document at all: every declared field is still
// emitted, because omission is not agreement.
func TestStatusFieldsUnavailable(t *testing.T) {
	specs := []StatusField{
		{Field: "container_reference", Kind: StatusExact, HostctlPointer: "/capacity/reference", IncumbentPointer: "/reference"},
		{Field: "free_bytes_status", Kind: StatusNumeric, HostctlPointer: "/capacity/free_bytes", IncumbentPointer: "/free_bytes"},
	}
	fields := StatusFieldsUnavailable(specs, FindingUnavailableIncumbent, "its output is not JSON: unexpected end of input")
	if len(fields) != len(specs) {
		t.Fatalf("emitted %d entries for %d declared fields", len(fields), len(specs))
	}
	for index, field := range fields {
		if field.Finding != FindingUnavailableIncumbent {
			t.Errorf("%s: finding = %q", field.Field, field.Finding)
		}
		if !strings.Contains(field.Evidence, specs[index].IncumbentPointer) {
			t.Errorf("%s: evidence does not name the pointer that could not be read: %s", field.Field, field.Evidence)
		}
		if !strings.Contains(field.Evidence, "unexpected end of input") {
			t.Errorf("%s: evidence does not carry the reason: %s", field.Field, field.Evidence)
		}
		if err := field.Validate(); err != nil {
			t.Errorf("%s: %v", field.Field, err)
		}
	}
}

// TestHostctlCandidateSetDeduplicatesExpansions pins the finding that motivated
// carrying candidate_root at all: a directory candidate expands into many
// actions, so building the comparison set from action paths compared a
// population the incumbent never enumerates. The set must name candidates.
func TestHostctlCandidateSetDeduplicatesExpansions(t *testing.T) {
	plan := `{"storage_classes":["a"],
		"class_counts":{"a":{"matched_candidates":2,"eligible_candidates":2,"truncated":false,"truncation_reasons":[]}},
		"actions":[
			{"class":"a","candidate_root":"/tmp/one","path":"/tmp/one/deep/leaf"},
			{"class":"a","candidate_root":"/tmp/one","path":"/tmp/one/deep"},
			{"class":"a","candidate_root":"/tmp/one","path":"/tmp/one"},
			{"class":"a","candidate_root":"/tmp/two","path":"/tmp/two"}],
		"limits":{"truncated":false,"reasons":[]}}`
	got, err := PlanCandidateSet(json.RawMessage(plan), "a")
	if err != nil {
		t.Fatalf("hostctlCandidateSet returned an error: %v", err)
	}
	want := []string{"/tmp/one", "/tmp/two"}
	if len(got.EligiblePaths.Paths) != len(want) {
		t.Fatalf("eligible paths = %v, want %v", got.EligiblePaths.Paths, want)
	}
	for i := range want {
		if got.EligiblePaths.Paths[i] != want[i] {
			t.Fatalf("eligible paths = %v, want %v", got.EligiblePaths.Paths, want)
		}
	}
}

func TestInventoryMatchedSetIsPreBudget(t *testing.T) {
	raw := `{"adapter":{"id":"storage/linux-fs","version":"0.1.0"},"observed_at":"2026-08-22T00:00:00Z","capacity":{"kind":"filesystem","reference":"1","uuid":null,"total_bytes":1,"free_bytes":1,"used_bytes":0,"allocation_unit_bytes":4096,"backing_pool":null,"evidence":["x"]},"devices":[{"device_identifier":"d","uuid":null,"name":"n","mount_point":"/","filesystem_type":"ext4","used_bytes":0}],"matched_set":{"classes":[{"name":"labelled-trash","matched_candidates":3,"eligible_candidates":2,"paths":["/tmp/c","/tmp/a","/tmp/b"],"matched_paths":["/tmp/c","/tmp/a","/tmp/b"],"eligible_paths":["/tmp/a","/tmp/b"]}]}}`
	got, err := InventoryMatchedSet(json.RawMessage(raw), "labelled-trash")
	if err != nil {
		t.Fatal(err)
	}
	if !got.MatchedPaths.Complete || !got.EligiblePaths.Complete || got.EligibleCount != 2 {
		t.Fatalf("matched_complete=%v eligible_complete=%v eligible=%d", got.MatchedPaths.Complete, got.EligiblePaths.Complete, got.EligibleCount)
	}
	want := []string{"/tmp/a", "/tmp/b", "/tmp/c"}
	if len(got.MatchedPaths.Paths) != len(want) {
		t.Fatalf("matched paths=%v want %v", got.MatchedPaths.Paths, want)
	}
	for i := range want {
		if got.MatchedPaths.Paths[i] != want[i] {
			t.Fatalf("matched paths=%v want %v", got.MatchedPaths.Paths, want)
		}
	}
	if _, err := InventoryMatchedSet(json.RawMessage(`{"devices":[]}`), "labelled-trash"); err == nil {
		t.Fatal("missing matched_set succeeded")
	}
	legacy := `{"matched_set":{"classes":[{"name":"labelled-trash","matched_candidates":1,"eligible_candidates":0,"paths":["/tmp/a"]}]}}`
	if _, err := InventoryMatchedSet(json.RawMessage(legacy), "labelled-trash"); err == nil || !strings.Contains(err.Error(), "matched_paths") {
		t.Fatalf("ambiguous legacy paths were accepted: %v", err)
	}
	missingZero := `{"matched_set":{"classes":[{"name":"labelled-trash","matched_candidates":0,"eligible_candidates":0,"paths":[],"matched_paths":[]}]}}`
	if _, err := InventoryMatchedSet(json.RawMessage(missingZero), "labelled-trash"); err == nil || !strings.Contains(err.Error(), "explicitly emit") {
		t.Fatalf("missing zero-count eligible_paths was accepted: %v", err)
	}
	contradictory := `{"matched_set":{"classes":[{"name":"labelled-trash","matched_candidates":1,"eligible_candidates":0,"paths":["/tmp/a"],"matched_paths":["/tmp/a"],"eligible_paths":["/tmp/a"]}]}}`
	if _, err := InventoryMatchedSet(json.RawMessage(contradictory), "labelled-trash"); err == nil || !strings.Contains(err.Error(), "eligible candidates") {
		t.Fatalf("eligible count/path contradiction was accepted: %v", err)
	}
	duplicate := `{"matched_set":{"classes":[{"name":"labelled-trash","matched_candidates":2,"eligible_candidates":0,"paths":["/tmp/a","/tmp/a"],"matched_paths":["/tmp/a","/tmp/a"],"eligible_paths":[]}]}}`
	if _, err := InventoryMatchedSet(json.RawMessage(duplicate), "labelled-trash"); err == nil || !strings.Contains(err.Error(), "duplicate matched_paths") {
		t.Fatalf("duplicate matched_paths was accepted: %v", err)
	}
	nonSubset := `{"matched_set":{"classes":[{"name":"labelled-trash","matched_candidates":1,"eligible_candidates":1,"paths":["/tmp/a"],"matched_paths":["/tmp/a"],"eligible_paths":["/tmp/b"]}]}}`
	if _, err := InventoryMatchedSet(json.RawMessage(nonSubset), "labelled-trash"); err == nil || !strings.Contains(err.Error(), "not a subset") {
		t.Fatalf("eligible path outside matched population was accepted: %v", err)
	}
}

// A plan without candidate_root predates candidate-atomic gating. Its action
// paths are an expansion, and silently comparing them would resurrect the
// defect as a wrong answer rather than an error.
func TestHostctlCandidateSetRefusesPlansWithoutCandidateRoot(t *testing.T) {
	plan := `{"storage_classes":["a"],
		"class_counts":{"a":{"matched_candidates":1,"eligible_candidates":1,"truncated":false,"truncation_reasons":[]}},
		"actions":[{"class":"a","path":"/tmp/one"}],
		"limits":{"truncated":false,"reasons":[]}}`
	if _, err := PlanCandidateSet(json.RawMessage(plan), "a"); err == nil {
		t.Fatal("a plan without candidate_root was accepted")
	}
}
