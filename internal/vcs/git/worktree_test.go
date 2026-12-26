package git

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// gitBinary builds fixtures with the real git rather than whatever `git`
// resolves to on the developer's PATH. Some hosts shim it with a wrapper that
// refuses `git worktree add` outside managed roots, which would make these
// fixtures unbuildable inside t.TempDir(). Production probes use the same
// pinned executable through gittool.Path.
func gitBinary() string {
	if _, err := os.Stat("/usr/bin/git"); err == nil {
		return "/usr/bin/git"
	}
	return "git"
}

func gitEnv() []string {
	return append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	command := exec.Command(gitBinary(), args...)
	command.Dir = dir
	command.Env = gitEnv()
	out, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// repoWithWorktree builds a repository with three commits and one linked
// worktree checked out behind them, which is the shape every case below needs.
func repoWithWorktree(t *testing.T) (repo, worktree string) {
	t.Helper()
	root := t.TempDir()
	repo = filepath.Join(root, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "init", "-q", "-b", "main", ".")
	for _, body := range []string{"a", "b", "c"} {
		if err := os.WriteFile(filepath.Join(repo, "f"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		git(t, repo, "add", "f")
		git(t, repo, "commit", "-qm", body)
	}
	worktree = filepath.Join(root, "wt")
	git(t, repo, "worktree", "add", "-q", worktree, "-b", "topic", "HEAD~2")
	return repo, worktree
}

func TestRegistered(t *testing.T) {
	repo, worktree := repoWithWorktree(t)

	registration, answer := RegisteredContext(context.Background(), worktree)
	if answer.Verdict != Yes {
		t.Fatalf("linked worktree verdict = %q (%s)", answer.Verdict, answer.Reason)
	}
	if registration.AdminDir == "" || registration.RepositoryDir == "" {
		t.Fatalf("registration = %+v", registration)
	}

	// The primary worktree is not a linked one, and must not be treated as a
	// candidate for a class that removes linked worktrees.
	if _, answer := RegisteredContext(context.Background(), repo); answer.Verdict != No {
		t.Fatalf("primary worktree verdict = %q (%s)", answer.Verdict, answer.Reason)
	}

	// A worktree-shaped directory the registry does not know can never satisfy
	// worktree_registered.
	plain := filepath.Join(t.TempDir(), "plain")
	if err := os.MkdirAll(plain, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, answer := RegisteredContext(context.Background(), plain); answer.Verdict != No {
		t.Fatalf("unregistered directory verdict = %q (%s)", answer.Verdict, answer.Reason)
	}
}

func TestCleanAcceptsAQuietWorktree(t *testing.T) {
	_, worktree := repoWithWorktree(t)
	registration, _ := RegisteredContext(context.Background(), worktree)
	if answer := CleanContext(context.Background(), worktree, registration, true); answer.Verdict != Yes {
		t.Fatalf("quiet worktree verdict = %q (%s)", answer.Verdict, answer.Reason)
	}
}

func TestCleanRejectsTrackedModifications(t *testing.T) {
	_, worktree := repoWithWorktree(t)
	registration, _ := RegisteredContext(context.Background(), worktree)
	if err := os.WriteFile(filepath.Join(worktree, "f"), []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if answer := CleanContext(context.Background(), worktree, registration, false); answer.Verdict != No {
		t.Fatalf("modified worktree verdict = %q (%s)", answer.Verdict, answer.Reason)
	}
}

func TestCleanTreatsUntrackedAsPolicy(t *testing.T) {
	_, worktree := repoWithWorktree(t)
	registration, _ := RegisteredContext(context.Background(), worktree)
	if err := os.WriteFile(filepath.Join(worktree, "scratch.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if answer := CleanContext(context.Background(), worktree, registration, true); answer.Verdict != No {
		t.Fatalf("blocking class accepted untracked content: %q (%s)", answer.Verdict, answer.Reason)
	}
	if answer := CleanContext(context.Background(), worktree, registration, false); answer.Verdict != Yes {
		t.Fatalf("permitting class rejected untracked content: %q (%s)", answer.Verdict, answer.Reason)
	}
}

// The case that makes vcs_clean more than a status check, and the one that
// would otherwise have been silent data loss: a worktree paused mid-rebase
// reports an entirely empty status while holding rewritten commits that exist
// nowhere else, in the administrative directory deregistration removes.
func TestCleanRejectsAPausedRebaseWithASpotlessTree(t *testing.T) {
	_, worktree := repoWithWorktree(t)
	registration, _ := RegisteredContext(context.Background(), worktree)

	if err := os.WriteFile(filepath.Join(worktree, "f"), []byte("topic"), 0o600); err != nil {
		t.Fatal(err)
	}
	git(t, worktree, "commit", "-qam", "topic work")
	// A rebase stopped at an explicit break has no conflict, so the tree is
	// pristine while the operation is very much in progress.
	command := exec.Command(gitBinary(), "rebase", "-i", "HEAD~1")
	command.Dir = worktree
	command.Env = append(gitEnv(), `GIT_SEQUENCE_EDITOR=printf 'break\n' >>`)
	if out, err := command.CombinedOutput(); err != nil {
		t.Skipf("could not stage a paused rebase in this environment: %v\n%s", err, out)
	}

	status := git(t, worktree, "status", "--porcelain=v1")
	if status != "" {
		t.Fatalf("precondition failed: the tree was expected to look pristine, got %q", status)
	}
	answer := CleanContext(context.Background(), worktree, registration, true)
	if answer.Verdict != No {
		t.Fatalf("a worktree paused mid-rebase was reported clean: %q (%s)", answer.Verdict, answer.Reason)
	}
}

func TestCleanIsIndeterminateWithoutAnAdminDirectory(t *testing.T) {
	_, worktree := repoWithWorktree(t)
	if answer := CleanContext(context.Background(), worktree, Registration{}, true); answer.Verdict != Indeterminate {
		t.Fatalf("verdict without an admin directory = %q (%s)", answer.Verdict, answer.Reason)
	}
}

func TestRegisteredRejectsSymlinkedGitMarkerAndNilContextGuards(t *testing.T) {
	_, worktree := repoWithWorktree(t)
	reg, ans := RegisteredContext(context.Background(), worktree)
	if ans.Verdict != Yes {
		t.Fatalf("expected valid linked worktree, got %+v", ans)
	}
	symWT := filepath.Join(t.TempDir(), "sym-wt")
	if err := os.MkdirAll(symWT, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(reg.AdminDir, filepath.Join(symWT, ".git")); err != nil {
		t.Fatal(err)
	}
	if _, got := RegisteredContext(context.Background(), symWT); got.Verdict != No {
		t.Fatalf("Registered accepted symlinked .git marker: %+v", got)
	}
	var nilCtx context.Context
	if got := PrivateStateContext(nilCtx, Registration{}); got.Verdict != Indeterminate {
		t.Fatalf("PrivateStateContext(nil, empty) = %+v, want Indeterminate", got)
	}
	if got := JudgedPrivateStateContext(nilCtx, Registration{}); got.Verdict != Indeterminate {
		t.Fatalf("JudgedPrivateStateContext(nil, empty) = %+v, want Indeterminate", got)
	}
}
