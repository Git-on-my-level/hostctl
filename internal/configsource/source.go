package configsource

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"

	"hostctl/internal/boundedexec"
	"hostctl/internal/contract"
	"hostctl/internal/vcs/gittool"
)

const (
	StateSchemaVersion = "1.0"
	UpdateTimeout      = 120 * time.Second
	updateLockName     = "update.lock"
	reviewedRef        = "refs/hostctl/reviewed"
	legacyReviewedRef  = "refs/remotes/origin/hostctl-reviewed"
)

type Paths struct {
	Base     string `json:"base_path"`
	Checkout string `json:"checkout_path"`
	State    string `json:"state_path"`
}

type State struct {
	SchemaVersion string `json:"schema_version"`
	Remote        string `json:"remote"`
	Ref           string `json:"ref"`
	AppliedCommit string `json:"applied_commit"`
	AppliedAt     string `json:"applied_at"`
}

type Status struct {
	Configured          bool               `json:"configured"`
	InSync              bool               `json:"in_sync"`
	State               string             `json:"state"`
	Remote              *string            `json:"remote"`
	Ref                 *string            `json:"ref"`
	AppliedCommit       *string            `json:"applied_commit"`
	AppliedAt           *string            `json:"applied_at"`
	CheckoutCommit      *string            `json:"checkout_commit"`
	CheckoutClean       *bool              `json:"checkout_clean"`
	CheckoutRefRelation string             `json:"checkout_ref_relation"`
	RemoteFreshness     string             `json:"remote_freshness"`
	BundleSHA256        *string            `json:"bundle_sha256"`
	LiveConfigSHA256    *string            `json:"live_config_sha256"`
	PrescriptionPath    *string            `json:"prescription_path"`
	HostID              *string            `json:"host_id"`
	Paths               Paths              `json:"paths"`
	Diagnostics         []string           `json:"diagnostics"`
	Warnings            []contract.Message `json:"warnings,omitempty"`
}

type Plan struct {
	Operation string   `json:"operation"`
	Remote    *string  `json:"remote"`
	Ref       *string  `json:"ref"`
	Paths     Paths    `json:"paths"`
	Actions   []string `json:"actions"`
}

type Error struct {
	Code    string
	Message string
	Refusal bool
	Err     error
}

func (e *Error) Error() string {
	if e.Err == nil {
		return e.Message
	}
	return fmt.Sprintf("%s: %v", e.Message, e.Err)
}

func DefaultPaths() (Paths, error) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return Paths{}, fmt.Errorf("resolve user home: %w", err)
	}
	var share string
	switch runtime.GOOS {
	case "darwin":
		share = filepath.Join(home, "Library", "Application Support")
	case "linux":
		share = os.Getenv("XDG_DATA_HOME")
		if share == "" {
			share = filepath.Join(home, ".local", "share")
		} else if !filepath.IsAbs(share) {
			return Paths{}, fmt.Errorf("XDG_DATA_HOME must be absolute")
		}
	default:
		return Paths{}, fmt.Errorf("no config-source data directory for %s", runtime.GOOS)
	}
	base := filepath.Join(share, "hostctl", "config-source")
	return Paths{Base: base, Checkout: filepath.Join(base, "checkout"), State: filepath.Join(base, "state.json")}, nil
}

func InitPlan(paths Paths, remote, ref string) Plan {
	return Plan{Operation: "init", Remote: &remote, Ref: &ref, Paths: paths, Actions: []string{
		"create the config-source cache directory",
		"initialize a new managed checkout and fetch only the reviewed ref into a private namespace",
		"resolve the reviewed ref and detach the checkout at that commit",
		"record the applied commit atomically",
	}}
}

func UpdatePlan(paths Paths, state State) Plan {
	return Plan{Operation: "update", Remote: &state.Remote, Ref: &state.Ref, Paths: paths, Actions: []string{
		"verify the managed checkout is clean",
		"migrate a legacy reviewed marker only if it matches the recorded applied commit, then fetch only the reviewed ref into a private namespace",
		"refuse unless the fetched commit fast-forwards the checkout",
		"detach the checkout at the fetched commit",
		"record the applied commit atomically",
		"record the closed last-attempt receipt atomically",
	}}
}

