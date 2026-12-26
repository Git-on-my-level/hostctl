package vcs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	neturl "net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/Git-on-my-level/hostctl/internal/boundedexec"
	"github.com/Git-on-my-level/hostctl/internal/boundedfs"
	vcsgit "github.com/Git-on-my-level/hostctl/internal/vcs/git"
	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
)

// gitSubmoduleRefusal is the exact diagnostic of Git's validate_no_submodules
// (builtin/worktree.c), unchanged since Git 2.17. Git checks it before the
// dirty-tree check and before deleting anything, so a refusal carrying it has
// modified nothing. Native removal runs under LC_ALL=C so the text is never
// translated.
const gitSubmoduleRefusal = "fatal: working trees containing submodules cannot be moved or removed"

// maxSubmoduleNesting bounds recursion through populated nested submodules.
const maxSubmoduleNesting = 32

// maxSubmoduleLocalRefs bounds how many local refs of one module repository
// have their reflogs read. A module beyond it is refused, never partly proven.
const maxSubmoduleLocalRefs = 1024

// submoduleOperationMarkers are module gitdir entries meaning an operation is
// paused or in progress. A paused rebase reports a clean status while holding
// commits nothing else references, so each one refuses release outright.
var submoduleOperationMarkers = []string{
	"rebase-merge", "rebase-apply", "MERGE_HEAD", "CHERRY_PICK_HEAD",
	"REVERT_HEAD", "BISECT_LOG", "sequencer", "index.lock", "HEAD.lock",
}

// nativeWorktreeEnv runs a native worktree removal with untranslated
// diagnostics, so IsSubmoduleRefusal cannot miss a localized refusal.
func nativeWorktreeEnv() []string {
	return append(gittool.ReadEnv(), "LC_ALL=C")
}

// IsSubmoduleRefusal reports whether a failed non-force `git worktree remove`
// or `git worktree move` was refused by Git's submodule check: exit status 128
// with exactly that fatal line. Any other refusal is not matched, so it keeps
// its existing handling.
func IsSubmoduleRefusal(output []byte, err error) bool {
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 128 {
		return false
	}
	for _, line := range strings.Split(string(output), "\n") {
		if strings.TrimSpace(line) == gitSubmoduleRefusal {
			return true
		}
	}
	return false
}

// SubmoduleRelease is a proof that a linked worktree's submodule state is
// regenerable, and the exact set of entries releasing it removes.
//
// Git refuses to remove a linked worktree whose administrative directory holds
// per-worktree submodule repositories (<admin>/modules) or whose index holds a
// populated submodule. Those repositories are destroyed with the worktree and
// the superproject's recovery pin and salvage bundle hold none of their
// objects. Release is therefore permitted only when every one of them holds
// nothing that exists only there:
//
//   - every module repository under <admin>/modules, including nested and stale
//     ones no index names any more, is a plain Git directory with no symlink
//     anywhere in it, no paused or in-progress operation and no linked worktree
//     of its own;
//   - every commit reachable from its HEAD, from any local ref other than
//     refs/remotes/*, or from the reflogs of HEAD and of those refs (tags
//     excepted), is contained in a branch or tag its surviving remotes
//     advertise live. Remote-tracking refs are not trusted: they are a local
//     cache the release would delete. A local remote inside the worktree or
//     its administrative directory is deleted too and does not count. An
//     annotated tag object must itself be advertised. No surviving remote, or
//     no advertised tip present locally, leaves nothing excluded, so any
//     reachable commit refuses;
//   - each populated submodule checkout is bound to exactly one module in this
//     worktree's store, has no index flags that hide content, no tracked
//     content filter, and an empty status with untracked and ignored files
//     listed and submodules never ignored;
//   - each unpopulated module's index equals its HEAD and its recorded work
//     tree, and every unpopulated submodule directory, is absent or empty;
//   - the superproject itself has an empty status with submodules not ignored.
//
// Reflogs. Unlike a superproject worktree, whose branch reflogs survive in the
// shared repository and whose HEAD hostctl pins, nothing of a module repository
// survives release and nothing can be pinned in it. Reflog-only commits,
// including older stash entries, therefore refuse release rather than being
// discarded as they are for the superproject's per-worktree HEAD reflog.
//
// Ignored files. hostctl's ignored-content, credential and allowlist gates read
// the superproject's ignored set, which never descends into a submodule. An
// ignored file inside a submodule has passed no gate, so it refuses release
// instead of being deleted the way native removal deletes the superproject's
// already-gated ignored files.
//
// Release never runs `git submodule deinit`: in a linked worktree that rewrites
// the repository configuration shared by every worktree, unregistering the
// submodule for the primary checkout too.
type SubmoduleRelease struct {
	root        string
	admin       string
	modulesDir  string
	modulesInfo fs.FileInfo
	modules     []string
	populated   []populatedSubmodule
	remotes     map[string]moduleAdvertisement
	offline     bool
}

