package comparison

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/canonical"
)

// listingEntry is one line of a filesystem listing digest.
//
// It records mode, size, and modification time as well as the path, because the
// claim a before/after pair of these digests supports is "no path was created,
// removed, or changed", and a name-only listing cannot see the last third of
// that. Size is recorded only for regular files: a directory's st_size is an
// allocation detail that moves for reasons that are not content changes, and a
// digest that flickers is a digest nobody trusts.
type listingEntry struct {
	Path     string `json:"path"`
	Kind     string `json:"kind"`
	Mode     uint32 `json:"mode"`
	Size     int64  `json:"size"`
	Modified string `json:"modified"`
	// Error records a path the walk could not stat. It is kept in the listing
	// rather than dropped, so an unreadable subtree changes the digest instead
	// of quietly leaving the observation smaller.
	Error string `json:"error,omitempty"`
}

// Listing walks root to maxDepth and returns the deterministic listing bytes
// and their digest.
//
// maxDepth is relative to root: 0 is root itself, 1 is its immediate children.
// The walk is depth-bounded rather than unbounded because an evidence item must
// be an observation someone can repeat within the window, and a full walk of a
// scratch volume is not that.
func Listing(root string, maxDepth int) ([]byte, string, error) {
	entries := []listingEntry{}
	cleanRoot := filepath.Clean(root)
	rootDepth := strings.Count(cleanRoot, string(filepath.Separator))
	walkErr := filepath.WalkDir(cleanRoot, func(path string, dirEntry fs.DirEntry, err error) error {
		relative, relErr := filepath.Rel(cleanRoot, path)
		if relErr != nil {
			relative = path
		}
		if err != nil {
			entries = append(entries, listingEntry{Path: relative, Kind: "unreadable", Error: err.Error()})
			if dirEntry != nil && dirEntry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		depth := strings.Count(path, string(filepath.Separator)) - rootDepth
		entry := listingEntry{Path: relative, Kind: kindOf(dirEntry)}
		info, infoErr := dirEntry.Info()
		if infoErr != nil {
			entry.Error = infoErr.Error()
		} else {
			entry.Mode = uint32(info.Mode().Perm())
			entry.Modified = info.ModTime().UTC().Format(time.RFC3339)
			if info.Mode().IsRegular() {
				entry.Size = info.Size()
			}
		}
		entries = append(entries, entry)
		if dirEntry.IsDir() && depth >= maxDepth {
			return fs.SkipDir
		}
		return nil
	})
	if walkErr != nil {
		return nil, "", fmt.Errorf("walk %s: %w", root, walkErr)
	}
	data, err := canonical.Bytes(entries)
	if err != nil {
		return nil, "", fmt.Errorf("canonicalize listing of %s: %w", root, err)
	}
	return data, canonical.DigestBytes(data), nil
}

func kindOf(entry fs.DirEntry) string {
	switch {
	case entry.IsDir():
		return "dir"
	case entry.Type()&fs.ModeSymlink != 0:
		return "symlink"
	case entry.Type() == 0:
		return "file"
	default:
		return "other"
	}
}

// captureEvidence takes one evidence observation and returns the bundle item
// plus the raw bytes the digest was taken over.
//
// A capture that fails still produces an item. The bundle schema requires a
// digest on every evidence entry and at least one entry per side, so a failure
// that dropped the item would shrink the evidence set silently -- the exact
// shape of omission-reads-as-agreement this bundle exists to prevent. Instead
// the failure text is what gets digested, the description says so in capitals,
// and the returned error drives complete = false.
func (r *Recorder) captureEvidence(step EvidenceStep, at time.Time) (EvidenceItem, []byte, error) {
	item := EvidenceItem{
		Kind:        step.Kind,
		Description: step.Description,
		CapturedAt:  Stamp(at),
	}
	if step.Path != "" {
		path := step.Path
		item.Path = &path
	}
	var payload []byte
	var failure error
	switch step.Method {
	case MethodListingDigest:
		data, digest, err := Listing(step.Path, step.MaxDepth)
		if err != nil {
			failure = err
		} else {
			payload, item.Digest = data, digest
		}
	case MethodCommand:
		result := r.Run(step.Argv, timeoutOf(step.TimeoutSeconds, defaultEvidenceTimeout))
		switch {
		case result.Err != nil:
			failure = fmt.Errorf("run %s: %w", strings.Join(step.Argv, " "), result.Err)
		case result.ExitCode != 0:
			failure = fmt.Errorf("%s exited %d: %s", strings.Join(step.Argv, " "), result.ExitCode, strings.TrimSpace(string(result.Stderr)))
		default:
			payload = result.Stdout
			item.Digest = canonical.DigestBytes(payload)
		}
	default:
		failure = fmt.Errorf("unknown evidence method %q", step.Method)
	}
	if failure != nil {
		payload = []byte("CAPTURE FAILED: " + failure.Error() + "\n")
		item.Digest = canonical.DigestBytes(payload)
		item.Description = "CAPTURE FAILED (" + failure.Error() + "): " + step.Description
		return item, payload, failure
	}
	return item, payload, nil
}

// captureWindow captures every evidence item on one side of the window. It
// returns the items, the raw payloads keyed by digest, and one message per
// failure.
func (r *Recorder) captureWindow(steps []EvidenceStep, side string) ([]EvidenceItem, map[string][]byte, []string) {
	items := make([]EvidenceItem, 0, len(steps))
	payloads := map[string][]byte{}
	var failures []string
	for index, step := range steps {
		if step.Capture == EvidenceCaptureAfter && side != "after" {
			continue
		}
		item, payload, err := r.captureEvidence(step, r.now())
		items = append(items, item)
		payloads[item.Digest] = payload
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s evidence[%d] (%s) could not be captured: %v", side, index, step.Kind, err))
		}
	}
	return items, payloads, failures
}

// writeRaw writes a payload into the sidecar directory under its digest, so a
// reviewer can re-derive every digest in the bundle from bytes on disk. An
// empty RawDir disables the sidecar, which is what tests use.
func (r *Recorder) writeRaw(digest string, payload []byte) error {
	if r.RawDir == "" || digest == "" {
		return nil
	}
	if err := os.MkdirAll(r.RawDir, 0o755); err != nil {
		return err
	}
	name := strings.TrimPrefix(digest, "sha256:")
	return os.WriteFile(filepath.Join(r.RawDir, name), payload, 0o644)
}