func Init(paths Paths, remote, ref string, now time.Time) (Status, error) {
	if remote == "" || ref == "" {
		return Status{}, &Error{Code: "config_source_arguments_invalid", Message: "remote and ref must be non-empty", Refusal: true}
	}
	if !validRef(ref) {
		return Status{}, &Error{Code: "config_source_ref_invalid", Message: "ref is not a valid Git ref name", Refusal: true}
	}
	if existing, err := ReadState(paths); err == nil {
		status := Inspect(paths, nil)
		if existing.Remote == remote && existing.Ref == ref && status.State == "ready" && status.InSync {
			return status, nil
		}
		return Status{}, &Error{Code: "config_source_already_configured", Message: "a different or unhealthy config source is already configured", Refusal: true}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return Status{}, err
	}
	if _, err := os.Lstat(paths.Checkout); err == nil {
		return Status{}, &Error{Code: "config_source_checkout_exists", Message: "checkout exists without valid source state; refusing to adopt or overwrite it", Refusal: true}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return Status{}, err
	}
	if err := os.MkdirAll(paths.Base, 0o700); err != nil {
		return Status{}, fmt.Errorf("create config source cache: %w", err)
	}
	release, err := acquireUpdateLock(paths)
	if err != nil {
		return Status{}, err
	}
	defer release()
	if _, err := os.Lstat(paths.Checkout); err == nil {
		return Status{}, &Error{Code: "config_source_checkout_exists", Message: "checkout exists without valid source state; refusing to adopt or overwrite it", Refusal: true}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return Status{}, err
	}
	tmp, err := os.MkdirTemp(paths.Base, ".checkout-")
	if err != nil {
		return Status{}, fmt.Errorf("create staged checkout: %w", err)
	}
	defer os.RemoveAll(tmp)
	if err := runGit(context.Background(), "", "init", "--", tmp); err != nil {
		return Status{}, fmt.Errorf("initialize config source: %w", err)
	}
	if err := runGit(context.Background(), tmp, "remote", "add", "--", "origin", remote); err != nil {
		return Status{}, fmt.Errorf("configure config source remote: %w", err)
	}
	commit, err := fetchRef(context.Background(), tmp, ref)
	if err != nil {
		return Status{}, err
	}
	if err := runGit(context.Background(), tmp, "checkout", "--detach", commit); err != nil {
		return Status{}, fmt.Errorf("checkout reviewed ref: %w", err)
	}
	if err := os.Rename(tmp, paths.Checkout); err != nil {
		return Status{}, fmt.Errorf("activate staged checkout: %w", err)
	}
	state := State{SchemaVersion: StateSchemaVersion, Remote: remote, Ref: ref, AppliedCommit: commit, AppliedAt: now.UTC().Format(time.RFC3339Nano)}
	if err := WriteState(paths, state); err != nil {
		return Status{}, err
	}
	return Inspect(paths, nil), nil
}

func Update(paths Paths, now time.Time) (Status, error) {
	return UpdateContext(context.Background(), paths, now)
}

func UpdateContext(ctx context.Context, paths Paths, now time.Time) (Status, error) {
	elapsedStart := time.Now()
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, UpdateTimeout)
	defer cancel()
	if _, err := readStateContext(ctx, paths); err != nil {
		return Status{}, updateTimeout(err)
	}
	release, err := acquireUpdateLock(paths)
	if err != nil {
		return Status{}, err
	}
	defer release()
	startedAt := now.UTC().Format(time.RFC3339Nano)
	status, err := updateHeld(ctx, paths, now)
	if recErr := writeClosedAttempt(paths, startedAt, now.Add(time.Since(elapsedStart)), status, err); recErr != nil {
		return Status{}, &Error{Code: "config_source_receipt_write_failed", Message: "config source last-attempt receipt could not be written", Err: recErr}
	}
	return status, err
}

