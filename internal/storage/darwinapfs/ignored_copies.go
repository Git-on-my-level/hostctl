package darwinapfs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"hostctl/internal/storage/model"
	vcsgit "hostctl/internal/vcs/git"
)

// maxIgnoredCopyBytes bounds the comparison of one ignored file against its
// primary-checkout counterpart. Credential files are small; anything larger
// is not compared and keeps its ordinary verdict.
const maxIgnoredCopyBytes = 1 << 20

// ignoredCopyAllowance reports whether the ignored entry at rel (relative to
// the candidate worktree) holds nothing unique: it is a regular file whose
// bytes equal the same relative path in the primary checkout, or a symlink
// whose target lies outside the candidate tree. A nil allowance waives nothing.
type ignoredCopyAllowance func(rel string) bool

func (allow ignoredCopyAllowance) covers(rel string) bool {
	return allow != nil && allow(rel)
}

// ProbeWorktreeApplySafetyOptions is the destroy-scope gate set with the
// prescription's opt-in members applied. With IgnoredCopiesOfPrimary false it
// is exactly ProbeWorktreeApplySafetyContext or ProbeJudgedWorktreeApplySafety.
func (a *Adapter) ProbeWorktreeApplySafetyOptions(parent context.Context, path string, options model.WorktreeSafetyOptions) model.ApplySafety {
	return a.probeWorktreeSafetyWith(parent, path, options.Remote, options.Judged, options.IgnoredCopiesOfPrimary)
}

// primaryCopyAllowance resolves the primary checkout only when an entry first
// needs a waiver. A primary that cannot be confirmed (a bare repository, a
// separated git dir, a failed probe) waives nothing, so every entry keeps its
// ordinary verdict; the class is never refused merely for opting in.
func primaryCopyAllowance(ctx context.Context, candidate string, registration vcsgit.Registration) ignoredCopyAllowance {
	resolved := false
	primary, candidateReal := "", ""
	return func(rel string) bool {
		if !resolved {
			resolved = true
			root, answer := vcsgit.PrimaryWorktreeContext(ctx, registration)
			real, err := filepath.EvalSymlinks(candidate)
			if answer.Verdict == vcsgit.Yes && err == nil && !withinLiteralPath(real, root) && !withinLiteralPath(root, real) {
				primary, candidateReal = root, real
			}
		}
		return primary != "" && ignoredCopyOfPrimary(ctx, candidateReal, primary, rel)
	}
}

func ignoredCopyOfPrimary(ctx context.Context, candidate, primary, rel string) bool {
	if ctx.Err() != nil || !filepath.IsLocal(filepath.FromSlash(rel)) {
		return false
	}
	local := filepath.Join(candidate, filepath.FromSlash(rel))
	info, err := os.Lstat(local)
	if err != nil {
		return false
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		// Removal unlinks the link, never its target. A target inside the
		// candidate is removed with it and is inspected as its own entry.
		target, err := filepath.EvalSymlinks(local)
		return err == nil && !withinLiteralPath(candidate, target)
	}
	if !info.Mode().IsRegular() || info.Size() > maxIgnoredCopyBytes {
		return false
	}
	reference := filepath.Join(primary, filepath.FromSlash(rel))
	referenceInfo, err := os.Lstat(reference)
	if err != nil || !referenceInfo.Mode().IsRegular() || referenceInfo.Size() != info.Size() {
		return false
	}
	left, ok := boundedDigest(local, info)
	if !ok {
		return false
	}
	right, ok := boundedDigest(reference, referenceInfo)
	return ok && bytes.Equal(left, right)
}

// boundedDigest hashes a regular file of known size and confirms it did not
// change identity or length while being read.
func boundedDigest(path string, expected fs.FileInfo) ([]byte, bool) {
	file, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(opened, expected) || opened.Size() != expected.Size() {
		return nil, false
	}
	hash := sha256.New()
	read, err := io.Copy(hash, io.LimitReader(file, maxIgnoredCopyBytes+1))
	if err != nil || read != expected.Size() {
		return nil, false
	}
	return hash.Sum(nil), true
}
