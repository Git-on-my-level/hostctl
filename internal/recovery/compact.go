package recovery

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/boundedexec"
	"github.com/Git-on-my-level/hostctl/internal/boundedfs"
	"github.com/Git-on-my-level/hostctl/internal/vcs"
	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
)

// DecisionCompact releases a retained recovery's worktree/ on the
// prescription's own authority, because its bundle provably holds everything
// the tree would lose. It is recorded in plans, never in review documents.
const DecisionCompact = "compact"

// CompactDecider names the authority behind an automatic compaction.
const CompactDecider = "prescription:compact_after_hours"

// inProgressState names admin-directory entries that record an operation a
// patch cannot carry: a merge, rebase, cherry-pick, revert or bisect.
var inProgressState = []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "BISECT_LOG", "rebase-merge", "rebase-apply", "sequencer"}

// ErrTooNew indicates the salvage has not yet reached compact_after_hours.
var ErrTooNew = errors.New("salvage is younger than compact_after_hours")

// ProveCompaction verifies the retention age, worktree state, and bundle
// coverage of the tracked patch and untracked files. Ignored files must also
// be covered unless the prescription explicitly makes them disposable.
func ProveCompaction(ctx context.Context, rec Recovery, regenerableNames []string, now time.Time, minAge time.Duration, disposableIgnored bool) error {
	if ctx == nil {
		ctx = context.Background()
	}
	_, err := proveAt(ctx, rec, regenerableNames, now, minAge, disposableIgnored)
	return err
}

// maxReflogPins bounds the reflog-only commits one compaction pins.
const maxReflogPins = 256

// proveAt is ProveCompaction for the tree at rec.Path, returning the commits
// only the worktree's HEAD reflog reaches. Compaction pins them before the
// reflog is discarded with the admin directory.
func proveAt(ctx context.Context, rec Recovery, regenerableNames []string, now time.Time, minAge time.Duration, disposableIgnored bool) ([]string, error) {
	if minAge <= 0 {
		return nil, errors.New("compaction is not prescribed")
	}
	created, err := time.Parse(time.RFC3339Nano, rec.Manifest.CreatedAt)
	if err != nil {
		return nil, fmt.Errorf("salvage time is unreadable: %w", err)
	}
	if now.Sub(created) < minAge {
		return nil, ErrTooNew
	}
	admin, err := vcs.AdminDirContext(ctx, rec.Path)
	if err != nil {
		return nil, fmt.Errorf("recovery registration could not be read: %w", err)
	}
	for _, name := range inProgressState {
		if _, err := os.Lstat(filepath.Join(admin, name)); err == nil {
			return nil, fmt.Errorf("an operation is in progress (%s)", name)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("operation state %s could not be read: %w", name, err)
		}
	}
	refs, err := boundedexec.RunWithOutputLimit(ctx, "", gittool.ReadEnv(), 30*time.Second, 4096, gittool.Path,
		gittool.ReadArgs("-C", rec.Path, "for-each-ref", "--count=1", "--format=%(refname)", "refs/worktree", "refs/bisect", "refs/rewritten")...)
	if err != nil {
		return nil, fmt.Errorf("per-worktree refs could not be read: %w", err)
	}
	if len(bytes.TrimSpace(refs)) != 0 {
		return nil, errors.New("the worktree has per-worktree refs")
	}
	// git worktree move refuses any tree with submodules, so compaction
	// cannot quarantine one; refuse it here rather than plan it every run.
	if _, err := os.Lstat(filepath.Join(rec.Path, ".gitmodules")); err == nil {
		return nil, errors.New("the worktree has submodules, which compaction cannot move aside")
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf(".gitmodules could not be read: %w", err)
	}
	if err := refuseChangedSubmodules(ctx, rec.Path); err != nil {
		return nil, err
	}
	if err := vcs.VerifySalvageCoversContext(ctx, rec.Path, rec.Bundle, rec.Manifest); err != nil {
		return nil, err
	}
	if !disposableIgnored {
		if err := proveIgnoredCovered(ctx, rec, regenerableNames); err != nil {
			return nil, err
		}
	}
	tips, err := reflogOnlyCommits(ctx, rec.Path)
	if err != nil {
		return nil, err
	}
	if len(tips) > maxReflogPins {
		return nil, fmt.Errorf("%d reflog-only commits exceed the %d a compaction pins", len(tips), maxReflogPins)
	}
	return tips, nil
}