func updateHeld(ctx context.Context, paths Paths, now time.Time) (Status, error) {
	state, err := readStateContext(ctx, paths)
	if err != nil {
		return Status{}, updateTimeout(err)
	}
	status := InspectContext(ctx, paths, nil)
	if err := updateTimeout(ctx.Err()); err != nil {
		return Status{}, err
	}
	if status.CheckoutClean == nil || !*status.CheckoutClean {
		recovered, err := recoverInterruptedActivation(ctx, paths, status.CheckoutCommit)
		if err != nil {
			return Status{}, updateTimeout(err)
		}
		if !recovered {
			return Status{}, &Error{Code: "config_source_checkout_dirty", Message: "managed checkout is dirty; inspect and restore it instead of clobbering local edits", Refusal: true}
		}
		status = InspectContext(ctx, paths, nil)
		if err := updateTimeout(ctx.Err()); err != nil {
			return Status{}, err
		}
		if status.CheckoutClean == nil || !*status.CheckoutClean {
			return Status{}, &Error{Code: "config_source_checkout_dirty", Message: "managed checkout is still dirty after recovering an interrupted activation", Refusal: true}
		}
	} else if err := clearActivationJournal(paths); err != nil {
		return Status{}, err
	}
	if status.CheckoutCommit == nil {
		return Status{}, &Error{Code: "config_source_checkout_invalid", Message: "managed checkout commit could not be verified", Refusal: true}
	}
	if status.State != "ready" || (status.CheckoutRefRelation != "equal" && status.CheckoutRefRelation != "behind_reviewed_ref") {
		return Status{}, &Error{Code: "config_source_checkout_untrusted", Message: "managed checkout provenance is not safe to update", Refusal: true}
	}
	if err := migrateReviewedRef(ctx, paths.Checkout, state); err != nil {
		return Status{}, updateTimeout(err)
	}
	commit, err := fetchRef(ctx, paths.Checkout, state.Ref)
	if err != nil {
		return Status{}, updateTimeout(err)
	}
	if err := runGit(ctx, paths.Checkout, "merge-base", "--is-ancestor", *status.CheckoutCommit, commit); err != nil {
		if timed := updateTimeout(err); timed != err {
			return Status{}, timed
		}
		return Status{}, &Error{Code: "config_source_non_fast_forward", Message: "reviewed ref does not fast-forward the managed checkout", Refusal: true, Err: err}
	}
	if commit != *status.CheckoutCommit {
		if err := activate(ctx, paths, *status.CheckoutCommit, commit); err != nil {
			return Status{}, updateTimeout(fmt.Errorf("activate fetched commit: %w", err))
		}
		// The checkout now holds the new commit. Record and verify it even if
		// the caller's deadline passed meanwhile; otherwise the next update
		// finds a clean checkout that state never applied and refuses it.
		fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), activationFinishTimeout)
		defer cancel()
		ctx = fctx
	}
	if err := updateTimeout(ctx.Err()); err != nil {
		return Status{}, err
	}
	state.AppliedCommit = commit
	state.AppliedAt = now.UTC().Format(time.RFC3339Nano)
	if err := WriteState(paths, state); err != nil {
		return Status{}, err
	}
	result := InspectContext(ctx, paths, nil)
	if err := updateTimeout(ctx.Err()); err != nil {
		return Status{}, err
	}
	if result.State != "ready" || !result.InSync || result.CheckoutCommit == nil || *result.CheckoutCommit != commit {
		return Status{}, &Error{Code: "config_source_checkout_untrusted", Message: "updated checkout did not pass final provenance verification", Refusal: true}
	}
	return result, nil
}

// activationJournal records an in-place checkout before it starts. If the
// checkout dies mid-write (killed, timed out, disk full) the managed checkout
// is left half-written with a stale index.lock. Without the journal that state
// is indistinguishable from a local edit, so every later update refused it and
// storage auto refused on the dirty config: on m5-mbp that blocked all reclaim
// for 13 hours while the disk filled (2026-11-14 21:30Z).
type activationJournal struct {
	From      string `json:"from"`
	To        string `json:"to"`
	StartedAt string `json:"started_at"`
}

const activationJournalName = "activation.json"

// activationTimeout bounds the in-place checkout separately from the shared
// update deadline: a fetch that used most of that deadline must not leave the
// checkout too little time to finish writing files.
var activationTimeout = 5 * time.Minute

// activationFinishTimeout bounds recording and verifying a completed
// activation after the caller's deadline.
var activationFinishTimeout = 60 * time.Second

func activationJournalPath(paths Paths) string {
	return filepath.Join(paths.Base, activationJournalName)
}

func activate(ctx context.Context, paths Paths, from, to string) error {
	data, err := json.Marshal(activationJournal{From: from, To: to, StartedAt: time.Now().UTC().Format(time.RFC3339Nano)})
	if err != nil {
		return err
	}
	if err := writeFileAtomic(paths.Base, activationJournalPath(paths), append(data, '\n')); err != nil {
		return fmt.Errorf("record activation journal: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Once files start changing, finish the checkout even if the caller's
	// deadline passes; its own bound still applies.
	actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), activationTimeout)
	defer cancel()
	if _, err := gitActivationExec(actx, paths.Checkout, "checkout", "--detach", to); err != nil {
		return err
	}
	return clearActivationJournal(paths)
}

