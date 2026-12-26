package apply

import (
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/contract"
	storageplan "github.com/Git-on-my-level/hostctl/internal/storage/plan"
)

var (
	fixtureNow      = time.Date(2026, 8, 19, 12, 10, 0, 0, time.UTC)
	fixtureHostID   = "darwin:00000000-0000-4000-8000-000000000001"
	fixtureConfig   = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	fixtureAdapter  = "storage/darwin-apfs"
	fixtureAdapterV = "2.1.0"
	fixtureHostctlV = "0.3.0-m2"
)

// fixtureCapabilities is a satisfactory live projection: supported, executable,
// completely probed, and unexpired.
//
// Its probe window is anchored to the apply-time clock rather than to a fixed
// instant, because that is what a real apply sees: capabilities are re-probed at
// apply time, so their freshness window always straddles "now". Cases that need
// stale probe evidence say so explicitly instead of getting it as a side effect
// of moving the clock, which would confuse the probe-freshness gate with the
// plan-expiry gate -- the two clocks SPEC section 6 insists are different.
func fixtureCapabilities(now time.Time) contract.CapabilitySet {
	evidence := "statfs(2) on the container"
	constraint := contract.Constraint{Value: true, Basis: "probe", Evidence: &evidence, EvidenceKind: "direct"}
	capability := contract.Capability{
		Status: "supported", Executable: true,
		Constraints: map[string]contract.Constraint{"target_identity": constraint},
		ProbedAt:    now.UTC().Format(time.RFC3339), ValidUntil: now.UTC().Add(30 * time.Second).Format(time.RFC3339),
		ProbeState: "complete",
	}
	return contract.CapabilitySet{"class_apply": capability, "free_space": capability}
}

// fixtureArtifact is a plan that must validate cleanly. Every fault-injection
// case starts from this and changes exactly one thing, so a case that produces
// an unexpected refusal has proved that the one field it touched is bound.
func fixtureArtifact(t *testing.T) storageplan.Artifact {
	t.Helper()
	commit := "9f2c0b1d4e5a6b7c8d9e0f1a2b3c4d5e6f708192"
	clean := true
	capabilityDigest, err := fixtureCapabilities(fixtureNow).StableDigest()
	if err != nil {
		t.Fatal(err)
	}
	artifact := storageplan.Artifact{
		SchemaVersion: storageplan.SchemaVersion, HostID: fixtureHostID, Class: "storage",
		AdapterID: fixtureAdapter, AdapterVersion: fixtureAdapterV, HostctlMajorVersion: "0",
		CreatedAt: "2026-08-19T12:00:00Z", ExpiresAt: "2026-08-19T12:30:00Z",
		Prescription: storageplan.ConfigBinding{
			Source: "/etc/hostctl/source", Digest: fixtureConfig, Commit: &commit, Clean: &clean,
		},
		CapabilityDigest: capabilityDigest,
		StorageClasses:   []string{"cache"},
		ClassSelectorDigests: map[string]string{
			"cache": "sha256:4444444444444444444444444444444444444444444444444444444444444444",
		},
		ClassCounts: map[string]storageplan.ClassCounts{
			"cache": {MatchedCandidates: 2, EligibleCandidates: 2, PlannedCandidates: 1, PlannedActions: 2, TruncationReasons: []string{}},
		},
		Actions: []storageplan.Action{
			{
				Class: "cache", CandidateRoot: "/var/tmp/hostctl-cache/cache-a", Path: "/var/tmp/hostctl-cache/cache-a/leaf", Operation: "remove_file",
				FilesystemIdentity: "16777232", TargetIdentity: storageplan.Identity{Device: "16777232", Inode: "1001"},
				Metadata: storageplan.Metadata{Mode: 0o600, SizeBytes: 7, ModifiedAt: "2026-08-18T09:15:00Z"},
			},
			{
				Class: "cache", CandidateRoot: "/var/tmp/hostctl-cache/cache-a", Path: "/var/tmp/hostctl-cache/cache-a", Operation: "remove_directory",
				FilesystemIdentity: "16777232", TargetIdentity: storageplan.Identity{Device: "16777232", Inode: "1000"},
				Metadata: storageplan.Metadata{Mode: 0o40755, SizeBytes: 96, ModifiedAt: "2026-08-18T09:15:00Z"},
			},
		},
		Limits: storageplan.Limits{
			MaxActionItems: 500, MaxActionBytes: 214748364800,
			PlannedActionItems: 2, PlannedActionBytes: 103, Reasons: []string{},
		},
	}
	return reseal(t, artifact)
}

// reseal recomputes the artifact's own digest, so a fault-injection case can
// choose whether it is forging a plan (mutate, do not reseal: digest refuses) or
// testing a field's own gate (mutate and reseal: only that gate refuses).
func reseal(t *testing.T, artifact storageplan.Artifact) storageplan.Artifact {
	t.Helper()
	digest, err := storageplan.Digest(artifact)
	if err != nil {
		t.Fatal(err)
	}
	artifact.Digest = digest
	return artifact
}

func fixtureInput() ValidateInput {
	return ValidateInput{
		HostID: fixtureHostID, Class: "storage",
		AdapterID: fixtureAdapter, AdapterVersion: fixtureAdapterV,
		HostctlVersion: fixtureHostctlV,
		ConfigState:    "ready", ConfigDigest: fixtureConfig,
		Capabilities:         fixtureCapabilities(fixtureNow),
		RequiredCapabilities: []string{"class_apply"},
		Now:                  fixtureNow,
	}
}

