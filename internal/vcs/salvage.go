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
	"github.com/Git-on-my-level/hostctl/internal/removalrefusal"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/Git-on-my-level/hostctl/internal/boundedexec"
	"github.com/Git-on-my-level/hostctl/internal/changestamp"
	"github.com/Git-on-my-level/hostctl/internal/storage/model"
	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
)

// SalvageSchema identifies the manifest written into every salvage bundle.
const SalvageSchema = "hostctl-salvage/1"

// MaxSalvageBytes bounds the tracked patch plus non-ignored untracked files.
// Opt-in ignored payloads have their own prescribed aggregate bound.
// A worktree whose unique local content is larger is not salvaged and keeps
// failing closed; unique work of that size is not debris.
const MaxSalvageBytes = 64 << 20

// maxSalvageGitOutput bounds one Git transcript, and so the tracked patch:
// the bounded executor's ceiling. A larger diff fails closed.
const maxSalvageGitOutput = 4 << 20

var errSalvageByteLimit = removalrefusal.New("salvage_byte_limit", fmt.Sprintf("unique local content exceeds the %d-byte salvage bound", MaxSalvageBytes))
var errSalvageEntryType = removalrefusal.New("salvage_entry_type", "salvage entry is not a regular file")

// SalvagePreflightError exposes only a fixed classification, never source bytes,
// filenames, or Git diagnostics. Indeterminate distinguishes an unavailable
// read from content known to exceed the existing salvage protocol's bounds.
type SalvagePreflightError struct {
	reason        string
	indeterminate bool
	cause         error
}

func (e *SalvagePreflightError) Error() string       { return e.reason }
func (e *SalvagePreflightError) Unwrap() error       { return e.cause }
func (e *SalvagePreflightError) Indeterminate() bool { return e.indeterminate }

// CheckSalvageContentContext checks the exact capture used by patch salvage
// without publishing a bundle. Each invocation reads fresh state; it is not a
// removal proof, and final capture and byte-identical recapture remain required.
func CheckSalvageContentContext(ctx context.Context, path string) (err error) {
	defer func() { err = removalrefusal.Wrap(removalrefusal.Unknown, err) }()
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	// Refuse tracked filters before status can invoke a repository helper.
	err = CheckPatchPreservabilityContext(ctx, path)
	if err == nil {
		var status []byte
		status, err = salvageGit(ctx, path, "status", "--porcelain=v1", "--untracked-files=normal")
		// Match the remover's guarded clean fast path without reading a
		// patch or untracked payload.
		if err == nil && len(bytes.TrimSpace(status)) != 0 {
			_, err = captureLocalContent(ctx, path)
		}
	}
	if err == nil {
		return nil
	}
	e := &SalvagePreflightError{reason: "local salvage capture unavailable or changed", indeterminate: true, cause: err}
	switch {
	case errors.Is(err, boundedexec.ErrOutputLimit):
		e.reason, e.indeterminate = "tracked patch or Git metadata exceeds the 4 MiB salvage bound", false
	case errors.Is(err, errSalvageByteLimit):
		e.reason, e.indeterminate = "local content exceeds the 64 MiB salvage bound", false
	case errors.Is(err, errSalvageEntryType):
		e.reason, e.indeterminate = "salvage includes unsupported nonregular content", false
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		e.reason = "local salvage capture cancelled or timed out"
	}
	return e
}

// SalvageFile is one captured file in a bundle.
type SalvageFile struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// SalvageManifest describes what a bundle preserves and where it came from.
type SalvageManifest struct {
	Origin       string        `json:"origin,omitempty"`
	HeadPin      string        `json:"head_pin,omitempty"`
	CaptureNotes []string      `json:"capture_notes,omitempty"`
	Schema       string        `json:"schema"`
	Worktree     string        `json:"worktree"`
	Branch       string        `json:"branch"`
	Head         string        `json:"head"`
	CreatedAt    string        `json:"created_at"`
	PatchSHA256  string        `json:"patch_sha256"`
	PatchSize    int64         `json:"patch_size"`
	Untracked    []SalvageFile `json:"untracked"`
	Deleted      []string      `json:"deleted,omitempty"`
	Ignored      []SalvageFile `json:"ignored,omitempty"`
	Restore      string        `json:"restore"`
	// Remote names the prescribed remote whose live advertisement decided
	// which committed work is unique. Empty when commit capture was disabled.
	Remote string `json:"remote,omitempty"`
	// UniqueCommits lists the head commits no live advertised branch or tag
	// contained at capture time; CommitsPatchSHA256/Size describe the
	// aggregate binary patch of that work relative to CommitsBase.
	UniqueCommits      []string `json:"unique_commits,omitempty"`
	CommitsBase        string   `json:"commits_base,omitempty"`
	CommitsPatchSHA256 string   `json:"commits_patch_sha256,omitempty"`
	CommitsPatchSize   int64    `json:"commits_patch_size,omitempty"`
}

type salvageCapture struct {
	head          string
	candidateInfo fs.FileInfo
	patch         []byte
	deleted       []string
	untracked     map[string][]byte
	ignored       map[string][]byte
	order         []string
	rootInfo      fs.FileInfo
	bundleInfo    fs.FileInfo
	commits       commitCapture
}

type commitCapture struct {
	base    string
	commits []string
	patch   []byte
}