func clearActivationJournal(paths Paths) error {
	if err := os.Remove(activationJournalPath(paths)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("clear activation journal: %w", err)
	}
	return nil
}

// recoverInterruptedActivation restores the checkout to the journal's From
// commit when, and only when, the dirt is exactly what an interrupted
// From->To checkout could have written: HEAD is still From and every dirty
// path changes between From and To. Any other dirt is treated as a local edit
// and left for a human (returns false).
func recoverInterruptedActivation(ctx context.Context, paths Paths, head *string) (bool, error) {
	raw, err := os.ReadFile(activationJournalPath(paths))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read activation journal: %w", err)
	}
	var journal activationJournal
	if err := json.Unmarshal(raw, &journal); err != nil || journal.From == "" || journal.To == "" {
		return false, nil
	}
	if head == nil || *head != journal.From {
		return false, nil
	}
	changed, err := gitCombined(ctx, paths.Checkout, "diff", "--name-only", "--no-renames", "-z", journal.From, journal.To)
	if err != nil {
		// To is not available locally: the dirt cannot be attributed to the
		// activation, so leave it for a human as before.
		return false, nil
	}
	allowed := map[string]bool{}
	for _, p := range strings.Split(changed, "\x00") {
		if p != "" {
			allowed[p] = true
		}
	}
	dirty, err := gitCombined(ctx, paths.Checkout, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--no-renames")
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
		// The path is one the checkout changes, but a person may have edited
		// it since. Accept only content the interrupted checkout itself could
		// have left: absent, the From blob, or a prefix of the To blob (git
		// writes a file front to back, so a killed write leaves a prefix).
		ok, err := activationContent(ctx, paths.Checkout, journal, path)
		if err != nil || !ok {
			return false, nil
		}
	}
	if !sawDirty {
		return false, nil
	}
	// The update lock only serializes hostctl. Another git process may own
	// index.lock, so remove it only once it is older than any activation
	// could run; a fresher lock leaves the checkout for the next attempt.
	lock := filepath.Join(paths.Checkout, ".git", "index.lock")
	if info, err := os.Lstat(lock); err == nil {
		if time.Since(info.ModTime()) < staleIndexLockAge {
			return false, nil
		}
		if err := os.Remove(lock); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return false, fmt.Errorf("remove stale index lock: %w", err)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return false, fmt.Errorf("inspect index lock: %w", err)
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

// staleIndexLockAge is how old index.lock must be before recovery treats it
// as left by a killed process rather than held by a live one.
var staleIndexLockAge = activationTimeout + time.Minute

// activationContent reports whether the working-tree state of path is one an
// interrupted From->To checkout could have produced.
func activationContent(ctx context.Context, checkout string, journal activationJournal, path string) (bool, error) {
	full := filepath.Join(checkout, filepath.FromSlash(path))
	info, err := os.Lstat(full)
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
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
	from, fromOK := blobAt(ctx, checkout, journal.From, path)
	if fromOK && string(content) == from {
		return true, nil
	}
	to, toOK := blobAt(ctx, checkout, journal.To, path)
	return toOK && strings.HasPrefix(to, string(content)), nil
}

func blobAt(ctx context.Context, checkout, commit, path string) (string, bool) {
	out, err := gitCombined(ctx, checkout, "cat-file", "blob", commit+":"+path)
	if err != nil {
		return "", false
	}
	return out, true
}

func writeFileAtomic(dir, dest string, data []byte) error {
	tmp, err := os.CreateTemp(dir, ".activation-")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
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
	return os.Rename(name, dest)
}

func Inspect(paths Paths, liveHostID *string) Status {
	return InspectContext(context.Background(), paths, liveHostID)
}

func InspectContext(ctx context.Context, paths Paths, liveHostID *string) Status {
	result := Status{State: "absent", RemoteFreshness: "unknown", CheckoutRefRelation: "unknown", Paths: paths, Diagnostics: []string{}}
	state, err := readStateContext(ctx, paths)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			result.Configured = true
			result.State = "malformed"
			var pathErr *fs.PathError
			var inspectErr *inspectionError
			if errors.As(err, &pathErr) || errors.As(err, &inspectErr) || ctx.Err() != nil {
				result.State = "unavailable"
			}
			result.Diagnostics = append(result.Diagnostics, err.Error())
		}
		return result
	}
	result.Configured = true
	result.Remote, result.Ref, result.AppliedCommit, result.AppliedAt = ptr(state.Remote), ptr(state.Ref), ptr(state.AppliedCommit), ptr(state.AppliedAt)
	clean, commit, err := gitIdentity(ctx, paths.Checkout)
	result.CheckoutClean, result.CheckoutCommit = clean, commit
	if err != nil {
		result.State = "unavailable"
		result.Diagnostics = append(result.Diagnostics, err.Error())
		return result
	}
	origin, err := gitOutput(ctx, paths.Checkout, "remote", "get-url", "origin")
	if err != nil {
		result.State = "unavailable"
		result.Diagnostics = append(result.Diagnostics, "could not inspect managed checkout origin: "+err.Error())
		return result
	}
	if origin != state.Remote {
		result.State = "malformed"
		result.Diagnostics = append(result.Diagnostics, "managed checkout origin does not match recorded remote")
		return result
	}
	legacy, _, err := readRefCommit(ctx, paths.Checkout, legacyReviewedRef)
	if err == nil {
		result.Warnings, err = checkoutWarnings(ctx, paths.Checkout, legacy != "")
	}
	if err != nil {
		result.State = "unavailable"
		result.Diagnostics = append(result.Diagnostics, "could not inspect managed checkout shared-ref hazards: "+err.Error())
		return result
	}
	ref, err := inspectionReviewedRef(ctx, paths.Checkout)
	if err != nil {
		result.State = "unavailable"
		result.Diagnostics = append(result.Diagnostics, "could not inspect managed checkout reviewed ref: "+err.Error())
		return result
	}
	if ref == legacyReviewedRef && legacy != state.AppliedCommit {
		result.Diagnostics = append(result.Diagnostics, "legacy reviewed ref differs from the recorded applied commit; refusing migration")
	}
	result.CheckoutRefRelation = refRelation(ctx, paths.Checkout, *commit, ref)
	if result.CheckoutRefRelation == "unknown" {
		result.State = "unavailable"
		result.Diagnostics = append(result.Diagnostics, "could not inspect managed checkout reviewed-ref relation")
		return result
	}
	if !*clean {
		result.State = "dirty"
		result.Diagnostics = append(result.Diagnostics, "managed checkout has uncommitted or untracked content")
	} else if *commit != state.AppliedCommit {
		result.State = "unapplied_checkout"
		result.Diagnostics = append(result.Diagnostics, "checkout commit differs from the recorded applied commit")
	} else {
		result.State = "ready"
		result.InSync = result.CheckoutRefRelation == "equal"
		if !result.InSync {
			result.Diagnostics = append(result.Diagnostics, "checkout differs from the last explicitly fetched reviewed ref")
		}
	}
	if liveHostID != nil {
		result.HostID = ptr(*liveHostID)
		matches, matchErr := PrescriptionMatches(paths.Checkout, *liveHostID)
		if matchErr != nil {
			result.Diagnostics = append(result.Diagnostics, matchErr.Error())
			result.State, result.InSync = "malformed", false
			var pathErr *fs.PathError
			if errors.As(matchErr, &pathErr) {
				result.State = "unavailable"
			}
		} else if len(matches) == 1 {
			result.PrescriptionPath = ptr(matches[0])
			digest, digestErr := fileSHA256(matches[0])
			if digestErr != nil {
				result.Diagnostics = append(result.Diagnostics, digestErr.Error())
				result.State, result.InSync = "unavailable", false
			} else {
				result.BundleSHA256, result.LiveConfigSHA256 = ptr(digest), ptr(digest)
			}
		} else if len(matches) == 0 {
			result.Diagnostics = append(result.Diagnostics, fmt.Sprintf("no prescription matches host id %s", *liveHostID))
		} else {
			result.Diagnostics = append(result.Diagnostics, fmt.Sprintf("multiple prescriptions match host id %s", *liveHostID))
			result.State, result.InSync = "malformed", false
		}
	}
	return result
}