func TestValidateAppliesActionBudgetsPerClass(t *testing.T) {
	artifact := fixtureArtifact(t)
	second := append([]storageplan.Action(nil), artifact.Actions...)
	for index := range second {
		second[index].Class = "logs"
		second[index].CandidateRoot = strings.Replace(second[index].CandidateRoot, "hostctl-cache/cache-a", "hostctl-logs/log-a", 1)
		second[index].Path = strings.Replace(second[index].Path, "hostctl-cache/cache-a", "hostctl-logs/log-a", 1)
		second[index].TargetIdentity.Inode = "200" + string(rune('0'+index))
	}
	artifact.StorageClasses = []string{"cache", "logs"}
	artifact.ClassSelectorDigests["logs"] = "sha256:5555555555555555555555555555555555555555555555555555555555555555"
	artifact.ClassCounts["logs"] = storageplan.ClassCounts{MatchedCandidates: 1, EligibleCandidates: 1, PlannedCandidates: 1, PlannedActions: 2, TruncationReasons: []string{}}
	artifact.Actions = append(artifact.Actions, second...)
	artifact.Limits.MaxActionItems = 2
	artifact.Limits.MaxActionBytes = 103
	artifact.Limits.PlannedActionItems = 4
	artifact.Limits.PlannedActionBytes = 206
	artifact = reseal(t, artifact)

	if refusals := Validate(artifact, fixtureInput()); len(refusals) != 0 {
		t.Fatalf("two classes that each fit one class budget were refused: %+v", refusals)
	}
}

// setClock moves apply time and re-probes the capabilities with it, which is
// what a real apply at that instant would have observed.
func setClock(input *ValidateInput, now time.Time) {
	input.Now = now
	input.Capabilities = fixtureCapabilities(now)
}

func codesOf(refusals []Refusal) []string {
	codes := make([]string, 0, len(refusals))
	for _, refusal := range refusals {
		codes = append(codes, refusal.Code)
	}
	sort.Strings(codes)
	return codes
}

// TestValidateAcceptsAFreshPlan proves the fixture is genuinely valid, without
// which every rejection test below would pass for the wrong reason.
func TestValidateAcceptsAFreshPlan(t *testing.T) {
	if refusals := Validate(fixtureArtifact(t), fixtureInput()); len(refusals) != 0 {
		t.Fatalf("a fresh, matching plan was refused: %+v", refusals)
	}
}

func TestValidateBoundedBatchIsAutoOnlyAndDigestBound(t *testing.T) {
	artifact := fixtureArtifact(t)
	artifact.Batch = &storageplan.BoundedBatch{
		Mode: storageplan.BoundedBatchMode, SourceProjectionTruncated: true,
		SelectionOrder: storageplan.BoundedBatchSelectionOrder, CandidateBytesBasis: storageplan.BoundedBatchBytesBasis,
		SelectedCandidatesComplete: true, EligibleSetComplete: true, BacklogRemaining: true,
		SelectedCandidates: 1, DeferredCandidates: 1, SelectedCandidateBytes: 103, DeferredCandidateBytes: 211,
		StopReasons: []string{"max_action_items"}, NextRun: storageplan.BoundedBatchNextRun,
		Classes: map[string]storageplan.BoundedBatchClass{"cache": {
			EligibleCandidates: 2, SelectedCandidates: 1, DeferredCandidates: 1,
			SelectedCandidateBytes: 103, DeferredCandidateBytes: 211, StopReasons: []string{"max_action_items"},
		}},
	}
	artifact = reseal(t, artifact)
	if got := codesOf(Validate(artifact, fixtureInput())); strings.Join(got, ",") != ReasonBoundedBatchUnsupported {
		t.Fatalf("attended apply refusal codes=%v", got)
	}
	input := fixtureInput()
	input.AllowBoundedBatch = true
	if refusals := Validate(artifact, input); len(refusals) != 0 {
		t.Fatalf("in-process bounded batch refused: %+v", refusals)
	}
	artifact.Batch.DeferredCandidateBytes++
	artifact = reseal(t, artifact)
	if got := codesOf(Validate(artifact, input)); !containsString(got, ReasonActionCountMismatch) {
		t.Fatalf("tampered batch accounting refusal codes=%v", got)
	}
}

func TestValidateBoundedBatchRequiresCompleteContiguousCandidateExpansion(t *testing.T) {
	artifact := fixtureArtifact(t)
	artifact.Batch = &storageplan.BoundedBatch{
		Mode: storageplan.BoundedBatchMode, SourceProjectionTruncated: true,
		SelectionOrder: storageplan.BoundedBatchSelectionOrder, CandidateBytesBasis: storageplan.BoundedBatchBytesBasis,
		SelectedCandidatesComplete: true, EligibleSetComplete: true, BacklogRemaining: true,
		SelectedCandidates: 1, DeferredCandidates: 1, SelectedCandidateBytes: 103, DeferredCandidateBytes: 211,
		StopReasons: []string{"max_action_items"}, NextRun: storageplan.BoundedBatchNextRun,
		Classes: map[string]storageplan.BoundedBatchClass{"cache": {
			EligibleCandidates: 2, SelectedCandidates: 1, DeferredCandidates: 1,
			SelectedCandidateBytes: 103, DeferredCandidateBytes: 211, StopReasons: []string{"max_action_items"},
		}},
	}
	artifact.Actions = artifact.Actions[:1]
	counts := artifact.ClassCounts["cache"]
	counts.PlannedActions = 1
	artifact.ClassCounts["cache"] = counts
	artifact.Limits.PlannedActionItems = 1
	artifact.Limits.PlannedActionBytes = artifact.Actions[0].Metadata.SizeBytes
	artifact = reseal(t, artifact)
	input := fixtureInput()
	input.AllowBoundedBatch = true
	if got := codesOf(Validate(artifact, input)); !containsString(got, ReasonActionCountMismatch) {
		t.Fatalf("incomplete candidate expansion refusal codes=%v", got)
	}
}

