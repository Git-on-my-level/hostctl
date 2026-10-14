package judgment

import (
	"testing"
	"time"
)

// The host policy extends host verdicts mechanically: ignorable untracked
// artifacts do not keep a proven tree, and old unique undelivered work on a
// salvaging class may be reclaimed because removal preserves it first. Every
// other shape keeps the legacy decision.
func TestHostVerdictForPolicy(t *testing.T) {
	now := time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC)
	old := now.Add(-30 * 24 * time.Hour)
	young := now.Add(-2 * 24 * time.Hour)
	salvage := HostPolicy{SalvageUniqueAfter: 14 * 24 * time.Hour, SalvageConfigured: true, Now: now}
	digest := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	tests := []struct {
		name     string
		evidence Evidence
		policy   HostPolicy
		decision string
		decided  bool
	}{
		{
			name:     "ignorable artifact does not keep a concluded clean tree",
			evidence: Evidence{StateDigest: digest, Completion: "concluded", RemoteEvidence: []string{"origin contains HEAD"}, Status: "## wt-x\n?? .agent-brief/", DirectoryMtime: old.Format(time.RFC3339Nano)},
			policy:   HostPolicy{IgnorableUntracked: []string{".agent-brief/"}},
			decision: "reclaim",
			decided:  true,
		},
		{
			name:     "non-ignorable untracked content still needs the model",
			evidence: Evidence{StateDigest: digest, Completion: "concluded", RemoteEvidence: []string{"origin contains HEAD"}, Status: "## wt-x\n?? notes.txt"},
			policy:   HostPolicy{IgnorableUntracked: []string{".agent-brief/"}},
			decided:  false,
		},
		{
			name:     "untracked content without an allowlist still needs the model",
			evidence: Evidence{StateDigest: digest, Completion: "concluded", RemoteEvidence: []string{"origin contains HEAD"}, Status: "## wt-x\n?? .agent-brief/"},
			decided:  false,
		},
		{
			name:     "old unresolved unique work is reclaimed by salvage",
			evidence: Evidence{StateDigest: digest, Completion: "unresolved", CompletionReason: "no merged pull request", Status: "## wt-x", DirectoryMtime: old.Format(time.RFC3339Nano)},
			policy:   salvage,
			decision: "reclaim",
			decided:  true,
		},
		{
			name:     "young unresolved unique work stays retained",
			evidence: Evidence{StateDigest: digest, Completion: "unresolved", CompletionReason: "no merged pull request", Status: "## wt-x", DirectoryMtime: young.Format(time.RFC3339Nano)},
			policy:   salvage,
			decision: "retain",
			decided:  true,
		},
		{
			name:     "unresolved work preserved by a live remote branch stays retained",
			evidence: Evidence{StateDigest: digest, Completion: "unresolved", CompletionReason: "no merged pull request", RemoteEvidence: []string{"origin contains HEAD via refs/remotes/origin/wt-x"}, Status: "## wt-x", DirectoryMtime: old.Format(time.RFC3339Nano)},
			policy:   salvage,
			decision: "retain",
			decided:  true,
		},
		{
			name:     "unresolved work without salvage configured stays retained",
			evidence: Evidence{StateDigest: digest, Completion: "unresolved", CompletionReason: "no merged pull request", Status: "## wt-x", DirectoryMtime: old.Format(time.RFC3339Nano)},
			policy:   HostPolicy{Now: now},
			decision: "retain",
			decided:  true,
		},
		{
			name:     "open pull request at head stays retained",
			evidence: Evidence{StateDigest: digest, Completion: "open", CompletionReason: "pull request 5 is open at HEAD", Status: "## wt-x", DirectoryMtime: old.Format(time.RFC3339Nano)},
			policy:   salvage,
			decision: "retain",
			decided:  true,
		},
		{
			name:     "dirty resolved tree still needs the model",
			evidence: Evidence{StateDigest: digest, Completion: "concluded", RemoteEvidence: []string{"origin contains HEAD"}, Status: "## wt-x\nM file.go", DirectoryMtime: old.Format(time.RFC3339Nano)},
			policy:   salvage,
			decided:  false,
		},
		{
			name:     "incomplete evidence stays uncertain",
			evidence: Evidence{Problem: "origin fetch failed", StateDigest: digest},
			policy:   salvage,
			decision: "uncertain",
			decided:  true,
		},
		{
			name:     "legacy policy keeps legacy decisions on all shapes",
			evidence: Evidence{StateDigest: digest, Completion: "unresolved", CompletionReason: "no proof", RemoteEvidence: []string{"origin contains HEAD"}, Status: "## wt-x", DirectoryMtime: old.Format(time.RFC3339Nano)},
			policy:   HostPolicy{},
			decision: "retain",
			decided:  true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			verdict, decided := HostVerdictForPolicy(tc.evidence, tc.policy)
			if decided != tc.decided {
				t.Fatalf("decided=%v want %v (verdict %+v)", decided, tc.decided, verdict)
			}
			if decided && verdict.Decision != tc.decision {
				t.Fatalf("decision=%q want %q reason=%q", verdict.Decision, tc.decision, verdict.Reason)
			}
		})
	}
}