// HostRoot maps either a host manifest or a class prescription to its host root.
func HostRoot(path string) string {
	if filepath.Base(path) == "host.json" {
		return filepath.Dir(path)
	}
	return filepath.Dir(filepath.Dir(path))
}

func PrescriptionMatches(checkout, hostID string) ([]string, error) {
	patterns := []string{"host.json", "storage/ephemeral.json", "storage/ephemeral.yaml", "storage/ephemeral.yml", "secrets/secrets.json", "packages/packages.json", "managed-files/managed-files.json", "services/services.json", "workspace/workspace.json"}
	hosts, err := os.ReadDir(filepath.Join(checkout, "hosts"))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return []string{}, nil
		}
		return nil, err
	}
	var hostDirs []string
	for _, host := range hosts {
		path := filepath.Join(checkout, "hosts", host.Name())
		info, err := os.Stat(path)
		if err != nil {
			return nil, err
		}
		if info.IsDir() {
			hostDirs = append(hostDirs, path)
		}
	}
	roots := map[string]string{}
	identities := map[string]string{}
	for _, relative := range patterns {
		var paths []string
		for _, hostDir := range hostDirs {
			path := filepath.Join(hostDir, relative)
			if _, err := os.Stat(path); err == nil {
				paths = append(paths, path)
			} else if !errors.Is(err, fs.ErrNotExist) {
				return nil, err
			}
		}
		for _, path := range paths {
			data, err := os.ReadFile(path)
			if err != nil {
				return nil, err
			}
			var id string
			if strings.HasPrefix(strings.TrimSpace(string(data)), "{") {
				id, err = jsonHostID(data)
				if err != nil {
					return nil, fmt.Errorf("read host_id from %s: %w", path, err)
				}
			} else {
				seen := false
				for _, line := range strings.Split(string(data), "\n") {
					parts := strings.SplitN(line, ":", 2)
					if len(parts) == 2 && strings.TrimSpace(parts[0]) == "host_id" {
						if seen {
							return nil, fmt.Errorf("duplicate host_id in %s", path)
						}
						seen = true
						id = strings.Trim(strings.TrimSpace(parts[1]), "\"'")
					}
				}
			}
			root := HostRoot(path)
			if previous, ok := identities[root]; ok && previous != id {
				return nil, fmt.Errorf("conflicting host identities under %s", root)
			}
			identities[root] = id
			if id == hostID {
				if _, ok := roots[root]; !ok {
					roots[root] = path
				}
			}
		}
	}
	matches := []string{}
	for _, path := range roots {
		matches = append(matches, path)
	}
	sort.Strings(matches)
	return matches, nil
}

