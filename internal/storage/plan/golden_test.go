package plan

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Git-on-my-level/hostctl/internal/storage/eval"
)

// canonicalBytesForTest runs the same encode/normalize/canonicalize pipeline as
// digest, stopping before sha256 so the test can assert on the bytes.
func canonicalBytesForTest(value any) (string, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return "", err
	}
	decoder := json.NewDecoder(bytes.NewReader(buffer.Bytes()))
	decoder.UseNumber()
	var decoded any
	if err := decoder.Decode(&decoded); err != nil {
		return "", err
	}
	buffer.Reset()
	if err := writeCanonical(&buffer, decoded); err != nil {
		return "", err
	}
	return buffer.String(), nil
}

// The plan digest is the security boundary for apply: apply re-derives it and
// refuses to act if it moved. plan_test.go proves the digest reacts to mutation,
// but nothing pins the actual bytes, so a change to the canonicalizer (member
// ordering, string escaping, number handling, or which members are digested)
// could keep every mutation test green while silently changing every digest in
// the field.
//
// This file pins one. goldenArtifact is a fully fixed Artifact literal -- no
// t.TempDir, no clock, no filesystem -- built directly rather than through
// Build, because Build's action paths are live filesystem paths that differ per
// run and would make any pin meaningless.
//
// If this test fails, the canonicalization changed. That is a breaking change to
// every recorded plan digest and needs an explicit decision, not a re-pin.
//
// Re-pinned once, deliberately, when actions gained candidate_root: safety
// gating is candidate-atomic and apply cannot group a plan's actions without
// it, so the field is required rather than optional and every plan digest moved.
// That was the explicit decision this comment asks for.
const goldenDigest = "sha256:33ad3a37e0485611f2444095260392e83f9c670dbb287e768b375ba6265eec80"

func goldenArtifact() Artifact {
	commit := "9f2c0b1d4e5a6b7c8d9e0f1a2b3c4d5e6f708192"
	clean := true
	return Artifact{
		SchemaVersion:       SchemaVersion,
		HostID:              "darwin:00000000-0000-4000-8000-000000000001",
		Class:               "storage",
		AdapterID:           "storage/darwin-apfs",
		AdapterVersion:      "2.1.0",
		HostctlMajorVersion: "0",
		CreatedAt:           "2026-08-19T12:00:00Z",
		ExpiresAt:           "2026-08-19T12:30:00Z",
		Prescription: ConfigBinding{
			Source: "/etc/hostctl/source",
			Digest: "sha256:1111111111111111111111111111111111111111111111111111111111111111",
			Commit: &commit,
			Clean:  &clean,
		},
		CapabilityDigest: "sha256:2222222222222222222222222222222222222222222222222222222222222222",
		StorageClasses:   []string{"build-artifacts", "cache"},
		ClassSelectorDigests: map[string]string{
			"build-artifacts": "sha256:3333333333333333333333333333333333333333333333333333333333333333",
			"cache":           "sha256:4444444444444444444444444444444444444444444444444444444444444444",
		},
		ClassCounts: map[string]ClassCounts{
			"build-artifacts": {MatchedCandidates: 4, EligibleCandidates: 3, PlannedCandidates: 2, PlannedActions: 3, VanishedCandidates: 1, Truncated: true, TruncationReasons: []string{"max_action_items"}},
			"cache":           {MatchedCandidates: 2, EligibleCandidates: 2, PlannedCandidates: 1, PlannedActions: 1, VanishedCandidates: 0, Truncated: false, TruncationReasons: []string{}},
		},
		Actions: []Action{
			{
				Class: "cache", CandidateRoot: "/var/tmp/hostctl-cache/cache-a", Path: "/var/tmp/hostctl-cache/cache-a/leaf",
				Operation: "remove_file", FilesystemIdentity: "16777232",
				TargetIdentity: Identity{Device: "16777232", Inode: "1001"},
				Metadata:       Metadata{Mode: 0o600, SizeBytes: 7, ModifiedAt: "2026-08-18T09:15:00Z"},
			},
			{
				Class: "cache", CandidateRoot: "/var/tmp/hostctl-cache/cache-a", Path: "/var/tmp/hostctl-cache/cache-a",
				Operation: "remove_directory", FilesystemIdentity: "16777232",
				TargetIdentity: Identity{Device: "16777232", Inode: "1000"},
				Metadata:       Metadata{Mode: 0o40755, SizeBytes: 96, ModifiedAt: "2026-08-18T09:15:00Z"},
			},
			{
				Class: "build-artifacts", CandidateRoot: "/var/tmp/worktrees/repo/.build", Path: "/var/tmp/worktrees/repo/.build",
				Operation: "remove_directory", FilesystemIdentity: "16777232",
				TargetIdentity: Identity{Device: "16777232", Inode: "2000"},
				Metadata:       Metadata{Mode: 0o40755, SizeBytes: 128, ModifiedAt: "2026-08-17T22:00:00Z"},
			},
		},
		Limits: Limits{
			MaxActionItems: 500, MaxActionBytes: 214748364800,
			PlannedActionItems: 3, PlannedActionBytes: 231,
			Truncated: true, Reasons: []string{"max_action_items"},
		},
	}
}

