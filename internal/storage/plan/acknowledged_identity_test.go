package plan

import (
	"strings"
	"testing"
)

func TestAcknowledgedIdentityFaultBindsTheApprovalToThePlannedRoot(t *testing.T) {
	root := Action{Class: "trees", CandidateRoot: "/w/a", Path: "/w/a", TargetIdentity: Identity{Device: "1", Inode: "10"}}
	admin := Action{Class: "trees", CandidateRoot: "/w/a", Path: "/repo/.git/worktrees/a", Scope: ScopeAdministrative, TargetIdentity: Identity{Device: "1", Inode: "99"}}
	approved := ReviewAcknowledgement{Class: "trees", Candidates: []string{"/w/a"}, Identities: []AcknowledgedIdentity{{Path: "/w/a", Device: "1", Inode: "10"}}}
	for name, tc := range map[string]struct {
		actions []Action
		ack     ReviewAcknowledgement
		want    string
	}{
		"the approved directory is the planned one": {[]Action{root, admin}, approved, ""},
		"another inode at the path":                 {[]Action{{Class: "trees", CandidateRoot: "/w/a", Path: "/w/a", TargetIdentity: Identity{Device: "1", Inode: "11"}}, admin}, approved, "named a different directory"},
		"another device at the path":                {[]Action{{Class: "trees", CandidateRoot: "/w/a", Path: "/w/a", TargetIdentity: Identity{Device: "2", Inode: "10"}}, admin}, approved, "named a different directory"},
		"a plan from before identities were kept":   {[]Action{root, admin}, ReviewAcknowledgement{Class: "trees", Candidates: []string{"/w/a"}}, "records no approved identity"},
		"only the administrative half is planned":   {[]Action{admin}, approved, "no action on the candidate root"},
		"the root belongs to another class":         {[]Action{{Class: "other", CandidateRoot: "/w/a", Path: "/w/a", TargetIdentity: Identity{Device: "1", Inode: "10"}}}, approved, "no action on the candidate root"},
	} {
		got := AcknowledgedIdentityFault(Artifact{Actions: tc.actions}, tc.ack, "/w/a")
		if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
			t.Errorf("%s: fault %q, want %q", name, got, tc.want)
		}
	}
}