// inspectionError distinguishes a failed observation from invalid decoded data.
type inspectionError struct{ error }

func (e *inspectionError) Unwrap() error { return e.error }

func ReadState(paths Paths) (State, error) {
	return readStateContext(context.Background(), paths)
}

func readStateContext(ctx context.Context, paths Paths) (State, error) {
	if err := ctx.Err(); err != nil {
		return State{}, err
	}
	data, err := os.ReadFile(paths.State)
	if err != nil {
		return State{}, err
	}
	var state State
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&state); err != nil {
		return State{}, fmt.Errorf("decode config source state: %w", err)
	}
	if state.SchemaVersion != StateSchemaVersion || state.Remote == "" || state.Ref == "" || state.AppliedCommit == "" || state.AppliedAt == "" {
		return State{}, fmt.Errorf("config source state is incomplete or unsupported")
	}
	if state.Ref == "" || strings.HasPrefix(state.Ref, "-") {
		return State{}, fmt.Errorf("config source ref is invalid")
	}
	if err := runGit(ctx, "", "check-ref-format", "--allow-onelevel", state.Ref); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			return State{}, fmt.Errorf("config source ref is invalid")
		}
		return State{}, &inspectionError{err}
	}
	if !isHexCommit(state.AppliedCommit) {
		return State{}, fmt.Errorf("config source applied commit is invalid")
	}
	appliedAt, err := time.Parse(time.RFC3339Nano, state.AppliedAt)
	if err != nil || appliedAt.Location() != time.UTC {
		return State{}, fmt.Errorf("config source applied time is not UTC RFC 3339")
	}
	return state, nil
}

func validRef(ref string) bool { return validRefContext(context.Background(), ref) }

func validRefContext(ctx context.Context, ref string) bool {
	return ref != "" && !strings.HasPrefix(ref, "-") && runGit(ctx, "", "check-ref-format", "--allow-onelevel", ref) == nil
}

func isHexCommit(value string) bool {
	if len(value) != 40 && len(value) != 64 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func jsonHostID(data []byte) (string, error) {
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return "", fmt.Errorf("top level must be an object")
	}
	hostID := ""
	seen := false
	for decoder.More() {
		keyToken, err := decoder.Token()
		if err != nil {
			return "", err
		}
		key, ok := keyToken.(string)
		if !ok {
			return "", fmt.Errorf("object key is not a string")
		}
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			return "", err
		}
		if key == "host_id" {
			if seen {
				return "", fmt.Errorf("duplicate host_id")
			}
			seen = true
			if err := json.Unmarshal(raw, &hostID); err != nil {
				return "", fmt.Errorf("host_id must be a string")
			}
		}
	}
	if _, err := decoder.Token(); err != nil {
		return "", err
	}
	return hostID, nil
}