// refuseChangedSubmodules refuses any submodule Git reports as changed:
// salvage captures the superproject only, so a submodule's own modified or
// untracked files, or a moved submodule commit, are not in the bundle. A
// clean submodule's content is its recorded commit, which the shared
// repository keeps.
func refuseChangedSubmodules(ctx context.Context, path string) error {
	out, err := boundedexec.RunWithOutputLimit(ctx, "", gittool.ReadEnv(), 2*time.Minute, 4<<20, gittool.Path,
		gittool.ReadArgs("-C", path, "status", "--porcelain=v2", "-z", "--no-renames", "--ignore-submodules=none", "--untracked-files=no")...)
	if err != nil {
		return fmt.Errorf("submodule state could not be read: %w", err)
	}
	for _, record := range bytes.Split(out, []byte{0}) {
		fields := strings.Fields(string(record))
		if len(fields) < 3 || (fields[0] != "1" && fields[0] != "u") {
			continue
		}
		if strings.HasPrefix(fields[2], "S") {
			return errors.New("a submodule has changes the bundle does not hold")
		}
	}
	return nil
}

// reflogOnlyCommits lists the commits in the worktree's own HEAD reflog that
// no branch, tag, remote ref or hostctl ref reaches. Removing the worktree
// discards that reflog, so these would become unreachable.
func reflogOnlyCommits(ctx context.Context, path string) ([]string, error) {
	logged, err := boundedexec.RunWithOutputLimit(ctx, "", gittool.ReadEnv(), 30*time.Second, 1<<20, gittool.Path,
		gittool.ReadArgs("-C", path, "reflog", "show", "--format=%H", "HEAD")...)
	if err != nil {
		return nil, fmt.Errorf("worktree HEAD reflog could not be read: %w", err)
	}
	logOIDs := map[string]bool{}
	var input bytes.Buffer
	for _, oid := range strings.Fields(string(logged)) {
		if isHexOID(oid) && !logOIDs[oid] {
			logOIDs[oid] = true
			input.WriteString(oid + "\n")
		}
	}
	if len(logOIDs) == 0 {
		return nil, nil
	}
	input.WriteString("--not\n--branches\n--tags\n--remotes\n--glob=refs/hostctl/*\n")
	reachable, err := boundedexec.RunWithInput(ctx, "", gittool.ReadEnv(), 2*time.Minute, 4<<20, bytes.NewReader(input.Bytes()), gittool.Path,
		gittool.ReadArgs("-C", path, "rev-list", "--stdin")...)
	if err != nil {
		return nil, fmt.Errorf("reflog-only commits could not be listed: %w", err)
	}
	var tips []string
	for _, oid := range strings.Fields(string(reachable)) {
		if logOIDs[oid] {
			tips = append(tips, oid)
		}
	}
	sort.Strings(tips)
	return tips, nil
}