func TestValidateBoundedBatchAcceptsFileCandidateRoot(t *testing.T) {
	artifact := fixtureArtifact(t)
	fileRoot := "/var/tmp/hostctl-cache/lockfile"
	artifact.Actions = []storageplan.Action{{
		Class: "cache", CandidateRoot: fileRoot, Path: fileRoot, Operation: "remove_file",
		FilesystemIdentity: "16777232", TargetIdentity: storageplan.Identity{Device: "16777232", Inode: "2001"},
		Metadata: storageplan.Metadata{Mode: 0o600, SizeBytes: 3, ModifiedAt: "2026-08-18T09:15:00Z"},
	}}
	artifact.ClassCounts["cache"] = storageplan.ClassCounts{
		MatchedCandidates: 2, EligibleCandidates: 2, PlannedCandidates: 1, PlannedActions: 1, TruncationReasons: []string{},
	}
	artifact.Limits.PlannedActionItems = 1
	artifact.Limits.PlannedActionBytes = 3
	artifact.Batch = &storageplan.BoundedBatch{
		Mode: storageplan.BoundedBatchMode, SourceProjectionTruncated: true,
		SelectionOrder: storageplan.BoundedBatchSelectionOrder, CandidateBytesBasis: storageplan.BoundedBatchBytesBasis,
		SelectedCandidatesComplete: true, EligibleSetComplete: true, BacklogRemaining: true,
		SelectedCandidates: 1, DeferredCandidates: 1, SelectedCandidateBytes: 3, DeferredCandidateBytes: 211,
		StopReasons: []string{"max_action_items"}, NextRun: storageplan.BoundedBatchNextRun,
		Classes: map[string]storageplan.BoundedBatchClass{"cache": {
			EligibleCandidates: 2, SelectedCandidates: 1, DeferredCandidates: 1,
			SelectedCandidateBytes: 3, DeferredCandidateBytes: 211, StopReasons: []string{"max_action_items"},
		}},
	}
	artifact = reseal(t, artifact)
	input := fixtureInput()
	input.AllowBoundedBatch = true
	if got := codesOf(Validate(artifact, input)); len(got) != 0 {
		t.Fatalf("file candidate batch refusal codes=%v", got)
	}
}

func TestValidateLargestBoundedBatchAllowsEqualActionBytes(t *testing.T) {
	artifact := storageplan.Artifact{
		Actions: []storageplan.Action{
			{Class: "cache", CandidateRoot: "/var/tmp/cache/b", Path: "/var/tmp/cache/b", Operation: "remove_file", Metadata: storageplan.Metadata{Mode: 0o600, SizeBytes: 10}},
			{Class: "cache", CandidateRoot: "/var/tmp/cache/a", Path: "/var/tmp/cache/a", Operation: "remove_file", Metadata: storageplan.Metadata{Mode: 0o600, SizeBytes: 10}},
		},
		Batch: &storageplan.BoundedBatch{
			SelectionOrder: storageplan.BoundedBatchSelectionOrderLargest,
			Classes: map[string]storageplan.BoundedBatchClass{"cache": {
				SelectedCandidates:     2,
				SelectedCandidateOrder: []string{"/var/tmp/cache/b", "/var/tmp/cache/a"},
			}},
		},
	}
	if mismatches := boundedBatchActionStructureMismatches(artifact); len(mismatches) != 0 {
		t.Fatalf("equal expanded bytes were rejected: %v", mismatches)
	}
	artifact.Actions[1].Metadata.SizeBytes = 20
	if mismatches := boundedBatchActionStructureMismatches(artifact); len(mismatches) != 0 {
		t.Fatalf("post-evaluation expansion drift was rejected: %v", mismatches)
	}
}

func TestValidateLargestBoundedBatchRequiresRecordedRootOrder(t *testing.T) {
	artifact := storageplan.Artifact{
		Actions: []storageplan.Action{
			{Class: "cache", CandidateRoot: "/var/tmp/cache/b", Path: "/var/tmp/cache/b", Operation: "remove_file", Metadata: storageplan.Metadata{Mode: 0o600, SizeBytes: 10}},
		},
		Batch: &storageplan.BoundedBatch{
			SelectionOrder: storageplan.BoundedBatchSelectionOrderLargest,
			Classes:        map[string]storageplan.BoundedBatchClass{"cache": {SelectedCandidates: 1}},
		},
	}
	if mismatches := boundedBatchActionStructureMismatches(artifact); len(mismatches) == 0 {
		t.Fatal("largest-first batch without recorded root order was accepted")
	}
}

