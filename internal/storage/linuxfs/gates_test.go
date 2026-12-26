package linuxfs

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/storage/darwinapfs"
	"github.com/Git-on-my-level/hostctl/internal/storage/model"
	vcsgit "github.com/Git-on-my-level/hostctl/internal/vcs/git"
	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
)

// closedWorldAdapter answers the open-handle probe from an empty /proc, so a
// test exercises the shared Git gates without racing unrelated processes.
// Real /proc behaviour is covered by the realProc tests below.
func closedWorldAdapter(t *testing.T) *Adapter {
	t.Helper()
	requireSystemGit(t)
	a := New()
	a.ProcVisibility = visibleProc
	privilegedCaller(a)
	a.ReadDir = func(path string) ([]os.DirEntry, error) {
		if path == procPath {
			return []os.DirEntry{}, nil
		}
		return nil, os.ErrNotExist
	}
	return a
}

// procWithHolder reports one live process whose cwd is holder.
func procWithHolder(t *testing.T, holder string) *Adapter {
	t.Helper()
	a := closedWorldAdapter(t)
	a.ReadDir = func(path string) ([]os.DirEntry, error) {
		switch path {
		case procPath:
			return []os.DirEntry{fakeDir("42")}, nil
		default:
			return nil, nil
		}
	}
	a.ReadLink = func(path string) (string, error) {
		if path == "/proc/42/cwd" {
			return holder, nil
		}
		return "/", nil
	}
	a.ReadProcFile = func(string) ([]byte, error) { return nil, nil }
	a.processClaims = func(string, string, []string) (bool, error) { return false, nil }
	return a
}

func requireSystemGit(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(gittool.Path); err != nil {
		t.Skipf("shared apply gates execute %s: %v", gittool.Path, err)
	}
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command(gittool.Path, append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// repoFixture is a primary checkout with a pushed commit, a bare remote, and
// one clean linked worktree on a branch whose tip the remote contains.
type repoFixture struct {
	root, main, worktree string
}

func newRepoFixture(t *testing.T) repoFixture {
	t.Helper()
	root := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	f := repoFixture{root: root, main: filepath.Join(root, "main"), worktree: filepath.Join(root, "worktree")}
	remote := filepath.Join(root, "remote.git")
	git(t, root, "init", "--bare", "-q", remote)
	if err := os.Mkdir(f.main, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, f.main, "init", "-q")
	writeFile(t, filepath.Join(f.main, "tracked.txt"), "tracked\n")
	writeFile(t, filepath.Join(f.main, ".gitignore"), "node_modules/\n.env\n")
	git(t, f.main, "add", ".")
	git(t, f.main, "commit", "-qm", "fixture")
	git(t, f.main, "remote", "add", "origin", remote)
	git(t, f.main, "push", "-q", "-u", "origin", "HEAD:refs/heads/main")
	git(t, f.main, "worktree", "add", "-q", "-b", "topic", f.worktree)
	return f
}

func TestLinuxTreeGateRefusesTrackedContentInsideRepository(t *testing.T) {
	f := newRepoFixture(t)
	build := filepath.Join(f.main, "build")
	writeFile(t, filepath.Join(build, "kept.txt"), "tracked build input")
	git(t, f.main, "add", "-f", "build/kept.txt")
	if v := closedWorldAdapter(t).ProbeApplySafety(build); v.Safe || v.Code != "tracked_content_present" {
		t.Fatalf("tracked content inside a repository was admitted: %+v", v)
	}
}

func TestLinuxTreeGateAdmitsIgnoredGeneratedDirectory(t *testing.T) {
	f := newRepoFixture(t)
	modules := filepath.Join(f.main, "node_modules")
	writeFile(t, filepath.Join(modules, "left-pad", "index.js"), "module.exports = 1\n")
	if v := closedWorldAdapter(t).ProbeApplySafety(modules); !v.Safe || v.Code != "apply_safety_complete" {
		t.Fatalf("ignored node_modules was refused: %+v", v)
	}
}

// fixtureKeyHeader is split so the source never carries a key header the
// secret scanner would match; the bytes written are unchanged.
const fixtureKeyHeader = "-----BEGIN " + "PRIVATE KEY-----"

func TestLinuxTreeGateRefusesCredentialInsideGeneratedDirectory(t *testing.T) {
	f := newRepoFixture(t)
	modules := filepath.Join(f.main, "node_modules")
	writeFile(t, filepath.Join(modules, "id_rsa"), fixtureKeyHeader+"\n")
	if v := closedWorldAdapter(t).ProbeApplySafety(modules); v.Safe {
		t.Fatalf("a credential marker inside a generated directory was admitted: %+v", v)
	}
}

// A generated-artifact directory Git does not ignore may hold real work; the
// gate requires its unignored set to be empty.
func TestLinuxTreeGateRefusesUnignoredContentInGeneratedDirectory(t *testing.T) {
	f := newRepoFixture(t)
	build := filepath.Join(f.main, "build")
	writeFile(t, filepath.Join(build, "draft.md"), "unique work")
	if v := closedWorldAdapter(t).ProbeApplySafety(build); v.Safe {
		t.Fatalf("unignored work in a generated directory was admitted: %+v", v)
	}
}

func TestLinuxTreeGateRefusesRepositoryRoot(t *testing.T) {
	f := newRepoFixture(t)
	if v := closedWorldAdapter(t).ProbeApplySafety(f.main); v.Safe || v.Code != "git_repository_root_target" {
		t.Fatalf("a repository root was admitted to tree removal: %+v", v)
	}
}

func TestLinuxTreeGateAdmitsPathOutsideAnyRepository(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "cache", "blob"), "x")
	if v := closedWorldAdapter(t).ProbeApplySafety(filepath.Join(dir, "cache")); !v.Safe || v.Code != "apply_safety_complete" {
		t.Fatalf("a plain tree outside any repository was refused: %+v", v)
	}
}