// TestPlanDigestGolden pins the exact digest of a fixed artifact. It is the
// canonical-bytes contract, not just an internal consistency check.
func TestPlanDigestGolden(t *testing.T) {
	got, err := digestWithoutArtifactDigest(goldenArtifact())
	if err != nil {
		t.Fatal(err)
	}
	if got != goldenDigest {
		t.Fatalf("plan canonicalization changed.\n  got  %s\n  want %s\nRe-pinning this value invalidates every plan digest already recorded on a host; treat it as a breaking change.", got, goldenDigest)
	}
	// Recomputation is stable across calls (map iteration order must not leak).
	for i := 0; i < 32; i++ {
		again, err := digestWithoutArtifactDigest(goldenArtifact())
		if err != nil {
			t.Fatal(err)
		}
		if again != got {
			t.Fatalf("digest is not deterministic across runs: %s then %s", got, again)
		}
	}
}

// TestPlanDigestExcludesItsOwnMember proves the digest member is not digested:
// an artifact already carrying a digest, and one carrying a wrong digest, both
// hash to the same value as one carrying none.
func TestPlanDigestExcludesItsOwnMember(t *testing.T) {
	bare := goldenArtifact()
	withDigest := goldenArtifact()
	withDigest.Digest = goldenDigest
	withWrongDigest := goldenArtifact()
	withWrongDigest.Digest = "sha256:deadbeef"

	for name, artifact := range map[string]Artifact{"bare": bare, "self": withDigest, "wrong": withWrongDigest} {
		got, err := digestWithoutArtifactDigest(artifact)
		if err != nil {
			t.Fatal(err)
		}
		if got != goldenDigest {
			t.Fatalf("%s artifact digested to %s, want %s: the digest member is being included in its own digest", name, got, goldenDigest)
		}
	}
}

func TestPressureEvidenceAndAgeSelectionAreDigestBound(t *testing.T) {
	criticalAge := 6.0
	artifact := goldenArtifact()
	artifact.Pressure = &eval.PressureEvidence{
		Tier: "critical", ObservedAt: "2026-09-05T12:00:00Z", CapacityKind: "filesystem",
		CapacityReference: "fixture", FreeBytes: 1, CriticalFreeGiB: 10, CriticalFreeBytes: 10 * (1 << 30),
	}
	artifact.AgeSelections = map[string]eval.AgeSelection{
		"cache": {IdleMinAgeHours: 24, CriticalMinAgeHours: &criticalAge, SelectedMinAgeHours: 6, Source: "critical_pressure"},
	}
	baseline, err := digestWithoutArtifactDigest(artifact)
	if err != nil {
		t.Fatal(err)
	}
	artifact.Pressure.FreeBytes++
	pressureChanged, err := digestWithoutArtifactDigest(artifact)
	if err != nil {
		t.Fatal(err)
	}
	if pressureChanged == baseline {
		t.Fatal("pressure evidence did not move the plan digest")
	}
	artifact.Pressure.FreeBytes--
	artifact.AgeSelections["cache"] = eval.AgeSelection{IdleMinAgeHours: 24, CriticalMinAgeHours: &criticalAge, SelectedMinAgeHours: 7, Source: "critical_pressure"}
	ageChanged, err := digestWithoutArtifactDigest(artifact)
	if err != nil {
		t.Fatal(err)
	}
	if ageChanged == baseline {
		t.Fatal("age selection evidence did not move the plan digest")
	}
}

