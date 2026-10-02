// Package fixtureproof verifies reviewed public fixture content without ever
// returning or logging the file's bytes. It grants no path or removal authority.
package fixtureproof

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"os"
	"regexp"
	"strings"
	"syscall"
)

const MaxBytes = 64 << 10
const MaxProofs = 32

// PathPattern admits exact paths below a package directory, never a store-root
// credential, glob, dot segment, absolute path, or platform-dependent separator.
const PathPattern = `^([A-Za-z0-9_@+-][A-Za-z0-9_.@+-]*|\.[A-Za-z0-9_@+-][A-Za-z0-9_.@+-]*)(/([A-Za-z0-9_@+-][A-Za-z0-9_.@+-]*|\.[A-Za-z0-9_@+-][A-Za-z0-9_.@+-]*))+$`
const SHA256Pattern = `^sha256:[0-9a-f]{64}$`

type Proof struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

func ValidPath(path string) bool { matched, _ := regexp.MatchString(PathPattern, path); return matched }
func ValidSHA256(digest string) bool {
	matched, _ := regexp.MatchString(SHA256Pattern, digest)
	return matched
}

// Matches fails closed on a symlink at any component, a special file, an
// oversized or changed file, incomplete reads, or cancellation. Directory
// handles stay rooted below the exact candidate even if names are raced.
func Matches(ctx context.Context, candidate string, proof Proof) bool {
	if ctx.Err() != nil || !ValidPath(proof.Path) || !ValidSHA256(proof.SHA256) {
		return false
	}
	info, err := os.Lstat(candidate)
	if err != nil || !info.IsDir() || info.Mode()&fs.ModeSymlink != 0 {
		return false
	}
	root, err := os.OpenRoot(candidate)
	if err != nil {
		return false
	}
	defer root.Close()
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		return false
	}
	parts := strings.Split(proof.Path, "/")
	parent := root
	for _, part := range parts[:len(parts)-1] {
		if ctx.Err() != nil {
			return false
		}
		before, err := parent.Lstat(part)
		if err != nil || !before.IsDir() || before.Mode()&fs.ModeSymlink != 0 {
			return false
		}
		next, err := parent.OpenRoot(part)
		if err != nil {
			return false
		}
		defer next.Close()
		after, err := next.Stat(".")
		if err != nil || !os.SameFile(before, after) {
			return false
		}
		parent = next
	}
	name := parts[len(parts)-1]
	before, err := parent.Lstat(name)
	if err != nil || !before.Mode().IsRegular() || before.Size() > MaxBytes {
		return false
	}
	file, err := parent.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	defer file.Close()
	opened, err = file.Stat()
	if err != nil || !sameState(before, opened) {
		return false
	}
	hash := sha256.New()
	count, err := io.Copy(hash, io.LimitReader(file, MaxBytes+1))
	if err != nil || count != before.Size() || ctx.Err() != nil {
		return false
	}
	after, err := file.Stat()
	if err != nil || !sameState(before, after) {
		return false
	}
	current, err := parent.Lstat(name)
	if err != nil || !sameState(before, current) {
		return false
	}
	return "sha256:"+hex.EncodeToString(hash.Sum(nil)) == proof.SHA256
}

func sameState(left, right fs.FileInfo) bool {
	return right.Mode().IsRegular() && os.SameFile(left, right) && left.Size() == right.Size() && left.Mode() == right.Mode() && left.ModTime().Equal(right.ModTime())
}
