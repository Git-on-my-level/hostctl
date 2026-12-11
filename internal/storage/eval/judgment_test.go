package eval

import (
	"context"
	"encoding/json"
	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/judgment"
	"github.com/Git-on-my-level/hostctl/internal/localstate"
	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func judgmentFixture(t *testing.T) (string, config.Class, time.Time) {
	t.Helper()
	root := t.TempDir()
	main := filepath.Join(root, "main")
	trees := filepath.Join(root, "trees")
	path := filepath.Join(trees, "task")
	os.Mkdir(trees, 0700)
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command(gittool.Path, append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
		if b, e := cmd.CombinedOutput(); e != nil {
			t.Fatalf("git: %v %s", e, b)
		}
	}
	run(root, "init", "-q", main)
	run(main, "commit", "--allow-empty", "-qm", "base")
	run(main, "worktree", "add", "-qb", "task", path)
	os.WriteFile(filepath.Join(path, "dirty"), []byte("local"), 0600)
	now := time.Now().UTC()
	os.Chtimes(path, now.Add(-48*time.Hour), now.Add(-48*time.Hour))
	policy := []byte("retain unless origin contains work")
	os.WriteFile(filepath.Join(root, "policy.md"), policy, 0600)
	claim := filepath.Join(root, "claims.json")
	writeJudgmentClaims(t, claim, trees, now, "")
	class := config.Class{Eligibility: "auto", Handler: "worktree_reclaim", HandlerParameters: config.HandlerParameters{Discovery: config.Discovery{Mode: "linked_worktrees", WorktreeMaxDepth: 1}}, Roots: []config.Root{{Path: trees, MaxDepth: 1, AllChildren: true}}, NameGlobs: []string{"*"}, ProtectMarkers: []string{"DISK_SPACE_KEEP"}, Destroy: &config.Destroy{Scope: "worktree"}, VcsSynced: &config.VcsSynced{Remote: "unreachable-never-contact"}, Age: config.AgePolicy{Source: "self", MinAgeHours: 24}, Coverage: config.Coverage{MinDiscoveredItems: 1}, ActiveClaim: &config.ActiveClaim{AuthorityID: "claims", Document: claim}, Judgment: &config.Judgment{AuthorityID: "reclaim", Document: filepath.Join(root, "judgment.json"), PolicyRoot: root, Policy: "policy.md"}}
	e, err := judgment.Snapshot(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	d := judgment.Document{Protocol: judgment.Protocol, AuthorityID: "reclaim", GeneratedAt: now.Format(time.RFC3339Nano), TTLSeconds: 3600, PolicyDigest: judgment.Digest(policy), Publisher: judgment.Publisher{Provider: "zai", Model: "glm-5.3-flash"}, Verdicts: []judgment.Verdict{{Path: path, Decision: "reclaim", RemoteEvidence: []string{"origin contains fixture HEAD"}, StateDigest: e.StateDigest, Reason: "already remote"}}}
	if err := judgment.Write(class.Judgment.Document, d); err != nil {
		t.Fatal(err)
	}
	return path, class, now
}
func writeJudgmentClaims(t *testing.T, document, root string, now time.Time, held string) {
	t.Helper()
	claims := []any{}
	if held != "" {
		claims = append(claims, map[string]string{"path": held, "holder": "live", "state": "working"})
	}
	b, _ := json.Marshal(map[string]any{"protocol": "claims-v1", "authority_id": "claims", "generated_at": now.Format(time.RFC3339Nano), "ttl_seconds": 3600, "coverage_roots": []string{root}, "claims": claims})
	if err := os.WriteFile(document, b, 0600); err != nil {
		t.Fatal(err)
	}
}
func TestJudgmentAdmissionAndMechanicalGates(t *testing.T) {
	for _, kind := range []string{"dirty_reclaim", "no_verdict", "claimed", "pin", "marker", "rebase", "lock", "new_commit", "stale", "no_judgment"} {
		t.Run(kind, func(t *testing.T) {
			path, cl, now := judgmentFixture(t)
			switch kind {
			case "no_verdict":
				os.Remove(cl.Judgment.Document)
			case "claimed":
				writeJudgmentClaims(t, cl.ActiveClaim.Document, filepath.Dir(path), now, path)
			case "pin":
				cl.ExactPins = []string{filepath.Base(path)}
			case "marker":
				os.WriteFile(filepath.Join(path, "DISK_SPACE_KEEP"), nil, 0600)
			case "rebase", "lock":
				cmd := exec.Command(gittool.Path, "-C", path, "rev-parse", "--absolute-git-dir")
				out, err := cmd.Output()
				if err != nil {
					t.Fatal(err)
				}
				name := "rebase-merge"
				if kind == "lock" {
					name = "locked"
				}
				os.WriteFile(filepath.Join(strings.TrimSpace(string(out)), name), nil, 0600)
			case "new_commit":
				cmd := exec.Command(gittool.Path, "-C", path, "-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-qm", "unique")
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("%v %s", err, out)
				}
			case "stale":
				now = now.Add(2 * time.Hour)
				writeJudgmentClaims(t, cl.ActiveClaim.Document, filepath.Dir(path), now, "")
			case "no_judgment":
				cl.Judgment = nil
			}
			r := Evaluate("worktrees", cl, now)
			gate := RecheckCandidate(path, cl, now)
			if kind == "dirty_reclaim" {
				if len(r.Candidates) != 1 || !gate.Passed {
					t.Fatalf("report=%+v recheck=%+v", r, gate)
				}
			} else if len(r.Candidates) != 0 || gate.Passed {
				t.Fatalf("unsafe admission: %+v %+v", r, gate)
			}
		})
	}
}

// A removal that already failed on exactly this tree state withholds the
// candidate until the state changes; a stale refusal for another state does not.
func TestRemovalRefusalWithholdsOnlyTheUnchangedState(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	path, cl, now := judgmentFixture(t)
	e, err := judgment.Snapshot(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if err := judgment.UpdateRefusal(path, &judgment.Refusal{StateDigest: e.StateDigest, Code: "git_worktree_remove_refused", Detail: "contains modified files", At: now.Format(time.RFC3339Nano)}); err != nil {
		t.Fatal(err)
	}
	r := Evaluate("worktrees", cl, now)
	gate := RecheckCandidate(path, cl, now)
	if len(r.Candidates) != 0 || gate.Passed || !strings.HasPrefix(gate.Reason, "removal_refused:") {
		t.Fatalf("an unchanged refused tree was admitted: report=%+v gate=%+v", r.Candidates, gate)
	}
	for _, age := range []time.Duration{6 * time.Hour, 6*time.Hour + time.Nanosecond} {
		if err := judgment.UpdateRefusal(path, &judgment.Refusal{StateDigest: e.StateDigest, Code: "git_worktree_remove_refused", At: now.Add(-age).Format(time.RFC3339Nano)}); err != nil {
			t.Fatal(err)
		}
		gate := RecheckCandidate(path, cl, now)
		if gate.Passed != (age > 6*time.Hour) {
			t.Fatalf("retry age=%s gate=%+v", age, gate)
		}
	}
	if err := judgment.UpdateRefusal(path, &judgment.Refusal{StateDigest: strings.Repeat("0", 64), Code: "git_worktree_remove_refused", Detail: "contains modified files", At: now.Format(time.RFC3339Nano)}); err != nil {
		t.Fatal(err)
	}
	if gate := RecheckCandidate(path, cl, now); !gate.Passed {
		t.Fatalf("a refusal for another state withheld the candidate: %+v", gate)
	}
	if err := judgment.UpdateRefusal(path, nil); err != nil {
		t.Fatal(err)
	}
	if ledger, err := judgment.ReadRefusals(); err != nil || len(ledger.Refusals) != 0 {
		t.Fatalf("cleared ledger = %+v, %v", ledger, err)
	}
}

func TestRetainedJudgmentStateChangeIsVisible(t *testing.T) {
	path, cl, now := judgmentFixture(t)
	p := JudgmentProbe(cl, now)
	d := p.Document
	d.Verdicts[0].Decision = "retain"
	d.Verdicts[0].RemoteEvidence = []string{}
	d.Verdicts[0].Reason = "completion unresolved"
	if err := judgment.Write(cl.Judgment.Document, d); err != nil {
		t.Fatal(err)
	}
	ok, reason := judgmentGate(context.Background(), path, JudgmentProbe(cl, now))
	if ok || !strings.Contains(reason, "completion unresolved") {
		t.Fatalf("retention vanished: %v %s", ok, reason)
	}
	if err := os.WriteFile(filepath.Join(path, "new-work"), []byte("new local state"), 0600); err != nil {
		t.Fatal(err)
	}
	ok, reason = judgmentGate(context.Background(), path, JudgmentProbe(cl, now))
	if ok || !strings.HasPrefix(reason, "judgment_state_changed:") {
		t.Fatalf("old retention described changed work: %v %s", ok, reason)
	}
}

// Active filters are unsupported by patch preservation. They make the order
// observable: unavailable/nonreclaim judgments must withhold without spending
// the destructive-admission probe, while a consumable reclaim still refuses.
func TestJudgmentDefersPreservationUnlessAdmissionIsPossible(t *testing.T) {
	for _, kind := range []string{"missing", "invalid", "stale", "policy_mismatch", "authority_mismatch", "model_mismatch", "retain", "uncertain", "expired_verdict", "absent_path", "reclaim", "nonjudged"} {
		t.Run(kind, func(t *testing.T) {
			path, cl, now := judgmentFixture(t)
			if err := os.WriteFile(filepath.Join(path, "source.txt"), []byte("original\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(path, ".gitattributes"), []byte("source.txt filter=custom\n"), 0600); err != nil {
				t.Fatal(err)
			}
			for _, args := range [][]string{{"add", "source.txt", ".gitattributes"}, {"config", "filter.custom.clean", "/usr/bin/true"}} {
				cmd := exec.Command(gittool.Path, append([]string{"-C", path}, args...)...)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v %s", args, err, out)
				}
			}
			// Keep age and claim authority unchanged after seeding local state.
			if err := os.Chtimes(path, now.Add(-48*time.Hour), now.Add(-48*time.Hour)); err != nil {
				t.Fatal(err)
			}
			d := JudgmentProbe(cl, now).Document
			e, err := judgment.Snapshot(context.Background(), path)
			if err != nil {
				t.Fatal(err)
			}
			d.Verdicts[0].StateDigest = e.StateDigest
			switch kind {
			case "stale":
				d.GeneratedAt = now.Add(-2 * time.Hour).Format(time.RFC3339Nano)
			case "policy_mismatch":
				d.PolicyDigest = strings.Repeat("0", 64)
			case "authority_mismatch":
				d.AuthorityID = "different"
			case "model_mismatch":
				d.Publisher.Model = "different"
			case "retain", "uncertain":
				d.Verdicts[0].Decision = kind
			case "expired_verdict":
				d.Verdicts[0].JudgedAt = now.Add(-2 * time.Hour).Format(time.RFC3339Nano)
			case "absent_path":
				d.Verdicts[0].Path += "-different"
			}
			if err := judgment.Write(cl.Judgment.Document, d); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "missing":
				if err := os.Remove(cl.Judgment.Document); err != nil {
					t.Fatal(err)
				}
			case "invalid":
				if err := os.WriteFile(cl.Judgment.Document, []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
			case "nonjudged":
				cl.Judgment = nil
			}
			want := "needs_judgment:"
			if kind == "reclaim" || kind == "nonjudged" {
				want = "worktree_patch_not_preservable:"
			}
			r := Evaluate("worktrees", cl, now)
			if len(r.Candidates) != 0 || len(r.Withheld) != 1 || !strings.HasPrefix(r.Withheld[0].Reason, want) {
				t.Fatalf("wrong admission/probe order: candidates=%+v withheld=%+v retained=%+v", r.Candidates, r.Withheld, r.Retained)
			}
			gate := RecheckCandidate(path, cl, now)
			if gate.Passed || !strings.HasPrefix(gate.Reason, want) {
				t.Fatalf("apply recheck bypassed preservation: %+v", gate)
			}
		})
	}
}

func TestLegacyTransientRemovalRefusalDoesNotWithholdUnchangedTree(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	path, cl, now := judgmentFixture(t)
	snapshot, err := judgment.Snapshot(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	file, err := judgment.RefusalPath()
	if err != nil {
		t.Fatal(err)
	}
	for _, detail := range []string{"active_claim:claimed:owner", "directory measurement exceeded traversal limit", "apply_operation_timeout: context deadline exceeded"} {
		ledger := judgment.RefusalLedger{SchemaVersion: 1, Refusals: map[string]judgment.Refusal{path: {StateDigest: snapshot.StateDigest, Code: "git_worktree_remove_refused", Detail: detail, At: now.Format(time.RFC3339Nano)}}}
		if err := localstate.Write(file, ledger); err != nil {
			t.Fatal(err)
		}
		report := Evaluate("worktrees", cl, now)
		gate := RecheckCandidate(path, cl, now)
		if len(report.Candidates) != 1 || !gate.Passed {
			t.Fatalf("legacy transient withheld unchanged tree: %s %+v %+v", detail, report.Candidates, gate)
		}
	}
}