func WriteState(paths Paths, state State) error {
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(paths.Base, ".state-")
	if err != nil {
		return fmt.Errorf("stage config source state: %w", err)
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
	if err := os.Rename(name, paths.State); err != nil {
		return fmt.Errorf("activate config source state: %w", err)
	}
	return nil
}

func fetchRef(ctx context.Context, checkout, ref string) (string, error) {
	// An empty refmap suppresses remote.origin.fetch, including opportunistic
	// remote-tracking updates. Resolve the explicit destination, not FETCH_HEAD.
	// --no-prune overrides a host's fetch.prune/remote.origin.prune, which would
	// otherwise delete this explicit destination ref during the same fetch.
	if err := runGit(ctx, checkout, "fetch", "--no-tags", "--no-prune", "--refmap=", "origin", "+"+ref+":"+reviewedRef); err != nil {
		return "", fmt.Errorf("fetch reviewed ref %q: %w", ref, err)
	}
	commit, err := gitOutput(ctx, checkout, "rev-parse", "--verify", reviewedRef+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("resolve reviewed ref %q: %w", ref, err)
	}
	// Preserve the marker's commit identity when the enrolled ref is an
	// annotated tag, whose fetched object is a tag rather than a commit.
	if err := runGit(ctx, checkout, "update-ref", reviewedRef, commit); err != nil {
		return "", fmt.Errorf("record fetched reviewed ref: %w", err)
	}
	return commit, nil
}

// readRefCommit distinguishes an absent ref (exit 1) from a failed observation.
// A broken ref or a non-commit target never permits legacy fallback.
func readRefCommit(ctx context.Context, checkout, ref string) (string, bool, error) {
	if err := runGit(ctx, checkout, "show-ref", "--verify", "--quiet", ref); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			return "", false, nil
		}
		return "", false, err
	}
	commit, err := gitOutput(ctx, checkout, "rev-parse", "--verify", ref+"^{commit}")
	return commit, true, err
}

// Inspection never writes refs. The legacy value remains comparison evidence;
// it only satisfies readiness when HEAD, applied state and that value agree.
func inspectionReviewedRef(ctx context.Context, checkout string) (string, error) {
	_, exists, err := readRefCommit(ctx, checkout, reviewedRef)
	if err != nil || exists {
		return reviewedRef, err
	}
	return legacyReviewedRef, nil
}

// Called only under the update lock and before any network operation. Publish
// with compare-and-swap so an external writer cannot be silently overwritten.
// Keep the legacy ref: it may now be an ordinary remote-tracking branch.
func migrateReviewedRef(ctx context.Context, checkout string, state State) error {
	_, exists, err := readRefCommit(ctx, checkout, reviewedRef)
	if err != nil {
		return err
	}
	if exists {
		return nil
	}
	legacy, exists, err := readRefCommit(ctx, checkout, legacyReviewedRef)
	if err != nil {
		return err
	}
	if !exists || legacy != state.AppliedCommit {
		return &Error{Code: "config_source_checkout_untrusted", Message: "legacy reviewed ref does not match the recorded applied commit; refusing migration", Refusal: true}
	}
	if err := runGit(ctx, checkout, "update-ref", reviewedRef, legacy, ""); err != nil {
		return fmt.Errorf("migrate verified reviewed ref: %w", err)
	}
	return nil
}

func checkoutWarnings(ctx context.Context, checkout string, legacyPresent bool) ([]contract.Message, error) {
	warnings := []contract.Message{}
	if legacyPresent {
		warnings = append(warnings, contract.Warn("config_source_reserved_ref_collision", "cached origin/hostctl-reviewed occupies the reserved legacy marker name; it may be a legacy marker or a colliding remote branch, whose presence is not verified without a fetch", map[string]any{"ref": legacyReviewedRef}))
	}
	// NUL framing keeps paths containing newlines from fabricating records.
	out, err := gitOutput(ctx, checkout, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return warnings, err
	}
	count := 0
	for _, field := range strings.Split(out, "\x00") {
		if strings.HasPrefix(field, "worktree ") {
			count++
		}
	}
	if count == 0 {
		return warnings, fmt.Errorf("git worktree list returned no checkout records")
	}
	if count > 1 {
		warnings = append(warnings, contract.Warn("config_source_linked_worktrees", "managed checkout has linked worktrees sharing refs; other agents' fetches can mutate shared refs; use a separate clone for development", map[string]any{"worktree_count": count}))
	}
	return warnings, nil
}