func TestValidateAdministrativeActionsRequireWorktreeApplySupport(t *testing.T) {
	artifact := fixtureArtifact(t)
	admin := artifact.Actions[0]
	admin.Scope = storageplan.ScopeAdministrative
	admin.Path = "/var/tmp/hostctl-repo/.git/worktrees/cache-a/HEAD"
	artifact.Actions = append(artifact.Actions, admin)
	artifact.Limits.PlannedActionItems++
	artifact.Limits.PlannedActionBytes += admin.Metadata.SizeBytes
	counts := artifact.ClassCounts["cache"]
	counts.PlannedActions++
	artifact.ClassCounts["cache"] = counts
	artifact = reseal(t, artifact)

	input := fixtureInput()
	if got := codesOf(Validate(artifact, input)); !containsString(got, ReasonWorktreeDestroyUnsupported) {
		t.Fatalf("unsupported worktree refusal codes=%v", got)
	}
	input.AllowWorktreeDestroy = true
	input.WorktreeClasses = map[string]bool{"cache": true}
	if refusals := Validate(artifact, input); len(refusals) != 0 {
		t.Fatalf("supported worktree artifact refused: %+v", refusals)
	}
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// TestValidateRejectionTable is SPEC section 6's whole-plan rejection table as
// fault injection: start from a valid plan, change one thing, and require
// exactly the expected refusal set. "Exactly" matters in both directions -- a
// missing code is a gate that does not exist, and an extra one is a gate that
// fires on unrelated changes and will train operators to ignore it.
func TestValidateRejectionTable(t *testing.T) {
	cases := map[string]struct {
		mutate func(*testing.T, *storageplan.Artifact, *ValidateInput)
		want   []string
	}{
		// A worktree's deregistration actions are outside the candidate root by
		// design. Apply now authorises them; they must not be refused as
		// malformed or as an unsupported destroy.
		"whole-worktree deregistration is accepted when scoped": {
			mutate: func(t *testing.T, a *storageplan.Artifact, input *ValidateInput) {
				admin := a.Actions[0]
				admin.Scope = storageplan.ScopeAdministrative
				admin.Path = "/var/tmp/hostctl-repo/.git/worktrees/cache-a/HEAD"
				a.Actions = append(a.Actions, admin)
				a.Limits.PlannedActionItems = len(a.Actions)
				a.Limits.PlannedActionBytes += admin.Metadata.SizeBytes
				counts := a.ClassCounts["cache"]
				counts.PlannedActions++
				a.ClassCounts["cache"] = counts
				*a = reseal(t, *a)
				input.AllowWorktreeDestroy = true
				input.WorktreeClasses = map[string]bool{"cache": true}
			},
			want: []string{},
		},
		"an unknown action scope is malformed": {
			mutate: func(t *testing.T, a *storageplan.Artifact, _ *ValidateInput) {
				a.Actions[0].Scope = "somewhere-else"
				*a = reseal(t, *a)
			},
			want: []string{ReasonMalformedAction},
		},
		"forged plan: content changed without resealing": {
			mutate: func(_ *testing.T, a *storageplan.Artifact, _ *ValidateInput) {
				a.Actions[0].Path = "/var/tmp/hostctl-cache/cache-a/other"
			},
			want: []string{ReasonDigestMismatch},
		},
		"forged plan: digest replaced": {
			mutate: func(_ *testing.T, a *storageplan.Artifact, _ *ValidateInput) {
				a.Digest = "sha256:0000000000000000000000000000000000000000000000000000000000000000"
			},
			want: []string{ReasonDigestMismatch},
		},
		"plan carries no digest": {
			mutate: func(_ *testing.T, a *storageplan.Artifact, _ *ValidateInput) { a.Digest = "" },
			want:   []string{ReasonDigestMismatch},
		},
		"unsupported schema version": {
			mutate: func(t *testing.T, a *storageplan.Artifact, _ *ValidateInput) {
				a.SchemaVersion = "3.0"
				*a = reseal(t, *a)
			},
			want: []string{ReasonSchemaUnsupported},
		},
		"planned on another host": {
			mutate: func(t *testing.T, a *storageplan.Artifact, _ *ValidateInput) {
				a.HostID = "darwin:00000000-0000-4000-8000-000000000002"
				*a = reseal(t, *a)
			},
			want: []string{ReasonHostMismatch},
		},
		"host identity changed under the plan": {
			mutate: func(_ *testing.T, _ *storageplan.Artifact, in *ValidateInput) {
				in.HostID = "darwin:00000000-0000-4000-8000-00000000000f"
			},
			want: []string{ReasonHostMismatch},
		},
		"plan is for another class": {
			mutate: func(t *testing.T, a *storageplan.Artifact, _ *ValidateInput) {
				a.Class = "secrets"
				*a = reseal(t, *a)
			},
			want: []string{ReasonClassMismatch},
		},
		"another adapter would execute it": {
			mutate: func(_ *testing.T, _ *storageplan.Artifact, in *ValidateInput) {
				in.AdapterID = "storage/linux-fs"
			},
			want: []string{ReasonAdapterMismatch},
		},
		"adapter major version moved": {
			mutate: func(_ *testing.T, _ *storageplan.Artifact, in *ValidateInput) {
				in.AdapterVersion = "3.0.0"
			},
			want: []string{ReasonAdapterMismatch},
		},
		"adapter minor version moved is not a refusal": {
			mutate: func(_ *testing.T, _ *storageplan.Artifact, in *ValidateInput) {
				in.AdapterVersion = "2.9.7"
			},
			want: nil,
		},
		"hostctl major version moved": {
			mutate: func(_ *testing.T, _ *storageplan.Artifact, in *ValidateInput) {
				in.HostctlVersion = "1.0.0"
			},
			want: []string{ReasonHostctlVersionMismatch},
		},
		"config source is not ready": {
			mutate: func(_ *testing.T, _ *storageplan.Artifact, in *ValidateInput) {
				in.ConfigState = "dirty"
			},
			want: []string{ReasonConfigNotReady},
		},
		"config source is absent": {
			mutate: func(_ *testing.T, _ *storageplan.Artifact, in *ValidateInput) {
				in.ConfigState, in.ConfigDigest = "absent", ""
			},
			want: []string{ReasonConfigNotReady, ReasonConfigChanged},
		},
		"prescription content changed after planning": {
			mutate: func(_ *testing.T, _ *storageplan.Artifact, in *ValidateInput) {
				in.ConfigDigest = strings.Replace(fixtureConfig, "1111", "1112", 1)
			},
			want: []string{ReasonConfigChanged},
		},
		"created_at beyond the skew allowance": {
			mutate: func(t *testing.T, a *storageplan.Artifact, _ *ValidateInput) {
				a.CreatedAt = "2026-08-19T12:20:00Z"
				*a = reseal(t, *a)
			},
			want: []string{ReasonFutureDated},
		},
		"created_at inside the skew allowance is not a refusal": {
			mutate: func(t *testing.T, a *storageplan.Artifact, _ *ValidateInput) {
				// 4 minutes 59 seconds ahead: inside the 300s tolerance.
				a.CreatedAt = "2026-08-19T12:14:59Z"
				*a = reseal(t, *a)
			},
			want: nil,
		},
		"plan already expired": {
			mutate: func(_ *testing.T, _ *storageplan.Artifact, in *ValidateInput) {
				setClock(in, time.Date(2026, 8, 19, 12, 31, 0, 0, time.UTC))
			},
			want: []string{ReasonExpired},
		},
		"plan expires exactly now": {
			mutate: func(_ *testing.T, _ *storageplan.Artifact, in *ValidateInput) {
				setClock(in, time.Date(2026, 8, 19, 12, 30, 0, 0, time.UTC))
			},
			want: []string{ReasonExpired},
		},
		"plan expires one second from now": {
			mutate: func(_ *testing.T, _ *storageplan.Artifact, in *ValidateInput) {
				setClock(in, time.Date(2026, 8, 19, 12, 29, 59, 0, time.UTC))
			},
			want: nil,
		},
		"timestamps are not UTC": {
			mutate: func(t *testing.T, a *storageplan.Artifact, _ *ValidateInput) {
				a.CreatedAt, a.ExpiresAt = "2026-08-19T14:00:00+02:00", "2026-08-19T14:30:00+02:00"
				*a = reseal(t, *a)
			},
			want: []string{ReasonTimestampMalformed, ReasonTimestampMalformed},
		},
		"expires_at precedes created_at": {
			mutate: func(t *testing.T, a *storageplan.Artifact, _ *ValidateInput) {
				a.ExpiresAt = "2026-08-19T11:30:00Z"
				*a = reseal(t, *a)
			},
			want: []string{ReasonExpired, ReasonTimestampMalformed},
		},
		"plan was truncated": {
			mutate: func(t *testing.T, a *storageplan.Artifact, _ *ValidateInput) {
				a.Limits.Truncated = true
				a.Limits.Reasons = []string{"max_action_items"}
				*a = reseal(t, *a)
			},
			want: []string{ReasonTruncated},
		},
		"a class was truncated without the plan saying so": {
			mutate: func(t *testing.T, a *storageplan.Artifact, _ *ValidateInput) {
				counts := a.ClassCounts["cache"]
				counts.Truncated = true
				a.ClassCounts["cache"] = counts
				*a = reseal(t, *a)
			},
			want: []string{ReasonTruncated},
		},
		"capability projection changed": {
			mutate: func(_ *testing.T, _ *storageplan.Artifact, in *ValidateInput) {
				capability := in.Capabilities["free_space"]
				capability.Constraints = map[string]contract.Constraint{}
				in.Capabilities["free_space"] = capability
			},
			want: []string{ReasonCapabilityMismatch},
		},
		"capability status degraded since planning": {
			mutate: func(t *testing.T, a *storageplan.Artifact, in *ValidateInput) {
				capability := in.Capabilities["class_apply"]
				capability.Status = "degraded"
				in.Capabilities["class_apply"] = capability
				// Rebind the plan to the degraded projection so this case
				// isolates the status gate from the digest gate.
				digest, err := in.Capabilities.StableDigest()
				if err != nil {
					t.Fatal(err)
				}
				a.CapabilityDigest = digest
				*a = reseal(t, *a)
			},
			want: []string{ReasonCapabilityUnsatisfactory},
		},
		"capability probe evidence expired": {
			mutate: func(_ *testing.T, _ *storageplan.Artifact, in *ValidateInput) {
				// The plan is still fresh (12:30 expiry) but the 30-second probe
				// backing it is not. Two clocks, two gates.
				capability := in.Capabilities["class_apply"]
				capability.ValidUntil = "2026-08-19T12:09:00Z"
				in.Capabilities["class_apply"] = capability
			},
			want: []string{ReasonCapabilityUnsatisfactory},
		},
		"required capability absent from the live projection": {
			mutate: func(_ *testing.T, _ *storageplan.Artifact, in *ValidateInput) {
				in.RequiredCapabilities = []string{"class_apply", "clone_backed_copy"}
			},
			want: []string{ReasonCapabilityUnsatisfactory},
		},
		"probe did not complete": {
			mutate: func(t *testing.T, a *storageplan.Artifact, in *ValidateInput) {
				capability := in.Capabilities["class_apply"]
				capability.ProbeState = "timeout"
				in.Capabilities["class_apply"] = capability
				digest, err := in.Capabilities.StableDigest()
				if err != nil {
					t.Fatal(err)
				}
				a.CapabilityDigest = digest
				*a = reseal(t, *a)
			},
			want: []string{ReasonCapabilityUnsatisfactory},
		},
		// A probe that timed out did not finish observing, so it refuses as
		// unsatisfactory naming the incomplete probe; the digest mismatch is
		// still reported alongside so an incomplete probe cannot mask a genuine
		// capability change elsewhere in the projection.
		"probe timed out and its projection changed": {
			mutate: func(_ *testing.T, _ *storageplan.Artifact, in *ValidateInput) {
				capability := in.Capabilities["class_apply"]
				capability.Status, capability.Executable, capability.ProbeState = "unavailable", false, "timeout"
				in.Capabilities["class_apply"] = capability
			},
			want: []string{ReasonCapabilityMismatch, ReasonCapabilityUnsatisfactory},
		},
		"probe timed out while another capability also changed": {
			mutate: func(_ *testing.T, _ *storageplan.Artifact, in *ValidateInput) {
				capability := in.Capabilities["class_apply"]
				capability.ProbeState = "timeout"
				in.Capabilities["class_apply"] = capability
				other := in.Capabilities["free_space"]
				other.Constraints = map[string]contract.Constraint{}
				in.Capabilities["free_space"] = other
			},
			want: []string{ReasonCapabilityMismatch, ReasonCapabilityUnsatisfactory},
		},
		"probe was partial and its projection changed": {
			mutate: func(_ *testing.T, _ *storageplan.Artifact, in *ValidateInput) {
				capability := in.Capabilities["class_apply"]
				capability.Status, capability.ProbeState = "degraded", "partial"
				in.Capabilities["class_apply"] = capability
			},
			want: []string{ReasonCapabilityMismatch, ReasonCapabilityUnsatisfactory},
		},
		// A probe that completed and found the capability gone is a real change.
		"probe completed and found the capability unavailable": {
			mutate: func(_ *testing.T, _ *storageplan.Artifact, in *ValidateInput) {
				capability := in.Capabilities["class_apply"]
				capability.Status, capability.Executable, capability.ProbeState = "unavailable", false, "failed"
				in.Capabilities["class_apply"] = capability
			},
			want: []string{ReasonCapabilityMismatch, ReasonCapabilityUnsatisfactory},
		},
		"action path is empty": {
			mutate: func(t *testing.T, a *storageplan.Artifact, _ *ValidateInput) {
				a.Actions[0].Path = ""
				*a = reseal(t, *a)
			},
			want: []string{ReasonMalformedAction},
		},
		"action path is relative": {
			mutate: func(t *testing.T, a *storageplan.Artifact, _ *ValidateInput) {
				a.Actions[0].Path = "var/tmp/hostctl-cache/cache-a/leaf"
				*a = reseal(t, *a)
			},
			want: []string{ReasonMalformedAction},
		},
		"action path is unresolved": {
			mutate: func(t *testing.T, a *storageplan.Artifact, _ *ValidateInput) {
				a.Actions[0].Path = "/var/tmp/hostctl-cache/../hostctl-cache/cache-a/leaf"
				*a = reseal(t, *a)
			},
			want: []string{ReasonMalformedAction},
		},
		"action device is empty": {
			mutate: func(t *testing.T, a *storageplan.Artifact, _ *ValidateInput) {
				a.Actions[0].TargetIdentity.Device = ""
				*a = reseal(t, *a)
			},
			want: []string{ReasonMalformedAction},
		},
		"action inode is empty": {
			mutate: func(t *testing.T, a *storageplan.Artifact, _ *ValidateInput) {
				a.Actions[0].TargetIdentity.Inode = ""
				*a = reseal(t, *a)
			},
			want: []string{ReasonMalformedAction},
		},
		"action inode is not numeric": {
			mutate: func(t *testing.T, a *storageplan.Artifact, _ *ValidateInput) {
				a.Actions[0].TargetIdentity.Inode = "1001a"
				*a = reseal(t, *a)
			},
			want: []string{ReasonMalformedAction},
		},
		"action target is on another filesystem than its own gate": {
			mutate: func(t *testing.T, a *storageplan.Artifact, _ *ValidateInput) {
				a.Actions[0].FilesystemIdentity = "16777240"
				*a = reseal(t, *a)
			},
			want: []string{ReasonMalformedAction},
		},
		"action operation is unknown": {
			mutate: func(t *testing.T, a *storageplan.Artifact, _ *ValidateInput) {
				a.Actions[0].Operation = "shred"
				*a = reseal(t, *a)
			},
			want: []string{ReasonMalformedAction},
		},
		"the same path is planned twice": {
			mutate: func(t *testing.T, a *storageplan.Artifact, _ *ValidateInput) {
				a.Actions[1].Path = a.Actions[0].Path
				*a = reseal(t, *a)
			},
			want: []string{ReasonMalformedAction},
		},
		"declared action count disagrees with the action list": {
			mutate: func(t *testing.T, a *storageplan.Artifact, _ *ValidateInput) {
				a.Limits.PlannedActionItems = 3
				*a = reseal(t, *a)
			},
			want: []string{ReasonActionCountMismatch},
		},
		"one class exceeds the per-class action ceiling": {
			mutate: func(t *testing.T, a *storageplan.Artifact, _ *ValidateInput) {
				a.Limits.MaxActionItems = 1
				*a = reseal(t, *a)
			},
			want: []string{ReasonActionCountMismatch},
		},
		"nonpositive action ceiling": {
			mutate: func(t *testing.T, a *storageplan.Artifact, _ *ValidateInput) {
				a.Limits.MaxActionItems = 0
				*a = reseal(t, *a)
			},
			want: []string{ReasonActionCountMismatch},
		},
		"nonpositive byte ceiling": {
			mutate: func(t *testing.T, a *storageplan.Artifact, _ *ValidateInput) {
				a.Limits.MaxActionBytes = -1
				*a = reseal(t, *a)
			},
			want: []string{ReasonActionCountMismatch},
		},
		"declared class action count disagrees with its actions": {
			mutate: func(t *testing.T, a *storageplan.Artifact, _ *ValidateInput) {
				counts := a.ClassCounts["cache"]
				counts.PlannedActions = 1
				a.ClassCounts["cache"] = counts
				*a = reseal(t, *a)
			},
			want: []string{ReasonActionCountMismatch},
		},
		"action names an unlisted class": {
			mutate: func(t *testing.T, a *storageplan.Artifact, _ *ValidateInput) {
				a.Actions[0].Class = "unlisted"
				*a = reseal(t, *a)
			},
			want: []string{ReasonActionCountMismatch},
		},
		"declared action bytes disagree with metadata": {
			mutate: func(t *testing.T, a *storageplan.Artifact, _ *ValidateInput) {
				a.Limits.PlannedActionBytes--
				*a = reseal(t, *a)
			},
			want: []string{ReasonActionCountMismatch},
		},
		"one class exceeds the per-class byte ceiling": {
			mutate: func(t *testing.T, a *storageplan.Artifact, _ *ValidateInput) {
				a.Limits.MaxActionBytes = 102
				*a = reseal(t, *a)
			},
			want: []string{ReasonActionCountMismatch},
		},
		// A plan silently emptied of its actions is the interesting truncation
		// case: it looks harmless and is a rewritten artifact.
		"actions removed after planning": {
			mutate: func(_ *testing.T, a *storageplan.Artifact, _ *ValidateInput) {
				a.Actions = a.Actions[:1]
			},
			want: []string{ReasonActionCountMismatch, ReasonDigestMismatch},
		},
	}

	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			artifact := fixtureArtifact(t)
			input := fixtureInput()
			testCase.mutate(t, &artifact, &input)
			got := codesOf(Validate(artifact, input))
			want := append([]string(nil), testCase.want...)
			sort.Strings(want)
			if len(got) != len(want) {
				t.Fatalf("refusal codes=%v want=%v", got, want)
			}
			for i := range got {
				if got[i] != want[i] {
					t.Fatalf("refusal codes=%v want=%v", got, want)
				}
			}
		})
	}
}

