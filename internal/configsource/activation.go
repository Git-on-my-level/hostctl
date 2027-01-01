package configsource

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// activationJournal records an in-place checkout before it starts. If the
// process dies mid-activation (killed, timed out, disk full), the managed
// checkout is left half-written with a stale git lock. Without the journal
// that state is indistinguishable from a local edit, so every later update
// refused it and storage auto refused on the dirty config.
type activationJournal struct {
	SchemaVersion string `json:"schema_version"`
	From          string `json:"from"`
	To            string `json:"to"`
	StartedAt     string `json:"started_at"`
}

const (
	activationJournalName          = "activation.json"
	activationJournalSchemaVersion = "1.0"
)

var (
	// activationTimeout bounds the in-place checkout separately from the
	// shared update deadline: a fetch that used most of that deadline must
	// not leave the checkout too little time to finish writing files.
	activationTimeout = 2 * time.Minute
	// activationFinishTimeout bounds recording and verifying a completed
	// activation after the caller's deadline.
	activationFinishTimeout = 60 * time.Second
	// staleGitLockAge is how old a git lock must be before recovery treats it
	// as left by a killed process rather than held by a live git.
	staleGitLockAge = activationTimeout + time.Minute
)

var gitActivationExec = func(ctx context.Context, dir string, args ...string) (string, error) {
	return execGitBounded(ctx, activationTimeout, dir, args...)
}

func activationJournalPath(paths Paths) string {
	return filepath.Join(paths.Base, activationJournalName)
}

func writeActivationJournal(paths Paths, journal activationJournal) error {
	if journal.SchemaVersion == "" {
		journal.SchemaVersion = activationJournalSchemaVersion
	}
	data, err := json.MarshalIndent(journal, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(paths.Base, ".activation-")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, activationJournalPath(paths)); err != nil {
		return err
	}
	return syncDir(paths.Base)
}

func readActivationJournal(paths Paths) (activationJournal, bool, error) {
	data, err := readRegularFileBounded(activationJournalPath(paths), 4096, true)
	if errors.Is(err, fs.ErrNotExist) {
		return activationJournal{}, false, nil
	}
	if err != nil {
		return activationJournal{}, false, err
	}
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	var journal activationJournal
	if err := decoder.Decode(&journal); err != nil {
		return activationJournal{}, false, fmt.Errorf("decode activation journal: %w", err)
	}
	if journal.SchemaVersion != activationJournalSchemaVersion || !isHexCommit(journal.From) || !isHexCommit(journal.To) || journal.From == journal.To {
		return activationJournal{}, false, fmt.Errorf("activation journal is incomplete or unsupported")
	}
	return journal, true, nil
}

func clearActivationJournal(paths Paths) error {
	if err := os.Remove(activationJournalPath(paths)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("clear activation journal: %w", err)
	}
	return nil
}

func activate(ctx context.Context, paths Paths, from, to string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, name := range []string{"HEAD.lock", "index.lock"} {
		left, err := clearStaleGitLock(filepath.Join(paths.Checkout, ".git", name), time.Now())
		if err != nil {
			return err
		}
		if left {
			return fmt.Errorf("git lock %s is present and recent; leaving it for its owner", name)
		}
	}
	journal := activationJournal{
		SchemaVersion: activationJournalSchemaVersion,
		From:          from,
		To:            to,
		StartedAt:     time.Now().UTC().Format(time.RFC3339Nano),
	}
	if err := writeActivationJournal(paths, journal); err != nil {
		return fmt.Errorf("record activation journal: %w", err)
	}
	// Once files start changing, finish the checkout even if the caller's
	// deadline passes; its own bound still applies.
	actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), activationTimeout)
	defer cancel()
	if _, err := gitActivationExec(actx, paths.Checkout, "checkout", "--detach", to); err != nil {
		return err
	}
	return nil
}

