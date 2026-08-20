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

func set(class string, discovered, eligible int, complete bool, truncation string, paths ...string) CandidateSet {
	return CandidateSet{
		Class:           class,
		DiscoveredCount: discovered,
		EligibleCount:   eligible,
		Paths:           paths,
		PathsComplete:   complete,
		Truncation:      truncation,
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
				class + ".candidate_set_stable":    FindingEqual,
				class + ".discovered_count":        FindingEqual,
				class + ".eligible_count":          FindingEqual,
				class + ".candidate_paths":         FindingEqual,
				class + ".incumbent_paths_covered": FindingEqual,
				class + ".hostctl_only_paths":      FindingEqual,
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
				class + ".discovered_count":        FindingUnequal,
				class + ".eligible_count":          FindingUnequal,
				class + ".candidate_paths":         FindingUnequal,
				class + ".incumbent_paths_covered": FindingUnequal,
				class + ".hostctl_only_paths":      FindingEqual,
			},
			wantEvidence: map[string][]string{
				class + ".incumbent_paths_covered": {"/z"},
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
				class + ".hostctl_only_paths":      FindingHostctlOnly,
				class + ".incumbent_paths_covered": FindingEqual,
				class + ".candidate_paths":         FindingUnequal,
			},
			wantEvidence: map[string][]string{
				class + ".hostctl_only_paths": {"/only-hostctl"},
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
				class + ".candidate_paths":         FindingNotCompared,
				class + ".hostctl_only_paths":      FindingNotCompared,
				class + ".incumbent_paths_covered": FindingEqual,
			},
			wantEvidence: map[string][]string{
				class + ".candidate_paths": {"max_action_items", "printed list capped at 40 of 71"},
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
				class + ".incumbent_paths_covered": FindingEqual,
				class + ".candidate_paths":         FindingNotCompared,
				class + ".hostctl_only_paths":      FindingNotCompared,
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
				class + ".incumbent_paths_covered": FindingNotCompared,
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
				class + ".discovered_count": FindingUnavailableIncumbent,
				class + ".eligible_count":   FindingUnavailableIncumbent,
				class + ".candidate_paths":  FindingEqual,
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
				class + ".candidate_set_stable":    FindingIndeterminate,
				class + ".discovered_count":        FindingIndeterminate,
				class + ".eligible_count":          FindingIndeterminate,
				class + ".candidate_paths":         FindingIndeterminate,
				class + ".incumbent_paths_covered": FindingIndeterminate,
				class + ".hostctl_only_paths":      FindingIndeterminate,
			},
			wantEvidence: map[string][]string{
				class + ".candidate_paths": {"/b"},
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
				class + ".candidate_set_stable":    FindingEqual,
				class + ".discovered_count":        FindingUnavailableIncumbent,
				class + ".candidate_paths":         FindingUnavailableIncumbent,
				class + ".incumbent_paths_covered": FindingUnavailableIncumbent,
				class + ".hostctl_only_paths":      FindingUnavailableIncumbent,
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
				class + ".candidate_paths":      FindingUnavailableHostctl,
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
				"candidate_set_stable", "discovered_count", "eligible_count",
				"candidate_paths", "incumbent_paths_covered", "hostctl_only_paths",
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
	value, ok := indexed["scratch-tmp.candidate_paths"].HostctlValue.([]string)
	if !ok {
		t.Fatalf("hostctl_value is %T, want []string", indexed["scratch-tmp.candidate_paths"].HostctlValue)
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
				"actions":[{"class":"a","path":"/x"},{"class":"b","path":"/y"},{"class":"a","path":"/w"}],
				"limits":{"truncated":false,"reasons":[]}}`,
			class:        "a",
			wantPaths:    []string{"/w", "/x"},
			wantComplete: true,
		},
		{
			name: "a plan-level cap truncates the class too",
			plan: `{"storage_classes":["a"],
				"class_counts":{"a":{"matched_candidates":4,"eligible_candidates":2,"truncated":false,"truncation_reasons":[]}},
				"actions":[{"class":"a","path":"/x"}],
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
			if strings.Join(got.Paths, ",") != strings.Join(test.wantPaths, ",") {
				t.Errorf("paths = %v, want %v", got.Paths, test.wantPaths)
			}
			if got.PathsComplete != test.wantComplete {
				t.Errorf("paths_complete = %t, want %t", got.PathsComplete, test.wantComplete)
			}
			if got.Truncation != test.wantTruncated {
				t.Errorf("truncation = %q, want %q", got.Truncation, test.wantTruncated)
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