// TestValidateReportsEveryApplicableRefusal proves Validate does not stop at the
// first problem. An operator repairing a stale environment one refusal per run,
// each time taking the exclusive lock, is the failure mode this prevents.
func TestValidateReportsEveryApplicableRefusal(t *testing.T) {
	artifact := fixtureArtifact(t)
	artifact.HostID = "darwin:00000000-0000-4000-8000-0000000000ff"
	artifact.Limits.Truncated = true
	artifact.Limits.Reasons = []string{"max_action_bytes"}
	artifact.Actions[0].Path = "relative/path"
	artifact = reseal(t, artifact)

	input := fixtureInput()
	input.ConfigState = "stale"
	input.Now = time.Date(2026, 8, 19, 13, 0, 0, 0, time.UTC)

	got := codesOf(Validate(artifact, input))
	want := []string{
		ReasonCapabilityUnsatisfactory, ReasonConfigNotReady, ReasonExpired,
		ReasonHostMismatch, ReasonMalformedAction, ReasonTruncated,
	}
	sort.Strings(want)
	if len(got) != len(want) {
		t.Fatalf("refusal codes=%v want=%v", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("refusal codes=%v want=%v", got, want)
		}
	}
}

// TestRefusalsCarryActionIndexAndStableOrder: a per-action refusal has to name
// the action, and the report order has to be stable so two runs can be diffed.
func TestRefusalsCarryActionIndexAndStableOrder(t *testing.T) {
	artifact := fixtureArtifact(t)
	artifact.Actions[0].Path = ""
	artifact.Actions[1].Operation = "shred"
	artifact = reseal(t, artifact)

	refusals := Validate(artifact, fixtureInput())
	if len(refusals) != 2 {
		t.Fatalf("refusals=%+v want two malformed actions", refusals)
	}
	for i, refusal := range refusals {
		if refusal.Code != ReasonMalformedAction {
			t.Fatalf("refusal %d has code %q", i, refusal.Code)
		}
		if refusal.Action == nil || *refusal.Action != i {
			t.Fatalf("refusal %d does not name action %d: %+v", i, i, refusal)
		}
		if refusal.Message == "" {
			t.Fatalf("refusal %d carries no message", i)
		}
	}
	for run := 0; run < 8; run++ {
		again := Validate(artifact, fixtureInput())
		if len(again) != len(refusals) {
			t.Fatalf("refusal count is not stable: %d then %d", len(refusals), len(again))
		}
		for i := range again {
			if again[i].Code != refusals[i].Code || again[i].Message != refusals[i].Message || *again[i].Action != *refusals[i].Action {
				t.Fatalf("refusal order is not stable: %+v then %+v", refusals[i], again[i])
			}
		}
	}
}

