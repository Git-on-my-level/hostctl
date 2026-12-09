package darwinapfs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"hostctl/internal/changestamp"
	"hostctl/internal/storage/model"
	vcsgit "hostctl/internal/vcs/git"
)

// This is a preservation proof, not a generated-artifact waiver. The bound
// accommodates installed runtime binaries while reads remain streamed and
// subject to the enclosing worktree gate's deadline.
const maxIgnoredCopyBytes = 256 << 20

type ignoredCopyAllowance func(rel string) bool

func (allow ignoredCopyAllowance) covers(rel string) bool { return allow != nil && allow(rel) }

func (a *Adapter) ProbeWorktreeApplySafetyOptions(parent context.Context, path string, options model.WorktreeSafetyOptions) model.ApplySafety {
	policy := model.IgnoredSalvage(parent)
	policy.Enabled, policy.MaxBytes = options.SalvageIgnored, options.SalvageIgnoredMaxBytes
	policy.DiscardDisposable = options.DiscardIgnored
	parent = model.WithIgnoredSalvage(parent, policy)
	return a.probeWorktreeSafetyWith(parent, path, options.Remote, options.Judged, options.IgnoredCopiesOfPrimary)
}

func primaryCopyAllowance(ctx context.Context, candidate string, registration vcsgit.Registration) ignoredCopyAllowance {
	resolved := false
	primary, candidateReal := "", ""
	return func(rel string) bool {
		if !resolved {
			resolved = true
			root, answer := vcsgit.PrimaryWorktreeContext(ctx, registration)
			real, err := filepath.EvalSymlinks(candidate)
			rootReal, rootErr := filepath.EvalSymlinks(root)
			if answer.Verdict == vcsgit.Yes && err == nil && rootErr == nil && !withinLiteralPath(real, rootReal) && !withinLiteralPath(rootReal, real) {
				primary, candidateReal = rootReal, real
			}
		}
		return primary != "" && ignoredCopyOfPrimaryWith(ctx, candidateReal, primary, rel, registration.AdminDir, nil)
	}
}

func ignoredCopyOfPrimary(ctx context.Context, candidate, primary, rel string) bool {
	return ignoredCopyOfPrimaryWith(ctx, candidate, primary, rel, "", nil)
}

// afterLocalRead is a private deterministic race seam; production has no hook.
func ignoredCopyOfPrimaryWith(ctx context.Context, candidate, primary, rel, administrative string, afterLocalRead func()) bool {
	if ctx.Err() != nil || !filepath.IsLocal(filepath.FromSlash(rel)) {
		return false
	}
	local, ok, err := openIgnoredCopy(ctx, candidate, rel)
	if err != nil || !ok {
		return false
	}
	defer local.close()
	if local.before.Mode()&fs.ModeSymlink != 0 {
		// Only the link is removed. Resolve twice and bind the link and its parent
		// paths; targets in either tree removed by Git are not preserved copies.
		candidateReal, rootErr := filepath.EvalSymlinks(candidate)
		administrativeReal := ""
		if administrative != "" {
			var err error
			administrativeReal, err = filepath.EvalSymlinks(administrative)
			if err != nil {
				return false
			}
		}
		target, err := filepath.EvalSymlinks(filepath.Join(candidate, filepath.FromSlash(rel)))
		if rootErr != nil || err != nil || withinLiteralPath(candidateReal, target) || (administrativeReal != "" && withinLiteralPath(administrativeReal, target)) {
			return false
		}
		targetInfo, err := changestamp.Settle(ctx, func() (fs.FileInfo, error) { return os.Lstat(target) })
		if err != nil {
			return false
		}
		if afterLocalRead != nil {
			afterLocalRead()
		}
		again, err := filepath.EvalSymlinks(filepath.Join(candidate, filepath.FromSlash(rel)))
		current, statErr := os.Lstat(target)
		return err == nil && statErr == nil && again == target && sameIgnoredCopyState(targetInfo, current) && local.stable() && ctx.Err() == nil
	}
	if !local.before.Mode().IsRegular() || local.before.Size() < 0 || local.before.Size() > maxIgnoredCopyBytes {
		return false
	}
	reference, ok, err := openIgnoredCopy(ctx, primary, rel)
	if err != nil || !ok {
		return false
	}
	defer reference.close()
	if !reference.before.Mode().IsRegular() || reference.before.Size() != local.before.Size() {
		return false
	}
	// Reference components cannot be links. Both physical roots are checked
	// against the candidate even for callers that do not resolve the primary.
	candidateReal, err := filepath.EvalSymlinks(candidate)
	primaryReal, rootErr := filepath.EvalSymlinks(primary)
	if err != nil || rootErr != nil || withinLiteralPath(candidateReal, primaryReal) || withinLiteralPath(primaryReal, candidateReal) {
		return false
	}
	left, ok := local.digest(ctx)
	if !ok {
		return false
	}
	if afterLocalRead != nil {
		afterLocalRead()
	}
	right, ok := reference.digest(ctx)
	return ok && bytes.Equal(left, right) && local.stable() && reference.stable() && ctx.Err() == nil
}

