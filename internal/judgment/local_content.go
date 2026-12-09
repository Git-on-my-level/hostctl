package judgment

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"hostctl/internal/boundedexec"
	"hostctl/internal/changestamp"
	"hostctl/internal/vcs/gittool"
)

const maxSnapshotMetadata = 4 << 20
const maxSnapshotContent int64 = 64 << 20
const maxSnapshotFiles = 20000

// These fixed reasons are safe to publish. Underlying OS/Git errors and file
// contents never enter candidate evidence or model prompts.
type snapshotFailure struct{ reason string }

func (f *snapshotFailure) Error() string { return f.reason }
func snapshotFail(reason string) error   { return &snapshotFailure{reason} }

// snapshotObservationError keeps a cancelled settle and a missing change time
// distinct from a file that could not be read. Settle returns the context
// error unwrapped, and a missing change time is a changed read.
func snapshotObservationError(err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return snapshotFail("local content probe was cancelled")
	}
	if errors.Is(err, changestamp.ErrUnsettled) || errors.Is(err, changestamp.ErrNoChangeTime) {
		return snapshotFail("local content changed during capture")
	}
	return snapshotFail("local content is unreadable")
}

func snapshotGit(ctx context.Context, path string, args ...string) ([]byte, error) {
	base := gittool.ReadArgs("-c", "core.trustctime=true", "-c", "core.checkStat=default", "-c", "core.ignorestat=false", "-C", path)
	env := gittool.ReadEnv()
	// Status itself may run attribute clean filters. Neutralise each configured
	// filter through fixed config arguments, without invoking or mutating it.
	listing, _, err := boundedexec.RunSeparate(ctx, "", env, 30*time.Second, maxSnapshotMetadata, gittool.Path, append(base, "config", "--null", "--name-only", "--get-regexp", `^filter\..*\.(clean|smudge|process|required)$`)...)
	var exit *exec.ExitError
	if err != nil && !(errors.As(err, &exit) && exit.ExitCode() == 1) {
		return nil, snapshotFail("local filter metadata is unavailable")
	}
	filters := map[string]bool{}
	for _, key := range strings.Split(string(listing), "\x00") {
		if key == "" {
			continue
		}
		dot := strings.LastIndex(key, ".")
		if dot <= len("filter.") || !strings.HasPrefix(key, "filter.") {
			return nil, snapshotFail("local filter metadata is unsupported")
		}
		filters[key[:dot]] = true
	}
	if len(filters) > 1024 {
		return nil, snapshotFail("local filter metadata exceeds its bound")
	}
	names := make([]string, 0, len(filters))
	for name := range filters {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		base = append(base, "-c", name+".clean=", "-c", name+".smudge=", "-c", name+".process=", "-c", name+".required=false")
	}
	out, _, err := boundedexec.RunSeparate(ctx, "", env, 30*time.Second, maxSnapshotMetadata, gittool.Path, append(base, args...)...)
	if err != nil {
		return nil, snapshotFail("local Git metadata unavailable or exceeded its 4 MiB bound")
	}
	return out, nil
}