// SalvageOptions carries the class prescription into salvage. Remote names
// the prescribed remote whose live advertisement decides which committed work
// is unique; when empty, committed patch capture is disabled. The complete
// registered recovery tree still preserves committed and uncommitted state.
type SalvageOptions struct {
	Remote string
	// CaptureIgnored returns only bounded, non-generated regular-file payloads
	// admitted by the prescribed native reader. Credential markers are excluded.
	CaptureIgnored func(context.Context, string) (map[string][]byte, error)
	// BeforeRemove re-verifies host activity, claims and admission under the
	// caller's already-held storage lock, after slow salvage publication.
	BeforeRemove func(context.Context, string) error
	// FinalContentActivity runs local ignored-content and activity checks after
	// all archiving, while native HEAD.lock is held but its descriptor is closed.
	FinalContentActivity func(context.Context, string) error
	// DiscardIgnored unlinks, in place and after every other gate, the
	// ignored credentials and symlinks the prescription makes disposable,
	// immediately before a whole-tree recovery transfer. Under that policy a
	// transfer without it is refused, so none can move into salvage.
	DiscardIgnored        func(context.Context, string) (model.IgnoredDiscardCounts, error)
	pinMessage            string
	AllowDeliveredRemoval bool
	IgnorableUntracked    []string
	beforeRemove          func(string) error
	afterPin              func(string) error
	// Deterministic regression seam for a write after the final recapture.
	beforeMove func(string) error
	// Regression seam for activity arriving during the submodule proof.
	afterSubmoduleProof func(string) error
}

func salvageGit(ctx context.Context, path string, args ...string) ([]byte, error) {
	out, _, err := boundedexec.RunSeparate(ctx, "", gittool.ReadEnv(), 60*time.Second, maxSalvageGitOutput, gittool.Path, gittool.ReadArgs(append([]string{"-C", path}, args...)...)...)
	if err != nil {
		return nil, fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return out, nil
}

// captureLocalContent reads everything removal would destroy that Git does
// not ignore: the non-deletion tracked diff against HEAD (binary-safe),
// deleted paths (whose original contents are preserved by HEAD),
// and every untracked, non-ignored regular file. Symlinks and other entry
// types are refused, because a bundle could not restore them faithfully.
func captureLocalContent(ctx context.Context, path string) (salvageCapture, error) {
	c := salvageCapture{untracked: map[string][]byte{}}
	candidateInfo, err := os.Lstat(path)
	if err != nil || !candidateInfo.IsDir() {
		return c, errors.New("candidate directory unavailable")
	}
	c.candidateInfo = candidateInfo
	head, err := salvageGit(ctx, path, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return c, err
	}
	c.head = strings.TrimSpace(string(head))
	if err := CheckPatchPreservabilityContext(ctx, path); err != nil {
		return c, err
	}
	patch, err := salvageGit(ctx, path, "diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--diff-filter=d", "--binary", "HEAD", "--")
	if err != nil {
		return c, err
	}
	c.patch = patch
	deleted, err := salvageGit(ctx, path, "diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--diff-filter=D", "--name-only", "-z", "HEAD", "--")
	if err != nil {
		return c, err
	}
	for _, rel := range strings.Split(string(deleted), "\x00") {
		if rel == "" {
			continue
		}
		if !utf8.ValidString(rel) || !filepath.IsLocal(filepath.FromSlash(rel)) || filepath.ToSlash(filepath.Clean(filepath.FromSlash(rel))) != rel {
			return c, errors.New("deleted path is not canonical local UTF-8")
		}
		c.deleted = append(c.deleted, rel)
	}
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
		data, err := readSalvageFile(ctx, path, clean, MaxSalvageBytes-total, nil)
		if err != nil {
			return c, fmt.Errorf("untracked file %q: %w", rel, err)
		}
		total += int64(len(data))
		c.untracked[filepath.ToSlash(clean)] = data
		c.order = append(c.order, filepath.ToSlash(clean))
	}
	return c, nil
}

// CheckIndexVisibilityContext refuses flags that let Git status and diff conceal
// modified tracked bytes. Inspect only; clearing a flag would mutate user state.
func CheckIndexVisibilityContext(ctx context.Context, path string) error {
	listing, err := salvageGit(ctx, path, "ls-files", "-v", "-z")
	if err != nil {
		return err
	}
	for _, entry := range strings.Split(string(listing), "\x00") {
		if entry == "" {
			continue
		}
		if len(entry) < 3 || entry[1] != ' ' {
			return errors.New("cannot verify tracked index flags")
		}
		if entry[0] == 'S' || (entry[0] >= 'a' && entry[0] <= 'z') {
			return removalrefusal.New("salvage_index_flags", "tracked index flags can hide local content; worktree kept")
		}
	}
	return nil
}

// CheckPatchPreservabilityContext is stricter than a content snapshot: the v1
// patch protocol cannot preserve hidden, filtered, or distinct staged bytes.
// Every judged removal checks it, including the status-clean fast path.
func CheckPatchPreservabilityContext(ctx context.Context, path string) (err error) {
	defer func() { err = removalrefusal.Wrap(removalrefusal.Unknown, err) }()
	if err := CheckIndexVisibilityContext(ctx, path); err != nil {
		return err
	}
	if err := checkSalvageFilters(ctx, path); err != nil {
		return err
	}
	status, err := salvageGit(ctx, path, "status", "--porcelain=v1", "-z", "--untracked-files=no", "--no-renames")
	if err != nil {
		return err
	}
	for _, entry := range strings.Split(string(status), "\x00") {
		if entry == "" {
			continue
		}
		if len(entry) < 4 || entry[2] != ' ' {
			return errors.New("cannot verify staged and unstaged content")
		}
		if entry[0] != ' ' && entry[1] != ' ' {
			return removalrefusal.New("salvage_staged_unstaged", "distinct staged and unstaged content is not preserved by patch salvage; worktree kept")
		}
	}
	return nil
}