type ignoredCopyDirectory struct {
	parent *os.Root
	name   string
	info   fs.FileInfo
}
type ignoredCopyFile struct {
	file             *os.File
	roots            []*os.Root
	links            []ignoredCopyDirectory
	parent           *os.Root
	name, rootPath   string
	before, rootInfo fs.FileInfo
}

func (f *ignoredCopyFile) close() {
	if f.file != nil {
		f.file.Close()
	}
	for i := len(f.roots) - 1; i >= 0; i-- {
		f.roots[i].Close()
	}
}

// Each component is opened relative to an already-held root and checked after
// opening. os.Root confines traversal; final O_NOFOLLOW/nonblocking flags also
// prevent a replaced link or FIFO from becoming a followed/blocking read.
func openIgnoredCopy(ctx context.Context, rootPath, rel string) (*ignoredCopyFile, bool, error) {
	return openIgnoredCopyBounded(ctx, rootPath, rel, maxIgnoredCopyBytes)
}
func openIgnoredCopyBounded(ctx context.Context, rootPath, rel string, maxBytes int64) (*ignoredCopyFile, bool, error) {
	return openIgnoredCopyHandle(ctx, rootPath, rel, maxBytes, false)
}
func openIgnoredDisposalMetadata(ctx context.Context, rootPath, rel string) (*ignoredCopyFile, bool, error) {
	return openIgnoredCopyHandle(ctx, rootPath, rel, 0, true)
}