// TestCodesListsEveryEmittableReason keeps the registry-facing list honest: a
// new constant that Codes() does not report would be an unregistered code.
func TestCodesListsEveryEmittableReason(t *testing.T) {
	declared := map[string]bool{}
	for _, code := range Codes() {
		if declared[code] {
			t.Fatalf("Codes() reports %q twice", code)
		}
		declared[code] = true
		if !strings.HasPrefix(code, "plan_") {
			t.Fatalf("refusal code %q is not prefixed plan_", code)
		}
	}
	for _, code := range []string{
		ReasonActionCountMismatch, ReasonAdapterMismatch, ReasonCapabilityMismatch,
		ReasonCapabilityUnsatisfactory, ReasonClassMismatch, ReasonConfigChanged,
		ReasonConfigNotReady, ReasonDigestMismatch, ReasonExpired, ReasonFutureDated,
		ReasonHostMismatch, ReasonHostctlVersionMismatch, ReasonMalformedAction,
		ReasonSchemaUnsupported, ReasonTimestampMalformed, ReasonTruncated,
	} {
		if !declared[code] {
			t.Fatalf("Codes() omits %q", code)
		}
	}
	if !sort.StringsAreSorted(Codes()) {
		t.Fatal("Codes() is not sorted")
	}
}

// TestCapabilityDigestExcludesProbeClocks pins the SPEC section 6 rule that
// makes plan/apply capability comparison possible at all: if probed_at or
// valid_until were bound, every plan would be unverifiable seconds after it was
// written, because the adapter sets a 30-second probe TTL.
func TestCapabilityDigestExcludesProbeClocks(t *testing.T) {
	base := fixtureCapabilities(fixtureNow)
	first, err := base.StableDigest()
	if err != nil {
		t.Fatal(err)
	}
	reprobed := fixtureCapabilities(fixtureNow)
	capability := reprobed["class_apply"]
	capability.ProbedAt, capability.ValidUntil = "2026-08-19T12:29:45Z", "2026-08-19T12:30:15Z"
	reprobed["class_apply"] = capability
	second, err := reprobed.StableDigest()
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatal("re-probing moved the stable capability digest; probe freshness must not be digest-bound")
	}

	changed := fixtureCapabilities(fixtureNow)
	weakened := changed["class_apply"]
	weakened.Status = "degraded"
	changed["class_apply"] = weakened
	third, err := changed.StableDigest()
	if err != nil {
		t.Fatal(err)
	}
	if third == first {
		t.Fatal("a status change did not move the stable capability digest")
	}
}