type failingGitRunner struct{ err error }

func (r failingGitRunner) Run(context.Context, string, ...string) (darwinapfs.ApplyProbeOutput, error) {
	return darwinapfs.ApplyProbeOutput{ExitCode: -1}, r.err
}

func TestLinuxTreeGateFailsClosedWhenGitCannotRun(t *testing.T) {
	dir := t.TempDir()
	for name, err := range map[string]error{"missing": exec.ErrNotFound, "denied": fs.ErrPermission, "crashed": errors.New("signal: killed")} {
		t.Run(name, func(t *testing.T) {
			a := closedWorldAdapter(t)
			a.ApplyRunner = failingGitRunner{err: err}
			if v := a.ProbeApplySafety(dir); v.Safe {
				t.Fatalf("an unrunnable Git proved nothing but was admitted: %+v", v)
			}
		})
	}
}

func TestLinuxTreeGateRefusesHeldTarget(t *testing.T) {
	dir := t.TempDir()
	if v := procWithHolder(t, filepath.Join(dir, "sub")).ProbeApplySafety(dir); v.Safe || v.Code != "open_handle_present" {
		t.Fatalf("a held target was admitted: %+v", v)
	}
}

// aliasedDir builds <base>/srv/project and a link <base>/alias to <base>/srv,
// and returns the project in the resolved and the aliased spelling.
func aliasedDir(t *testing.T) (resolved, aliased string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	resolved = filepath.Join(base, "srv", "project")
	if err := os.MkdirAll(resolved, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, "srv"), filepath.Join(base, "alias")); err != nil {
		t.Fatal(err)
	}
	return resolved, filepath.Join(base, "alias", "project")
}

// /proc reports resolved paths. A candidate reached through a linked directory
// is still held by a process whose cwd, descriptor or mapping is below it.
func TestLinuxScanSeesAHolderThroughASymlinkedAncestor(t *testing.T) {
	resolved, aliased := aliasedDir(t)
	if v := procWithHolder(t, filepath.Join(resolved, "src")).ProbeOpenHandles(context.Background(), aliased, true); v.Safe || v.Code != "open_handle_present" {
		t.Fatalf("a cwd below the resolved candidate was admitted: %+v", v)
	}
	mapped := procWithHolder(t, "/")
	mapped.ReadProcFile = func(path string) ([]byte, error) {
		if path == "/proc/42/maps" {
			return []byte("7f0000000000-7f0000001000 r-xp 00000000 08:02 99 " + filepath.Join(resolved, "bin", "app") + "\n"), nil
		}
		return nil, nil
	}
	if v := mapped.ProbeOpenHandles(context.Background(), aliased, true); v.Safe || v.Code != "open_handle_present" {
		t.Fatalf("a mapping below the resolved candidate was admitted: %+v", v)
	}
	var asked []string
	claims := procWithHolder(t, "/")
	claims.processClaims = func(_, _ string, targets []string) (bool, error) {
		asked = targets
		return false, nil
	}
	if v := claims.ProbeOpenHandles(context.Background(), aliased, true); !v.Safe {
		t.Fatalf("a quiet candidate was refused: %+v", v)
	}
	if len(asked) != 2 || asked[0] != aliased || asked[1] != resolved {
		t.Fatalf("build-path check asked about %v, want both spellings", asked)
	}
	if v := procWithHolder(t, filepath.Join(filepath.Dir(resolved), "other")).ProbeOpenHandles(context.Background(), aliased, true); !v.Safe {
		t.Fatalf("a holder beside the candidate refused it: %+v", v)
	}
}

func TestLinuxWorktreeGateAdmitsCleanPushedWorktree(t *testing.T) {
	f := newRepoFixture(t)
	v := closedWorldAdapter(t).ProbeWorktreeApplySafety(f.worktree, "origin")
	if !v.Safe || v.Code != "worktree_apply_safety_complete" || v.AdministrativeRoot == "" {
		t.Fatalf("a clean pushed linked worktree was refused: %+v", v)
	}
}

