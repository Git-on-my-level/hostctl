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
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"hostctl/internal/boundedexec"
)

const StateSchemaVersion = "1.0"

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
	Configured          bool     `json:"configured"`
	InSync              bool     `json:"in_sync"`
	State               string   `json:"state"`
	Remote              *string  `json:"remote"`
	Ref                 *string  `json:"ref"`
	AppliedCommit       *string  `json:"applied_commit"`
	CheckoutCommit      *string  `json:"checkout_commit"`
	CheckoutClean       *bool    `json:"checkout_clean"`
	CheckoutRefRelation string   `json:"checkout_ref_relation"`
	RemoteFreshness     string   `json:"remote_freshness"`
	BundleSHA256        *string  `json:"bundle_sha256"`
	LiveConfigSHA256    *string  `json:"live_config_sha256"`
	PrescriptionPath    *string  `json:"prescription_path"`
	HostID              *string  `json:"host_id"`
	Paths               Paths    `json:"paths"`
	Diagnostics         []string `json:"diagnostics"`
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
		"clone the remote into a new managed checkout",
		"resolve the reviewed ref and detach the checkout at that commit",
		"record the applied commit atomically",
	}}
}

func UpdatePlan(paths Paths, state State) Plan {
	return Plan{Operation: "update", Remote: &state.Remote, Ref: &state.Ref, Paths: paths, Actions: []string{
		"verify the managed checkout is clean",
		"fetch the reviewed ref explicitly",
		"refuse unless the fetched commit fast-forwards the checkout",
		"detach the checkout at the fetched commit",
		"record the applied commit atomically",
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
	tmp, err := os.MkdirTemp(paths.Base, ".checkout-")
	if err != nil {
		return Status{}, fmt.Errorf("create staged checkout: %w", err)
	}
	defer os.RemoveAll(tmp)
	if err := runGit("", "clone", "--no-checkout", "--origin", "origin", "--", remote, tmp); err != nil {
		return Status{}, fmt.Errorf("clone config source: %w", err)
	}
	commit, err := fetchRef(tmp, ref)
	if err != nil {
		return Status{}, err
	}
	if err := runGit(tmp, "checkout", "--detach", commit); err != nil {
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
	state, err := ReadState(paths)
	if err != nil {
		return Status{}, err
	}
	status := Inspect(paths, nil)
	if status.CheckoutClean == nil || !*status.CheckoutClean {
		return Status{}, &Error{Code: "config_source_checkout_dirty", Message: "managed checkout is dirty; inspect and restore it instead of clobbering local edits", Refusal: true}
	}
	if status.CheckoutCommit == nil {
		return Status{}, &Error{Code: "config_source_checkout_invalid", Message: "managed checkout commit could not be verified", Refusal: true}
	}
	if status.State != "ready" || (status.CheckoutRefRelation != "equal" && status.CheckoutRefRelation != "behind_reviewed_ref") {
		return Status{}, &Error{Code: "config_source_checkout_untrusted", Message: "managed checkout provenance is not safe to update", Refusal: true}
	}
	commit, err := fetchRef(paths.Checkout, state.Ref)
	if err != nil {
		return Status{}, err
	}
	if err := runGit(paths.Checkout, "merge-base", "--is-ancestor", *status.CheckoutCommit, commit); err != nil {
		return Status{}, &Error{Code: "config_source_non_fast_forward", Message: "reviewed ref does not fast-forward the managed checkout", Refusal: true, Err: err}
	}
	if commit != *status.CheckoutCommit {
		if err := runGit(paths.Checkout, "checkout", "--detach", commit); err != nil {
			return Status{}, fmt.Errorf("activate fetched commit: %w", err)
		}
	}
	state.AppliedCommit = commit
	state.AppliedAt = now.UTC().Format(time.RFC3339Nano)
	if err := WriteState(paths, state); err != nil {
		return Status{}, err
	}
	return Inspect(paths, nil), nil
}

func Inspect(paths Paths, liveHostID *string) Status {
	result := Status{State: "absent", RemoteFreshness: "unknown", CheckoutRefRelation: "unknown", Paths: paths, Diagnostics: []string{}}
	state, err := ReadState(paths)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			result.Configured = true
			result.State = "malformed"
			result.Diagnostics = append(result.Diagnostics, err.Error())
		}
		return result
	}
	result.Configured = true
	result.Remote, result.Ref, result.AppliedCommit = ptr(state.Remote), ptr(state.Ref), ptr(state.AppliedCommit)
	clean, commit, err := gitIdentity(paths.Checkout)
	result.CheckoutClean, result.CheckoutCommit = clean, commit
	if err != nil {
		result.State = "malformed"
		result.Diagnostics = append(result.Diagnostics, err.Error())
		return result
	}
	origin, err := gitOutput(paths.Checkout, "remote", "get-url", "origin")
	if err != nil || origin != state.Remote {
		result.State = "malformed"
		result.Diagnostics = append(result.Diagnostics, "managed checkout origin does not match recorded remote")
		return result
	}
	result.CheckoutRefRelation = refRelation(paths.Checkout, *commit, "refs/remotes/origin/hostctl-reviewed")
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
		} else if len(matches) == 1 {
			result.PrescriptionPath = ptr(matches[0])
			digest, digestErr := fileSHA256(matches[0])
			if digestErr != nil {
				result.Diagnostics = append(result.Diagnostics, digestErr.Error())
				result.State, result.InSync = "malformed", false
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
	roots := map[string]string{}
	identities := map[string]string{}
	for _, relative := range patterns {
		paths, err := filepath.Glob(filepath.Join(checkout, "hosts", "*", relative))
		if err != nil {
			return nil, err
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

func ReadState(paths Paths) (State, error) {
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
	if !validRef(state.Ref) {
		return State{}, fmt.Errorf("config source ref is invalid")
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

func validRef(ref string) bool {
	return ref != "" && !strings.HasPrefix(ref, "-") && runGit("", "check-ref-format", "--allow-onelevel", ref) == nil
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

func fetchRef(checkout, ref string) (string, error) {
	if err := runGit(checkout, "fetch", "--no-tags", "origin", ref); err != nil {
		return "", fmt.Errorf("fetch reviewed ref %q: %w", ref, err)
	}
	commit, err := gitOutput(checkout, "rev-parse", "--verify", "FETCH_HEAD^{commit}")
	if err != nil {
		return "", fmt.Errorf("resolve reviewed ref %q: %w", ref, err)
	}
	if err := runGit(checkout, "update-ref", "refs/remotes/origin/hostctl-reviewed", commit); err != nil {
		return "", fmt.Errorf("record fetched reviewed ref: %w", err)
	}
	return commit, nil
}

func gitIdentity(checkout string) (*bool, *string, error) {
	status, err := gitOutput(checkout, "status", "--porcelain=v1", "--untracked-files=all")
	if err != nil {
		return nil, nil, fmt.Errorf("read checkout cleanliness: %w", err)
	}
	clean := status == ""
	commit, err := gitOutput(checkout, "rev-parse", "HEAD")
	if err != nil {
		return &clean, nil, fmt.Errorf("read checkout commit: %w", err)
	}
	return &clean, &commit, nil
}

func refRelation(checkout, commit, ref string) string {
	refCommit, err := gitOutput(checkout, "rev-parse", "--verify", ref+"^{commit}")
	if err != nil {
		return "unknown"
	}
	if commit == refCommit {
		return "equal"
	}
	if runGit(checkout, "merge-base", "--is-ancestor", commit, refCommit) == nil {
		return "behind_reviewed_ref"
	}
	if runGit(checkout, "merge-base", "--is-ancestor", refCommit, commit) == nil {
		return "ahead_of_reviewed_ref"
	}
	return "diverged"
}

func runGit(dir string, args ...string) error {
	_, err := gitCombined(dir, args...)
	return err
}

func gitOutput(dir string, args ...string) (string, error) {
	out, err := gitCombined(dir, args...)
	return strings.TrimSpace(out), err
}

func gitCombined(dir string, args ...string) (string, error) {
	base := []string{"--no-optional-locks", "-c", "core.fsmonitor=false", "-c", "core.untrackedCache=false", "-c", "gc.auto=0", "-c", "maintenance.auto=false"}
	if dir != "" {
		base = append(base, "-C", dir)
	}
	out, err := boundedexec.Run(context.Background(), "", append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0"), 30*time.Second, "git", append(base, args...)...)
	if err != nil {
		return string(out), fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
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