func TestValidateCapabilityMismatchNotesIncompleteProbeOnlyWhenIncomplete(t *testing.T) {
	artifact := fixtureArtifact(t)

	// Incomplete probe + unrelated real capability change: mismatch is reported
	// alongside unsatisfactory and notes the incomplete capability.
	incomplete := fixtureInput()
	applyCap := incomplete.Capabilities["class_apply"]
	applyCap.ProbeState = "timeout"
	incomplete.Capabilities["class_apply"] = applyCap
	freeCap := incomplete.Capabilities["free_space"]
	freeCap.Constraints = map[string]contract.Constraint{}
	incomplete.Capabilities["free_space"] = freeCap
	var mismatchMsg string
	for _, r := range Validate(artifact, incomplete) {
		if r.Code == ReasonCapabilityMismatch {
			mismatchMsg = r.Message
		}
	}
	if !strings.Contains(mismatchMsg, "incomplete live probe for class_apply") {
		t.Fatalf("mismatch message %q did not note incomplete probe for class_apply", mismatchMsg)
	}

	// Completed probe that found capability unavailable: mismatch does not claim
	// an incomplete probe.
	failed := fixtureInput()
	applyCap = failed.Capabilities["class_apply"]
	applyCap.Status, applyCap.Executable, applyCap.ProbeState = "unavailable", false, "failed"
	failed.Capabilities["class_apply"] = applyCap
	mismatchMsg = ""
	for _, r := range Validate(artifact, failed) {
		if r.Code == ReasonCapabilityMismatch {
			mismatchMsg = r.Message
		}
	}
	if mismatchMsg == "" || strings.Contains(mismatchMsg, "incomplete live probe") {
		t.Fatalf("completed-probe mismatch message = %q", mismatchMsg)
	}
}

