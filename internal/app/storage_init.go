package app

import (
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

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/host"
)

// storageInitPrescriptionNames are the storage prescription file names a host
// root may carry. Init refuses when any of them exists, in any form, so it can
// never overwrite or shadow an existing prescription.
var storageInitPrescriptionNames = []string{"ephemeral.json", "ephemeral.yaml", "ephemeral.yml"}

type storageInitClass struct {
	Name        string `json:"name"`
	Eligibility string `json:"eligibility"`
	Handler     string `json:"handler"`
	Description string `json:"description"`
}

type storageInitResult struct {
	Directory        string             `json:"directory"`
	PrescriptionPath string             `json:"prescription_path"`
	Written          bool               `json:"written"`
	Digest           string             `json:"digest"`
	HostID           string             `json:"host_id"`
	ReviewedAt       string             `json:"reviewed_at"`
	ValidUntil       string             `json:"valid_until"`
	WorktreeRoots    []string           `json:"worktree_roots"`
	Classes          []storageInitClass `json:"classes"`
	Document         json.RawMessage    `json:"document"`
}

// runStorageInit writes the starter storage prescription into an existing,
// explicitly named host root. It never overwrites: a root that already holds
// a storage prescription is refused, and the final publication is a hard link
// that fails rather than replace a file that appeared meanwhile. With --plan
// it reports exactly the document it would write and writes nothing.
func (a *App) runStorageInit(request Request, envelope contract.Envelope, now time.Time) (contract.Envelope, int) {
	if !request.Plan {
		// SPEC §8: the class is declared by the command shape, including on
		// refusals that never reach the write.
		envelope.SideEffectClass = "local_operational_write"
	}
	if envelope.Host.ID == nil || *envelope.Host.ID == "" {
		source := host.IdentitySource()
		return envelope, envelope.Fail(contract.ExitRefusal, "storage_init_host_id_unavailable", "the live host id could not be verified, so no prescription can be bound to this host; "+source, map[string]any{"identity_source": source})
	}
	directory, err := canonicalExistingDirectory(request.ConfigPath)
	if err != nil {
		return envelope, envelope.Fail(contract.ExitRefusal, "storage_init_config_dir_invalid", "--config must name an existing directory; storage init does not create the host root", map[string]any{"directory": request.ConfigPath, "error": err.Error()})
	}
	if a.SourcePaths != nil {
		paths, pathErr := a.SourcePaths()
		if pathErr != nil {
			return envelope, envelope.Fail(contract.ExitRefusal, "storage_init_config_dir_invalid", "managed config source paths could not be resolved, so the target cannot be proven to lie outside the managed checkout", map[string]any{"directory": directory, "error": pathErr.Error()})
		}
		// An unresolvable base is refused too: the target's canonical path
		// cannot be compared with a base whose real location is unknown, and
		// its configured spelling proves nothing about where it resolves.
		base, baseErr := canonicalAllowingMissing(paths.Base)
		if baseErr != nil {
			return envelope, envelope.Fail(contract.ExitRefusal, "storage_init_config_dir_invalid", "the managed config source base could not be resolved, so the target cannot be proven to lie outside the managed checkout", map[string]any{"directory": directory, "managed_source": paths.Base, "error": baseErr.Error()})
		}
		if pathWithin(directory, base) {
			return envelope, envelope.Fail(contract.ExitRefusal, "storage_init_config_dir_invalid", "the managed config source is a cache of a reviewed repository; edit the authoring repository instead", map[string]any{"directory": directory, "managed_source": paths.Base})
		}
	}
	storageDir := filepath.Join(directory, "storage")
	finalPath := filepath.Join(storageDir, "ephemeral.json")
	if existing, existErr := existingStoragePrescription(storageDir); existErr != nil || existing != "" {
		details := map[string]any{"directory": directory}
		if existing != "" {
			details["existing"] = existing
		}
		if existErr != nil {
			details["error"] = existErr.Error()
		}
		return envelope, envelope.Fail(contract.ExitRefusal, "storage_init_prescription_exists", "this host root already has a storage prescription, or its presence could not be ruled out; storage init never overwrites one", details)
	}

	home, err := os.UserHomeDir()
	if err == nil {
		home, err = canonicalExistingDirectory(home)
	}
	if err != nil {
		return envelope, envelope.Fail(contract.ExitRefusal, "storage_init_root_invalid", "the account home directory could not be resolved, so the cache roots cannot be named", map[string]any{"error": err.Error()})
	}
	roots, rootErr := storageInitRoots(request.Roots, home)
	if rootErr != nil {
		return envelope, envelope.Fail(contract.ExitRefusal, "storage_init_root_invalid", rootErr.Error(), map[string]any{"roots": request.Roots})
	}
	params, paramErr := starterParams(*envelope.Host.ID, home, roots, now)
	if paramErr != nil {
		return envelope, envelope.Fail(contract.ExitRefusal, "storage_init_starter_invalid", "the starter prescription could not be rendered for this host", map[string]any{"error": paramErr.Error()})
	}
	// hostctl's own state is not something a worktree class should walk, and a
	// claims document belongs outside every class root. On Linux the default
	// document sits under ~/.local/state, which a root of ~/.local would hold.
	for _, root := range roots {
		holds, holdErr := directoryHolds(root, params.ClaimsDocument)
		if holdErr != nil {
			return envelope, envelope.Fail(contract.ExitRefusal, "storage_init_root_invalid", fmt.Sprintf("--root %q could not be compared with hostctl's claims directory: %v", root, holdErr), map[string]any{"roots": request.Roots})
		}
		if holds {
			message := fmt.Sprintf("--root %q contains the directory hostctl keeps its claims document in (%s); name the directories that hold your checkouts and worktrees instead", root, filepath.Dir(params.ClaimsDocument))
			return envelope, envelope.Fail(contract.ExitRefusal, "storage_init_root_invalid", message, map[string]any{"roots": request.Roots})
		}
	}
	document, renderErr := config.RenderStarter(params)
	if renderErr != nil {
		var invalid *config.StarterInvalidError
		if errors.As(renderErr, &invalid) {
			return envelope, envelope.Fail(contract.ExitRefusal, "storage_init_starter_invalid", starterInvalidMessage(invalid.Diagnostics), map[string]any{"diagnostics": invalid.Diagnostics})
		}
		return envelope, envelope.Fail(contract.ExitRefusal, "storage_init_starter_invalid", renderErr.Error(), nil)
	}
	result, err := storageInitSummary(directory, finalPath, document, roots)
	if err != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "storage_init_write_failed", "the starter prescription could not be summarised", map[string]any{"error": err.Error()})
	}
	if request.Plan {
		envelope.Result = result
		// Both follow-ups name --config themselves: neither command parses
		// without it, so the generic follow-up scoping cannot add it.
		argv := []string{"hostctl", "storage", "init", "--config", request.ConfigPath}
		for _, root := range request.Roots {
			argv = append(argv, "--root", root)
		}
		envelope.NextActions = append(envelope.NextActions, contract.Message{Code: "next_storage_init", Message: "write this starter prescription", Details: map[string]any{"argv": argv}})
		return envelope, contract.ExitOK
	}

	if err := publishStarter(storageDir, finalPath, document); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return envelope, envelope.Fail(contract.ExitRefusal, "storage_init_prescription_exists", "a storage prescription appeared in this host root before the starter was published; nothing was overwritten", map[string]any{"directory": directory, "error": err.Error()})
		}
		return envelope, envelope.Fail(contract.ExitOperational, "storage_init_write_failed", "the starter prescription could not be written", map[string]any{"path": finalPath, "error": err.Error()})
	}
	result.Written = true
	written, _ := a.resolveConfig(request.ConfigPath, envelope.Host.ID, now, "storage")
	envelope.Config = written.Identity
	if envelope.Config.Diagnostics == nil {
		envelope.Config.Diagnostics = []contract.ConfigDiagnostic{}
	}
	envelope.Result = result
	if written.Identity.State == "dirty" {
		envelope.Warnings = append(envelope.Warnings, contract.Message{Code: "storage_init_commit_required", Message: "the host root is inside a Git repository and now has uncommitted changes; commit the new prescription before planning, because a dirty source never authorises a plan", Details: map[string]any{"path": finalPath}})
	}
	envelope.NextActions = append(envelope.NextActions, contract.Message{Code: "next_config_lint", Message: "validate the new host root", Details: map[string]any{"argv": []string{"hostctl", "config", "lint", "--config", request.ConfigPath}}})
	// A plan is suggested only when it can run: a root that is not ready, such
	// as one with the uncommitted prescription above, refuses every plan.
	if written.Identity.State == "ready" {
		// The starter's worktree classes read the built-in claims publisher.
		// Until its document is fresh every worktree candidate is kept, so the
		// publisher comes before the first plan.
		envelope.NextActions = append(envelope.NextActions,
			contract.Message{Code: "next_storage_publish_claims", Message: "publish the process-observation claims document once; until it is fresh, every candidate in a worktree class is kept", Details: map[string]any{"argv": []string{"hostctl", "storage", "publish-claims"}}},
			contract.Message{Code: "next_claims_publisher_supervisor", Message: "install the timer that keeps the claims document fresh: apply this plan with hostctl supervisor apply --plan PATH, then repeat with --operation enable", Details: map[string]any{"argv": []string{"hostctl", "supervisor", "plan", "--operation", "install"}}})
		envelope.NextActions = append(envelope.NextActions, contract.Message{Code: "next_storage_plan", Message: "plan against the starter prescription; review classes plan no action until a person acknowledges candidates", Details: map[string]any{"argv": []string{"hostctl", "storage", "plan"}}})
	}
	return envelope, contract.ExitOK
}