type populatedSubmodule struct {
	dir     string
	module  string
	gitfile string
	info    fs.FileInfo
	content []byte
}

type moduleAdvertisement struct {
	config string
	tips   []string
}

// PrepareSubmoduleReleaseContext proves path's submodule state regenerable,
// reading each module's remotes live. It changes nothing. A main worktree is
// always refused: its modules live in the shared repository.
func PrepareSubmoduleReleaseContext(ctx context.Context, path string) (*SubmoduleRelease, error) {
	release := &SubmoduleRelease{remotes: map[string]moduleAdvertisement{}}
	if err := release.prove(ctx, path); err != nil {
		return nil, err
	}
	if release.modulesInfo == nil && len(release.populated) == 0 {
		return nil, errors.New("no per-worktree submodule state was found to release")
	}
	return release, nil
}

// Release re-runs the whole local proof against the advertisements read by
// Prepare (no remote IO), requires the identical module and checkout set,
// then removes each populated checkout's .git file, deepest first, and the
// worktree's module store, through descriptor-verified deletion that never
// follows symlinks. mutated reports whether any removal was attempted; when it
// is false the worktree is exactly as it was.
func (r *SubmoduleRelease) Release(ctx context.Context) (mutated bool, err error) {
	again := &SubmoduleRelease{remotes: r.remotes, offline: true}
	if err := again.prove(ctx, r.root); err != nil {
		return false, fmt.Errorf("submodule proof no longer holds: %w", err)
	}
	if !r.sameState(again) {
		return false, errors.New("submodule state changed since its proof")
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	for _, sub := range again.populated {
		current, err := readRegularBounded(sub.gitfile, 4096, sub.info)
		if err != nil || !bytes.Equal(current, sub.content) {
			return mutated, fmt.Errorf("submodule link %s changed before release", sub.gitfile)
		}
		mutated = true
		if err := boundedfs.RemoveTree(ctx, sub.gitfile, sub.info); err != nil {
			return mutated, fmt.Errorf("submodule link %s: %w", sub.gitfile, err)
		}
	}
	if again.modulesInfo != nil {
		mutated = true
		if err := boundedfs.RemoveTree(ctx, again.modulesDir, again.modulesInfo); err != nil {
			return mutated, fmt.Errorf("per-worktree submodule repositories: %w", err)
		}
	}
	return mutated, nil
}

func (r *SubmoduleRelease) sameState(other *SubmoduleRelease) bool {
	if r.root != other.root || r.admin != other.admin || !slices.Equal(r.modules, other.modules) || len(r.populated) != len(other.populated) {
		return false
	}
	if (r.modulesInfo == nil) != (other.modulesInfo == nil) || (r.modulesInfo != nil && !os.SameFile(r.modulesInfo, other.modulesInfo)) {
		return false
	}
	for i, sub := range r.populated {
		next := other.populated[i]
		if sub.dir != next.dir || sub.module != next.module || !os.SameFile(sub.info, next.info) || !bytes.Equal(sub.content, next.content) {
			return false
		}
	}
	return true
}

func (r *SubmoduleRelease) prove(ctx context.Context, path string) error {
	reg, answer := vcsgit.RegisteredContext(ctx, path)
	if answer.Verdict != vcsgit.Yes {
		return fmt.Errorf("not a linked worktree: %s", answer.Reason)
	}
	root, err := filepath.EvalSymlinks(path)
	if err != nil {
		return fmt.Errorf("worktree path: %w", err)
	}
	admin, err := filepath.EvalSymlinks(reg.AdminDir)
	if err != nil {
		return fmt.Errorf("worktree administrative directory: %w", err)
	}
	common, err := filepath.EvalSymlinks(reg.RepositoryDir)
	if err != nil {
		return fmt.Errorf("shared repository: %w", err)
	}
	// Only a linked worktree's private store may be released. The primary
	// checkout's modules live in <common>/modules and are never touched.
	if admin == common || filepath.Dir(admin) != filepath.Join(common, "worktrees") {
		return errors.New("administrative directory is not a linked worktree's private directory")
	}
	r.root, r.admin, r.modulesDir = root, admin, filepath.Join(admin, "modules")

	status, err := releaseGit(ctx, "-C", root, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignore-submodules=none")
	if err != nil {
		return fmt.Errorf("superproject status: %w", err)
	}
	if len(bytes.TrimSpace(status)) != 0 {
		return errors.New("superproject has changes with submodules not ignored")
	}
	if err := r.enumerateModules(ctx); err != nil {
		return err
	}
	known := map[string]bool{}
	for _, module := range r.modules {
		known[module] = true
	}
	if err := r.discoverPopulated(ctx, root, known, 0); err != nil {
		return err
	}
	// Deepest first, so no checkout loses its link before one nested in it.
	slices.SortFunc(r.populated, func(a, b populatedSubmodule) int {
		if c := strings.Count(b.dir, string(os.PathSeparator)) - strings.Count(a.dir, string(os.PathSeparator)); c != 0 {
			return c
		}
		return strings.Compare(a.dir, b.dir)
	})
	checkouts := map[string]string{}
	for _, sub := range r.populated {
		if _, dup := checkouts[sub.module]; dup {
			return fmt.Errorf("two submodule checkouts share module repository %s", sub.module)
		}
		checkouts[sub.module] = sub.dir
	}
	for _, module := range r.modules {
		if err := r.proveModule(ctx, module, checkouts[module]); err != nil {
			rel, _ := filepath.Rel(r.modulesDir, module)
			return fmt.Errorf("submodule repository %s: %w", filepath.ToSlash(rel), err)
		}
	}
	return nil
}

// enumerateModules walks <admin>/modules. Module names may contain slashes,
// so a directory in the module namespace is either a Git directory or an
// intermediate directory that must lead to one. Nested modules live in each
// module's own modules/ namespace. Every entry anywhere in the store must be a
// directory or regular file; a symlink or special file refuses.
func (r *SubmoduleRelease) enumerateModules(ctx context.Context) error {
	info, err := os.Lstat(r.modulesDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("per-worktree submodule store: %w", err)
	}
	if !info.IsDir() {
		return errors.New("per-worktree submodule store is not a plain directory")
	}
	r.modulesInfo = info
	modules := map[string]bool{}
	var namespaces []string
	nearest := func(p string) string {
		for dir := filepath.Dir(p); len(dir) > len(r.modulesDir); dir = filepath.Dir(dir) {
			if modules[dir] {
				return dir
			}
		}
		return ""
	}
	walkErr := boundedfs.Walk(ctx, r.modulesDir, boundedfs.MaxEntries, boundedfs.MaxDepth, func(p string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(r.modulesDir, p)
		if entry.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("symlink in per-worktree submodule store: %s", filepath.ToSlash(rel))
		}
		if !entry.IsDir() && !entry.Type().IsRegular() {
			return fmt.Errorf("special file in per-worktree submodule store: %s", filepath.ToSlash(rel))
		}
		if p == r.modulesDir {
			return nil
		}
		owner := nearest(p)
		if owner != "" {
			namespace := filepath.Join(owner, "modules")
			if p != namespace && !strings.HasPrefix(p, namespace+string(os.PathSeparator)) {
				return nil // the owning module's own Git internals
			}
			if p == namespace {
				if !entry.IsDir() {
					return fmt.Errorf("nested module store is not a directory: %s", filepath.ToSlash(rel))
				}
				return nil
			}
		}
		if !entry.IsDir() {
			return fmt.Errorf("file in module namespace is not a Git directory: %s", filepath.ToSlash(rel))
		}
		if looksLikeGitDir(p) {
			modules[p] = true
			return nil
		}
		namespaces = append(namespaces, p)
		return nil
	})
	if walkErr != nil {
		return fmt.Errorf("per-worktree submodule store: %w", walkErr)
	}
	for _, namespace := range namespaces {
		found := false
		for module := range modules {
			if strings.HasPrefix(module, namespace+string(os.PathSeparator)) {
				found = true
				break
			}
		}
		if !found {
			rel, _ := filepath.Rel(r.modulesDir, namespace)
			return fmt.Errorf("unrecognised directory in per-worktree submodule store: %s", filepath.ToSlash(rel))
		}
	}
	for module := range modules {
		r.modules = append(r.modules, module)
	}
	slices.Sort(r.modules)
	return nil
}

func looksLikeGitDir(path string) bool {
	head, err := os.Lstat(filepath.Join(path, "HEAD"))
	if err != nil || !head.Mode().IsRegular() {
		return false
	}
	for _, dir := range []string{"objects", "refs"} {
		info, err := os.Lstat(filepath.Join(path, dir))
		if err != nil || !info.IsDir() {
			return false
		}
	}
	return true
}

// discoverPopulated follows the gitlinks of dir's index. A populated checkout
// has a .git file binding it to a module in this worktree's store; an embedded
// repository, a link elsewhere, a symlinked path, or files in an unpopulated
// submodule directory refuses.
func (r *SubmoduleRelease) discoverPopulated(ctx context.Context, dir string, known map[string]bool, depth int) error {
	if depth > maxSubmoduleNesting {
		return fmt.Errorf("submodules nest deeper than %d levels", maxSubmoduleNesting)
	}
	listing, err := releaseGit(ctx, "-C", dir, "ls-files", "-z", "--stage")
	if err != nil {
		return fmt.Errorf("index of %s: %w", dir, err)
	}
	for _, record := range strings.Split(string(listing), "\x00") {
		if record == "" {
			continue
		}
		meta, rel, ok := strings.Cut(record, "\t")
		fields := strings.Fields(meta)
		if !ok || len(fields) != 3 {
			return fmt.Errorf("unparseable index entry in %s", dir)
		}
		if fields[0] != "160000" {
			continue
		}
		if fields[2] != "0" {
			return fmt.Errorf("unmerged submodule entry %s", rel)
		}
		local := filepath.FromSlash(rel)
		if !utf8.ValidString(rel) || !filepath.IsLocal(local) || filepath.Clean(local) != local {
			return fmt.Errorf("submodule path %q is not canonical and local", rel)
		}
		sub, absent := dir, false
		for _, component := range strings.Split(local, string(os.PathSeparator)) {
			sub = filepath.Join(sub, component)
			info, err := os.Lstat(sub)
			if errors.Is(err, fs.ErrNotExist) {
				absent = true
				break
			}
			if err != nil {
				return fmt.Errorf("submodule path %s: %w", rel, err)
			}
			if !info.IsDir() {
				return fmt.Errorf("submodule path %s passes through a symlink or file", rel)
			}
		}
		if absent {
			continue
		}
		gitfile := filepath.Join(sub, ".git")
		info, err := os.Lstat(gitfile)
		if errors.Is(err, fs.ErrNotExist) {
			empty, err := boundedfs.ImmediateEmpty(sub)
			if err != nil || !empty {
				return fmt.Errorf("unpopulated submodule directory %s is not empty", rel)
			}
			continue
		}
		if err != nil {
			return fmt.Errorf("submodule link %s: %w", rel, err)
		}
		if info.IsDir() {
			return fmt.Errorf("submodule %s embeds its own repository instead of linking to the module store", rel)
		}
		if !info.Mode().IsRegular() || info.Size() > 4096 {
			return fmt.Errorf("submodule link %s is not a small regular file", rel)
		}
		content, err := readRegularBounded(gitfile, 4096, info)
		if err != nil {
			return fmt.Errorf("submodule link %s: %w", rel, err)
		}
		target, ok := strings.CutPrefix(strings.TrimSuffix(string(content), "\n"), "gitdir: ")
		if !ok || target == "" || strings.ContainsAny(target, "\n\x00") {
			return fmt.Errorf("submodule link %s is not a gitdir file", rel)
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(sub, target)
		}
		module, err := filepath.EvalSymlinks(target)
		if err != nil || !known[module] {
			return fmt.Errorf("submodule %s is not linked into this worktree's module store", rel)
		}
		// Bind work tree and Git directory as Git itself resolves them, so a
		// core.worktree redirection cannot make status inspect another tree.
		gitDir, err := releaseGitPath(ctx, "-C", sub, "rev-parse", "--absolute-git-dir")
		if err != nil || gitDir != module {
			return fmt.Errorf("submodule %s does not resolve to its linked repository", rel)
		}
		top, err := releaseGitPath(ctx, "-C", sub, "rev-parse", "--show-toplevel")
		if err != nil || top != sub {
			return fmt.Errorf("submodule %s does not resolve to its own work tree", rel)
		}
		r.populated = append(r.populated, populatedSubmodule{dir: sub, module: module, gitfile: gitfile, info: info, content: content})
		if err := r.discoverPopulated(ctx, sub, known, depth+1); err != nil {
			return err
		}
	}
	return nil
}

func (r *SubmoduleRelease) proveModule(ctx context.Context, module, checkout string) error {
	if gitDir, err := releaseGitPath(ctx, "--git-dir", module, "rev-parse", "--absolute-git-dir"); err != nil || gitDir != module {
		return errors.New("not a Git directory")
	}
	for _, marker := range submoduleOperationMarkers {
		if _, err := os.Lstat(filepath.Join(module, marker)); err == nil {
			return fmt.Errorf("an operation is paused or in progress (%s)", marker)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%s could not be examined: %w", marker, err)
		}
	}
	if empty, err := boundedfs.ImmediateEmpty(filepath.Join(module, "worktrees")); err == nil && !empty {
		return errors.New("it has linked worktrees of its own")
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("its worktree registry could not be examined: %w", err)
	}
	advertised, err := r.advertisement(ctx, module)
	if err != nil {
		return err
	}
	if err := proveModuleCommits(ctx, module, advertised); err != nil {
		return err
	}
	if checkout != "" {
		if err := CheckIndexVisibilityContext(ctx, checkout); err != nil {
			return err
		}
		if err := checkSalvageFilters(ctx, checkout); err != nil {
			return err
		}
		status, err := releaseGit(ctx, "-C", checkout, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignored=traditional", "--ignore-submodules=none")
		if err != nil {
			return fmt.Errorf("checkout status: %w", err)
		}
		if len(bytes.TrimSpace(status)) != 0 {
			return errors.New("its checkout has staged, modified, untracked or ignored files")
		}
		return nil
	}
	// Unpopulated: a deinit leaves the index behind, and with it any staged
	// blob. Its recorded work tree must hold nothing either.
	if _, err := releaseGit(ctx, "--git-dir", module, "rev-parse", "--verify", "--quiet", "HEAD^{commit}"); err == nil {
		if _, err := releaseGit(ctx, "--git-dir", module, "diff-index", "--cached", "--quiet", "HEAD", "--"); err != nil {
			return errors.New("its index differs from its HEAD")
		}
	} else if _, err := os.Lstat(filepath.Join(module, "index")); !errors.Is(err, fs.ErrNotExist) {
		// proveModuleCommits already refused an unresolvable HEAD; an unborn
		// one with an index may hold staged blobs nothing references.
		return errors.New("unborn HEAD with an index")
	}
	worktree, err := releaseGit(ctx, "--git-dir", module, "config", "--file", filepath.Join(module, "config"), "--get", "core.worktree")
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			return fmt.Errorf("recorded work tree could not be read: %w", err)
		}
		return nil
	}
	recorded := strings.TrimSuffix(string(worktree), "\n")
	if !filepath.IsAbs(recorded) {
		recorded = filepath.Join(module, recorded)
	}
	empty, err := boundedfs.ImmediateEmpty(recorded)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil || !empty {
		return errors.New("its recorded work tree is not empty but no checkout links to it")
	}
	return nil
}