// TestPlanDigestBindsEveryField flips one digest-bound field at a time and
// requires the digest to move. Anything that does not move the digest is a field
// an attacker could rewrite between plan and apply.
func TestPlanDigestBindsEveryField(t *testing.T) {
	mutations := map[string]func(*Artifact){
		"schema_version":          func(a *Artifact) { a.SchemaVersion = "2.1" },
		"host_id":                 func(a *Artifact) { a.HostID = "darwin:00000000-0000-4000-8000-000000000002" },
		"class":                   func(a *Artifact) { a.Class = "network" },
		"adapter_id":              func(a *Artifact) { a.AdapterID = "storage/linux-fs" },
		"adapter_version":         func(a *Artifact) { a.AdapterVersion = "2.1.1" },
		"hostctl_major_version":   func(a *Artifact) { a.HostctlMajorVersion = "1" },
		"created_at":              func(a *Artifact) { a.CreatedAt = "2026-08-19T12:00:01Z" },
		"expires_at":              func(a *Artifact) { a.ExpiresAt = "2026-08-19T13:30:00Z" },
		"prescription.source":     func(a *Artifact) { a.Prescription.Source = "/etc/hostctl/other" },
		"prescription.digest":     func(a *Artifact) { a.Prescription.Digest = strings.Replace(a.Prescription.Digest, "1111", "1112", 1) },
		"prescription.commit":     func(a *Artifact) { other := "0000000000000000000000000000000000000000"; a.Prescription.Commit = &other },
		"prescription.commit_nil": func(a *Artifact) { a.Prescription.Commit = nil },
		"prescription.clean":      func(a *Artifact) { dirty := false; a.Prescription.Clean = &dirty },
		"capability_digest":       func(a *Artifact) { a.CapabilityDigest = strings.Replace(a.CapabilityDigest, "2222", "2223", 1) },
		"storage_classes":         func(a *Artifact) { a.StorageClasses = []string{"cache", "build-artifacts"} },
		"storage_classes_extra":   func(a *Artifact) { a.StorageClasses = append(a.StorageClasses, "logs") },
		"class_selector_digests": func(a *Artifact) {
			a.ClassSelectorDigests["cache"] = strings.Replace(a.ClassSelectorDigests["cache"], "4444", "4445", 1)
		},
		"class_selector_key": func(a *Artifact) { a.ClassSelectorDigests["logs"] = a.ClassSelectorDigests["cache"] },
		"class_counts.matched": func(a *Artifact) {
			counts := a.ClassCounts["cache"]
			counts.MatchedCandidates++
			a.ClassCounts["cache"] = counts
		},
		"class_counts.eligible": func(a *Artifact) {
			counts := a.ClassCounts["cache"]
			counts.EligibleCandidates++
			a.ClassCounts["cache"] = counts
		},
		"class_counts.planned_candidates": func(a *Artifact) {
			counts := a.ClassCounts["cache"]
			counts.PlannedCandidates++
			a.ClassCounts["cache"] = counts
		},
		"class_counts.planned_actions": func(a *Artifact) {
			counts := a.ClassCounts["cache"]
			counts.PlannedActions++
			a.ClassCounts["cache"] = counts
		},
		"class_counts.vanished": func(a *Artifact) {
			counts := a.ClassCounts["cache"]
			counts.VanishedCandidates++
			a.ClassCounts["cache"] = counts
		},
		"class_counts.truncated": func(a *Artifact) {
			counts := a.ClassCounts["cache"]
			counts.Truncated = true
			a.ClassCounts["cache"] = counts
		},
		"class_counts.reasons": func(a *Artifact) {
			counts := a.ClassCounts["cache"]
			counts.TruncationReasons = []string{"max_action_bytes"}
			a.ClassCounts["cache"] = counts
		},
		"action.path":                 func(a *Artifact) { a.Actions[0].Path = "/var/tmp/hostctl-cache/cache-a/other" },
		"action.class":                func(a *Artifact) { a.Actions[0].Class = "build-artifacts" },
		"action.operation":            func(a *Artifact) { a.Actions[0].Operation = "remove_directory" },
		"action.expected_device":      func(a *Artifact) { a.Actions[0].FilesystemIdentity = "16777233" },
		"action.target_device":        func(a *Artifact) { a.Actions[0].TargetIdentity.Device = "16777233" },
		"action.target_inode":         func(a *Artifact) { a.Actions[0].TargetIdentity.Inode = "1002" },
		"action.mode":                 func(a *Artifact) { a.Actions[0].Metadata.Mode = 0o644 },
		"action.size":                 func(a *Artifact) { a.Actions[0].Metadata.SizeBytes = 8 },
		"action.modified_at":          func(a *Artifact) { a.Actions[0].Metadata.ModifiedAt = "2026-08-18T09:15:01Z" },
		"action.order":                func(a *Artifact) { a.Actions[0], a.Actions[1] = a.Actions[1], a.Actions[0] },
		"action.removed":              func(a *Artifact) { a.Actions = a.Actions[:2] },
		"limits.max_action_items":     func(a *Artifact) { a.Limits.MaxActionItems = 501 },
		"limits.max_action_bytes":     func(a *Artifact) { a.Limits.MaxActionBytes = 214748364801 },
		"limits.planned_action_items": func(a *Artifact) { a.Limits.PlannedActionItems = 4 },
		"limits.planned_action_bytes": func(a *Artifact) { a.Limits.PlannedActionBytes = 232 },
		"limits.truncated":            func(a *Artifact) { a.Limits.Truncated = false },
		"limits.reasons":              func(a *Artifact) { a.Limits.Reasons = []string{"max_action_bytes"} },
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			artifact := goldenArtifact()
			mutate(&artifact)
			got, err := digestWithoutArtifactDigest(artifact)
			if err != nil {
				t.Fatal(err)
			}
			if got == goldenDigest {
				t.Fatalf("mutating %s did not change the plan digest: the field is not digest-bound", name)
			}
		})
	}
}