// starterInvalidMessage reports the validator diagnostics that rejected the
// rendered starter. Overlap of a worktree root with a cache root is one such
// diagnostic, and the message carries whichever diagnostics were produced.
func starterInvalidMessage(diagnostics []contract.ConfigDiagnostic) string {
	parts := make([]string, 0, len(diagnostics))
	seen := map[string]bool{}
	for _, item := range diagnostics {
		if item.Message == "" || seen[item.Message] {
			continue
		}
		seen[item.Message] = true
		parts = append(parts, item.Message)
	}
	if len(parts) == 0 {
		return "the starter prescription for these roots fails the storage validator"
	}
	return "the starter prescription for these roots fails the storage validator: " + strings.Join(parts, "; ")
}

func starterParams(hostID, home string, roots []string, now time.Time) (config.StarterParams, error) {
	params := config.StarterParams{GOOS: runtime.GOOS, HostID: hostID, Home: home, WorktreeRoots: roots, ReviewedAt: now}
	var err error
	if params.NPMHome, err = canonicalAllowingMissing(filepath.Join(home, ".npm")); err != nil {
		return params, err
	}
	switch runtime.GOOS {
	case "darwin":
		if params.ClaimsDocument, err = canonicalAllowingMissing(filepath.Join(home, "Library", "Application Support", "hostctl", "claims", "hostctl-claims.json")); err != nil {
			return params, err
		}
		if params.CacheHome, err = canonicalAllowingMissing(filepath.Join(home, "Library", "Caches")); err != nil {
			return params, err
		}
		if params.DerivedData, err = canonicalAllowingMissing(filepath.Join(home, "Library", "Developer", "Xcode", "DerivedData")); err != nil {
			return params, err
		}
	case "linux":
		// Beside the runtime directory (internal/lock.RuntimeDir): state that
		// must survive a logout, so not XDG_RUNTIME_DIR.
		state := os.Getenv("XDG_STATE_HOME")
		if state == "" || !filepath.IsAbs(state) {
			state = filepath.Join(home, ".local", "state")
		}
		if params.ClaimsDocument, err = canonicalAllowingMissing(filepath.Join(state, "hostctl", "claims", "hostctl-claims.json")); err != nil {
			return params, err
		}
		cache := os.Getenv("XDG_CACHE_HOME")
		if cache == "" || !filepath.IsAbs(cache) {
			// The XDG base directory specification says a relative value is
			// invalid and must be ignored.
			cache = filepath.Join(home, ".cache")
		}
		if params.CacheHome, err = canonicalAllowingMissing(cache); err != nil {
			return params, err
		}
	default:
		return params, fmt.Errorf("storage init has no starter prescription for %s", runtime.GOOS)
	}
	return params, nil
}