// advertisement reads, live, every branch and tag each surviving remote of
// module advertises, keeping the tips present locally. A remote counts only
// when it outlives the removal: a local repository inside the worktree being
// removed or its administrative directory (the module itself, a mirror in the
// module store, a bare repository in the tree) is deleted with what it would
// vouch for, and a local path that cannot be resolved, or is relative, is not
// trusted. Remotes are read by name with the URL Git resolves for them, after
// url.*.insteadOf rewriting; a pushurl-only remote has no fetch URL here and
// is never consulted. On the offline re-proof the reading is reused, provided
// the remote configuration and resolved URLs are unchanged.
func (r *SubmoduleRelease) advertisement(ctx context.Context, module string) ([]string, error) {
	config, err := releaseGit(ctx, "--git-dir", module, "config", "--file", filepath.Join(module, "config"), "--get-regexp", `^remote\..*\.url$`)
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			return nil, fmt.Errorf("remote configuration could not be read: %w", err)
		}
		config = nil
	}
	var names []string
	for _, line := range strings.Split(strings.TrimSpace(string(config)), "\n") {
		key, _, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		name := strings.TrimSuffix(strings.TrimPrefix(key, "remote."), ".url")
		if name == "" || strings.HasPrefix(name, "-") {
			return nil, fmt.Errorf("remote name %q is not usable", name)
		}
		names = append(names, name)
	}
	slices.Sort(names)
	names = slices.Compact(names)
	fingerprint := string(config)
	var surviving []string
	for _, name := range names {
		// --get-url resolves without network access.
		url, err := releaseGit(ctx, "--git-dir", module, "ls-remote", "--get-url", name)
		if err != nil {
			return nil, fmt.Errorf("URL of remote %s could not be resolved: %w", name, err)
		}
		resolved := strings.TrimSuffix(string(url), "\n")
		// remote.<name>.vcs routes the remote through a git-remote-<vcs>
		// helper whatever its URL says, so where it reads from is unknown.
		vcs, err := releaseGit(ctx, "--git-dir", module, "config", "--get", "remote."+name+".vcs")
		if err != nil {
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 {
				return nil, fmt.Errorf("helper configuration of remote %s could not be read: %w", name, err)
			}
			vcs = nil
		}
		counted := len(vcs) == 0 && r.remoteOutlivesRemoval(resolved)
		fingerprint += fmt.Sprintf("\x00%s\x00%s\x00%q\x00%t", name, resolved, vcs, counted)
		if counted {
			surviving = append(surviving, name)
		}
	}
	if r.offline {
		cached, ok := r.remotes[module]
		if !ok || cached.config != fingerprint {
			return nil, errors.New("remote configuration changed since its live advertisement was read")
		}
		return cached.tips, nil
	}
	var oids []string
	for _, name := range surviving {
		out, err := releaseGit(ctx, "--git-dir", module, "ls-remote", "--quiet", name, "refs/heads/*", "refs/tags/*")
		if err != nil {
			return nil, fmt.Errorf("live advertisement of remote %s unavailable: %w", name, err)
		}
		for _, line := range strings.Split(string(out), "\n") {
			if fields := strings.Fields(line); len(fields) == 2 && isHexOID(fields[0]) {
				oids = append(oids, fields[0])
			}
		}
	}
	tips, err := presentObjects(ctx, module, oids)
	if err != nil {
		return nil, err
	}
	r.remotes[module] = moduleAdvertisement{config: fingerprint, tips: tips}
	return tips, nil
}