func checkSalvageFilters(ctx context.Context, path string) error {
	listing, err := salvageGit(ctx, path, "ls-files", "-z")
	if err != nil || len(listing) == 0 {
		return err
	}
	attributes, err := boundedexec.RunWithInput(ctx, "", append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0"), 60*time.Second, maxSalvageGitOutput, bytes.NewReader(listing), gittool.Path, "-c", "core.fsmonitor=false", "-C", path, "check-attr", "-z", "--stdin", "filter")
	if err != nil {
		return fmt.Errorf("cannot verify tracked content filters: %w", err)
	}
	fields := strings.Split(strings.TrimSuffix(string(attributes), "\x00"), "\x00")
	if len(fields)%3 != 0 {
		return errors.New("cannot verify tracked content filters")
	}
	for i := 0; i < len(fields); i += 3 {
		if fields[i+1] != "filter" || (fields[i+2] != "unspecified" && fields[i+2] != "unset") {
			return removalrefusal.New("salvage_content_filter", "tracked content filter is not preserved by patch salvage; worktree kept")
		}
	}
	return nil
}

// readSalvageFile keeps every lookup below directory descriptors. It never
// follows a symlink, and reads at most the snapshotted length plus one byte,
// even if a writer grows the file after the size check. afterOpen is a local
// deterministic race-test seam; production passes nil.
func readSalvageFile(ctx context.Context, candidate, rel string, remaining int64, afterOpen func(*os.File) error) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !filepath.IsLocal(rel) || filepath.Clean(rel) != rel || remaining < 0 {
		return nil, errors.New("invalid salvage path or byte budget")
	}
	beforeRoot, err := os.Lstat(candidate)
	if err != nil || !beforeRoot.IsDir() {
		return nil, fmt.Errorf("salvage source is not a directory: %v", err)
	}
	root, err := os.OpenRoot(candidate)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	openedRoot, err := root.Stat(".")
	if err != nil || !os.SameFile(beforeRoot, openedRoot) {
		return nil, errors.New("salvage source directory changed")
	}
	type directoryLink struct {
		parent *os.Root
		name   string
		info   fs.FileInfo
	}
	var links []directoryLink
	parent := root
	parts := strings.Split(rel, string(filepath.Separator))
	for _, part := range parts[:len(parts)-1] {
		info, err := parent.Lstat(part)
		if err != nil || !info.IsDir() {
			return nil, fmt.Errorf("salvage parent is not a directory: %v", err)
		}
		next, err := parent.OpenRoot(part)
		if err != nil {
			return nil, err
		}
		defer next.Close()
		opened, err := next.Stat(".")
		if err != nil || !os.SameFile(info, opened) {
			return nil, errors.New("salvage parent directory changed")
		}
		links = append(links, directoryLink{parent, part, info})
		parent = next
	}
	name := parts[len(parts)-1]
	// Bind the leaf only once its ctime is a full timestamp granule old
	// (changestamp): otherwise a same-size rewrite with a restored mtime inside
	// that granule would pass every later state comparison.
	before, err := changestamp.Settle(ctx, func() (fs.FileInfo, error) { return parent.Lstat(name) })
	if errors.Is(err, changestamp.ErrUnsettled) {
		return nil, errors.New("salvage file changed before read")
	}
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, errSalvageEntryType
	}
	if before.Size() < 0 || before.Size() > remaining {
		return nil, errSalvageByteLimit
	}
	f, err := parent.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !sameSalvageFileState(before, opened) {
		return nil, errors.New("salvage file changed before read")
	}
	if afterOpen != nil {
		if err := afterOpen(f); err != nil {
			return nil, err
		}
	}
	data, err := io.ReadAll(io.LimitReader(&salvageContextReader{ctx, f}, before.Size()+1))
	if err != nil {
		return nil, err
	}
	after, err := f.Stat()
	if err != nil || !sameSalvageFileState(before, after) || int64(len(data)) != before.Size() {
		return nil, errors.New("salvage file changed while read")
	}
	current, err := parent.Lstat(name)
	if err != nil || !sameSalvageFileState(before, current) {
		return nil, errors.New("salvage file path changed while read")
	}
	for _, link := range links {
		current, err := link.parent.Lstat(link.name)
		if err != nil || !current.IsDir() || !os.SameFile(link.info, current) {
			return nil, errors.New("salvage parent path changed while read")
		}
	}
	currentRoot, err := os.Lstat(candidate)
	if err != nil || !currentRoot.IsDir() || !os.SameFile(beforeRoot, currentRoot) {
		return nil, errors.New("salvage source path changed while read")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return data, nil
}

func sameSalvageFileState(before, after fs.FileInfo) bool {
	beforeChange, afterChange := changestamp.ChangeTime(before), changestamp.ChangeTime(after)
	return after.Mode().IsRegular() && os.SameFile(before, after) && before.Size() == after.Size() && before.Mode() == after.Mode() && before.ModTime().Equal(after.ModTime()) && !beforeChange.IsZero() && beforeChange.Equal(afterChange)
}

type salvageContextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r *salvageContextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

func (c salvageCapture) equal(other salvageCapture) bool {
	if c.head != other.head || !bytes.Equal(c.patch, other.patch) || !slices.Equal(c.deleted, other.deleted) || len(c.order) != len(other.order) || !c.commits.equal(other.commits) {
		return false
	}
	for _, rel := range c.order {
		data, present := other.untracked[rel]
		if !present || !bytes.Equal(c.untracked[rel], data) {
			return false
		}
	}
	return true
}

