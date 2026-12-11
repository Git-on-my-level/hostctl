package eval

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/judgment"
)

func TestWholeWorktreeEvaluationRefusesUnpreservableContentBeforeAdmission(t *testing.T) {
	for _, state := range []string{"assume-unchanged", "skip-worktree", "tracked-filter", "staged-and-unstaged", "working-matches-head"} {
		t.Run(state, func(t *testing.T) {
			root := t.TempDir()
			main := filepath.Join(root, "main")
			trees := filepath.Join(root, "trees")
			worktree := filepath.Join(trees, "candidate")
			run := func(dir string, args ...string) {
				t.Helper()
				cmd := exec.Command(testGitBinary(), args...)
				cmd.Dir = dir
				cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=hostctl", "GIT_AUTHOR_EMAIL=hostctl@example.invalid", "GIT_COMMITTER_NAME=hostctl", "GIT_COMMITTER_EMAIL=hostctl@example.invalid")
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v: %s", args, err, out)
				}
			}
			if err := os.MkdirAll(main, 0o700); err != nil {
				t.Fatal(err)
			}
			run(main, "init", "-q", "-b", "main")
			if err := os.WriteFile(filepath.Join(main, "tracked"), []byte("base\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			run(main, "add", "tracked")
			run(main, "commit", "-qm", "fixture")
			run(main, "worktree", "add", "-q", "-b", "candidate", worktree)
			switch state {
			case "assume-unchanged", "skip-worktree":
				run(worktree, "update-index", "--"+state, "tracked")
			case "tracked-filter":
				if err := os.WriteFile(filepath.Join(worktree, ".gitattributes"), []byte("tracked filter=discard\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				run(worktree, "config", "filter.discard.clean", "/usr/bin/true")
			case "staged-and-unstaged", "working-matches-head":
				if err := os.WriteFile(filepath.Join(worktree, "tracked"), []byte("staged A\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				run(worktree, "add", "tracked")
			}
			working := "unstaged B\n"
			if state == "working-matches-head" {
				working = "base\n"
			}
			if err := os.WriteFile(filepath.Join(worktree, "tracked"), []byte(working), 0o600); err != nil {
				t.Fatal(err)
			}
			class := basicClass(trees)
			class.Handler = "worktree_reclaim"
			class.Destroy = &config.Destroy{Scope: "worktree"}
			class.HandlerParameters.Discovery = config.Discovery{Mode: "linked_worktrees", WorktreeMaxDepth: 1}
			for _, mode := range []string{"nonjudged", "missing", "reclaim"} {
				now := time.Now().UTC()
				want := "worktree_patch_not_preservable:"
				if mode != "nonjudged" {
					policy := []byte("fixture")
					if err := os.WriteFile(filepath.Join(root, "policy.md"), policy, 0600); err != nil {
						t.Fatal(err)
					}
					class.Judgment = &config.Judgment{AuthorityID: "fixture", Document: filepath.Join(root, "judgment.json"), PolicyRoot: root, Policy: "policy.md"}
					if mode == "missing" {
						want = "needs_judgment:"
					} else {
						// A structurally valid fresh reclaim cannot waive these
						// native gates, regardless of its supplied state binding.
						d := judgment.Document{Protocol: judgment.Protocol, AuthorityID: "fixture", GeneratedAt: now.Format(time.RFC3339Nano), TTLSeconds: 3600, PolicyDigest: judgment.Digest(policy), Publisher: judgment.HostPublisher, Verdicts: []judgment.Verdict{{Path: worktree, Decision: "reclaim", RemoteEvidence: []string{"fixture remote proof"}, StateDigest: strings.Repeat("0", 64), Reason: "fixture", Source: judgment.SourceHost}}}
						if err := judgment.Write(class.Judgment.Document, d); err != nil {
							t.Fatal(err)
						}
					}
				}
				report := Evaluate("trees", class, now)
				if report.EligibleCandidates != 0 || len(report.Withheld) != 1 || !strings.HasPrefix(report.Withheld[0].Reason, want) {
					t.Fatalf("mode=%s: eligible=%d withheld=%+v", mode, report.EligibleCandidates, report.Withheld)
				}
				recheck := RecheckCandidateContext(context.Background(), worktree, class, now)
				if recheck.Passed || !strings.HasPrefix(recheck.Reason, want) {
					t.Fatalf("mode=%s: apply recheck differs: %+v", mode, recheck)
				}
			}
		})
	}
}