// storageInitRoots resolves each --root to its canonical directory. A root
// must exist, and it may not be the home directory or one of its ancestors:
// walking the whole account for worktrees reaches privacy-protected and
// unrelated trees, and any unreadable directory makes the class indeterminate.
func storageInitRoots(requested []string, home string) ([]string, error) {
	seen := map[string]bool{}
	roots := make([]string, 0, len(requested))
	for _, value := range requested {
		root, err := canonicalExistingDirectory(value)
		if err != nil {
			return nil, fmt.Errorf("--root %q must name an existing directory: %v", value, err)
		}
		refused, err := homeOrAncestor(root, home)
		if err != nil {
			return nil, fmt.Errorf("--root %q could not be compared with the home directory: %v", value, err)
		}
		if refused {
			return nil, fmt.Errorf("--root %q is the home directory or one of its ancestors; name the directories that hold your checkouts and worktrees instead", value)
		}
		if !seen[root] {
			seen[root] = true
			roots = append(roots, root)
		}
	}
	sort.Strings(roots)
	return roots, nil
}

// homeOrAncestor reports whether root is the home directory or one of its
// ancestors. It compares file identity, not spelling: on a case-insensitive
// volume /users/me names the same directory as /Users/me, and resolving
// symbolic links does not change how a path is spelled.
func homeOrAncestor(root, home string) (bool, error) {
	rootInfo, err := os.Stat(root)
	if err != nil {
		return false, err
	}
	for current := home; ; current = filepath.Dir(current) {
		info, err := os.Stat(current)
		if err != nil {
			return false, err
		}
		if os.SameFile(rootInfo, info) {
			return true, nil
		}
		if filepath.Dir(current) == current {
			return false, nil
		}
	}
}