func TestValidateGlobalLargestBatchOrder(t *testing.T) {
	artifact := storageplan.Artifact{
		Actions: []storageplan.Action{
			{Class: "worktrees", CandidateRoot: "/trees/large", Path: "/trees/large", Operation: "remove_directory", Metadata: storageplan.Metadata{SizeBytes: 4096}},
			{Class: "go-build-cache", CandidateRoot: "/cache/tiny", Path: "/cache/tiny", Operation: "remove_file", Metadata: storageplan.Metadata{SizeBytes: 1}},
		},
		Batch: &storageplan.BoundedBatch{SelectionOrder: storageplan.BoundedBatchSelectionOrderGlobalLargest, Classes: map[string]storageplan.BoundedBatchClass{
			"worktrees":      {SelectedCandidates: 1, SelectedCandidateOrder: []string{"/trees/large"}},
			"go-build-cache": {SelectedCandidates: 1, SelectedCandidateOrder: []string{"/cache/tiny"}},
		}},
	}
	if mismatches := boundedBatchActionStructureMismatches(artifact); len(mismatches) != 0 {
		t.Fatalf("global order rejected: %v", mismatches)
	}
	artifact.Actions[0], artifact.Actions[1] = artifact.Actions[1], artifact.Actions[0]
	if mismatches := boundedBatchActionStructureMismatches(artifact); len(mismatches) == 0 {
		t.Fatal("class-first starvation order accepted as global largest-first")
	}
}

func TestBoundedBatchRecoveryAccountingCannotHideTargets(t *testing.T) {
	artifact := storageplan.Artifact{
		StorageClasses: []string{"cache", "trees"},
		ClassCounts: map[string]storageplan.ClassCounts{
			"cache": {EligibleCandidates: 1, PlannedCandidates: 0},
			"trees": {EligibleCandidates: 0, PlannedCandidates: 1},
		},
		Actions: []storageplan.Action{{Class: "trees", CandidateRoot: "/salvage/tree/node_modules", Path: "/salvage/tree/node_modules", Operation: "remove_directory", Scope: storageplan.ScopeRecoveryArtifact, Metadata: storageplan.Metadata{SizeBytes: 9}}},
		Batch: &storageplan.BoundedBatch{Mode: storageplan.BoundedBatchMode, SourceProjectionTruncated: true, SelectionOrder: storageplan.BoundedBatchSelectionOrder, CandidateBytesBasis: storageplan.BoundedBatchBytesBasis, SelectedCandidatesComplete: true, EligibleSetComplete: true, BacklogRemaining: true, DeferredCandidates: 1, DeferredCandidateBytes: 17, StopReasons: []string{"max_action_items"}, NextRun: storageplan.BoundedBatchNextRun, Classes: map[string]storageplan.BoundedBatchClass{
			"cache": {EligibleCandidates: 1, DeferredCandidates: 1, DeferredCandidateBytes: 17, StopReasons: []string{"max_action_items"}},
			"trees": {SelectedRecoveryTargets: 1, SelectedRecoveryBytes: 9},
		}},
	}
	if got := boundedBatchMismatches(artifact); len(got) != 0 {
		t.Fatal(got)
	}
	for _, kind := range []string{"count", "bytes", "missing", "invented"} {
		t.Run(kind, func(t *testing.T) {
			changed := artifact
			b := *artifact.Batch
			b.Classes = make(map[string]storageplan.BoundedBatchClass)
			for k, v := range artifact.Batch.Classes {
				b.Classes[k] = v
			}
			progress := b.Classes["trees"]
			switch kind {
			case "count":
				progress.SelectedRecoveryTargets++
			case "bytes":
				progress.SelectedRecoveryBytes++
			case "missing":
				progress.SelectedRecoveryTargets = 0
			case "invented":
				changed.Actions = nil
			}
			b.Classes["trees"] = progress
			changed.Batch = &b
			if got := boundedBatchMismatches(changed); len(got) == 0 {
				t.Fatal("invalid recovery accounting accepted")
			}
		})
	}
}