// reconcileActivation completes or rolls back an activation interrupted by a
// killed process. It returns false when there is no provable interrupted
// activation so the caller still refuses ordinary local edits.
func reconcileActivation(ctx context.Context, paths Paths, state *State, status Status, now time.Time) (bool, error) {
	journal, exists, err := readActivationJournal(paths)
	if err != nil {
		return false, &Error{Code: "config_source_checkout_untrusted", Message: "config source activation journal is invalid", Refusal: true, Err: err}
	}
	if !exists {
		return recoverLegacyActivation(ctx, paths, *state, status)
	}
	if state.AppliedCommit == journal.To {
		// The state write completed; a crash before removing the journal only
		// leaves this stale record.
		if status.CheckoutCommit != nil && *status.CheckoutCommit == journal.To && status.CheckoutClean != nil && *status.CheckoutClean {
			if err := clearActivationJournal(paths); err != nil {
				return false, err
			}
			return true, nil
		}
		return false, &Error{Code: "config_source_checkout_untrusted", Message: "managed checkout does not match the recorded applied commit", Refusal: true}
	}
	if state.AppliedCommit != journal.From {
		return false, &Error{Code: "config_source_checkout_untrusted", Message: "activation journal does not match the recorded applied commit", Refusal: true}
	}
	if status.CheckoutCommit == nil {
		return false, &Error{Code: "config_source_checkout_invalid", Message: "managed checkout commit could not be verified", Refusal: true}
	}
	head := *status.CheckoutCommit
	clean := status.CheckoutClean != nil && *status.CheckoutClean
	switch {
	case head == journal.To && clean:
		// Checkout completed, state recording did not. Record the commit the
		// clean checkout now holds.
		state.AppliedCommit = journal.To
		state.AppliedAt = now.UTC().Format(time.RFC3339Nano)
		if err := WriteState(paths, *state); err != nil {
			return false, err
		}
		if err := clearActivationJournal(paths); err != nil {
			return false, err
		}
		return true, nil
	case head == journal.From && clean:
		// Killed before any file changed; discard the journal and proceed.
		if err := clearActivationJournal(paths); err != nil {
			return false, err
		}
		return true, nil
	case head == journal.From && !clean:
		ok, err := restoreInterruptedActivation(ctx, paths, journal)
		if err != nil {
			return false, err
		}
		if !ok {
			return false, nil
		}
		return true, nil
	default:
		return false, nil
	}
}

// recoverLegacyActivation recognizes the half-applied checkout left by a
// process killed before activation journals existed: HEAD is still the
// applied commit, index/worktree hold exactly a fetched reviewed commit, and
// a stale git lock remains. Any other dirt is left for a human.
func recoverLegacyActivation(ctx context.Context, paths Paths, state State, status Status) (bool, error) {
	if status.CheckoutCommit == nil || status.CheckoutClean == nil || *status.CheckoutClean {
		return false, nil
	}
	if *status.CheckoutCommit != state.AppliedCommit {
		return false, nil
	}
	stale, err := hasStaleGitLock(paths.Checkout, time.Now())
	if err != nil || !stale {
		return false, err
	}
	ref, err := inspectionReviewedRef(ctx, paths.Checkout)
	if err != nil {
		return false, err
	}
	to, exists, err := readRefCommit(ctx, paths.Checkout, ref)
	if err != nil || !exists || !isHexCommit(to) || to == state.AppliedCommit {
		return false, err
	}
	journal := activationJournal{
		SchemaVersion: activationJournalSchemaVersion,
		From:          state.AppliedCommit,
		To:            to,
	}
	return restoreInterruptedActivation(ctx, paths, journal)
}

func restoreInterruptedActivation(ctx context.Context, paths Paths, journal activationJournal) (bool, error) {
	ok, err := activationProvenanceMatches(ctx, paths.Checkout, journal)
	if err != nil || !ok {
		return false, err
	}
	for _, name := range []string{"HEAD.lock", "index.lock"} {
		left, err := clearStaleGitLock(filepath.Join(paths.Checkout, ".git", name), time.Now())
		if err != nil {
			return false, err
		}
		if left {
			return false, nil
		}
	}
	actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), activationTimeout)
	defer cancel()
	// --no-overwrite-ignore: never discard an ignored file in the way; fail
	// closed instead and leave the checkout for a human.
	if _, err := gitActivationExec(actx, paths.Checkout, "checkout", "--force", "--no-overwrite-ignore", "--detach", journal.From); err != nil {
		return false, fmt.Errorf("restore interrupted activation: %w", err)
	}
	if _, err := gitActivationExec(actx, paths.Checkout, "clean", "-f", "--", "."); err != nil {
		return false, fmt.Errorf("clean interrupted activation: %w", err)
	}
	if err := clearActivationJournal(paths); err != nil {
		return false, err
	}
	return true, nil
}