func proveIgnoredCovered(ctx context.Context, rec Recovery, regenerableNames []string) error {
	regenerable, err := Regenerable(ctx, rec.Path, regenerableNames)
	if err != nil {
		return fmt.Errorf("regenerable artifacts could not be listed: %w", err)
	}
	skip := map[string]bool{}
	for _, path := range regenerable {
		skip[path] = true
	}
	archived := map[string]vcs.SalvageFile{}
	for _, file := range rec.Manifest.Ignored {
		if _, dup := archived[file.Path]; dup {
			return fmt.Errorf("manifest lists ignored %s twice", file.Path)
		}
		archived[file.Path] = file
	}
	out, err := boundedexec.RunWithOutputLimit(ctx, "", gittool.ReadEnv(), 2*time.Minute, 4<<20, gittool.Path,
		gittool.ReadArgs("-C", rec.Path, "ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--directory")...)
	if err != nil {
		return fmt.Errorf("ignored entries could not be listed: %w", err)
	}
	check := func(path string, info fs.FileInfo) error {
		rel, err := filepath.Rel(rec.Path, path)
		if err != nil || !filepath.IsLocal(rel) {
			return fmt.Errorf("ignored path %s escapes the recovery", path)
		}
		rel = filepath.ToSlash(rel)
		if !info.Mode().IsRegular() {
			return fmt.Errorf("ignored %s is not a regular file", rel)
		}
		if info.Mode().Perm()&0o111 != 0 {
			return fmt.Errorf("ignored %s is executable; the bundle cannot restore its mode", rel)
		}
		file, ok := archived[rel]
		if !ok {
			return fmt.Errorf("ignored %s is not in the bundle", rel)
		}
		if info.Size() != file.Size {
			return fmt.Errorf("ignored %s changed since salvage", rel)
		}
		digest, err := fileDigest(path)
		if err != nil || digest != file.SHA256 {
			return fmt.Errorf("ignored %s changed since salvage", rel)
		}
		if err := vcs.VerifySalvageIgnoredCopyContext(ctx, rec.Bundle, file); err != nil {
			return fmt.Errorf("bundled copy of ignored %s: %w", rel, err)
		}
		return nil
	}
	for _, record := range bytes.Split(out, []byte{0}) {
		entry := strings.TrimSuffix(string(record), "/")
		if entry == "" {
			continue
		}
		local := filepath.FromSlash(entry)
		if !filepath.IsLocal(local) {
			return fmt.Errorf("ignored entry %q escapes the recovery", entry)
		}
		path := filepath.Join(rec.Path, local)
		if !strings.HasPrefix(path, rec.Path+string(os.PathSeparator)) {
			return fmt.Errorf("ignored entry %q escapes the recovery", entry)
		}
		if insideAny(path, skip) {
			continue
		}
		info, err := os.Lstat(path)
		if err != nil {
			return fmt.Errorf("ignored %s could not be read: %w", entry, err)
		}
		if !info.IsDir() {
			if err := check(path, info); err != nil {
				return err
			}
			continue
		}
		err = boundedfs.Walk(ctx, path, boundedfs.MaxWorktreeEntries, boundedfs.MaxDepth, func(walked string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				if skip[walked] {
					return fs.SkipDir
				}
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			return check(walked, info)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func insideAny(path string, dirs map[string]bool) bool {
	for dir := path; ; dir = filepath.Dir(dir) {
		if dirs[dir] {
			return true
		}
		if filepath.Dir(dir) == dir {
			return false
		}
	}
}

// Compact removes a retained recovery's worktree/ after proving it lossless.
// It pins every reflog-only commit and HEAD, then moves the tree to a
// quarantine name inside its bundle with native Git, so writers that address
// it by path can no longer reach it, and proves losslessness again there.
// Only then does native Git remove it with force: the proof, not a clean
// status, licenses discarding the local changes. If the second proof fails
// the tree is moved back. The bundle keeps its marker, patch, copies and
// manifest; with no worktree/ it is an ordinary patch bundle. A process that
// already holds a descriptor inside the tree is apply's open-handle probe's
// to refuse; it is not re-checked here.
//
// beforeRemove, when set, runs on the quarantined tree after the final proof
// and immediately before removal; apply passes its open-handle probe so a
// descriptor opened after its earlier check still refuses. What it cannot
// see is a descriptor opened in the instant between that probe and removal.
func Compact(ctx context.Context, recovery string, regenerableNames []string, now time.Time, minAge time.Duration, disposableIgnored bool, beforeRemove func(string) error) error {
	if ctx == nil {
		ctx = context.Background()
	}
	bundle := filepath.Dir(recovery)
	rec, ok, err := readBundle(bundle)
	if err != nil {
		return err
	}
	if !ok || rec.Path != recovery {
		return errors.New("recovery bundle is not intact; recovery kept")
	}
	if _, err := proveAt(ctx, rec, regenerableNames, now, minAge, disposableIgnored); err != nil {
		return fmt.Errorf("compaction proof failed; recovery kept: %w", err)
	}
	// HEAD first, under its documented name; then whatever else only the
	// reflog reaches, re-listed now that HEAD is pinned.
	if err := pinHead(ctx, recovery, bundle); err != nil {
		return err
	}
	tips, err := reflogOnlyCommits(ctx, recovery)
	if err != nil {
		return fmt.Errorf("%w; recovery kept", err)
	}
	if len(tips) > maxReflogPins {
		return fmt.Errorf("%d reflog-only commits exceed the %d a compaction pins; recovery kept", len(tips), maxReflogPins)
	}
	if err := pinReflogCommits(ctx, recovery, bundle, tips); err != nil {
		return err
	}
	common, err := commonDir(ctx, recovery)
	if err != nil {
		return err
	}
	worktreeGitWith := func(runCtx context.Context, timeout time.Duration, args ...string) error {
		out, err := boundedexec.Run(runCtx, "", gittool.ReadEnv(), timeout, gittool.Path,
			gittool.ReadArgs(append([]string{"--git-dir", common, "worktree"}, args...)...)...)
		if err != nil {
			return fmt.Errorf("%w\n%s", err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	worktreeGit := func(args ...string) error {
		return worktreeGitWith(ctx, 5*time.Minute, args...)
	}
	quarantine := filepath.Join(bundle, CompactingName)
	rollbackMove := func() error {
		// Use a bounded non-cancelled context so an interrupted compaction
		// still restores worktree/ rather than stranding it in quarantine.
		rollbackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		return worktreeGitWith(rollbackCtx, 30*time.Second, "move", "--", quarantine, recovery)
	}
	if _, err := os.Lstat(quarantine); !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("compaction quarantine %s already exists; recovery kept", quarantine)
	}
	if err := worktreeGit("move", "--", recovery, quarantine); err != nil {
		return fmt.Errorf("git worktree move refused; recovery kept: %w", err)
	}
	if afterQuarantine != nil {
		afterQuarantine(quarantine)
	}
	moved := rec
	moved.Path = quarantine
	again, err := proveAt(ctx, moved, regenerableNames, now, minAge, disposableIgnored)
	if err == nil && len(again) != 0 {
		err = fmt.Errorf("%d reflog-only commits appeared after pinning", len(again))
	}
	if err != nil {
		if backErr := rollbackMove(); backErr != nil {
			return fmt.Errorf("the tree changed during compaction (%v) and could not be moved back; it is kept at %s: %w", err, quarantine, backErr)
		}
		return fmt.Errorf("the tree changed during compaction; recovery kept: %w", err)
	}
	if beforeRemove != nil {
		if err := beforeRemove(quarantine); err != nil {
			if backErr := rollbackMove(); backErr != nil {
				return fmt.Errorf("the tree is in use (%v) and could not be moved back; it is kept at %s: %w", err, quarantine, backErr)
			}
			return fmt.Errorf("the tree is in use; recovery kept: %w", err)
		}
	}
	if err := worktreeGit("remove", "--force", "--force", "--", quarantine); err != nil {
		return fmt.Errorf("git worktree remove refused; tree kept at %s: %w", quarantine, err)
	}
	return nil
}

// afterQuarantine is a test seam: a write between the move and the final proof.
var afterQuarantine func(string)

// CompactingName is the quarantine a compaction moves worktree/ to inside its
// bundle before the final proof and removal.
const CompactingName = vcs.CompactingWorktreeName

// pinReflogCommits creates refs/hostctl/recovered-reflog/<bundle>/<oid> for
// each reflog-only commit, creation only, in one atomic transaction.
func pinReflogCommits(ctx context.Context, recovery, bundle string, tips []string) error {
	if len(tips) == 0 {
		return nil
	}
	var input bytes.Buffer
	for _, oid := range tips {
		fmt.Fprintf(&input, "create refs/hostctl/recovered-reflog/%s/%s %s\n", filepath.Base(bundle), oid, oid)
	}
	if out, err := boundedexec.RunWithInput(ctx, "", gittool.ReadEnv(), time.Minute, 64<<10, bytes.NewReader(input.Bytes()), gittool.Path,
		gittool.ReadArgs("-C", recovery, "update-ref", "--create-reflog", "--stdin")...); err != nil {
		return fmt.Errorf("reflog-only commits could not be pinned; recovery kept: %w\n%s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