// networkTransports are the URL schemes Git serves itself or through the
// curl helper it ships, each reaching a server outside this host's removal.
// Matched case-sensitively, as Git's own get_protocol does. Any other
// <scheme>:// makes Git run a git-remote-<scheme> helper that may read a
// mirror anywhere, including inside what removal deletes, so it never counts.
// ftp and ftps are left out: Git's support for them is deprecated and
// nothing here needs them.
var networkTransports = map[string]bool{
	"https": true, "http": true, "ssh": true, "git": true, "git+ssh": true, "ssh+git": true,
}

// remoteOutlivesRemoval classifies a resolved remote URL the way Git chooses
// a transport: scheme://, then scp-like host:path when no slash precedes the
// first colon, otherwise a local path. Only an allowlisted network transport,
// an scp-like ssh address, or a local repository outside the worktree root and
// its administrative directory (which removal deletes) counts. A remote helper
// (name::address), an unknown scheme, or a relative or unresolvable local path
// is not trusted.
func (r *SubmoduleRelease) remoteOutlivesRemoval(url string) bool {
	if url == "" || strings.Contains(url, "::") || strings.ContainsAny(url, "\n\x00") {
		return false
	}
	if scheme, rest, ok := strings.Cut(url, "://"); ok && scheme != "" && !strings.Contains(scheme, "/") {
		if scheme != "file" {
			return networkTransports[scheme]
		}
		parsed, err := neturl.Parse(url)
		if err != nil || (parsed.Host != "" && parsed.Host != "localhost") || rest == "" {
			return false
		}
		return r.localRemoteOutlivesRemoval(parsed.Path)
	}
	colon, slash := strings.Index(url, ":"), strings.Index(url, "/")
	if colon > 0 && (slash < 0 || colon < slash) {
		return true
	}
	return r.localRemoteOutlivesRemoval(url)
}

