package vcs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/Git-on-my-level/hostctl/internal/boundedexec"
	"github.com/Git-on-my-level/hostctl/internal/boundedfs"
	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
)

const (
	maxEphemeralUntrackedBytes = 16 << 20
	maxEphemeralUntrackedFiles = 1024
)

// RemoveEphemeralWorktreeContext keeps a bounded local snapshot where needed
// and removes the original without relocating it. The caller rechecks claims,
// keep markers, identity and process activity in beforeRemove after archive IO.
func RemoveEphemeralWorktreeContext(ctx context.Context, path, root string, now time.Time, beforeRemove func(context.Context, string) error) (SalvageResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var result SalvageResult
	initial, err := os.Lstat(path)
	if err != nil {
		return result, err
	}
	if linked, err := IsLinkedWorktreeContext(ctx, path); err != nil || !linked {
		return result, errors.New("linked worktree marker absent or unreadable")
	}
	registered, registryErr := IsRegisteredLinkedContext(ctx, path)
	admin, _ := AdminDirContext(ctx, path)
	if resolved, err := filepath.EvalSymlinks(admin); err == nil {
		admin = resolved
	}
	common := ""
	if admin != "" {
		common, _ = CommonGitDirContext(ctx, admin)
	}
	if registered && common == "" {
		// The worktree still exists in Git's registry. Do not treat it as an
		// orphan if we cannot address native removal.
		return result, errors.New("registered worktree repository could not be resolved")
	}

	head, headErr := salvageGit(ctx, path, "rev-parse", "--verify", "HEAD^{commit}")
	patch, patchErr, indexErr := ephemeralPatch(ctx, path, admin)
	listing, listErr := salvageGit(ctx, path, "ls-files", "-z", "--others", "--exclude-standard")
	remoteRefs, refErr := salvageGit(ctx, path, "for-each-ref", "--count=1", "--contains", "HEAD", "--format=%(refname)", "refs/remotes")
	var capturedManifest *SalvageManifest
	// Local tracking refs only decide whether to write a patch archive.
	// They are never a prerequisite for reclaim and Git never queries a remote.
	if !registered || headErr != nil || patchErr != nil || indexErr != nil || listErr != nil || refErr != nil || len(patch)+len(listing) != 0 || len(remoteRefs) == 0 {
		manifest := SalvageManifest{
			Schema: SalvageSchema, Worktree: path, Head: strings.TrimSpace(string(head)),
			CreatedAt: now.UTC().Format(time.RFC3339Nano), PatchSHA256: digestHex(patch), PatchSize: int64(len(patch)),
			Untracked: []SalvageFile{},
			Restore:   "Check out the recorded HEAD (or head_pin) in the source repository. Apply tracked.patch if nonempty, then restore the files under untracked/.",
		}
		branch, _ := salvageGit(ctx, path, "symbolic-ref", "--quiet", "--short", "HEAD")
		origin, _ := salvageGit(ctx, path, "remote", "get-url", "origin")
		manifest.Branch = strings.TrimSpace(string(branch))
		manifest.Origin = archiveOrigin(strings.TrimSpace(string(origin)))
		if headErr != nil {
			manifest.CaptureNotes = append(manifest.CaptureNotes, "HEAD unavailable")
		}
		if patchErr != nil {
			manifest.CaptureNotes = append(manifest.CaptureNotes, "tracked patch unavailable or exceeded 4 MiB")
		}
		files := strings.Split(string(listing), "\x00")
		if indexErr != nil {
			manifest.CaptureNotes = append(manifest.CaptureNotes, "some tracked index flags could not be cleared for patch capture")
		}
		if listErr != nil {
			// A broken pointer can leave a complete directory with no usable
			// Git index. Save the small local files we can still read.
			manifest.CaptureNotes = append(manifest.CaptureNotes, "Git file listing unavailable; sampled local files")
			files = nil
			walkErr := boundedfs.Walk(ctx, path, boundedfs.MaxWorktreeEntries, boundedfs.MaxDepth, func(file string, entry fs.DirEntry, err error) error {
				if err != nil || file == path {
					return err
				}
				rel, err := filepath.Rel(path, file)
				if err != nil {
					return err
				}
				if ephemeralGeneratedPath(rel) {
					if entry.IsDir() {
						return filepath.SkipDir
					}
					return nil
				}
				if entry.Type().IsRegular() {
					files = append(files, rel)
				}
				return nil
			})
			if walkErr != nil {
				manifest.CaptureNotes = append(manifest.CaptureNotes, "local file scan incomplete")
			}
		}
		var err error
		result.Bundle, result.Pin, err = writeEphemeralBundle(ctx, path, root, &manifest, patch, files)
		if err != nil {
			return result, err
		}
		capturedManifest = &manifest
	}

	// If the first registry probe was inconclusive, try once more after Git
	// has resolved the repository. A usable common dir can directly remove
	// an entry that Git still owns. Only a verified unregistered orphan may
	// use filesystem removal; an indeterminate registry probe fails closed.
	if registryErr != nil {
		if common != "" && admin != common {
			registered, registryErr = IsRegisteredLinkedContext(ctx, path)
		}
		if registryErr != nil {
			return result, fmt.Errorf("worktree registration could not be determined: %w", registryErr)
		}
	}
	if !registered {
		admin = "" // A stale pointer may name a different worktree's admin dir.
	}
	if err := beforeRemove(ctx, admin); err != nil {
		return result, err
	}
	if err := verifyEphemeralUnchanged(ctx, path, admin, head, headErr, patch, patchErr, indexErr, listing, listErr, capturedManifest); err != nil {
		return result, err
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if registered {
		out, err := boundedexec.Run(ctx, "", gittool.ReadEnv(), nativeRemovalTimeout(ctx), gittool.Path,
			gittool.ReadArgs("--git-dir", common, "worktree", "remove", "--force", "--force", "--", path)...)
		if err != nil {
			return result, nativeRemovalFailure(fmt.Errorf("git worktree remove: %w\n%s", err, strings.TrimSpace(string(out))))
		}
	} else {
		if err := boundedfs.RemoveTree(ctx, path, initial); err != nil {
			return result, nativeRemovalFailure(err)
		}
		if common != "" {
			_, _ = boundedexec.Run(ctx, "", gittool.ReadEnv(), nativeRemovalTimeout(ctx), gittool.Path,
				gittool.ReadArgs("--git-dir", common, "worktree", "prune")...)
		}
	}
	result.Removed = true
	return result, nil
}

// verifyEphemeralUnchanged re-checks captured Git state and archived untracked
// files after beforeRemove so edits made after archive capture cannot be lost.
func verifyEphemeralUnchanged(ctx context.Context, path, admin string, head []byte, headErr error, patch []byte, patchErr, indexErr error, listing []byte, listErr error, manifest *SalvageManifest) error {
	if headErr == nil && patchErr == nil && indexErr == nil && listErr == nil {
		headNow, err := salvageGit(ctx, path, "rev-parse", "--verify", "HEAD^{commit}")
		if err != nil || !bytes.Equal(headNow, head) {
			return errors.New("worktree HEAD changed after capture; refusing removal")
		}
		patchNow, pErr, iErr := ephemeralPatch(ctx, path, admin)
		if pErr != nil || iErr != nil || !bytes.Equal(patchNow, patch) {
			return errors.New("worktree tracked content changed after capture; refusing removal")
		}
		listingNow, err := salvageGit(ctx, path, "ls-files", "-z", "--others", "--exclude-standard")
		if err != nil || !bytes.Equal(listingNow, listing) {
			return errors.New("worktree untracked file list changed after capture; refusing removal")
		}
	}
	if manifest != nil {
		for _, archived := range manifest.Untracked {
			data, err := readSalvageFile(ctx, path, filepath.FromSlash(archived.Path), archived.Size+1, nil)
			if err != nil || int64(len(data)) != archived.Size || digestHex(data) != archived.SHA256 {
				return errors.New("archived untracked file changed after capture; refusing removal")
			}
		}
	}
	return nil
}

// ephemeralPatch clears hidden-file flags on a temporary index so they do
// not hide changes from the archive. The live worktree index is untouched.
func ephemeralPatch(ctx context.Context, path, admin string) (patch []byte, patchErr, indexErr error) {
	diff := []string{"diff", "--no-ext-diff", "--no-textconv", "--binary", "--ignore-submodules=none", "HEAD", "--"}
	listing, indexErr := salvageGit(ctx, path, "ls-files", "-v", "-z")
	var flagged bytes.Buffer
	if indexErr == nil {
		for _, entry := range bytes.Split(listing, []byte{0}) {
			if len(entry) < 3 || entry[1] != ' ' {
				continue
			}
			flag := entry[0]
			if flag == 'S' || flag == 's' {
				// Missing sparse-checkout files are deliberately absent.
				if _, err := os.Lstat(filepath.Join(path, string(entry[2:]))); os.IsNotExist(err) {
					continue
				}
			} else if flag < 'a' || flag > 'z' {
				continue
			}
			flagged.Write(entry[2:])
			flagged.WriteByte(0)
		}
	}
	if flagged.Len() != 0 {
		patch, indexErr = diffEphemeralIndex(ctx, path, admin, flagged.Bytes(), diff)
		if indexErr == nil {
			return patch, nil, nil
		}
	}
	patch, patchErr = salvageGit(ctx, path, diff...)
	return patch, patchErr, indexErr
}

func diffEphemeralIndex(ctx context.Context, path, admin string, flagged []byte, diff []string) ([]byte, error) {
	if !filepath.IsAbs(admin) {
		return nil, errors.New("worktree index location unavailable")
	}
	indexPath := filepath.Join(admin, "index")
	indexFD, err := syscall.Open(indexPath, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	index := os.NewFile(uintptr(indexFD), indexPath)
	defer index.Close()
	if st, err := index.Stat(); err != nil || !st.Mode().IsRegular() {
		return nil, errors.New("worktree index is not a regular file")
	}
	tmp, err := os.MkdirTemp("", "hostctl-ephemeral-index-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	target := filepath.Join(tmp, "index")
	copyFile, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	const maxIndexBytes = 16 << 20
	written, copyErr := io.Copy(copyFile, io.LimitReader(index, maxIndexBytes+1))
	closeErr := copyFile.Close()
	if copyErr != nil || closeErr != nil || written > maxIndexBytes {
		return nil, errors.New("worktree index could not be copied within the temporary byte limit")
	}
	env := append(gittool.ReadEnv(), "GIT_INDEX_FILE="+target)
	args := func(tail ...string) []string {
		return gittool.ReadArgs(append([]string{"-C", path, "-c", "core.sparseCheckout=false"}, tail...)...)
	}
	for _, flag := range []string{"--no-assume-unchanged", "--no-skip-worktree"} {
		_, err := boundedexec.RunWithInput(ctx, "", env, 20*time.Second, maxSalvageGitOutput, bytes.NewReader(flagged), gittool.Path,
			args("update-index", flag, "-z", "--stdin")...)
		if err != nil {
			return nil, err
		}
	}
	out, _, err := boundedexec.RunSeparate(ctx, "", env, 30*time.Second, maxSalvageGitOutput, gittool.Path, args(diff...)...)
	return out, err
}

func archiveOrigin(origin string) string {
	if !strings.Contains(origin, "://") {
		if user, hostPath, ok := strings.Cut(origin, "@"); ok && !strings.Contains(user, "/") && strings.Contains(hostPath, ":") {
			return hostPath
		}
		return origin
	}
	parsed, err := url.Parse(origin)
	if err != nil {
		return ""
	}
	parsed.User, parsed.RawQuery, parsed.Fragment = nil, "", ""
	return parsed.String()
}

func ephemeralGeneratedPath(path string) bool {
	for _, part := range strings.Split(filepath.ToSlash(path), "/") {
		switch part {
		case ".git", "node_modules", ".venv", "venv", ".build", "build", "target", "DerivedData", ".next", ".dart_tool", "Pods", "dist", "__pycache__":
			return true
		}
	}
	return false
}

func writeEphemeralBundle(ctx context.Context, path, root string, manifest *SalvageManifest, patch []byte, files []string) (string, string, error) {
	if err := ctx.Err(); err != nil {
		return "", "", err
	}
	if !filepath.IsAbs(root) || filepath.Clean(root) != root || root == "/" {
		return "", "", errors.New("salvage root must be a canonical absolute directory")
	}
	if err := checkSalvageRoot(path, root); err != nil {
		return "", "", err
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", "", err
	}
	stage, err := os.MkdirTemp(root, ".ephemeral-")
	if err != nil {
		return "", "", err
	}
	defer os.RemoveAll(stage)
	bundle := filepath.Join(root, strings.TrimPrefix(filepath.Base(stage), "."))
	if err := writeSynced(filepath.Join(stage, "tracked.patch"), patch); err != nil {
		return "", "", err
	}
	remaining := int64(maxEphemeralUntrackedBytes)
	omitted := 0
	for _, rel := range files {
		if err := ctx.Err(); err != nil {
			return "", "", err
		}
		if rel == "" || ephemeralGeneratedPath(rel) {
			continue
		}
		if !utf8.ValidString(rel) || !filepath.IsLocal(rel) || filepath.Clean(rel) != rel || remaining == 0 || len(manifest.Untracked) == maxEphemeralUntrackedFiles {
			omitted++
			continue
		}
		data, err := readSalvageFile(ctx, path, rel, remaining, nil)
		if err != nil {
			omitted++
			continue
		}
		dest := filepath.Join(stage, "untracked", rel)
		if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
			return "", "", err
		}
		if err := writeSynced(dest, data); err != nil {
			return "", "", err
		}
		remaining -= int64(len(data))
		manifest.Untracked = append(manifest.Untracked, SalvageFile{Path: filepath.ToSlash(rel), Size: int64(len(data)), SHA256: digestHex(data)})
	}
	if omitted > 0 {
		manifest.CaptureNotes = append(manifest.CaptureNotes, fmt.Sprintf("%d local files exceeded archive limits or could not be copied", omitted))
	}
	if manifest.Head != "" {
		pin := "refs/hostctl/reclaimed/" + filepath.Base(bundle)
		if _, err := salvageGit(ctx, path, "update-ref", "--create-reflog", pin, manifest.Head, strings.Repeat("0", len(manifest.Head))); err == nil {
			manifest.HeadPin = pin
		} else {
			manifest.CaptureNotes = append(manifest.CaptureNotes, "HEAD could not be pinned")
		}
	}
	payload, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return "", manifest.HeadPin, err
	}
	if err := writeSynced(filepath.Join(stage, "manifest.json"), payload); err != nil {
		return "", manifest.HeadPin, err
	}
	if err := writeSynced(filepath.Join(stage, RetainedRecoveryMarker), retainedRecoveryMarkerContent); err != nil {
		return "", manifest.HeadPin, err
	}
	var dirs []string
	if err := filepath.WalkDir(stage, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.IsDir() {
			dirs = append(dirs, path)
		}
		return err
	}); err != nil {
		return "", manifest.HeadPin, err
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		if err := syncSalvageDirectory(dirs[i], (*os.File).Sync); err != nil {
			return "", manifest.HeadPin, err
		}
	}
	if err := os.Rename(stage, bundle); err != nil {
		return "", manifest.HeadPin, err
	}
	for dir := root; ; dir = filepath.Dir(dir) {
		if err := syncSalvageDirectory(dir, (*os.File).Sync); err != nil {
			return bundle, manifest.HeadPin, err
		}
		if filepath.Dir(dir) == dir {
			break
		}
	}
	return bundle, manifest.HeadPin, nil
}