func (c commitCapture) equal(other commitCapture) bool {
	if c.base != other.base || !bytes.Equal(c.patch, other.patch) || len(c.commits) != len(other.commits) {
		return false
	}
	for i, sha := range c.commits {
		if sha != other.commits[i] {
			return false
		}
	}
	return true
}

// captureUniqueCommits reads the committed work removal would strand: the
// head commits no live advertised branch or tag contains, patched relative to
// the prescribed remote's default branch. Every probe is a live read; a
// remote that cannot be asked, or a baseline that cannot be resolved locally,
// is an error so removal fails closed rather than guessing. Branch and tag
// advertisements bound the read; a head preserved only through a pull request
// ref is conservatively treated as unique and bundled.
func captureUniqueCommits(ctx context.Context, path, remote string) (commitCapture, error) {
	if strings.TrimSpace(remote) == "" {
		return commitCapture{}, nil
	}
	headOut, err := salvageGit(ctx, path, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return commitCapture{}, err
	}
	head := strings.TrimSpace(string(headOut))
	symref, err := salvageGit(ctx, path, "ls-remote", "--symref", "--quiet", remote, "HEAD")
	if err != nil {
		return commitCapture{}, fmt.Errorf("prescribed remote default branch unavailable: %w", err)
	}
	var defaultHead string
	for _, line := range strings.Split(string(symref), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[1] == "HEAD" && len(fields[0]) >= 40 {
			defaultHead = fields[0]
		}
	}
	if defaultHead == "" {
		return commitCapture{}, errors.New("prescribed remote did not identify a default branch head")
	}
	advertised, err := salvageGit(ctx, path, "ls-remote", "--quiet", remote, "refs/heads/*", "refs/tags/*")
	if err != nil {
		return commitCapture{}, fmt.Errorf("prescribed remote advertisement unavailable: %w", err)
	}
	tips := map[string]struct{}{}
	for _, line := range strings.Split(string(advertised), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 {
			tips[fields[0]] = struct{}{}
		}
	}
	resolvable, unavailable, err := resolvableCommitsContext(ctx, path, tips)
	if err != nil {
		return commitCapture{}, fmt.Errorf("advertised tips could not be resolved locally: %w", err)
	}
	if unavailable > 0 {
		return commitCapture{}, errors.New("advertised remote objects are unavailable; unique committed work is indeterminate")
	}
	if len(resolvable) == 0 {
		return commitCapture{}, errors.New("no advertised branch or tag resolves locally; unique committed work cannot be bounded")
	}
	args := append([]string{"rev-list", "HEAD", "--not"}, resolvable...)
	unique, err := salvageGit(ctx, path, args...)
	if err != nil {
		return commitCapture{}, err
	}
	var commits []string
	for _, line := range strings.Split(strings.TrimSpace(string(unique)), "\n") {
		// Apple Git leaks graft-deprecation advice onto stdout; accept only
		// object-identity lines so the manifest never records noise.
		if len(line) == 40 || len(line) == 64 {
			if _, err := hex.DecodeString(line); err == nil {
				commits = append(commits, line)
			}
		}
	}
	if len(commits) == 0 {
		return commitCapture{}, nil
	}
	// Require the live default branch as the baseline. An unavailable baseline
	// is an error, never permission to silently try a weaker proof.
	baseOut, err := salvageGit(ctx, path, "merge-base", "HEAD", defaultHead)
	if err != nil {
		return commitCapture{}, fmt.Errorf("unique committed work baseline unavailable: %w", err)
	}
	base := strings.TrimSpace(string(baseOut))
	if base == "" {
		return commitCapture{}, errors.New("unique committed work has no resolvable baseline")
	}
	patch, err := salvageGit(ctx, path, "diff", "--no-ext-diff", "--no-textconv", "--binary", base, head, "--")
	if err != nil {
		return commitCapture{}, err
	}
	return commitCapture{base: base, commits: commits, patch: patch}, nil
}

func digestHex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func writeSynced(path string, data []byte) error {
	return writeSalvageSynced(path, data, (*os.File).Sync)
}

func writeSalvageSynced(path string, data []byte, syncFile func(*os.File) error) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if n, err := f.Write(data); err != nil || n != len(data) {
		f.Close()
		if err == nil {
			err = io.ErrShortWrite
		}
		return err
	}
	if err := syncFile(f); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func verifySalvageFile(ctx context.Context, root, rel, want string, size int64) error {
	data, err := readSalvageFile(ctx, root, rel, size, nil)
	if err != nil {
		return err
	}
	if int64(len(data)) != size || digestHex(data) != want {
		return fmt.Errorf("salvage file %s failed read-back verification", rel)
	}
	return nil
}

// Salvage writes a verified bundle of the worktree's unique local content into
// root and returns its directory. The bundle is assembled in a private temporary
// directory and renamed into place only after every file reads back with the
// digest that was written. The caller must re-check the worktree against the
// returned capture before destroying it (see RemoveLinkedJudgedSalvagingContext).
func salvage(ctx context.Context, path, root string, now time.Time) (string, salvageCapture, error) {
	return salvageWithSync(ctx, path, root, now, (*os.File).Sync, SalvageOptions{})
}