func (r *SubmoduleRelease) localRemoteOutlivesRemoval(path string) bool {
	// A relative remote resolves against whichever directory Git settled
	// in, which depends on core.worktree; it is not trusted.
	if !filepath.IsAbs(path) {
		return false
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	for _, removed := range []string{r.root, r.admin} {
		if real == removed || strings.HasPrefix(real, removed+string(os.PathSeparator)) {
			return false
		}
	}
	return true
}

// presentObjects keeps the advertised commits and tags that exist locally; a
// tip that is absent here cannot exclude anything, so dropping it only makes
// the proof stricter.
func presentObjects(ctx context.Context, module string, oids []string) ([]string, error) {
	if len(oids) == 0 {
		return nil, nil
	}
	slices.Sort(oids)
	oids = slices.Compact(oids)
	out, err := releaseGitInput(ctx, strings.Join(oids, "\n")+"\n", "--git-dir", module, "cat-file", "--batch-check=%(objectname) %(objecttype)")
	if err != nil {
		return nil, fmt.Errorf("advertised objects could not be checked locally: %w", err)
	}
	var present []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || !isHexOID(fields[0]) {
			return nil, errors.New("advertised objects could not be checked locally")
		}
		if fields[1] == "commit" || fields[1] == "tag" {
			present = append(present, fields[0])
		}
	}
	return present, nil
}