func activationProvenanceMatches(ctx context.Context, checkout string, journal activationJournal) (bool, error) {
	changed, err := gitCombined(ctx, checkout, "diff", "--name-only", "--no-renames", "-z", journal.From, journal.To)
	if err != nil {
		// To is not available locally: the dirt cannot be attributed to the
		// activation, so leave it for a human.
		return false, nil
	}
	allowed := map[string]bool{}
	for _, path := range strings.Split(changed, "\x00") {
		if path != "" {
			allowed[path] = true
		}
	}
	dirty, err := gitCombined(ctx, checkout, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--no-renames")
	if err != nil {
		return false, fmt.Errorf("list dirty paths: %w", err)
	}
	sawDirty := false
	for _, entry := range strings.Split(dirty, "\x00") {
		if len(entry) < 4 {
			continue
		}
		sawDirty = true
		path := entry[3:]
		if !allowed[path] {
			return false, nil
		}
		ok, err := activationContent(ctx, checkout, journal, path)
		if err != nil {
			return false, err
		}
		if !ok {
			return false, nil
		}
	}
	return sawDirty, nil
}

// activationContent reports whether the working-tree state of path is exactly
// the From or To tree state (including absence). Anything else, including an
// empty or truncated file, is indistinguishable from a human edit and stays
// refused.
func activationContent(ctx context.Context, checkout string, journal activationJournal, path string) (bool, error) {
	full := filepath.Join(checkout, filepath.FromSlash(path))
	info, err := os.Lstat(full)
	if errors.Is(err, fs.ErrNotExist) {
		_, fromExists, err := blobAt(ctx, checkout, journal.From, path)
		if err != nil {
			return false, err
		}
		_, toExists, err := blobAt(ctx, checkout, journal.To, path)
		if err != nil {
			return false, err
		}
		return !fromExists || !toExists, nil
	}
	if err != nil {
		return false, err
	}
	var content []byte
	switch {
	case info.Mode().IsRegular():
		content, err = os.ReadFile(full)
	case info.Mode()&fs.ModeSymlink != 0:
		var target string
		target, err = os.Readlink(full)
		content = []byte(target)
	default:
		return false, nil
	}
	if err != nil {
		return false, err
	}
	from, fromExists, err := blobAt(ctx, checkout, journal.From, path)
	if err != nil {
		return false, err
	}
	if fromExists && string(content) == from {
		return true, nil
	}
	to, toExists, err := blobAt(ctx, checkout, journal.To, path)
	if err != nil {
		return false, err
	}
	if toExists && string(content) == to {
		return true, nil
	}
	return false, nil
}

// blobAt resolves an exact path in a commit tree. A missing tree entry is
// (exists=false, nil); lookup errors and non-blob entries are errors so
// recovery never mistakes an unverified path for a deletion.
func blobAt(ctx context.Context, checkout, commit, path string) (string, bool, error) {
	out, err := gitCombined(ctx, checkout, "--literal-pathspecs", "ls-tree", "-z", "--full-tree", commit, "--", path)
	if err != nil {
		return "", false, err
	}
	for _, entry := range strings.Split(out, "\x00") {
		if entry == "" {
			continue
		}
		tab := strings.IndexByte(entry, '\t')
		if tab < 0 || entry[tab+1:] != path {
			continue
		}
		meta := strings.Fields(entry[:tab])
		if len(meta) != 3 {
			return "", false, fmt.Errorf("unexpected ls-tree entry for %s", path)
		}
		if meta[1] != "blob" {
			return "", false, fmt.Errorf("path %s is a %s, not a blob", path, meta[1])
		}
		content, err := gitCombined(ctx, checkout, "cat-file", "blob", meta[2])
		if err != nil {
			return "", false, err
		}
		return content, true, nil
	}
	return "", false, nil
}

func hasStaleGitLock(checkout string, now time.Time) (bool, error) {
	for _, name := range []string{"HEAD.lock", "index.lock"} {
		info, err := os.Lstat(filepath.Join(checkout, ".git", name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, err
		}
		if info.Mode().IsRegular() && now.Sub(info.ModTime()) >= staleGitLockAge {
			return true, nil
		}
	}
	return false, nil
}

// clearStaleGitLock removes a lock left by a killed process and reports
// whether a recent lock was left in place for its owner.
func clearStaleGitLock(path string, now time.Time) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, fmt.Errorf("git lock %s is not a regular file", filepath.Base(path))
	}
	if now.Sub(info.ModTime()) < staleGitLockAge {
		return true, nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, fmt.Errorf("remove stale git lock %s: %w", filepath.Base(path), err)
	}
	return false, nil
}