// directoryHolds reports whether path is root or lies beneath it. Like
// homeOrAncestor it compares file identity, so a root spelled ~/library holds
// ~/Library/... on a case-insensitive volume. The path need not exist yet: a
// component that does not exist cannot be the root, so it is passed over.
func directoryHolds(root, path string) (bool, error) {
	rootInfo, err := os.Stat(root)
	if err != nil {
		return false, err
	}
	for current := path; ; current = filepath.Dir(current) {
		info, err := os.Stat(current)
		switch {
		case err == nil:
			if os.SameFile(rootInfo, info) {
				return true, nil
			}
		case !errors.Is(err, fs.ErrNotExist):
			return false, err
		}
		if filepath.Dir(current) == current {
			return false, nil
		}
	}
}

func storageInitSummary(directory, finalPath string, document []byte, roots []string) (storageInitResult, error) {
	var parsed config.Storage
	if err := json.Unmarshal(document, &parsed); err != nil {
		return storageInitResult{}, err
	}
	digest := sha256.Sum256(document)
	result := storageInitResult{
		Directory:        directory,
		PrescriptionPath: finalPath,
		Digest:           "sha256:" + hex.EncodeToString(digest[:]),
		HostID:           parsed.HostID,
		ReviewedAt:       parsed.ReviewedAt,
		ValidUntil:       parsed.ValidUntil,
		WorktreeRoots:    roots,
		Classes:          []storageInitClass{},
		Document:         json.RawMessage(document),
	}
	for _, name := range sortedNames(parsed.Classes) {
		class := parsed.Classes[name]
		result.Classes = append(result.Classes, storageInitClass{Name: name, Eligibility: class.Eligibility, Handler: class.Handler, Description: class.Description})
	}
	return result, nil
}

// existingStoragePrescription reports the first storage prescription name
// present in dir in any form (file, directory or link). A missing dir holds
// none; any other inspection error is returned so the caller fails closed.
func existingStoragePrescription(dir string) (string, error) {
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return dir, nil
	}
	for _, name := range storageInitPrescriptionNames {
		path := filepath.Join(dir, name)
		if _, err := os.Lstat(path); err == nil {
			return path, nil
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
	}
	return "", nil
}

// publishStarter writes document to a private temporary file beside
// finalPath, makes it durable, and publishes it with a hard link, which fails
// with fs.ErrExist instead of replacing a file of that name. The absence of
// every storage prescription name is re-checked immediately before the link.
func publishStarter(storageDir, finalPath string, document []byte) (err error) {
	if mkErr := os.Mkdir(storageDir, 0o755); mkErr != nil && !errors.Is(mkErr, fs.ErrExist) {
		return mkErr
	}
	if info, statErr := os.Lstat(storageDir); statErr != nil {
		return statErr
	} else if !info.IsDir() {
		return fmt.Errorf("%s is not a directory: %w", storageDir, fs.ErrExist)
	}
	temp, err := os.CreateTemp(storageDir, ".ephemeral.json.init-*")
	if err != nil {
		return err
	}
	tempPath := temp.Name()
	defer func() {
		_ = os.Remove(tempPath)
	}()
	if _, err := temp.Write(document); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Chmod(0o644); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if existing, err := existingStoragePrescription(storageDir); err != nil {
		return err
	} else if existing != "" {
		return fmt.Errorf("%s: %w", existing, fs.ErrExist)
	}
	if err := os.Link(tempPath, finalPath); err != nil {
		return err
	}
	if dir, err := os.Open(storageDir); err == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	return nil
}

func canonicalExistingDirectory(path string) (string, error) {
	if path == "" {
		return "", fmt.Errorf("empty path")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%s is not a directory", resolved)
	}
	return resolved, nil
}

// canonicalAllowingMissing resolves the longest existing prefix of an absolute
// path through its symbolic links and appends the missing remainder, so a root
// that does not exist yet is still written in the spelling it will have.
func canonicalAllowingMissing(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("path %q is not absolute", path)
	}
	path = filepath.Clean(path)
	var missing []string
	current := path
	for {
		resolved, err := filepath.EvalSymlinks(current)
		if err == nil {
			for i := len(missing) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, missing[i])
			}
			return resolved, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(current)
		if parent == current {
			return "", err
		}
		missing = append(missing, filepath.Base(current))
		current = parent
	}
}

// pathWithin reports whether path is base or lies below it.
func pathWithin(path, base string) bool {
	if path == base {
		return true
	}
	return strings.HasPrefix(path, strings.TrimSuffix(base, string(filepath.Separator))+string(filepath.Separator))
}