// ignoredCopyUnbound reports a leaf whose change time cannot yet prove a later
// equality recheck, or whose observation was cancelled. A plain stat failure
// stays a boolean refusal: the entry is not an inspectable file.
func ignoredCopyUnbound(err error) bool {
	return errors.Is(err, changestamp.ErrUnsettled) || errors.Is(err, changestamp.ErrNoChangeTime) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func openIgnoredCopyHandle(ctx context.Context, rootPath, rel string, maxBytes int64, metadataOnly bool) (_ *ignoredCopyFile, ok bool, err error) {
	if !filepath.IsAbs(rootPath) || !filepath.IsLocal(filepath.FromSlash(rel)) {
		return nil, false, nil
	}
	rootInfo, err := os.Lstat(rootPath)
	if err != nil || !rootInfo.IsDir() {
		return nil, false, nil
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return nil, false, nil
	}
	result := &ignoredCopyFile{roots: []*os.Root{root}, rootPath: rootPath, rootInfo: rootInfo, parent: root}
	defer func() {
		if !ok {
			result.close()
		}
	}()
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(rootInfo, opened) {
		return nil, false, nil
	}
	parts := strings.Split(filepath.FromSlash(rel), string(filepath.Separator))
	for _, part := range parts[:len(parts)-1] {
		info, err := result.parent.Lstat(part)
		if err != nil || !info.IsDir() {
			return nil, false, nil
		}
		next, err := result.parent.OpenRoot(part)
		if err != nil {
			return nil, false, nil
		}
		result.roots = append(result.roots, next)
		opened, err := next.Stat(".")
		if err != nil || !os.SameFile(info, opened) {
			return nil, false, nil
		}
		result.links = append(result.links, ignoredCopyDirectory{result.parent, part, info})
		result.parent = next
	}
	result.name = parts[len(parts)-1]
	// Every later stable() recheck trusts ctime to expose a same-size rewrite
	// with a restored mtime. That holds only once the bound ctime is a full
	// timestamp granule old, so a just-changed leaf is waited out (at most one
	// granule) or refused. The wait uses the caller's deadline. An unbound
	// observation is not the same answer as an entry that could not be opened.
	var settleErr error
	result.before, settleErr = changestamp.Settle(ctx, func() (fs.FileInfo, error) { return result.parent.Lstat(result.name) })
	if ignoredCopyUnbound(settleErr) {
		return nil, false, settleErr
	}
	if settleErr != nil {
		return nil, false, nil
	}
	if result.before.Mode()&fs.ModeSymlink != 0 || (metadataOnly && result.before.Mode().IsRegular()) {
		return result, true, nil
	}
	if !result.before.Mode().IsRegular() || result.before.Size() < 0 || result.before.Size() > maxBytes {
		return nil, false, nil
	}
	result.file, err = result.parent.OpenFile(result.name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, false, nil
	}
	opened, err = result.file.Stat()
	if err != nil || !sameIgnoredCopyState(result.before, opened) {
		return nil, false, nil
	}
	return result, true, nil
}

func sameIgnoredCopyState(before, after fs.FileInfo) bool {
	beforeChange, afterChange := ignoredCopyChangeTime(before), ignoredCopyChangeTime(after)
	beforeStat, beforeOK := before.Sys().(*syscall.Stat_t)
	afterStat, afterOK := after.Sys().(*syscall.Stat_t)
	if !beforeOK || !afterOK || beforeStat.Blocks != afterStat.Blocks || beforeStat.Nlink != afterStat.Nlink {
		return false
	}
	return os.SameFile(before, after) && before.Size() == after.Size() && before.Mode() == after.Mode() && before.ModTime().Equal(after.ModTime()) && !beforeChange.IsZero() && beforeChange.Equal(afterChange)
}
func (f *ignoredCopyFile) stable() bool {
	if f.file != nil {
		info, err := f.file.Stat()
		if err != nil || !sameIgnoredCopyState(f.before, info) {
			return false
		}
	}
	info, err := f.parent.Lstat(f.name)
	if err != nil || !sameIgnoredCopyState(f.before, info) {
		return false
	}
	for _, link := range f.links {
		current, err := link.parent.Lstat(link.name)
		if err != nil || !current.IsDir() || !os.SameFile(link.info, current) {
			return false
		}
	}
	current, err := os.Lstat(f.rootPath)
	return err == nil && current.IsDir() && os.SameFile(f.rootInfo, current)
}
func (f *ignoredCopyFile) digest(ctx context.Context) ([]byte, bool) {
	if f.file == nil || ctx.Err() != nil {
		return nil, false
	}
	hash := sha256.New()
	read, err := io.Copy(hash, io.LimitReader(&ignoredCopyContextReader{ctx, f.file}, f.before.Size()+1))
	if err != nil || read != f.before.Size() || !f.stable() || ctx.Err() != nil {
		return nil, false
	}
	return hash.Sum(nil), true
}

type ignoredCopyContextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r *ignoredCopyContextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := r.reader.Read(p)
	if contextErr := r.ctx.Err(); contextErr != nil {
		return n, contextErr
	}
	return n, err
}
