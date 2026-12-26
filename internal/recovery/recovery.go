package recovery

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/boundedexec"
	"github.com/Git-on-my-level/hostctl/internal/boundedfs"
	"github.com/Git-on-my-level/hostctl/internal/judgment"
	"github.com/Git-on-my-level/hostctl/internal/strictjson"
	"github.com/Git-on-my-level/hostctl/internal/vcs"
	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
)

// markerContent is what judged salvage writes into a retained recovery bundle.
var markerContent = []byte("hostctl-retained-worktree/1\n")

const maxManifestBytes = 16 << 20

// Recovery is one retained worktree inside its salvage bundle.
type Recovery struct {
	Bundle   string
	Path     string
	Manifest vcs.SalvageManifest
}

// ErrTooMany reports a salvage root with more recoveries than a document holds.
var ErrTooMany = errors.New("salvage root holds more retained recoveries than one review document records")

// Enumerate lists retained recoveries directly under root, in path order. A
// bundle whose marker, worktree or manifest is not exactly as salvage writes
// it is skipped and counted, never treated as a recovery.
func Enumerate(ctx context.Context, root string) ([]Recovery, int, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	entries, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	var found []Recovery
	malformed := 0
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		if !entry.IsDir() {
			continue
		}
		bundle := filepath.Join(root, entry.Name())
		rec, ok, err := readBundle(bundle)
		if err != nil {
			return nil, 0, err
		}
		if !ok {
			continue
		}
		if rec.Path == "" {
			malformed++
			continue
		}
		found = append(found, rec)
		if len(found) > MaxItems {
			return nil, 0, ErrTooMany
		}
	}
	sort.Slice(found, func(i, j int) bool { return found[i].Path < found[j].Path })
	return found, malformed, nil
}

// ReadRecovery reads the recovery at path (a bundle's worktree/) exactly as
// Enumerate would. ok is false when path is not an intact retained recovery.
func ReadRecovery(path string) (Recovery, bool, error) {
	rec, ok, err := readBundle(filepath.Dir(path))
	if err != nil || !ok || rec.Path != path {
		return Recovery{}, false, err
	}
	return rec, true, nil
}

// readBundle returns ok=false for an ordinary (patch-only) bundle and a
// Recovery with an empty Path for a bundle whose worktree/ is present but
// whose marker or manifest is not exactly as salvage writes it.
func readBundle(bundle string) (Recovery, bool, error) {
	marker, err := os.Lstat(filepath.Join(bundle, vcs.RetainedRecoveryMarker))
	if errors.Is(err, fs.ErrNotExist) {
		return Recovery{}, false, nil
	}
	if err != nil {
		return Recovery{}, false, err
	}
	malformed := Recovery{Bundle: bundle}
	if !marker.Mode().IsRegular() {
		return malformed, true, nil
	}
	content, err := readBoundedRegular(filepath.Join(bundle, vcs.RetainedRecoveryMarker), int64(len(markerContent)))
	if err != nil || !bytes.Equal(content, markerContent) {
		return malformed, true, nil
	}
	path := filepath.Join(bundle, "worktree")
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		// An interrupted compaction is counted, never mistaken for a
		// finished patch bundle.
		if _, qerr := os.Lstat(filepath.Join(bundle, vcs.CompactingWorktreeName)); !errors.Is(qerr, fs.ErrNotExist) {
			return malformed, true, nil
		}
		// Salvage marks every bundle; only one holding worktree/ is a recovery.
		return Recovery{}, false, nil
	}
	if err != nil || !info.IsDir() {
		return malformed, true, nil
	}
	data, err := readBoundedRegular(filepath.Join(bundle, "manifest.json"), maxManifestBytes)
	if err != nil {
		return malformed, true, nil
	}
	var manifest vcs.SalvageManifest
	if err := strictjson.Decode(data, &manifest); err != nil || manifest.Schema != vcs.SalvageSchema {
		return malformed, true, nil
	}
	return Recovery{Bundle: bundle, Path: path, Manifest: manifest}, true, nil
}