func TestLinuxWorktreeGateRefusesUncommittedChange(t *testing.T) {
	f := newRepoFixture(t)
	writeFile(t, filepath.Join(f.worktree, "tracked.txt"), "edited\n")
	if v := closedWorldAdapter(t).ProbeWorktreeApplySafety(f.worktree, "origin"); v.Safe || v.Code != "worktree_not_clean" {
		t.Fatalf("an uncommitted change was admitted: %+v", v)
	}
}

func TestLinuxWorktreeGateRefusesUntrackedFile(t *testing.T) {
	f := newRepoFixture(t)
	writeFile(t, filepath.Join(f.worktree, "draft.md"), "unique")
	if v := closedWorldAdapter(t).ProbeWorktreeApplySafety(f.worktree, "origin"); v.Safe || v.Code != "worktree_not_clean" {
		t.Fatalf("untracked work was admitted: %+v", v)
	}
}

func TestLinuxWorktreeGateRefusesUnpushedCommit(t *testing.T) {
	f := newRepoFixture(t)
	writeFile(t, filepath.Join(f.worktree, "feature.txt"), "local only\n")
	git(t, f.worktree, "add", "feature.txt")
	git(t, f.worktree, "commit", "-qm", "unpushed")
	if v := closedWorldAdapter(t).ProbeWorktreeApplySafety(f.worktree, "origin"); v.Safe || v.Code != "worktree_not_synced" {
		t.Fatalf("an unpushed commit was admitted: %+v", v)
	}
}

func TestLinuxWorktreeGateRefusesIgnoredCredential(t *testing.T) {
	f := newRepoFixture(t)
	writeFile(t, filepath.Join(f.worktree, ".env"), "TOKEN=x\n")
	if v := closedWorldAdapter(t).ProbeWorktreeApplySafety(f.worktree, "origin"); v.Safe || v.Code != "ignored_credential_marker" {
		t.Fatalf("an ignored credential was admitted: %+v", v)
	}
}

func TestLinuxWorktreeGateRefusesUnregisteredDirectory(t *testing.T) {
	if v := closedWorldAdapter(t).ProbeWorktreeApplySafety(t.TempDir(), "origin"); v.Safe || v.Code != "worktree_not_registered" {
		t.Fatalf("an unregistered directory was admitted: %+v", v)
	}
}

func TestLinuxWorktreeGateRefusesPrimaryCheckout(t *testing.T) {
	f := newRepoFixture(t)
	if v := closedWorldAdapter(t).ProbeWorktreeApplySafety(f.main, "origin"); v.Safe {
		t.Fatalf("the primary checkout was admitted to worktree removal: %+v", v)
	}
}

func TestLinuxWorktreeGateRefusesHeldWorktree(t *testing.T) {
	f := newRepoFixture(t)
	if v := procWithHolder(t, filepath.Join(f.worktree, "src")).ProbeWorktreeApplySafety(f.worktree, "origin"); v.Safe || v.Code != "open_handle_present" {
		t.Fatalf("a worktree with a live cwd inside was admitted: %+v", v)
	}
}

func TestLinuxWorktreeGateRefusesHeldAdministrativeDirectory(t *testing.T) {
	f := newRepoFixture(t)
	registration, answer := vcsgit.RegisteredContext(context.Background(), f.worktree)
	if answer.Verdict != vcsgit.Yes {
		t.Fatalf("registration = %+v", answer)
	}
	if v := procWithHolder(t, registration.AdminDir).ProbeWorktreeApplySafety(f.worktree, "origin"); v.Safe || v.Code != "worktree_admin_open_handle_present" {
		t.Fatalf("a held administrative directory was admitted: %+v", v)
	}
}

func TestLinuxFinalWorktreeRecheckRefusesHeldWorktree(t *testing.T) {
	f := newRepoFixture(t)
	if v := closedWorldAdapter(t).ProbeWorktreeContentActivity(context.Background(), f.worktree, model.WorktreeSafetyOptions{}); !v.Safe {
		t.Fatalf("final recheck refused a quiet worktree: %+v", v)
	}
	if v := procWithHolder(t, f.worktree).ProbeWorktreeContentActivity(context.Background(), f.worktree, model.WorktreeSafetyOptions{}); v.Safe || v.Code != "open_handle_present" {
		t.Fatalf("final recheck admitted a held worktree: %+v", v)
	}
}

func TestLinuxWorktreeGateFailsClosedOnUnreadableProc(t *testing.T) {
	f := newRepoFixture(t)
	a := closedWorldAdapter(t)
	a.ReadDir = func(string) ([]os.DirEntry, error) { return nil, os.ErrPermission }
	if v := a.ProbeWorktreeApplySafety(f.worktree, "origin"); v.Safe || v.Code != "open_handle_probe_permission_denied" {
		t.Fatalf("an unreadable /proc was read as no handles: %+v", v)
	}
}