// syncFile is operation-local so tests can prove every durability refusal keeps
// the source without changing process-global filesystem behavior.
func salvageWithSync(ctx context.Context, path, root string, now time.Time, syncFile func(*os.File) error, opts SalvageOptions) (string, salvageCapture, error) {
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return "", salvageCapture{}, errors.New("salvage root must be a canonical absolute path")
	}
	if err := checkSalvageRoot(path, root); err != nil {
		return "", salvageCapture{}, err
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", salvageCapture{}, err
	}
	if info, err := os.Lstat(root); err != nil || !info.IsDir() {
		return "", salvageCapture{}, fmt.Errorf("salvage root is not a directory: %v", err)
	}
	rootInfo, err := os.Lstat(root)
	if err != nil {
		return "", salvageCapture{}, err
	}
	// MkdirAll can have created multiple ancestors. Sync the complete chain so
	// the durable bundle never depends on an unsynced newly created root entry.
	for dir := root; ; dir = filepath.Dir(dir) {
		if err := syncSalvageDirectory(dir, syncFile); err != nil {
			return "", salvageCapture{}, err
		}
		if filepath.Dir(dir) == dir {
			break
		}
	}
	capture, err := captureLocalContent(ctx, path)
	if err != nil {
		return "", capture, err
	}
	if opts.CaptureIgnored != nil {
		capture.ignored, err = opts.CaptureIgnored(ctx, path)
		if err != nil {
			return "", capture, err
		}
	}
	if opts.Remote != "" {
		commits, commitErr := captureUniqueCommits(ctx, path, opts.Remote)
		if commitErr != nil {
			return "", capture, fmt.Errorf("unique committed work could not be captured: %w", commitErr)
		}
		capture.commits = commits
	}
	total := int64(len(capture.patch)) + int64(len(capture.commits.patch))
	for _, rel := range capture.order {
		total += int64(len(capture.untracked[rel]))
	}
	if total > MaxSalvageBytes {
		return "", capture, errSalvageByteLimit
	}
	head, err := salvageGit(ctx, path, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return "", capture, err
	}
	branch, _ := salvageGit(ctx, path, "symbolic-ref", "-q", "--short", "HEAD")
	headText := strings.TrimSpace(string(head))
	commonOut, err := salvageGit(ctx, path, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", capture, err
	}
	common := strings.TrimSpace(string(commonOut))
	if !filepath.IsAbs(common) || strings.ContainsAny(common, "\r\n\x00") {
		return "", capture, errors.New("salvage restore repository path is ambiguous")
	}

	suffix := make([]byte, 4)
	if _, err := rand.Read(suffix); err != nil {
		return "", capture, err
	}
	tmp, err := os.MkdirTemp(root, ".salvage-*")
	if err != nil {
		return "", capture, err
	}
	defer os.RemoveAll(tmp)
	tmpInfo, err := os.Lstat(tmp)
	if err != nil {
		return "", capture, err
	}
	manifest := SalvageManifest{
		Schema:      SalvageSchema,
		Worktree:    path,
		Branch:      strings.TrimSpace(string(branch)),
		Head:        headText,
		CreatedAt:   now.UTC().Format(time.RFC3339Nano),
		PatchSHA256: digestHex(capture.patch),
		PatchSize:   int64(len(capture.patch)),
		Untracked:   []SalvageFile{},
		Deleted:     capture.deleted,
		Restore:     "If worktree/ exists, keep its registration and use git worktree move to restore the complete tree, including later writes. Otherwise: keep refs/hostctl/reclaimed/ pins; removed-artifacts/ holds the original artifact inodes and may include later writes. Restore those alongside the verified snapshot.",
	}
	if len(capture.commits.commits) != 0 {
		manifest.Remote = opts.Remote
		manifest.UniqueCommits = capture.commits.commits
		manifest.CommitsBase = capture.commits.base
		manifest.CommitsPatchSHA256 = digestHex(capture.commits.patch)
		manifest.CommitsPatchSize = int64(len(capture.commits.patch))
		manifest.Restore += " Unique commits are also preserved in commits.patch relative to " + capture.commits.base + "; the command restores the captured HEAD directly."
	}
	// Every bundle is marked before publication, so the recovery move into
	// worktree/ never lands in an unprotected bundle. Without worktree/ the
	// marker still protects the patches from every class except bundle expiry.
	marker := retainedRecoveryMarkerContent
	if err := writeSalvageSynced(filepath.Join(tmp, RetainedRecoveryMarker), marker, syncFile); err != nil {
		return "", capture, err
	}
	if err := verifySalvageFile(ctx, tmp, RetainedRecoveryMarker, digestHex(marker), int64(len(marker))); err != nil {
		return "", capture, err
	}
	if err := writeSalvageSynced(filepath.Join(tmp, "tracked.patch"), capture.patch, syncFile); err != nil {
		return "", capture, err
	}
	if len(capture.commits.commits) != 0 {
		if err := writeSalvageSynced(filepath.Join(tmp, "commits.patch"), capture.commits.patch, syncFile); err != nil {
			return "", capture, err
		}
	}
	for _, rel := range capture.order {
		data := capture.untracked[rel]
		dest := filepath.Join(tmp, "untracked", filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
			return "", capture, err
		}
		if err := writeSalvageSynced(dest, data, syncFile); err != nil {
			return "", capture, err
		}
		manifest.Untracked = append(manifest.Untracked, SalvageFile{Path: rel, Size: int64(len(data)), SHA256: digestHex(data)})
	}
	for _, rel := range sortedIgnored(capture.ignored) {
		data := capture.ignored[rel]
		dest := filepath.Join(tmp, "ignored", filepath.FromSlash(rel))
		if !filepath.IsLocal(filepath.FromSlash(rel)) {
			return "", capture, errors.New("ignored salvage path escapes tree")
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
			return "", capture, err
		}
		if err := writeSalvageSynced(dest, data, syncFile); err != nil {
			return "", capture, err
		}
		manifest.Ignored = append(manifest.Ignored, SalvageFile{Path: rel, Size: int64(len(data)), SHA256: digestHex(data)})
	}
	restoreSteps := []string{salvageShellQuote(gittool.Path) + " --git-dir " + salvageShellQuote(common) + " worktree add --detach -- <dir> " + salvageShellQuote(headText)}
	for _, rel := range capture.deleted {
		restoreSteps = append(restoreSteps, salvageShellQuote(gittool.Path)+" --literal-pathspecs -C <dir> rm -- "+salvageShellQuote(rel))
	}
	if len(capture.patch) != 0 {
		restoreSteps = append(restoreSteps, salvageShellQuote(gittool.Path)+" -C <dir> apply --index - < tracked.patch")
	}
	if len(manifest.Untracked) != 0 {
		restoreSteps = append(restoreSteps, "cp -R untracked/. <dir>/")
	}
	if len(manifest.Ignored) != 0 {
		restoreSteps = append(restoreSteps, "cp -R ignored/. <dir>/")
	}
	manifest.Restore += " Run from this bundle directory, replacing <dir> with a shell-quoted absolute destination:\n" + strings.Join(restoreSteps, " && ")
	encoded, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return "", capture, err
	}
	encoded = append(encoded, '\n')
	if err := writeSalvageSynced(filepath.Join(tmp, "manifest.json"), encoded, syncFile); err != nil {
		return "", capture, err
	}
	if err := verifySalvageFile(ctx, tmp, "manifest.json", digestHex(encoded), int64(len(encoded))); err != nil {
		return "", capture, err
	}
	if err := verifySalvageFile(ctx, tmp, "tracked.patch", manifest.PatchSHA256, manifest.PatchSize); err != nil {
		return "", capture, err
	}
	if len(capture.commits.commits) != 0 {
		if err := verifySalvageFile(ctx, tmp, "commits.patch", manifest.CommitsPatchSHA256, manifest.CommitsPatchSize); err != nil {
			return "", capture, err
		}
	}
	for _, f := range manifest.Untracked {
		if err := verifySalvageFile(ctx, tmp, filepath.Join("untracked", filepath.FromSlash(f.Path)), f.SHA256, f.Size); err != nil {
			return "", capture, err
		}
	}
	for _, f := range manifest.Ignored {
		if err := verifySalvageFile(ctx, tmp, filepath.Join("ignored", filepath.FromSlash(f.Path)), f.SHA256, f.Size); err != nil {
			return "", capture, err
		}
	}
	var directories []string
	if err := filepath.WalkDir(tmp, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			directories = append(directories, path)
		}
		return nil
	}); err != nil {
		return "", capture, err
	}
	// Child directory entries become durable before their parent entries.
	sort.Sort(sort.Reverse(sort.StringSlice(directories)))
	for _, dir := range directories {
		if err := syncSalvageDirectory(dir, syncFile); err != nil {
			return "", capture, err
		}
	}
	if err := ctx.Err(); err != nil {
		return "", capture, err
	}
	name := fmt.Sprintf("%s-%s-%s-%s", filepath.Base(path), shortHead(headText), now.UTC().Format("20060102T150405Z"), hex.EncodeToString(suffix))
	final := filepath.Join(root, name)
	if err := checkSalvageRoot(path, root); err != nil {
		return "", capture, err
	}
	currentRoot, err := os.Lstat(root)
	if err != nil || !os.SameFile(rootInfo, currentRoot) {
		return "", capture, errors.New("salvage root changed before publication")
	}
	currentStage, err := os.Lstat(tmp)
	if err != nil || !currentStage.IsDir() || !os.SameFile(tmpInfo, currentStage) {
		return "", capture, errors.New("salvage staging directory changed before publication")
	}
	if err := os.Rename(tmp, final); err != nil {
		return "", capture, err
	}
	if err := syncSalvageDirectory(root, syncFile); err != nil {
		// Publication may have succeeded. Keep that recovery copy and report its
		// path, but never admit source removal without durable publication.
		return final, capture, err
	}
	currentRoot, err = os.Lstat(root)
	if err != nil || !os.SameFile(rootInfo, currentRoot) {
		return final, capture, errors.New("salvage root changed during publication")
	}
	capture.rootInfo = rootInfo
	capture.bundleInfo, err = os.Lstat(final)
	if err != nil || !capture.bundleInfo.IsDir() || !os.SameFile(tmpInfo, capture.bundleInfo) {
		return final, capture, errors.New("salvage bundle changed during publication")
	}
	return final, capture, nil
}

