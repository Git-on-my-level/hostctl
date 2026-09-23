package vcs

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"hostctl/internal/boundedexec"
	"hostctl/internal/vcs/gittool"
)

// SalvageSchema identifies the manifest written into every salvage bundle.
const SalvageSchema = "hostctl-salvage/1"

// MaxSalvageBytes bounds one bundle: the tracked patch plus untracked files.
// A worktree whose unique local content is larger is not salvaged and keeps
// failing closed; unique work of that size is not debris.
const MaxSalvageBytes = 64 << 20

// maxSalvageGitOutput bounds one Git transcript, and so the tracked patch:
// the bounded executor's ceiling. A larger diff fails closed.
const maxSalvageGitOutput = 4 << 20

// SalvageFile is one captured file in a bundle.
type SalvageFile struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// SalvageManifest describes what a bundle preserves and where it came from.
type SalvageManifest struct {
	Schema      string        `json:"schema"`
	Worktree    string        `json:"worktree"`
	Branch      string        `json:"branch"`
	Head        string        `json:"head"`
	CreatedAt   string        `json:"created_at"`
	PatchSHA256 string        `json:"patch_sha256"`
	PatchSize   int64         `json:"patch_size"`
	Untracked   []SalvageFile `json:"untracked"`
	Restore     string        `json:"restore"`
}

type salvageCapture struct {
	patch     []byte
	untracked map[string][]byte
	order     []string
}