func snapshotStatus(ctx context.Context, path string) ([]byte, error) {
	return snapshotGit(ctx, path, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--no-renames", "--ignore-submodules=none")
}

// localContentDigest binds actual dirty bytes and the separate index state.
// It never asks Git to render a diff: external diff, textconv and clean filters
// cannot define which bytes this safety decision observes.
func localContentDigest(ctx context.Context, path, admin string, status []byte) (string, error) {
	if len(status) == 0 {
		return "", nil
	}
	if status[len(status)-1] != 0 {
		return "", snapshotFail("local Git status is incomplete")
	}
	entries := map[string]string{}
	for _, record := range bytes.Split(status, []byte{0}) {
		if len(record) == 0 {
			continue
		}
		if len(record) < 4 || record[2] != ' ' {
			return "", snapshotFail("local Git status is unsupported")
		}
		xy, rel := string(record[:2]), string(record[3:])
		if strings.ContainsAny(xy, "URC!") {
			return "", snapshotFail("local Git status contains unsupported private state")
		}
		clean := filepath.Clean(filepath.FromSlash(rel))
		if !filepath.IsLocal(clean) || clean != filepath.FromSlash(rel) || len(strings.Split(clean, string(filepath.Separator))) > 128 {
			return "", snapshotFail("local content path is unsupported")
		}
		entries[clean] += xy
	}
	if len(entries) > maxSnapshotFiles {
		return "", snapshotFail("local content exceeds the 20000-file bound")
	}
	keys := make([]string, 0, len(entries))
	for rel := range entries {
		keys = append(keys, rel)
	}
	sort.Strings(keys)
	h := sha256.New()
	// Index bytes bind staging separately from the worktree. In particular,
	// different staged content with the same final file and MM status differs.
	index, n, _, missing, err := snapshotFile(ctx, admin, "index", maxSnapshotMetadata, false, nil)
	if err != nil || missing {
		if err != nil {
			return "", err
		}
		return "", snapshotFail("local index is unavailable")
	}
	fmt.Fprintf(h, "index:%s\n", index)
	total := n
	for _, rel := range keys {
		if ctx.Err() != nil {
			return "", snapshotFail("local content probe was cancelled")
		}
		digest, n, mode, missing, err := snapshotFile(ctx, path, rel, maxSnapshotContent-total, strings.Contains(entries[rel], "D"), nil)
		if err != nil {
			return "", err
		}
		total += n
		fmt.Fprintf(h, "%d:%s:%s:%d:%d:%t:%s\n", len(rel), rel, entries[rel], n, mode, missing, digest)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// snapshotFile resolves every component under held directory descriptors and
// refuses links/special entries. A test seam exercises mutation after open.
func snapshotFile(ctx context.Context, base, rel string, limit int64, allowMissing bool, afterOpen func(*os.File) error) (string, int64, fs.FileMode, bool, error) {
	if ctx.Err() != nil {
		return "", 0, 0, false, snapshotFail("local content probe was cancelled")
	}
	if limit < 0 {
		return "", 0, 0, false, snapshotFail("local content exceeds the 64 MiB bound")
	}
	beforeRoot, err := os.Lstat(base)
	if err != nil || !beforeRoot.IsDir() || beforeRoot.Mode()&fs.ModeSymlink != 0 {
		return "", 0, 0, false, snapshotFail("local content root identity is unavailable")
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return "", 0, 0, false, snapshotFail("local content root is unreadable")
	}
	defer root.Close()
	openedRoot, err := root.Stat(".")
	if err != nil || !os.SameFile(beforeRoot, openedRoot) {
		return "", 0, 0, false, snapshotFail("local content root changed during capture")
	}
	parts := strings.Split(rel, string(filepath.Separator))
	parent := root
	for _, part := range parts[:len(parts)-1] {
		before, err := parent.Lstat(part)
		if errors.Is(err, fs.ErrNotExist) && allowMissing {
			return "", 0, 0, true, nil
		}
		if err != nil {
			return "", 0, 0, false, snapshotFail("local content parent is unreadable")
		}
		if before.Mode()&fs.ModeSymlink != 0 {
			return "", 0, 0, false, snapshotFail("local content contains a symlink")
		}
		if !before.IsDir() {
			return "", 0, 0, false, snapshotFail("local content parent is not a directory")
		}
		next, err := parent.OpenRoot(part)
		if err != nil {
			return "", 0, 0, false, snapshotFail("local content parent is unreadable")
		}
		defer next.Close()
		opened, err := next.Stat(".")
		if err != nil || !os.SameFile(before, opened) {
			return "", 0, 0, false, snapshotFail("local content parent changed during capture")
		}
		parent = next
	}
	name := parts[len(parts)-1]
	// The leaf's ctime is the only stamp a same-size rewrite with a restored
	// mtime cannot forge; it proves stability only once it is a full timestamp
	// granule old (changestamp), so a just-changed file is waited out or refused.
	before, err := changestamp.Settle(ctx, func() (fs.FileInfo, error) { return parent.Lstat(name) })
	if errors.Is(err, fs.ErrNotExist) && allowMissing {
		return "", 0, 0, true, nil
	}
	if err != nil {
		return "", 0, 0, false, snapshotObservationError(err)
	}
	if before.Mode()&fs.ModeSymlink != 0 {
		return "", 0, 0, false, snapshotFail("local content contains a symlink")
	}
	if !before.Mode().IsRegular() {
		return "", 0, 0, false, snapshotFail("local content contains a non-regular file or dirty submodule")
	}
	if before.Size() > limit {
		return "", 0, 0, false, snapshotFail("local content exceeds its byte bound")
	}
	file, err := parent.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", 0, 0, false, snapshotFail("local content descriptor is unreadable")
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !snapshotSameFile(before, opened) {
		return "", 0, 0, false, snapshotFail("local content changed during capture")
	}
	if afterOpen != nil {
		if err := afterOpen(file); err != nil {
			return "", 0, 0, false, snapshotFail("local content test mutation failed")
		}
	}
	h := sha256.New()
	count, err := io.Copy(h, io.LimitReader(snapshotContextReader{ctx, file}, before.Size()+1))
	if err != nil || ctx.Err() != nil {
		return "", 0, 0, false, snapshotFail("local content read did not complete")
	}
	after, err := file.Stat()
	if err != nil || count != before.Size() || !snapshotSameFile(before, after) {
		return "", 0, 0, false, snapshotFail("local content changed during capture")
	}
	current, err := parent.Lstat(name)
	if err != nil || !snapshotSameFile(before, current) {
		return "", 0, 0, false, snapshotFail("local content path changed during capture")
	}
	return hex.EncodeToString(h.Sum(nil)), count, before.Mode(), false, nil
}

type snapshotContextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r snapshotContextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}
func snapshotSameFile(a, b fs.FileInfo) bool {
	return b.Mode().IsRegular() && os.SameFile(a, b) && a.Size() == b.Size() && a.Mode() == b.Mode() && a.ModTime().Equal(b.ModTime()) && snapshotCtime(a).Equal(snapshotCtime(b))
}
