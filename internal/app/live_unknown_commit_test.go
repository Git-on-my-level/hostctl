package app

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
)

// unknownCommitApplyFixture builds a linked worktree holding one never-pushed
// commit. Its origin is a credential-free GitHub identity. The remote reader
// pins GIT_SSH_COMMAND to "ssh -oBatchMode=yes", resolved through PATH, so an
// ssh fixture first on PATH serves a local bare repository: every live read
// in liveJudgedCompletion runs unmodified and nothing reaches the network,
// which the fixture also asserts. gh is a fixture
// answering the commits-to-pulls lookup with commitStderr; any other gh read
// fails, so the unknown-commit answer must decide without one.
func unknownCommitApplyFixture(t *testing.T, commitStderr func(head string) string) (tree string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root := t.TempDir()
	bare := filepath.Join(root, "origin.git")
	main := filepath.Join(root, "main")
	tree = filepath.Join(root, "unpushed")
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	git := "git"
	if _, err := os.Stat("/usr/bin/git"); err == nil {
		git = "/usr/bin/git"
	}
	run := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command(git, append([]string{"-c", "user.name=hostctl-test", "-c", "user.email=hostctl@example.invalid", "-c", "init.defaultBranch=main"}, args...)...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run(root, "init", "-q", "--bare", "-b", "main", bare)
	run(root, "clone", "-q", bare, main)
	run(main, "commit", "--allow-empty", "-qm", "base")
	run(main, "push", "-q", "origin", "main")
	sshLog := filepath.Join(root, "ssh.log")
	ssh := "#!/bin/sh\nfor last; do :; done\n" +
		"case \"$last\" in *\"/owner/repo.git\"*) ;; *) echo \"unexpected ssh $*\" >&2; exit 2 ;; esac\n" +
		"echo x >> '" + sshLog + "'\nexec '" + git + "' upload-pack '" + bare + "'\n"
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(ssh), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if data, err := os.ReadFile(sshLog); err != nil || !strings.Contains(string(data), "x") {
			t.Error("live remote reads did not go through the local ssh fixture")
		}
	})
	run(main, "remote", "set-url", "origin", "ssh://git@github.com/owner/repo.git")
	run(main, "worktree", "add", "-q", "--detach", tree, "main")
	if err := os.WriteFile(filepath.Join(tree, "work.txt"), []byte("never pushed"), 0o600); err != nil {
		t.Fatal(err)
	}
	run(tree, "add", "work.txt")
	run(tree, "commit", "-qm", "never pushed")
	head := run(tree, "rev-parse", "HEAD")

	stderr := filepath.Join(root, "commits-stderr.txt")
	if err := os.WriteFile(stderr, []byte(commitStderr(head)), 0o600); err != nil {
		t.Fatal(err)
	}
	gh := "#!/bin/sh\ncase \"$4\" in\n" +
		"  */commits/*/pulls*) /bin/cat '" + stderr + "' >&2; exit 1 ;;\n" +
		"esac\necho \"unexpected gh $*\" >&2\nexit 2\n"
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(gh), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return tree
}

func unknownCommitClass(salvageHours int) config.Class {
	return config.Class{
		Judgment:  &config.Judgment{AuthorityID: "worktree-judge", Document: "verdicts.json", Policy: "policy.md"},
		VcsSynced: &config.VcsSynced{Remote: "origin", MergedWork: &config.MergedWork{PatchEquivalence: true, GitHubPulls: true}},
		Destroy:   &config.Destroy{Scope: "worktree", Salvage: "patch", SalvageRoot: "/salvage", UniqueWorkSalvageAfterHours: salvageHours},
	}
}

// The repository's 422 "no commit found" answer for the live HEAD, with no
// open request examined to preserve it, is unresolved completion at apply
// time: the salvage age decides. Any other failed read stays
// authority_unavailable.
func TestLiveJudgedCompletionUnknownCommitReachesSalvageAge(t *testing.T) {
	unknown := func(head string) string { return "gh: No commit found for SHA: " + head + " (HTTP 422)\n" }
	old := time.Now().Add(30 * 24 * time.Hour)
	young := time.Now().Add(time.Hour)
	for _, tc := range []struct {
		name         string
		stderr       func(string) string
		salvageHours int
		now          time.Time
		safe         bool
		code, reason string
		reasonHas    string
	}{
		{name: "unknown commit past salvage age", stderr: unknown, salvageHours: 336, now: old, safe: true},
		{name: "unknown commit without salvage age", stderr: unknown, salvageHours: 0, now: old, reason: "live completion is unresolved; worktree kept"},
		{name: "unknown commit young tree", stderr: unknown, salvageHours: 336, now: young, reason: "live completion is unresolved; worktree kept"},
		{name: "503 stays unavailable", stderr: func(string) string { return "gh: unavailable (HTTP 503)\n" }, salvageHours: 336, now: old, code: "authority_unavailable", reasonHas: "merged GitHub proof unavailable: GitHub metadata read failed: HTTP 503"},
		{name: "unknown commit beside other stderr stays unavailable", stderr: func(head string) string { return unknown(head) + "HTTP/2.0 401 Unauthorized\n" }, salvageHours: 336, now: old, code: "authority_unavailable", reasonHas: "merged GitHub proof unavailable: GitHub metadata read failed: HTTP 422"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree := unknownCommitApplyFixture(t, tc.stderr)
			got := liveJudgedCompletion(context.Background(), unknownCommitClass(tc.salvageHours), tree, tc.now)
			if got.safe != tc.safe {
				t.Fatalf("safe = %v, want %v: %+v", got.safe, tc.safe, got)
			}
			if tc.code != "" && got.code != tc.code {
				t.Fatalf("code = %q, want %q: %+v", got.code, tc.code, got)
			}
			if tc.reasonHas != "" && (!strings.Contains(got.reason, tc.reasonHas) || strings.Contains(got.reason, "unknown to prescribed repository")) {
				t.Fatalf("reason = %q, want it to contain %q", got.reason, tc.reasonHas)
			}
			if tc.reason != "" && got.reason != tc.reason {
				t.Fatalf("reason = %q, want %q", got.reason, tc.reason)
			}
			if !tc.safe && tc.code == "" && got.code != "" {
				t.Fatalf("negative proof surfaced as unavailable: %+v", got)
			}
			if _, err := os.Stat(filepath.Join(tree, "work.txt")); err != nil {
				t.Fatalf("live gate touched the tree: %v", err)
			}
		})
	}
}