func salvageGit(ctx context.Context, path string, args ...string) ([]byte, error) {
	out, err := boundedexec.RunWithOutputLimit(ctx, "", append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0"), 60*time.Second, maxSalvageGitOutput, gittool.Path, append([]string{"-C", path}, args...)...)
	if err != nil {
		return nil, fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return out, nil
}

// salvageDiffArgs is the git-diff invocation that yields an applyable patch.
// `git diff` enables textconv by default and honors color and diff.external;
// `--binary` does not turn those off, and the recapture would treat two
// identical unusable transcripts as equal before --force removal.
func salvageDiffArgs(extra ...string) []string {
	return append([]string{"diff", "--no-color", "--no-ext-diff", "--no-textconv", "--binary"}, extra...)
}

func nulNames(out []byte) []string {
	parts := strings.Split(string(out), "\x00")
	names := make([]string, 0, len(parts))
	for _, rel := range parts {
		if rel != "" {
			names = append(names, rel)
		}
	}
	return names
}

func nameSet(names []string) map[string]struct{} {
	set := make(map[string]struct{}, len(names))
	for _, rel := range names {
		set[rel] = struct{}{}
	}
	return set
}

func joinPatches(a, b []byte) []byte {
	if len(b) == 0 {
		return a
	}
	if len(a) == 0 {
		return b
	}
	out := make([]byte, 0, len(a)+len(b)+1)
	out = append(out, a...)
	if !bytes.HasSuffix(a, []byte{'\n'}) {
		out = append(out, '\n')
	}
	return append(out, b...)
}

// captureTrackedPatch is the applyable tracked diff against HEAD: working
// tree versus HEAD, plus staged blobs that exist only in the index. A path
// whose index and working tree both hold unique blobs cannot be restored by
// one `git apply --index` patch, so capture fails closed.
func captureTrackedPatch(ctx context.Context, path string) ([]byte, error) {
	patch, err := salvageGit(ctx, path, salvageDiffArgs("HEAD", "--")...)
	if err != nil {
		return nil, err
	}
	wtOut, err := salvageGit(ctx, path, salvageDiffArgs("--name-only", "-z", "HEAD", "--")...)
	if err != nil {
		return nil, err
	}
	cachedOut, err := salvageGit(ctx, path, salvageDiffArgs("--name-only", "-z", "--cached", "HEAD", "--")...)
	if err != nil {
		return nil, err
	}
	unstagedOut, err := salvageGit(ctx, path, salvageDiffArgs("--name-only", "-z", "--")...)
	if err != nil {
		return nil, err
	}
	wtNames := nulNames(wtOut)
	cachedNames := nulNames(cachedOut)
	unstaged := nameSet(nulNames(unstagedOut))
	wt := nameSet(wtNames)
	cached := nameSet(cachedNames)
	for _, rel := range wtNames {
		if _, inIndex := cached[rel]; !inIndex {
			continue
		}
		if _, dirty := unstaged[rel]; dirty {
			return nil, fmt.Errorf("tracked path %q has unique index and working-tree blobs the patch cannot both restore", rel)
		}
	}
	var indexOnly []string
	for _, rel := range cachedNames {
		if _, inWT := wt[rel]; !inWT {
			indexOnly = append(indexOnly, rel)
		}
	}
	if len(indexOnly) == 0 {
		return patch, nil
	}
	args := append([]string{"--literal-pathspecs"}, salvageDiffArgs("--cached", "HEAD", "--")...)
	args = append(args, indexOnly...)
	extra, err := salvageGit(ctx, path, args...)
	if err != nil {
		return nil, err
	}
	return joinPatches(patch, extra), nil
}

// captureLocalContent reads everything removal would destroy that Git does
// not ignore: an applyable tracked diff against HEAD (working tree and
// index-only staged blobs) and every untracked, non-ignored regular file.
// Symlinks, other entry types, and paths whose index and working tree both
// hold unique blobs are refused, because a bundle could not restore them
// faithfully.
func captureLocalContent(ctx context.Context, path string) (salvageCapture, error) {
	c := salvageCapture{untracked: map[string][]byte{}}
	patch, err := captureTrackedPatch(ctx, path)
	if err != nil {
		return c, err
	}
	c.patch = patch
	total := int64(len(patch))
	listing, err := salvageGit(ctx, path, "ls-files", "-z", "--others", "--exclude-standard")
	if err != nil {
		return c, err
	}
	for _, rel := range strings.Split(string(listing), "\x00") {
		if rel == "" {
			continue
		}
		clean := filepath.Clean(filepath.FromSlash(rel))
		if !filepath.IsLocal(clean) {
			return c, fmt.Errorf("untracked path %q escapes the worktree", rel)
		}
		full := filepath.Join(path, clean)
		info, err := os.Lstat(full)
		if err != nil {
			return c, err
		}
		if !info.Mode().IsRegular() {
			return c, fmt.Errorf("untracked entry %q is not a regular file", rel)
		}
		total += info.Size()
		if total > MaxSalvageBytes {
			return c, fmt.Errorf("unique local content exceeds the %d-byte salvage bound", MaxSalvageBytes)
		}
		data, err := os.ReadFile(full)
		if err != nil {
			return c, err
		}
		if int64(len(data)) != info.Size() {
			return c, fmt.Errorf("untracked file %q changed while it was read", rel)
		}
		c.untracked[filepath.ToSlash(clean)] = data
		c.order = append(c.order, filepath.ToSlash(clean))
	}
	return c, nil
}

func (c salvageCapture) equal(other salvageCapture) bool {
	if !bytes.Equal(c.patch, other.patch) || len(c.order) != len(other.order) {
		return false
	}
	for _, rel := range c.order {
		if !bytes.Equal(c.untracked[rel], other.untracked[rel]) {
			return false
		}
	}
	return true
}

func digestHex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func writeSynced(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func verifyFile(path, want string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, io.LimitReader(f, MaxSalvageBytes+1)); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return fmt.Errorf("salvage file %s read back %s, wrote %s", path, got, want)
	}
	return nil
}

// Salvage writes a verified bundle of the worktree's unique local content into
// root and returns its directory. The bundle is assembled in a private temporary
// directory and renamed into place only after every file reads back with the
// digest that was written. The caller must re-check the worktree against the
// returned capture before destroying it (see RemoveLinkedJudgedSalvagingContext).
func salvage(ctx context.Context, path, root string, now time.Time) (string, salvageCapture, error) {
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return "", salvageCapture{}, errors.New("salvage root must be a canonical absolute path")
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", salvageCapture{}, err
	}
	if info, err := os.Lstat(root); err != nil || !info.IsDir() {
		return "", salvageCapture{}, fmt.Errorf("salvage root is not a directory: %v", err)
	}
	capture, err := captureLocalContent(ctx, path)
	if err != nil {
		return "", capture, err
	}
	head, err := salvageGit(ctx, path, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return "", capture, err
	}
	branch, _ := salvageGit(ctx, path, "symbolic-ref", "-q", "--short", "HEAD")
	headText := strings.TrimSpace(string(head))
	suffix := make([]byte, 4)
	if _, err := rand.Read(suffix); err != nil {
		return "", capture, err
	}
	tmp, err := os.MkdirTemp(root, ".salvage-*")
	if err != nil {
		return "", capture, err
	}
	defer os.RemoveAll(tmp)
	manifest := SalvageManifest{
		Schema:      SalvageSchema,
		Worktree:    path,
		Branch:      strings.TrimSpace(string(branch)),
		Head:        headText,
		CreatedAt:   now.UTC().Format(time.RFC3339Nano),
		PatchSHA256: digestHex(capture.patch),
		PatchSize:   int64(len(capture.patch)),
		Untracked:   []SalvageFile{},
		Restore:     "git worktree add <dir> " + headText + " && git -C <dir> apply --index tracked.patch && cp -R untracked/. <dir>/",
	}
	if err := writeSynced(filepath.Join(tmp, "tracked.patch"), capture.patch); err != nil {
		return "", capture, err
	}
	for _, rel := range capture.order {
		data := capture.untracked[rel]
		dest := filepath.Join(tmp, "untracked", filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
			return "", capture, err
		}
		if err := writeSynced(dest, data); err != nil {
			return "", capture, err
		}
		manifest.Untracked = append(manifest.Untracked, SalvageFile{Path: rel, Size: int64(len(data)), SHA256: digestHex(data)})
	}
	encoded, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return "", capture, err
	}
	if err := writeSynced(filepath.Join(tmp, "manifest.json"), append(encoded, '\n')); err != nil {
		return "", capture, err
	}
	if err := verifyFile(filepath.Join(tmp, "tracked.patch"), manifest.PatchSHA256); err != nil {
		return "", capture, err
	}
	for _, f := range manifest.Untracked {
		if err := verifyFile(filepath.Join(tmp, "untracked", filepath.FromSlash(f.Path)), f.SHA256); err != nil {
			return "", capture, err
		}
	}
	name := fmt.Sprintf("%s-%s-%s-%s", filepath.Base(path), shortHead(headText), now.UTC().Format("20060102T150405Z"), hex.EncodeToString(suffix))
	final := filepath.Join(root, name)
	if err := os.Rename(tmp, final); err != nil {
		return "", capture, err
	}
	if d, err := os.Open(root); err == nil {
		_ = d.Sync()
		d.Close()
	}
	return final, capture, nil
}