// readBoundedRegular reads a regular file without following symlinks or
// blocking on FIFOs, bounded to maxBytes.
func readBoundedRegular(path string, maxBytes int64) ([]byte, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	if st.Size() > maxBytes {
		return nil, fmt.Errorf("%s exceeds %d bytes", path, maxBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("%s exceeds %d bytes", path, maxBytes)
	}
	return data, nil
}

// Bind reads a recovery's live identity and state digest.
func Bind(ctx context.Context, path string) (Live, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	info, err := os.Lstat(path)
	if err != nil {
		return Live{}, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() {
		return Live{}, fmt.Errorf("%s has no directory identity", path)
	}
	snap, err := judgment.Snapshot(ctx, path)
	if err != nil {
		return Live{}, err
	}
	if snap.StateDigest == "" {
		return Live{}, fmt.Errorf("%s has no state digest", path)
	}
	return Live{
		Device:      strconv.FormatUint(uint64(stat.Dev), 10),
		Inode:       strconv.FormatUint(uint64(stat.Ino), 10),
		StateDigest: snap.StateDigest,
	}, nil
}

// Regenerable lists the artifact directories inside a recovery that may be
// stripped: a directory whose basename is prescribed, that Git ignores, and
// that holds no tracked path. The walk prunes at each match and is bounded.
func Regenerable(ctx context.Context, recovery string, names []string) ([]string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	wanted := map[string]bool{}
	for _, name := range names {
		wanted[name] = true
	}
	var matches []string
	err := boundedfs.Walk(ctx, recovery, boundedfs.MaxWorktreeEntries, boundedfs.MaxDepth, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == recovery || !entry.IsDir() {
			return nil
		}
		if entry.Name() == ".git" {
			return fs.SkipDir
		}
		if !wanted[entry.Name()] {
			return nil
		}
		matches = append(matches, path)
		return fs.SkipDir
	})
	if err != nil {
		return nil, err
	}
	var regenerable []string
	for _, path := range matches {
		rel, err := filepath.Rel(recovery, path)
		if err != nil {
			return nil, err
		}
		ignored, err := gitIgnored(ctx, recovery, rel)
		if err != nil {
			return nil, err
		}
		if !ignored {
			continue
		}
		tracked, err := gitTracksUnder(ctx, recovery, rel)
		if err != nil {
			return nil, err
		}
		if !tracked {
			regenerable = append(regenerable, path)
		}
	}
	sort.Strings(regenerable)
	return regenerable, nil
}

// IsRegenerable re-proves that one path is an entry Regenerable would list,
// without walking or asking Git about the rest of the recovery: it lies
// strictly inside the recovery, within the walk's depth bound, through real
// directories only, with no ".git" or prescribed name above it (where
// Regenerable would have stopped), carries a prescribed name itself, is
// ignored by Git and holds no tracked path. Any unreadable fact is an error.
func IsRegenerable(ctx context.Context, recovery, path string, names []string) (bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	wanted := map[string]bool{}
	for _, name := range names {
		wanted[name] = true
	}
	rel, err := filepath.Rel(recovery, path)
	if err != nil || rel == "." || !filepath.IsLocal(rel) || filepath.Join(recovery, rel) != filepath.Clean(path) {
		return false, nil
	}
	parts := strings.Split(rel, string(filepath.Separator))
	if len(parts) > boundedfs.MaxDepth || !wanted[parts[len(parts)-1]] {
		return false, nil
	}
	current := recovery
	for i, part := range parts {
		if part == ".git" || (i < len(parts)-1 && wanted[part]) {
			return false, nil
		}
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if err != nil {
			return false, err
		}
		if !info.IsDir() {
			return false, nil
		}
	}
	slashed := filepath.ToSlash(rel)
	ignored, err := gitIgnored(ctx, recovery, slashed)
	if err != nil || !ignored {
		return false, err
	}
	tracked, err := gitTracksUnder(ctx, recovery, slashed)
	if err != nil {
		return false, err
	}
	return !tracked, nil
}

// Measure splits a recovery's bytes into regenerable artifacts and the rest.
func Measure(ctx context.Context, recovery string, regenerable []string) (code, artifacts int64, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	total, err := boundedfs.Measure(ctx, recovery, boundedfs.MaxWorktreeEntries)
	if err != nil {
		return 0, 0, err
	}
	for _, path := range regenerable {
		bytes, err := boundedfs.Measure(ctx, path, boundedfs.MaxWorktreeEntries)
		if err != nil {
			return 0, 0, err
		}
		artifacts += bytes
	}
	if artifacts > total {
		artifacts = total
	}
	return total - artifacts, artifacts, nil
}

func gitIgnored(ctx context.Context, worktree, rel string) (bool, error) {
	_, err := boundedexec.Run(ctx, "", gittool.ReadEnv(), 30*time.Second, gittool.Path, gittool.ReadArgs("-C", worktree, "check-ignore", "-q", "--", rel+"/")...)
	if err == nil {
		return true, nil
	}
	var exit interface{ ExitCode() int }
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, nil
	}
	return false, fmt.Errorf("git check-ignore %s: %w", rel, err)
}

func gitTracksUnder(ctx context.Context, worktree, rel string) (bool, error) {
	out, err := boundedexec.RunWithOutputLimit(ctx, "", gittool.ReadEnv(), 30*time.Second, 4096, gittool.Path, gittool.ReadArgs("-C", worktree, "ls-files", "-z", "--", rel)...)
	if err != nil {
		return false, fmt.Errorf("git ls-files %s: %w", rel, err)
	}
	return len(out) != 0, nil
}

// maxOtherIgnored bounds the ignored paths listed in an ask.
const maxOtherIgnored = 20

// OtherIgnored lists ignored paths outside the regenerable artifacts, as Git
// reports them (directories collapsed), at most maxOtherIgnored of them.
func OtherIgnored(ctx context.Context, recovery string, regenerable []string) ([]string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	out, err := boundedexec.RunWithOutputLimit(ctx, "", gittool.ReadEnv(), 30*time.Second, 1<<20, gittool.Path,
		gittool.ReadArgs("-C", recovery, "status", "--porcelain=v1", "-z", "--ignored=traditional", "--untracked-files=normal")...)
	if err != nil {
		return nil, fmt.Errorf("git status --ignored: %w", err)
	}
	skip := map[string]bool{}
	for _, path := range regenerable {
		rel, err := filepath.Rel(recovery, path)
		if err == nil {
			skip[filepath.ToSlash(rel)+"/"] = true
		}
	}
	var other []string
	for _, record := range bytes.Split(out, []byte{0}) {
		entry := string(record)
		if !strings.HasPrefix(entry, "!! ") {
			continue
		}
		path := strings.TrimPrefix(entry, "!! ")
		if skip[path] || skip[path+"/"] {
			continue
		}
		other = append(other, path)
		if len(other) == maxOtherIgnored {
			break
		}
	}
	return other, nil
}