// proveModuleCommits refuses any commit reachable from the module's HEAD, its
// local (non-remote-tracking) refs, or the reflogs of HEAD and of those refs
// other than tags, that no advertised tip contains.
func proveModuleCommits(ctx context.Context, module string, advertised []string) error {
	var tips []string
	unborn := false
	head, err := releaseGit(ctx, "--git-dir", module, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	if err == nil {
		tips = append(tips, strings.TrimSpace(string(head)))
	} else if _, symErr := releaseGit(ctx, "--git-dir", module, "symbolic-ref", "--quiet", "HEAD"); symErr == nil {
		unborn = true
	} else {
		return errors.New("HEAD cannot be resolved")
	}
	isAdvertised := map[string]bool{}
	for _, oid := range advertised {
		isAdvertised[oid] = true
	}
	refs, err := releaseGit(ctx, "--git-dir", module, "for-each-ref", "--format=%(objectname) %(objecttype) %(refname)")
	if err != nil {
		return fmt.Errorf("local refs could not be listed: %w", err)
	}
	logged := []string{"HEAD"}
	for _, line := range strings.Split(strings.TrimSpace(string(refs)), "\n") {
		if line == "" {
			continue
		}
		fields := strings.SplitN(line, " ", 3)
		if len(fields) != 3 || !isHexOID(fields[0]) {
			return errors.New("local refs could not be parsed")
		}
		oid, kind, name := fields[0], fields[1], fields[2]
		if strings.HasPrefix(name, "refs/remotes/") {
			continue
		}
		switch kind {
		case "commit":
			tips = append(tips, oid)
		case "tag":
			if !isAdvertised[oid] {
				return fmt.Errorf("annotated tag %s is not advertised by any remote", name)
			}
		default:
			return fmt.Errorf("ref %s names a %s, not a commit", name, kind)
		}
		if !strings.HasPrefix(name, "refs/tags/") {
			logged = append(logged, name)
		}
	}
	if len(logged) > maxSubmoduleLocalRefs {
		return fmt.Errorf("%d local refs exceed the %d whose reflogs a release reads", len(logged), maxSubmoduleLocalRefs)
	}
	for _, name := range logged {
		if unborn && name == "HEAD" {
			// git reflog cannot resolve an unborn symbolic HEAD, but
			// checkout --orphan leaves the previous commits in logs/HEAD
			// and creates no branch ref that names them.
			recorded, err := unbornHeadReflog(module)
			if err != nil {
				return err
			}
			tips = append(tips, recorded...)
			continue
		}
		out, err := releaseGit(ctx, "--git-dir", module, "reflog", "show", "--format=%H", name, "--")
		if err != nil {
			return fmt.Errorf("reflog of %s could not be read: %w", name, err)
		}
		for _, oid := range strings.Fields(string(out)) {
			if !isHexOID(oid) {
				return fmt.Errorf("reflog of %s could not be parsed", name)
			}
			tips = append(tips, oid)
		}
	}
	if len(tips) == 0 {
		// Truly nothing reachable locally; an unborn module may still carry
		// staged blobs in its index.
		if _, err := os.Lstat(filepath.Join(module, "index")); !errors.Is(err, fs.ErrNotExist) {
			return errors.New("unborn HEAD with an index")
		}
		return nil
	}
	slices.Sort(tips)
	tips = slices.Compact(tips)
	var input strings.Builder
	for _, tip := range tips {
		input.WriteString(tip + "\n")
	}
	for _, tip := range advertised {
		input.WriteString("^" + tip + "\n")
	}
	unique, err := releaseGitInput(ctx, input.String(), "--git-dir", module, "rev-list", "--max-count=1", "--stdin")
	if err != nil {
		return fmt.Errorf("local commits could not be compared with the live advertisement: %w", err)
	}
	if text := strings.TrimSpace(string(unique)); text != "" {
		return fmt.Errorf("commit %s is reachable locally but from no advertised branch or tag", shortHead(text))
	}
	return nil
}

// unbornHeadReflog reads the commits recorded in an unborn HEAD's reflog.
// A missing reflog means the branch has never pointed at a commit. Any other
// failure refuses: a reflog that cannot be read may be the only name those
// commits have, and release would delete them.
func unbornHeadReflog(module string) ([]string, error) {
	path := filepath.Join(module, "logs", "HEAD")
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reflog of HEAD could not be read: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("reflog of HEAD could not be read: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("reflog of HEAD could not be read")
	}
	if info.Size() > maxSalvageGitOutput {
		return nil, fmt.Errorf("reflog of HEAD exceeds %d bytes", maxSalvageGitOutput)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxSalvageGitOutput+1))
	if err != nil {
		return nil, fmt.Errorf("reflog of HEAD could not be read: %w", err)
	}
	if int64(len(data)) > maxSalvageGitOutput {
		return nil, fmt.Errorf("reflog of HEAD exceeds %d bytes", maxSalvageGitOutput)
	}
	if len(data) == 0 {
		return nil, nil
	}
	if data[len(data)-1] != '\n' {
		return nil, errors.New("reflog of HEAD could not be parsed")
	}
	var oids []string
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		// "<old> <new> <ident> [<tz>]\t<message>", the same record git writes.
		// The new value is what `git reflog show --format=%H` would emit.
		head, _, _ := strings.Cut(line, "\t")
		fields := strings.Fields(head)
		if len(fields) < 2 || len(fields[0]) != len(fields[1]) || !isHexOID(fields[0]) || !isHexOID(fields[1]) {
			return nil, errors.New("reflog of HEAD could not be parsed")
		}
		if strings.Trim(fields[1], "0") == "" {
			continue
		}
		oids = append(oids, fields[1])
	}
	return oids, nil
}

func readRegularBounded(path string, maxBytes int64, expected fs.FileInfo) ([]byte, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Size() > maxBytes || (expected != nil && !os.SameFile(expected, st)) {
		return nil, errors.New("file is not the expected bounded regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, errors.New("file exceeds byte limit")
	}
	return data, nil
}

func releaseGit(ctx context.Context, args ...string) ([]byte, error) {
	out, stderr, err := boundedexec.RunSeparate(ctx, "", gittool.ReadEnv(), 60*time.Second, maxSalvageGitOutput, gittool.Path, gittool.ReadArgs(args...)...)
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(stderr)))
	}
	return out, nil
}

func releaseGitInput(ctx context.Context, input string, args ...string) ([]byte, error) {
	out, err := boundedexec.RunWithInput(ctx, "", gittool.ReadEnv(), 60*time.Second, maxSalvageGitOutput, strings.NewReader(input), gittool.Path, gittool.ReadArgs(args...)...)
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return out, nil
}

func releaseGitPath(ctx context.Context, args ...string) (string, error) {
	out, err := releaseGit(ctx, args...)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(strings.TrimRight(string(out), "\r\n"))
}