// Reject symlink aliases of the destination and source-contained roots before
// any bundle writes. Every existing ancestor must be a real directory.
func checkSalvageRoot(candidate, root string) error {
	resolvedCandidate, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return fmt.Errorf("resolve salvage source: %w", err)
	}
	resolvedCandidate, err = filepath.Abs(resolvedCandidate)
	if err != nil {
		return fmt.Errorf("resolve absolute salvage source: %w", err)
	}
	if resolvedCandidate == root || strings.HasPrefix(root, strings.TrimSuffix(resolvedCandidate, string(filepath.Separator))+string(filepath.Separator)) {
		return errors.New("salvage root must lie outside the worktree")
	}
	for dir := root; ; dir = filepath.Dir(dir) {
		info, err := os.Lstat(dir)
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		if err == nil && !info.IsDir() {
			return errors.New("salvage root ancestors must be directories without symlinks")
		}
		if filepath.Dir(dir) == dir {
			break
		}
	}
	return nil
}

func syncSalvageDirectory(path string, syncFile func(*os.File) error) error {
	before, err := os.Lstat(path)
	if err != nil || !before.IsDir() {
		return fmt.Errorf("salvage directory is unavailable for sync: %v", err)
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_DIRECTORY, 0)
	if err != nil {
		return fmt.Errorf("open salvage directory for sync: %w", err)
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(before, opened) {
		return errors.New("salvage directory changed before sync")
	}
	if err := syncFile(f); err != nil {
		return fmt.Errorf("sync salvage directory: %w", err)
	}
	current, err := os.Lstat(path)
	if err != nil || !current.IsDir() || !os.SameFile(before, current) {
		return errors.New("salvage directory changed during sync")
	}
	return f.Close()
}

func shortHead(head string) string {
	if len(head) > 12 {
		return head[:12]
	}
	return head
}

// SalvageResult reports the bundle written before a judged removal, if any.
type SalvageResult struct {
	Bundle  string
	Removed bool
	Pin     string
	// Discarded counts disposable ignored leaves unlinked before a recovery
	// transfer; it is zero for every other outcome.
	Discarded model.IgnoredDiscardCounts
}

// RemoveLinkedJudgedSalvagingContext publishes and verifies a patch bundle,
// rechecks host gates and content. Explicitly enabled delivered trees use plain
// native removal after pinning HEAD and archiving literal artifacts. Unique or
// dirty trees move intact into registered recovery, reclaiming zero disk bytes.
func RemoveLinkedJudgedSalvagingContext(ctx context.Context, path, root string, now time.Time, opts SalvageOptions) (result SalvageResult, err error) {
	defer func() { err = removalrefusal.Wrap(removalrefusal.Unknown, err) }()
	return removeLinkedJudgedSalvagingWithSync(ctx, path, root, now, (*os.File).Sync, opts)
}

func removeLinkedJudgedSalvagingWithSync(ctx context.Context, path, root string, now time.Time, syncFile func(*os.File) error, opts SalvageOptions) (SalvageResult, error) {
	if opts.AllowDeliveredRemoval {
		proof := deliveryContext(ctx, path, opts.Remote)
		if proof.Status == SyncIndeterminate {
			return SalvageResult{}, removalrefusal.New("authority_unavailable", proof.Reason)
		}
		if proof.Status == SyncPassed {
			opts.pinMessage = proof.pinMessage()
			if err := CheckPatchPreservabilityContext(ctx, path); err != nil {
				return SalvageResult{}, err
			}
			content, err := captureLocalContent(ctx, path)
			if err != nil {
				return SalvageResult{}, err
			}
			if len(content.patch) == 0 && CompileUntrackedMatcher(opts.IgnorableUntracked).AllIgnorable(content.order) {
				if len(content.order) == 0 && opts.CaptureIgnored == nil {
					return RemoveLinkedDeliveredContext(ctx, path, opts)
				}
				artifactOpts := opts
				artifactOpts.Remote = ""
				bundle, captured, err := salvageWithSync(ctx, path, root, now, syncFile, artifactOpts)
				if err != nil {
					return SalvageResult{Bundle: bundle}, err
				}
				if len(captured.patch) != 0 || !CompileUntrackedMatcher(opts.IgnorableUntracked).AllIgnorable(captured.order) {
					return SalvageResult{Bundle: bundle}, errors.New("new unique content entered artifact capture; tree kept")
				}
				// HEAD and file bytes must still agree before any artifact is moved.
				again, err := captureLocalContent(ctx, path)
				if err != nil || !again.equal(captured) {
					return SalvageResult{Bundle: bundle}, errors.New("tree changed after artifact capture; tree kept")
				}
				pin, err := removeDelivered(archivedIgnoredContext(ctx, captured), path, opts, &captured, bundle)
				return SalvageResult{Bundle: bundle, Removed: err == nil, Pin: pin}, err
			}
		}
	}

	// Recovery moves the entire directory, including ignored payloads. Never
	// transfer disposable credentials into salvage: they are discarded in place
	// first, and without a discarder unique work stays where it is.
	discardIgnored := model.IgnoredSalvage(ctx).DiscardDisposable
	if discardIgnored && opts.DiscardIgnored == nil {
		return SalvageResult{}, removalrefusal.New("ignored_content_not_allowlisted", "ignored disposal forbids whole-tree recovery transfer; unique work kept in place")
	}

	if err := CheckPatchPreservabilityContext(ctx, path); err != nil {
		return SalvageResult{}, err
	}
	bundle, captured, err := salvageWithSync(ctx, path, root, now, syncFile, opts)
	if err != nil {
		return SalvageResult{Bundle: bundle}, fmt.Errorf("salvage before removal failed; worktree kept: %w", err)
	}
	ctx = archivedIgnoredContext(ctx, captured)
	if opts.BeforeRemove != nil {
		if err := opts.BeforeRemove(ctx, path); err != nil {
			return SalvageResult{Bundle: bundle}, fmt.Errorf("final worktree gates refused; worktree kept: %w", err)
		}
	}
	if opts.CaptureIgnored != nil {
		current, err := opts.CaptureIgnored(ctx, path)
		if err != nil || !sameIgnoredPayload(current, captured.ignored) {
			return SalvageResult{Bundle: bundle}, errors.New("ignored content changed after archival; tree kept")
		}
	}
	again, err := captureLocalContent(ctx, path)
	if err == nil && opts.Remote != "" {
		var commitsErr error
		again.commits, commitsErr = captureUniqueCommits(ctx, path, opts.Remote)
		err = commitsErr
	}
	if err != nil || !again.equal(captured) {
		return SalvageResult{Bundle: bundle}, fmt.Errorf("worktree changed after salvage to %s; worktree kept", bundle)
	}
	if err := checkSalvageRoot(path, root); err != nil {
		return SalvageResult{Bundle: bundle}, fmt.Errorf("salvage root changed after publication; worktree kept: %w", err)
	}
	currentRoot, rootErr := os.Lstat(root)
	currentBundle, bundleErr := os.Lstat(bundle)
	if rootErr != nil || bundleErr != nil || !currentRoot.IsDir() || !currentBundle.IsDir() || !os.SameFile(captured.rootInfo, currentRoot) || !os.SameFile(captured.bundleInfo, currentBundle) {
		return SalvageResult{Bundle: bundle}, errors.New("salvage publication identity changed; worktree kept")
	}
	gitDir, err := resolveGitDirContext(ctx, path)
	if err != nil {
		return SalvageResult{Bundle: bundle}, fmt.Errorf("worktree gitdir: %w", err)
	}
	common, err := commonGitDirContext(ctx, gitDir)
	if err != nil {
		return SalvageResult{Bundle: bundle}, fmt.Errorf("worktree common gitdir: %w", err)
	}
	recovery := filepath.Join(bundle, "worktree")
	if _, err := os.Lstat(recovery); !errors.Is(err, fs.ErrNotExist) {
		return SalvageResult{Bundle: bundle}, errors.New("recovery destination is not absent; worktree kept")
	}
	var discarded model.IgnoredDiscardCounts
	if discardIgnored {
		// Every gate above has passed; only ignored disposable leaves go.
		discarded, err = opts.DiscardIgnored(ctx, path)
		if err != nil {
			return SalvageResult{Bundle: bundle, Discarded: discarded}, fmt.Errorf("ignored disposal before recovery transfer refused; worktree kept: %w", err)
		}
	}
	if opts.beforeMove != nil {
		if err := opts.beforeMove(path); err != nil {
			return SalvageResult{Bundle: bundle, Discarded: discarded}, err
		}
	}
	if err := ctx.Err(); err != nil {
		return SalvageResult{Bundle: bundle, Discarded: discarded}, err
	}
	// Git refuses to move a tree with submodules. That refusal deliberately
	// stands: unlike removal, no submodule release precedes the move. The move
	// reclaims nothing and exists to keep the tree whole, including writes
	// after the final recapture; release would leave a recovery whose
	// submodules can only be refetched from remotes that may since have
	// changed. Such a tree stays where it is.
	out, err := boundedexec.Run(ctx, "", gittool.ReadEnv(), nativeRemovalTimeout(ctx), gittool.Path,
		gittool.ReadArgs("--git-dir", common, "worktree", "move", "--", path, recovery)...)
	if err != nil {
		return SalvageResult{Bundle: bundle, Discarded: discarded}, nativeRemovalFailureCode("git_worktree_move_refused", fmt.Errorf("git worktree move to retained recovery %s: %w\n%s", recovery, err, strings.TrimSpace(string(out))))
	}
	return SalvageResult{Bundle: bundle, Discarded: discarded}, nil
}

func sortedIgnored(files map[string][]byte) []string {
	keys := make([]string, 0, len(files))
	for rel := range files {
		keys = append(keys, rel)
	}
	sort.Strings(keys)
	return keys
}
func archivedIgnoredContext(ctx context.Context, capture salvageCapture) context.Context {
	if capture.ignored == nil {
		return ctx
	}
	policy := model.IgnoredSalvage(ctx)
	policy.Enabled = true
	policy.Archived = map[string]string{}
	for rel, data := range capture.ignored {
		policy.Archived[rel] = digestHex(data)
	}
	return model.WithIgnoredSalvage(ctx, policy)
}

func sameIgnoredPayload(a, b map[string][]byte) bool {
	if len(a) != len(b) {
		return false
	}
	for rel, data := range a {
		other, ok := b[rel]
		if !ok || !bytes.Equal(data, other) {
			return false
		}
	}
	return true
}

// verifyPublishedIgnoredCapture is local and read-only. It is required on every
// delivered bundle path, including ignored-only trees where archiveArtifact
// never runs. Recheck publication identity on both sides of the bounded reads.
func verifyPublishedIgnoredCapture(ctx context.Context, candidate, bundle string, captured salvageCapture) error {
	root := filepath.Dir(bundle)
	if err := checkSalvageRoot(candidate, root); err != nil {
		return fmt.Errorf("salvage root changed; tree kept: %w", err)
	}
	checkIdentity := func() error {
		rootInfo, rootErr := os.Lstat(root)
		bundleInfo, bundleErr := os.Lstat(bundle)
		if rootErr != nil || bundleErr != nil || captured.rootInfo == nil || captured.bundleInfo == nil || !rootInfo.IsDir() || !bundleInfo.IsDir() || !os.SameFile(captured.rootInfo, rootInfo) || !os.SameFile(captured.bundleInfo, bundleInfo) {
			return errors.New("salvage publication identity changed; tree kept")
		}
		return nil
	}
	if err := checkIdentity(); err != nil {
		return err
	}
	for _, rel := range sortedIgnored(captured.ignored) {
		data := captured.ignored[rel]
		if err := verifySalvageFile(ctx, bundle, filepath.Join("ignored", filepath.FromSlash(rel)), digestHex(data), int64(len(data))); err != nil {
			return fmt.Errorf("published ignored archive verification failed; tree kept: %w", err)
		}
	}
	return checkIdentity()
}

func salvageShellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}