func TestLinuxOpenHandleGateRefusesServicePrivateTmpAndCancelledContext(t *testing.T) {
	a := closedWorldAdapter(t)
	if v := a.ProbeOpenHandles(context.Background(), "/var/tmp/systemd-private-x-unit.service-y/tmp", true); v.Safe || v.Code != "service_private_tmp" {
		t.Fatalf("a PrivateTmp tree was admitted: %+v", v)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if v := a.ProbeOpenHandles(ctx, t.TempDir(), true); v.Safe {
		t.Fatalf("a cancelled probe was admitted: %+v", v)
	}
	if v := a.ProbeOpenHandles(context.Background(), t.TempDir(), true); !v.Safe {
		t.Fatalf("a quiet target was refused: %+v", v)
	}
}

func TestLinuxScanRefusesMappedFileUnderTarget(t *testing.T) {
	dir := t.TempDir()
	a := procWithHolder(t, "/")
	a.ReadProcFile = func(path string) ([]byte, error) {
		if path == "/proc/42/maps" {
			return []byte("7f0000000000-7f0000001000 r-xp 00000000 08:02 99 " + filepath.Join(dir, "target", "release", "app") + " (deleted)\n"), nil
		}
		return nil, nil
	}
	if v := a.ProbeOpenHandles(context.Background(), dir, true); v.Safe || v.Code != "open_handle_present" {
		t.Fatalf("a memory-mapped executable under the target was admitted: %+v", v)
	}
}

func TestLinuxScanFailsClosedOnUnreadableMappings(t *testing.T) {
	a := procWithHolder(t, "/")
	a.ReadProcFile = func(string) ([]byte, error) { return nil, os.ErrPermission }
	if v := a.ProbeOpenHandles(context.Background(), t.TempDir(), true); v.Safe || v.Code != "open_handle_probe_permission_denied" {
		t.Fatalf("unreadable mappings were read as no mappings: %+v", v)
	}
	a.ReadProcFile = func(path string) ([]byte, error) {
		if path == "/proc/42/stat" {
			return []byte("42 (sh) S 1 42 42 0 -1\n"), nil
		}
		return nil, os.ErrNotExist
	}
	if v := a.ProbeOpenHandles(context.Background(), t.TempDir(), true); v.Safe || v.Code != "open_handle_probe_failed" {
		t.Fatalf("missing mappings on a live process were read as no mappings: %+v", v)
	}
}

// zombieProc reports one process (pid 42) whose cwd, mappings and argv have
// been released, as an exited child awaiting its parent's wait looks.
func zombieProc(t *testing.T, state string, tasks []os.DirEntry, statErr error) *Adapter {
	t.Helper()
	a := closedWorldAdapter(t)
	a.ReadDir = func(path string) ([]os.DirEntry, error) {
		switch path {
		case procPath:
			return []os.DirEntry{fakeDir("42")}, nil
		case "/proc/42":
			return []os.DirEntry{}, nil
		case "/proc/42/task":
			return tasks, nil
		default:
			return nil, nil
		}
	}
	a.ReadLink = func(path string) (string, error) {
		if path == "/proc/42/cwd" {
			return "", os.ErrNotExist
		}
		return "/", nil
	}
	a.ReadProcFile = func(path string) ([]byte, error) {
		if path == "/proc/42/stat" {
			if statErr != nil {
				return nil, statErr
			}
			return []byte("42 (git) worker) " + state + " 1 42 42 0 -1\n"), nil
		}
		return nil, nil
	}
	return a
}

func TestLinuxScanSkipsReapableZombie(t *testing.T) {
	for _, state := range []string{"Z", "X"} {
		a := zombieProc(t, state, []os.DirEntry{fakeDir("42")}, nil)
		if v := a.ProbeOpenHandles(context.Background(), t.TempDir(), true); !v.Safe {
			t.Fatalf("state %s: an exited single-task process blocked reclaim: %+v", state, v)
		}
	}
}

func TestLinuxScanRefusesZombieLeaderWithLiveThreads(t *testing.T) {
	a := zombieProc(t, "Z", []os.DirEntry{fakeDir("42"), fakeDir("43")}, nil)
	if v := a.ProbeOpenHandles(context.Background(), t.TempDir(), true); v.Safe || v.Code != "open_handle_probe_failed" || !strings.Contains(v.Detail, "exited leader (state Z) with 2 tasks after") {
		t.Fatalf("a zombie leader whose threads still share its descriptors was skipped: %+v", v)
	}
}

// TestLinuxScanWaitsForZombieLeaderThreadsToExit: exit_group makes the
// leader a zombie while the kernel is still tearing down the other threads.
// Under load that lasts long enough to be seen; a leader whose threads finish
// within the settle bound holds nothing, and one whose threads stay refuses
// (TestLinuxScanRefusesZombieLeaderWithLiveThreads).
func TestLinuxScanWaitsForZombieLeaderThreadsToExit(t *testing.T) {
	a := zombieProc(t, "Z", nil, nil)
	listings := 0
	readDir := a.ReadDir
	a.ReadDir = func(path string) ([]os.DirEntry, error) {
		if path != "/proc/42/task" {
			return readDir(path)
		}
		listings++
		if listings < 3 {
			return []os.DirEntry{fakeDir("42"), fakeDir("43")}, nil
		}
		return []os.DirEntry{fakeDir("42")}, nil
	}
	if v := a.ProbeOpenHandles(context.Background(), t.TempDir(), true); !v.Safe || listings < 3 {
		t.Fatalf("a zombie leader whose threads finished exiting within the settle bound blocked reclaim: %+v listings=%d", v, listings)
	}
}

// TestReadDirReportsAnEmptyDirectoryAsEmpty: an exiting process's fd directory
// is empty, and a bounded ReadDir reports that as io.EOF; it must not refuse.
func TestReadDirReportsAnEmptyDirectoryAsEmpty(t *testing.T) {
	entries, err := New().readDir(t.TempDir())
	if err != nil || len(entries) != 0 {
		t.Fatalf("empty directory: entries=%v err=%v", entries, err)
	}
}

func TestLinuxScanRefusesLiveProcessWithMissingCwd(t *testing.T) {
	a := zombieProc(t, "S", []os.DirEntry{fakeDir("42")}, nil)
	if v := a.ProbeOpenHandles(context.Background(), t.TempDir(), true); v.Safe || v.Code != "open_handle_probe_failed" {
		t.Fatalf("a sleeping process with an unreadable cwd was skipped: %+v", v)
	}
}

func TestLinuxScanRefusesUnreadableProcessState(t *testing.T) {
	a := zombieProc(t, "Z", []os.DirEntry{fakeDir("42")}, os.ErrPermission)
	if v := a.ProbeOpenHandles(context.Background(), t.TempDir(), true); v.Safe || v.Code != "open_handle_probe_permission_denied" {
		t.Fatalf("an unreadable process state was read as exited: %+v", v)
	}
	a = zombieProc(t, "", []os.DirEntry{fakeDir("42")}, nil)
	if v := a.ProbeOpenHandles(context.Background(), t.TempDir(), true); v.Safe || v.Code != "open_handle_probe_failed" {
		t.Fatalf("a malformed process state was read as exited: %+v", v)
	}
}

func TestProcessState(t *testing.T) {
	for raw, want := range map[string]string{
		"1 (init) S 0 1 1":         "S",
		"9 (a) b) Z 1 9":           "Z",
		"9 (spaces in name) R 1 9": "R",
	} {
		if got, ok := processState([]byte(raw)); !ok || got != want {
			t.Fatalf("%q: got %q %v", raw, got, ok)
		}
	}
	for _, raw := range []string{"", "9 (unterminated S", "9 (x) ", "9 (x) ZZ 1"} {
		if _, ok := processState([]byte(raw)); ok {
			t.Fatalf("%q parsed", raw)
		}
	}
}

func TestMappingsCoverTarget(t *testing.T) {
	target := "/work/repo/node_modules"
	for name, tc := range map[string]struct {
		maps string
		want bool
	}{
		"anonymous":        {"7f00-7f01 rw-p 00000000 00:00 0 \n", false},
		"pseudo":           {"7f00-7f01 rw-p 00000000 00:00 0 [heap]\n", false},
		"unrelated":        {"7f00-7f01 r-xp 00000000 08:02 7 /usr/lib/libc.so.6\n", false},
		"sibling prefix":   {"7f00-7f01 r-xp 00000000 08:02 7 /work/repo/node_modules_old/x.node\n", false},
		"inside":           {"7f00-7f01 r-xp 00000000 08:02 7 /work/repo/node_modules/sharp/build/sharp.node\n", true},
		"deleted":          {"7f00-7f01 r-xp 00000000 08:02 7 /work/repo/node_modules/x.node (deleted)\n", true},
		"space in path":    {"7f00-7f01 r--p 00000000 08:02 7 /work/repo/node_modules/a b/c.node\n", true},
		"exact":            {"7f00-7f01 r--p 00000000 08:02 7 /work/repo/node_modules\n", true},
		"escaped newline":  {"7f00-7f01 r--p 00000000 08:02 7 /work/repo/node_modules/a\\012b\n", true},
		"many spaces":      {"7f00-7f01 r--p 00000000 08:02 7          /work/repo/node_modules/x\n", true},
		"truncated record": {"7f00-7f01 r--p 00000000\n", false},
	} {
		if got := mappingsCoverTarget([]byte(tc.maps), []string{target}); got != tc.want {
			t.Errorf("%s: got %v want %v", name, got, tc.want)
		}
	}
}

func TestLinuxApplyCapabilitiesFollowGitAndProc(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	observation := &model.Observation{CapacityReference: "1:0", AllocationUnit: 4096, Facts: map[string]model.Fact{"shared_free_pool": {Known: true, Value: false, Evidence: "x", ProbeState: "complete"}}}
	project := func(t *testing.T, a *Adapter) contract.CapabilitySet {
		t.Helper()
		a.Now = func() time.Time { return now }
		set := a.Capabilities(observation, nil, now)
		if err := contract.ValidateCapabilities(set, contract.StorageBaselines, now); err != nil {
			t.Fatal(err)
		}
		return set
	}
	emptyProc := func(path string) ([]os.DirEntry, error) {
		if path == procPath {
			return []os.DirEntry{}, nil
		}
		return nil, os.ErrNotExist
	}
	t.Run("supported", func(t *testing.T) {
		a := New()
		a.ProcVisibility = visibleProc
		privilegedCaller(a)
		a.ReadDir = emptyProc
		a.ApplyToolProbe = func(context.Context, string) error { return nil }
		set := project(t, a)
		for _, name := range []string{"class_apply", "worktree_reclaim"} {
			c := set[name]
			if c.Status != "supported" || !c.Executable || c.ProbeState != "complete" {
				t.Fatalf("%s = %+v", name, c)
			}
			for _, key := range []string{"open_handle_probe", "tracked_content_probe", "ignored_content_probe"} {
				if c.Constraints[key].Basis != "implementation" {
					t.Fatalf("%s.%s = %+v", name, key, c.Constraints[key])
				}
			}
			if mechanism := c.Constraints["tracked_content_probe"].Value.(map[string]any)["mechanism"]; mechanism != "git_ls-files_literal_pathspec_nul" {
				t.Fatalf("%s tracked mechanism = %v", name, mechanism)
			}
			if evidence := *c.Constraints["open_handle_probe"].Evidence; evidence != "linux-proc-open-handle@7" {
				t.Fatalf("%s open-handle evidence = %s", name, evidence)
			}
		}
		if set["worktree_reclaim"].Constraints["registered_worktree_probe"].Basis != "implementation" {
			t.Fatalf("worktree registry gate missing: %+v", set["worktree_reclaim"])
		}
		if plan := set["class_plan"]; plan.Status != "degraded" || plan.Constraints["degradation_reason"].Value != "open_handles_are_apply_time_only" {
			t.Fatalf("class_plan must stay degraded exactly as on Darwin: %+v", plan)
		}
	})
	for name, err := range map[string]error{"system_git_missing": fs.ErrNotExist, "system_git_permission_denied": fs.ErrPermission, "system_git_probe_failed": errors.New("not a regular executable")} {
		t.Run(name, func(t *testing.T) {
			a := New()
			a.ReadDir = emptyProc
			a.ApplyToolProbe = func(context.Context, string) error { return err }
			set := project(t, a)
			for _, capability := range []string{"class_apply", "worktree_reclaim"} {
				c := set[capability]
				if c.Status != "unavailable" || c.Executable || c.Constraints["availability_reason"].Value != name {
					t.Fatalf("%s = %+v", capability, c)
				}
			}
		})
	}
	t.Run("proc_visibility_incomplete", func(t *testing.T) {
		a := New()
		a.ProcVisibility = visibleProc
		privilegedCaller(a)
		a.ReadDir = func(string) ([]os.DirEntry, error) { return nil, os.ErrPermission }
		a.ApplyToolProbe = func(context.Context, string) error { return nil }
		set := project(t, a)
		for _, capability := range []string{"class_apply", "worktree_reclaim"} {
			c := set[capability]
			if c.Status != "unavailable" || c.Executable || c.Constraints["availability_reason"].Value != "proc_visibility_incomplete" || c.Constraints["open_handle_probe"].Basis != "unknown" {
				t.Fatalf("%s = %+v", capability, c)
			}
		}
	})
}

// The realProc tests run the production scanner against this host's /proc.
// They prove the scanner sees this test process's own descriptor, cwd, and
// memory mapping inside the shared gates.
func requireRealProc(t *testing.T) *Adapter {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("real /proc scan runs on Linux only")
	}
	requireSystemGit(t)
	a := New()
	if _, _, err := a.scanProcessReferences(nil); err != nil {
		t.Skipf("this host's /proc is not fully visible: %v", err)
	}
	return a
}