func gitIdentity(ctx context.Context, checkout string) (*bool, *string, error) {
	status, err := gitOutput(ctx, checkout, "status", "--porcelain=v1", "--untracked-files=all")
	if err != nil {
		return nil, nil, fmt.Errorf("read checkout cleanliness: %w", err)
	}
	clean := status == ""
	commit, err := gitOutput(ctx, checkout, "rev-parse", "HEAD")
	if err != nil {
		return &clean, nil, fmt.Errorf("read checkout commit: %w", err)
	}
	return &clean, &commit, nil
}

func refRelation(ctx context.Context, checkout, commit, ref string) string {
	refCommit, err := gitOutput(ctx, checkout, "rev-parse", "--verify", ref+"^{commit}")
	if err != nil {
		return "unknown"
	}
	if commit == refCommit {
		return "equal"
	}
	if err := runGit(ctx, checkout, "merge-base", "--is-ancestor", commit, refCommit); err == nil {
		return "behind_reviewed_ref"
	} else if !isNegativeAncestry(err) {
		return "unknown"
	}
	if err := runGit(ctx, checkout, "merge-base", "--is-ancestor", refCommit, commit); err == nil {
		return "ahead_of_reviewed_ref"
	} else if !isNegativeAncestry(err) {
		return "unknown"
	}
	return "diverged"
}

func isNegativeAncestry(err error) bool {
	var exitErr *exec.ExitError
	return errors.As(err, &exitErr) && exitErr.ExitCode() == 1
}

func runGit(ctx context.Context, dir string, args ...string) error {
	_, err := gitCombined(ctx, dir, args...)
	return err
}

func gitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := gitCombined(ctx, dir, args...)
	return strings.TrimSpace(out), err
}

var gitExec = execGit

func gitCombined(ctx context.Context, dir string, args ...string) (string, error) {
	return gitExec(ctx, dir, args...)
}

func execGit(ctx context.Context, dir string, args ...string) (string, error) {
	return execGitBounded(ctx, 30*time.Second, dir, args...)
}

// gitActivationExec runs the in-place checkout with the activation bound
// instead of the 30s probe bound. A test seam like gitExec.
var gitActivationExec = func(ctx context.Context, dir string, args ...string) (string, error) {
	return execGitBounded(ctx, activationTimeout, dir, args...)
}

func execGitBounded(ctx context.Context, bound time.Duration, dir string, args ...string) (string, error) {
	base := []string{"--no-optional-locks", "-c", "core.fsmonitor=false", "-c", "core.untrackedCache=false", "-c", "gc.auto=0", "-c", "maintenance.auto=false"}
	if dir != "" {
		base = append(base, "-C", dir)
	}
	out, err := boundedexec.Run(ctx, "", append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0"), bound, gittool.Path, append(base, args...)...)
	if err != nil {
		return string(out), fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

func acquireUpdateLock(paths Paths) (func() error, error) {
	if paths.Base == "" {
		return nil, fmt.Errorf("config source base path is empty")
	}
	if err := os.MkdirAll(paths.Base, 0o700); err != nil {
		return nil, fmt.Errorf("create config source cache: %w", err)
	}
	path := filepath.Join(paths.Base, updateLockName)
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_CREAT|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open config source update lock: %w", err)
	}
	file := os.NewFile(uintptr(fd), path)
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, fmt.Errorf("stat config source update lock: %w", err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 || !ok || int(st.Uid) != os.Geteuid() {
		file.Close()
		return nil, fmt.Errorf("config source update lock is not an owner-only regular file")
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, &Error{Code: "config_source_update_in_progress", Message: "another config source update holds the overlap lock", Refusal: true, Err: err}
		}
		return nil, fmt.Errorf("lock config source update: %w", err)
	}
	return func() error {
		unlockErr := syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
		closeErr := file.Close()
		if unlockErr != nil {
			return unlockErr
		}
		return closeErr
	}, nil
}

func updateTimeout(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return &Error{Code: "config_source_update_timeout", Message: "config source update exceeded its deadline", Err: err}
	}
	return err
}

func fileSHA256(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

func ptr[T any](value T) *T { return &value }
