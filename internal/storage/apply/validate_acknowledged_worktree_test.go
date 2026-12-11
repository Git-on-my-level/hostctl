package apply

import (
	"strings"
	"testing"
	"time"

	storageplan "github.com/Git-on-my-level/hostctl/internal/storage/plan"
)

// A review acknowledgement authorises the administrative removal of exactly
// the candidates it names. This reads only the per-action worktree refusal, so
// the artifact needs nothing else to be valid.
func TestAcknowledgedCandidateAloneIsAuthorisedForAdministrativeRemoval(t *testing.T) {
	artifact := storageplan.Artifact{Actions: []storageplan.Action{
		{Class: "trees", CandidateRoot: "/w/approved", Path: "/repo/.git/worktrees/approved", Scope: storageplan.ScopeAdministrative},
		{Class: "trees", CandidateRoot: "/w/sibling", Path: "/repo/.git/worktrees/sibling", Scope: storageplan.ScopeAdministrative},
		{Class: "trees", CandidateRoot: "/w/approved", Path: "/w/approved.recovery", Scope: storageplan.ScopeRecovery},
		{Class: "other", CandidateRoot: "/w/approved", Path: "/repo/.git/worktrees/other", Scope: storageplan.ScopeAdministrative},
	}}
	refused := func(input ValidateInput) map[int]bool {
		got := map[int]bool{}
		for _, refusal := range Validate(artifact, input) {
			if refusal.Code == ReasonWorktreeDestroyUnsupported && refusal.Action != nil {
				got[*refusal.Action] = true
			}
		}
		return got
	}
	acknowledged := map[string]map[string]bool{"trees": {"/w/approved": true}}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	got := refused(ValidateInput{AllowWorktreeDestroy: true, AcknowledgedWorktreeCandidates: acknowledged, UnjudgedWorktreeClasses: map[string]bool{"trees": true}, Now: now})
	if got[0] {
		t.Fatal("the acknowledged candidate's administrative removal was refused")
	}
	for index, why := range map[int]string{
		1: "a sibling in the same class that the sheet does not name",
		2: "a recovery action, which a sheet never authorises",
		3: "the same candidate root under another class",
	} {
		if !got[index] {
			t.Errorf("action %d was authorised: %s", index, why)
		}
	}
	// The adapter must still be able to remove a worktree.
	if got := refused(ValidateInput{AllowWorktreeDestroy: false, AcknowledgedWorktreeCandidates: acknowledged, Now: now}); !got[0] {
		t.Fatal("an acknowledgement authorised removal on an adapter without worktree support")
	}
	// A sheet the plan carries but that authorises nothing says why, instead of
	// claiming the plan has no acknowledgement.
	refusals := Validate(artifact, ValidateInput{AllowWorktreeDestroy: true, UnjudgedWorktreeClasses: map[string]bool{"trees": true}, Now: now,
		AcknowledgementRefusals: map[string]map[string]string{"trees": {"/w/approved": "the class names no active_claim document"}}})
	said := false
	for _, refusal := range refusals {
		if refusal.Code == ReasonWorktreeDestroyUnsupported && refusal.Action != nil && *refusal.Action == 0 {
			said = strings.Contains(refusal.Message, "the class names no active_claim document") && !strings.Contains(refusal.Message, "no current review acknowledgement")
		}
	}
	if !said {
		t.Fatalf("the refusal does not give the acknowledgement's own reason: %+v", refusals)
	}
	// Without the acknowledgement nothing changes from before.
	if got := refused(ValidateInput{AllowWorktreeDestroy: true, UnjudgedWorktreeClasses: map[string]bool{"trees": true}, Now: now}); !got[0] || !got[1] {
		t.Fatalf("an unacknowledged unjudged plan was authorised: %v", got)
	}
}