func shortHead(head string) string {
	if len(head) > 12 {
		return head[:12]
	}
	return head
}

// SalvageResult reports the bundle written before a judged removal, if any.
type SalvageResult struct {
	Bundle string
}

// RemoveLinkedJudgedSalvagingContext is the judged remover for a class that
// declares salvage. A tree without tracked modifications is removed exactly as
// RemoveLinkedJudgedContext would, except that its untracked, non-ignored files
// are bundled first. A tree with tracked modifications is bundled, the bundle
// is verified, the worktree's local content is captured again and must equal
// what was bundled, and only then is it removed with --force. Any failure
// leaves the worktree untouched.
func RemoveLinkedJudgedSalvagingContext(ctx context.Context, path, root string, now time.Time) (SalvageResult, error) {
	listing, err := salvageGit(ctx, path, "status", "--porcelain=v1", "--untracked-files=normal")
	if err != nil {
		return SalvageResult{}, err
	}
	if len(bytes.TrimSpace(listing)) == 0 {
		return SalvageResult{}, RemoveLinkedJudgedContext(ctx, path)
	}
	bundle, captured, err := salvage(ctx, path, root, now)
	if err != nil {
		return SalvageResult{}, fmt.Errorf("salvage before removal failed; worktree kept: %w", err)
	}
	again, err := captureLocalContent(ctx, path)
	if err != nil || !again.equal(captured) {
		return SalvageResult{Bundle: bundle}, fmt.Errorf("worktree changed after salvage to %s; worktree kept", bundle)
	}
	gitDir, err := resolveGitDirContext(ctx, path)
	if err != nil {
		return SalvageResult{Bundle: bundle}, fmt.Errorf("worktree gitdir: %w", err)
	}
	common, err := commonGitDirContext(ctx, gitDir)
	if err != nil {
		return SalvageResult{Bundle: bundle}, fmt.Errorf("worktree common gitdir: %w", err)
	}
	out, err := boundedexec.Run(ctx, "", append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0"), 30*time.Second, gittool.Path, "--git-dir", common, "worktree", "remove", "--force", "--", path)
	if err != nil {
		return SalvageResult{Bundle: bundle}, fmt.Errorf("git worktree remove --force -- %s: %w\n%s", path, err, strings.TrimSpace(string(out)))
	}
	return SalvageResult{Bundle: bundle}, nil
}