// TestCanonicalBytesGolden pins the canonical serialization itself, so a failure
// distinguishes "the bytes changed" from "sha256 changed".
func TestCanonicalBytesGolden(t *testing.T) {
	artifact := goldenArtifact()
	artifact.Digest = ""
	canonical, err := canonicalBytesForTest(artifact)
	if err != nil {
		t.Fatal(err)
	}
	const prefix = `{"actions":[{"candidate_root":"/var/tmp/hostctl-cache/cache-a","class":"cache","expected_filesystem_device":"16777232","metadata":{"mode":384,"modified_at":"2026-08-18T09:15:00Z","size_bytes":7},"operation":"remove_file","path":"/var/tmp/hostctl-cache/cache-a/leaf"`
	if !strings.HasPrefix(canonical, prefix) {
		t.Fatalf("canonical member ordering changed.\n  got  %s\n  want prefix %s", canonical[:min(len(canonical), len(prefix)+40)], prefix)
	}
	// The top-level object must carry no "digest" member. (Nested "digest"
	// members under prescription, and capability_digest, are digest-bound and
	// must stay.)
	var top map[string]json.RawMessage
	if err := json.Unmarshal([]byte(canonical), &top); err != nil {
		t.Fatal(err)
	}
	if _, leaked := top["digest"]; leaked {
		t.Fatalf("the digest member leaked into the canonical bytes: %s", canonical)
	}
	if _, ok := top["prescription"]; !ok {
		t.Fatalf("canonical bytes lost the prescription binding: %s", canonical)
	}
}