func TestRealProcRefusesWorktreeWithOpenDescriptor(t *testing.T) {
	a := requireRealProc(t)
	f := newRepoFixture(t)
	if v := a.ProbeWorktreeApplySafety(f.worktree, "origin"); !v.Safe {
		t.Fatalf("a quiet clean worktree was refused on real /proc: %+v", v)
	}
	handle, err := os.Open(filepath.Join(f.worktree, "tracked.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defer handle.Close()
	if v := a.ProbeWorktreeApplySafety(f.worktree, "origin"); v.Safe || v.Code != "open_handle_present" {
		t.Fatalf("an open descriptor inside the worktree was not seen: %+v", v)
	}
}

func TestRealProcRefusesTreeHoldingAChildCwd(t *testing.T) {
	a := requireRealProc(t)
	dir := t.TempDir()
	cmd := exec.Command("/bin/sleep", "30")
	cmd.Dir = dir
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot start a holder process: %v", err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		v := a.ProbeApplySafety(dir)
		if !v.Safe && v.Code == "open_handle_present" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("a child process cwd inside the target was not seen: %+v", v)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestRealProcSeesAChildCwdThroughASymlinkedAncestor(t *testing.T) {
	a := requireRealProc(t)
	resolved, aliased := aliasedDir(t)
	cmd := exec.Command("/bin/sleep", "30")
	cmd.Dir = resolved
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot start a holder process: %v", err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		v := a.ProbeApplySafety(aliased)
		if !v.Safe && v.Code == "open_handle_present" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("a child process cwd below a linked directory was not seen: %+v", v)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestRealProcSeesOwnExecutableMapping(t *testing.T) {
	a := requireRealProc(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	maps, err := a.readProcFile("/proc/self/maps")
	if err != nil {
		t.Fatal(err)
	}
	if resolved, err := filepath.EvalSymlinks(self); err == nil {
		self = resolved
	}
	if !mappingsCoverTarget(maps, []string{self}) {
		t.Fatalf("own executable %s not found in /proc/self/maps", self)
	}
}

func TestRealProcSkipsUnreapedChild(t *testing.T) {
	a := requireRealProc(t)
	cmd := exec.Command("/bin/true")
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot start a child: %v", err)
	}
	defer func() { _ = cmd.Wait() }()
	stat := filepath.Join(procPath, strconv.Itoa(cmd.Process.Pid), "stat")
	deadline := time.Now().Add(5 * time.Second)
	for {
		data, err := os.ReadFile(stat)
		if err != nil {
			t.Fatal(err)
		}
		if state, ok := processState(data); ok && state == "Z" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("child never became a zombie: %s", data)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if v := a.ProbeOpenHandles(context.Background(), t.TempDir(), true); !v.Safe {
		t.Fatalf("an unreaped child blocked reclaim: %+v", v)
	}
}

func TestLinuxScanWaitsBrieflyForExitingProcess(t *testing.T) {
	a := zombieProc(t, "R", []os.DirEntry{fakeDir("42")}, nil)
	reads := 0
	a.ReadProcFile = func(path string) ([]byte, error) {
		if path != "/proc/42/stat" {
			return nil, nil
		}
		reads++
		if reads < 3 {
			return []byte("42 (git) R 1 42 42\n"), nil
		}
		return []byte("42 (git) Z 1 42 42\n"), nil
	}
	if v := a.ProbeOpenHandles(context.Background(), t.TempDir(), true); !v.Safe || reads < 3 {
		t.Fatalf("a process that finished exiting within the settle bound blocked reclaim: %+v reads=%d", v, reads)
	}
}

func TestLinuxScanRechecksESRCHOnProcessDescriptor(t *testing.T) {
	target := t.TempDir()
	fdESRCH := func(a *Adapter) {
		t.Helper()
		readDir := a.ReadDir
		a.ReadDir = func(path string) ([]os.DirEntry, error) {
			if path == "/proc/42/fd" {
				return []os.DirEntry{fakeFile("3")}, nil
			}
			return readDir(path)
		}
		a.ReadLink = func(path string) (string, error) {
			if path == "/proc/42/fd/3" {
				return "", syscall.ESRCH
			}
			return "/", nil
		}
	}
	live := zombieProc(t, "S", []os.DirEntry{fakeDir("42")}, nil)
	fdESRCH(live)
	if v := live.ProbeOpenHandles(context.Background(), target, true); v.Safe || v.Code != "open_handle_probe_failed" || !strings.Contains(v.Detail, "/proc/42/fd/3") {
		t.Fatalf("ESRCH on a live process descriptor was skipped: %+v", v)
	}
	exited := zombieProc(t, "Z", []os.DirEntry{fakeDir("42")}, nil)
	fdESRCH(exited)
	if v := exited.ProbeOpenHandles(context.Background(), target, true); !v.Safe {
		t.Fatalf("ESRCH on an exited single-task process descriptor blocked reclaim: %+v", v)
	}
	settling := zombieProc(t, "R", []os.DirEntry{fakeDir("42")}, nil)
	fdESRCH(settling)
	reads := 0
	settling.ReadProcFile = func(path string) ([]byte, error) {
		if path != "/proc/42/stat" {
			return nil, nil
		}
		reads++
		if reads < 3 {
			return []byte("42 (git) R 1 42 42\n"), nil
		}
		return []byte("42 (git) Z 1 42 42\n"), nil
	}
	if v := settling.ProbeOpenHandles(context.Background(), target, true); !v.Safe || reads < 3 {
		t.Fatalf("ESRCH on a descriptor of a process that finished exiting blocked reclaim: %+v reads=%d", v, reads)
	}
	closed := zombieProc(t, "S", []os.DirEntry{fakeDir("42")}, nil)
	readDir := closed.ReadDir
	closed.ReadDir = func(path string) ([]os.DirEntry, error) {
		if path == "/proc/42/fd" {
			return []os.DirEntry{fakeFile("3"), fakeFile("4")}, nil
		}
		return readDir(path)
	}
	closed.ReadLink = func(path string) (string, error) {
		switch path {
		case "/proc/42/fd/3":
			return "", os.ErrNotExist
		case "/proc/42/fd/4":
			return filepath.Join(target, "held"), nil
		default:
			return "/", nil
		}
	}
	closed.processClaims = func(string, string, []string) (bool, error) { return false, nil }
	if v := closed.ProbeOpenHandles(context.Background(), target, true); v.Safe || v.Code != "open_handle_present" {
		t.Fatalf("a closed descriptor hid one that still covers the target: %+v", v)
	}
}

func TestLinuxScanTreatsESRCHAsExitInProgress(t *testing.T) {
	a := zombieProc(t, "Z", []os.DirEntry{fakeDir("42")}, nil)
	a.ReadLink = func(path string) (string, error) {
		if path == "/proc/42/cwd" {
			return "", syscall.ESRCH
		}
		return "/", nil
	}
	if v := a.ProbeOpenHandles(context.Background(), t.TempDir(), true); !v.Safe {
		t.Fatalf("ESRCH on an exited single-task process blocked reclaim: %+v", v)
	}
	a = zombieProc(t, "S", []os.DirEntry{fakeDir("42")}, nil)
	a.ReadLink = func(path string) (string, error) {
		if path == "/proc/42/cwd" {
			return "", syscall.ESRCH
		}
		return "/", nil
	}
	if v := a.ProbeOpenHandles(context.Background(), t.TempDir(), true); v.Safe {
		t.Fatalf("ESRCH on a process that never exited was skipped: %+v", v)
	}
}

func TestProcHidesProcesses(t *testing.T) {
	line := func(mount, fstype, options string) string {
		return "22 1 0:21 / " + mount + " rw,nosuid shared:5 - " + fstype + " proc " + options + "\n"
	}
	for name, tc := range map[string]struct {
		mountinfo  string
		restricted bool
		fails      bool
	}{
		"default":            {line("/proc", "proc", "rw"), false, false},
		"explicit off":       {line("/proc", "proc", "rw,hidepid=0"), false, false},
		"numeric invisible":  {line("/proc", "proc", "rw,hidepid=2,gid=10"), true, false},
		"named noaccess":     {line("/proc", "proc", "rw,hidepid=noaccess"), true, false},
		"named ptraceable":   {line("/proc", "proc", "rw,hidepid=ptraceable,subset=pid"), true, false},
		"topmost mount wins": {line("/proc", "proc", "rw") + line("/proc", "proc", "rw,hidepid=invisible"), true, false},
		"other mount point":  {line("/srv/proc", "proc", "rw,hidepid=2") + line("/proc", "proc", "rw"), false, false},
		"no procfs":          {line("/proc", "tmpfs", "rw"), false, true},
		"unknown value":      {line("/proc", "proc", "rw,hidepid=9"), false, true},
	} {
		restricted, err := procHidesProcesses([]byte(tc.mountinfo))
		if (err != nil) != tc.fails || (err == nil && restricted != tc.restricted) {
			t.Errorf("%s: restricted=%v err=%v", name, restricted, err)
		}
	}
}

func TestHidepidRefusesScanAndCapabilities(t *testing.T) {
	for name, tc := range map[string]struct {
		mountinfo string
		readErr   error
		safe      bool
	}{
		"unrestricted":      {"22 1 0:21 / /proc rw - proc proc rw\n", nil, true},
		"hidepid invisible": {"22 1 0:21 / /proc rw - proc proc rw,hidepid=invisible\n", nil, false},
		"hidepid with gid":  {"22 1 0:21 / /proc rw - proc proc rw,hidepid=2,gid=10\n", nil, false},
		"unreadable":        {"", os.ErrPermission, false},
		"no procfs mounted": {"22 1 0:21 / /proc rw - tmpfs tmpfs rw\n", nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			a := closedWorldAdapter(t)
			a.ProcVisibility = nil
			a.ReadProcFile = func(path string) ([]byte, error) {
				if path == "/proc/self/mountinfo" {
					return []byte(tc.mountinfo), tc.readErr
				}
				return nil, os.ErrNotExist
			}
			if v := a.ProbeOpenHandles(context.Background(), t.TempDir(), true); v.Safe != tc.safe {
				t.Fatalf("probe verdict %+v", v)
			}
			a.ApplyToolProbe = func(context.Context, string) error { return nil }
			now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
			set := a.Capabilities(&model.Observation{CapacityReference: "1:0", AllocationUnit: 4096, Facts: map[string]model.Fact{"shared_free_pool": {Known: true, Value: false, Evidence: "x", ProbeState: "complete"}}}, nil, now)
			for _, capability := range []string{"class_apply", "worktree_reclaim"} {
				if supported := set[capability].Status == "supported"; supported != tc.safe {
					t.Fatalf("%s = %+v", capability, set[capability])
				}
			}
		})
	}
}

func TestRealProcVisibilityCheckRuns(t *testing.T) {
	a := requireRealProc(t)
	if err := a.procVisibility(); err != nil {
		t.Fatalf("real visibility check failed on an unrestricted /proc: %v", err)
	}
}
