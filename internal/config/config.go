package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"hostctl/internal/contract"
)

const DefaultPointer = "/etc/hostctl/config-source"

type Root struct {
	Path         string   `json:"path"`
	MaxDepth     int      `json:"max_depth"`
	AllChildren  bool     `json:"all_children"`
	ExcludeNames []string `json:"exclude_names"`
}

type NoMatchesException struct {
	Reason    string `json:"reason"`
	ExpiresAt string `json:"expires_at"`
}

type Coverage struct {
	MinDiscoveredItems int                 `json:"min_discovered_items"`
	MinMatchedItems    int                 `json:"min_matched_items,omitempty"`
	AllowNoMatches     *NoMatchesException `json:"allow_no_matches,omitempty"`
}

type AgePolicy struct {
	Source       string   `json:"source"`
	MinAgeHours  float64  `json:"min_age_hours"`
	ExcludeGlobs []string `json:"exclude_globs"`
}

type RetentionPolicy struct {
	KeepMostRecent        int     `json:"keep_most_recent"`
	SizeFloorMiB          float64 `json:"size_floor_mib"`
	BelowFloorMinAgeHours float64 `json:"below_floor_min_age_hours"`
}

type ParentFiles struct {
	AllOf []string `json:"all_of"`
	AnyOf []string `json:"any_of"`
}

type Sentinel struct {
	Type                   string                 `json:"type"`
	ParentFilesByCandidate map[string]ParentFiles `json:"parent_files_by_candidate,omitempty"`
}

type Discovery struct {
	Mode                 string   `json:"mode"`
	WorktreeMarker       string   `json:"worktree_marker,omitempty"`
	WorktreeMaxDepth     int      `json:"worktree_max_depth,omitempty"`
	ArtifactNames        []string `json:"artifact_names,omitempty"`
	ArtifactMaxDepth     int      `json:"artifact_max_depth,omitempty"`
	PruneAtArtifactMatch bool     `json:"prune_at_artifact_match,omitempty"`
}

type SubAction struct {
	Type          string   `json:"type"`
	RelativeGlobs []string `json:"relative_globs"`
}

type HandlerParameters struct {
	Discovery  Discovery   `json:"discovery"`
	SubActions []SubAction `json:"sub_actions"`
}

type Class struct {
	Eligibility       string              `json:"eligibility"`
	Handler           string              `json:"handler"`
	HandlerParameters HandlerParameters   `json:"handler_parameters"`
	Roots             []Root              `json:"roots"`
	NameGlobs         []string            `json:"name_globs"`
	ProtectMarkers    []string            `json:"protect_markers"`
	DisposableMarkers []string            `json:"disposable_markers"`
	Sentinels         map[string]Sentinel `json:"sentinels"`
	RequireSentinels  []string            `json:"require_sentinels"`
	Age               AgePolicy           `json:"age"`
	Retention         *RetentionPolicy    `json:"retention,omitempty"`
	ExactPins         []string            `json:"exact_pins"`
	Coverage          Coverage            `json:"coverage"`
	Description       string              `json:"description"`
}

type Storage struct {
	SchemaVersion string `json:"schema_version"`
	HostID        string `json:"host_id"`
	ReviewedAt    string `json:"reviewed_at"`
	ValidUntil    string `json:"valid_until"`
	Headroom      struct {
		WarnFreeGiB         float64 `json:"warn_free_gib"`
		CriticalFreeGiB     float64 `json:"critical_free_gib"`
		ProtectedReserveGiB float64 `json:"protected_reserve_gib"`
		GrowthWarnGiBHour   float64 `json:"growth_warn_gib_per_hour"`
	} `json:"headroom"`
	Plans struct {
		MaxAgeMinutes int `json:"max_age_minutes"`
	} `json:"plans"`
	Automatic struct {
		MaxItems    int     `json:"max_items"`
		MaxBytesGiB float64 `json:"max_bytes_gib"`
	} `json:"automatic"`
	Classes map[string]Class `json:"classes"`
}

type Source struct {
	Identity contract.Config
	Storage  *Storage
}

func Resolve(explicit string, liveHostID *string, now time.Time) Source {
	path := explicit
	if path == "" {
		data, err := os.ReadFile(DefaultPointer)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return absent(nil)
			}
			return malformed(pointer(DefaultPointer), "")
		}
		path = strings.TrimSpace(string(data))
		if path == "" || strings.ContainsAny(path, "\r\n") || !filepath.IsAbs(path) {
			return malformed(pointer(DefaultPointer), "")
		}
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return absent(pointer(path))
		}
		return malformed(pointer(path), "")
	}
	canonical, err = filepath.Abs(canonical)
	if err != nil {
		return malformed(pointer(path), "")
	}
	info, err := os.Stat(canonical)
	if err != nil || !info.IsDir() {
		return malformed(pointer(canonical), "")
	}
	digest, err := contentDigest(canonical)
	if err != nil {
		return malformed(pointer(canonical), "")
	}
	identity := contract.Config{State: "malformed", Source: pointer(canonical), Digest: pointer(digest), RemoteFreshness: "unknown"}
	clean, commit, gitErr := gitIdentity(canonical)
	identity.Clean = clean
	identity.Commit = commit
	if gitErr != nil {
		return Source{Identity: identity}
	}
	configPath := ""
	for _, candidate := range []string{"storage/ephemeral.yaml", "storage/ephemeral.yml", "storage/ephemeral.json"} {
		candidatePath := filepath.Join(canonical, candidate)
		if st, statErr := os.Stat(candidatePath); statErr == nil && st.Mode().IsRegular() {
			if configPath != "" {
				return Source{Identity: identity}
			}
			configPath = candidatePath
		}
	}
	if configPath == "" {
		return Source{Identity: identity}
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		return Source{Identity: identity}
	}
	storage, err := decodeStorage(data)
	if err != nil || validateStorage(&storage) != nil {
		return Source{Identity: identity}
	}
	reviewed, reviewedErr := time.Parse(time.RFC3339, storage.ReviewedAt)
	validUntil, validErr := time.Parse(time.RFC3339, storage.ValidUntil)
	if reviewedErr != nil || validErr != nil || !validUntil.After(reviewed) || !strings.HasSuffix(storage.ReviewedAt, "Z") || !strings.HasSuffix(storage.ValidUntil, "Z") {
		return Source{Identity: identity}
	}
	identity.HostID = pointer(storage.HostID)
	identity.ReviewedAt = pointer(storage.ReviewedAt)
	identity.ValidUntil = pointer(storage.ValidUntil)
	if liveHostID == nil || storage.HostID != *liveHostID {
		identity.State = "host_mismatch"
		return Source{Identity: identity, Storage: &storage}
	}
	if clean != nil && !*clean {
		identity.State = "dirty"
		return Source{Identity: identity, Storage: &storage}
	}
	if !now.Before(validUntil) {
		identity.State = "stale"
		return Source{Identity: identity, Storage: &storage}
	}
	identity.State = "ready"
	return Source{Identity: identity, Storage: &storage}
}

func absent(source *string) Source {
	return Source{Identity: contract.Config{State: "absent", Source: source, RemoteFreshness: "unknown"}}
}

func malformed(source *string, digest string) Source {
	var d *string
	if digest != "" {
		d = &digest
	}
	return Source{Identity: contract.Config{State: "malformed", Source: source, Digest: d, RemoteFreshness: "unknown"}}
}

func pointer[T any](v T) *T { return &v }

func decodeStorage(data []byte) (Storage, error) {
	jsonData := data
	var generic any
	if firstNonSpace(data) != '{' {
		value, err := parseYAML(data)
		if err != nil {
			return Storage{}, err
		}
		generic = value
		jsonData, err = json.Marshal(value)
		if err != nil {
			return Storage{}, err
		}
	} else if err := rejectDuplicateJSONKeys(data); err != nil {
		return Storage{}, err
	} else if err := json.Unmarshal(data, &generic); err != nil {
		return Storage{}, err
	}
	if err := validateConfigShape(generic); err != nil {
		return Storage{}, err
	}
	var out Storage
	decoder := json.NewDecoder(bytes.NewReader(jsonData))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&out); err != nil {
		return Storage{}, err
	}
	if decoder.More() {
		return Storage{}, fmt.Errorf("multiple documents")
	}
	return out, nil
}

func validateConfigShape(value any) error {
	top, ok := value.(map[string]any)
	if !ok {
		return fmt.Errorf("config root must be an object")
	}
	if err := requireKeys(top, "config", "schema_version", "host_id", "reviewed_at", "valid_until", "headroom", "plans", "automatic", "classes"); err != nil {
		return err
	}
	headroom, ok := top["headroom"].(map[string]any)
	if !ok {
		return fmt.Errorf("headroom must be an object")
	}
	if err := requireKeys(headroom, "headroom", "warn_free_gib", "critical_free_gib", "protected_reserve_gib", "growth_warn_gib_per_hour"); err != nil {
		return err
	}
	plans, ok := top["plans"].(map[string]any)
	if !ok {
		return fmt.Errorf("plans must be an object")
	}
	if err := requireKeys(plans, "plans", "max_age_minutes"); err != nil {
		return err
	}
	automatic, ok := top["automatic"].(map[string]any)
	if !ok {
		return fmt.Errorf("automatic must be an object")
	}
	if err := requireKeys(automatic, "automatic", "max_items", "max_bytes_gib"); err != nil {
		return err
	}
	classes, ok := top["classes"].(map[string]any)
	if !ok || len(classes) == 0 {
		return fmt.Errorf("classes must be a non-empty object")
	}
	for name, raw := range classes {
		class, ok := raw.(map[string]any)
		if !ok {
			return fmt.Errorf("class %s must be an object", name)
		}
		if err := requireKeys(class, "class "+name, "eligibility", "handler", "handler_parameters", "roots", "name_globs", "protect_markers", "disposable_markers", "sentinels", "require_sentinels", "age", "exact_pins", "coverage", "description"); err != nil {
			return err
		}
		roots, ok := class["roots"].([]any)
		if !ok || len(roots) == 0 {
			return fmt.Errorf("class %s roots must be a non-empty array", name)
		}
		for i, rawRoot := range roots {
			root, ok := rawRoot.(map[string]any)
			if !ok {
				return fmt.Errorf("class %s root %d must be an object", name, i)
			}
			if err := requireKeys(root, fmt.Sprintf("class %s root %d", name, i), "path", "max_depth", "all_children", "exclude_names"); err != nil {
				return err
			}
		}
		coverage, ok := class["coverage"].(map[string]any)
		if !ok {
			return fmt.Errorf("class %s coverage must be an object", name)
		}
		if err := requireKeys(coverage, "class "+name+" coverage", "min_discovered_items"); err != nil {
			return err
		}
		_, hasFloor := coverage["min_matched_items"]
		_, hasException := coverage["allow_no_matches"]
		if hasFloor == hasException {
			return fmt.Errorf("class %s coverage must contain exactly one of min_matched_items or allow_no_matches", name)
		}
	}
	return nil
}

func requireKeys(object map[string]any, label string, keys ...string) error {
	for _, key := range keys {
		if _, ok := object[key]; !ok {
			return fmt.Errorf("%s missing required field %s", label, key)
		}
	}
	return nil
}

func rejectDuplicateJSONKeys(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	var walk func() error
	walk = func() error {
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		delim, isDelim := token.(json.Delim)
		if !isDelim {
			return nil
		}
		switch delim {
		case '{':
			seen := map[string]bool{}
			for decoder.More() {
				keyToken, keyErr := decoder.Token()
				if keyErr != nil {
					return keyErr
				}
				key, ok := keyToken.(string)
				if !ok {
					return fmt.Errorf("object key is not a string")
				}
				if seen[key] {
					return fmt.Errorf("duplicate JSON key %q", key)
				}
				seen[key] = true
				if err := walk(); err != nil {
					return err
				}
			}
			_, err = decoder.Token()
			return err
		case '[':
			for decoder.More() {
				if err := walk(); err != nil {
					return err
				}
			}
			_, err = decoder.Token()
			return err
		default:
			return fmt.Errorf("unexpected JSON delimiter")
		}
	}
	return walk()
}

func firstNonSpace(data []byte) byte {
	for _, b := range data {
		if b != ' ' && b != '\t' && b != '\r' && b != '\n' {
			return b
		}
	}
	return 0
}

func validateStorage(s *Storage) error {
	if s.SchemaVersion != "2.0" || s.HostID == "" || len(s.Classes) == 0 || s.Plans.MaxAgeMinutes <= 0 || s.Automatic.MaxItems <= 0 || s.Automatic.MaxItems > 10_000_000 || s.Automatic.MaxBytesGiB < 0 || s.Automatic.MaxBytesGiB > 8_388_607 || s.Headroom.WarnFreeGiB < 0 || s.Headroom.CriticalFreeGiB < 0 || s.Headroom.ProtectedReserveGiB < 0 || s.Headroom.GrowthWarnGiBHour < 0 {
		return fmt.Errorf("missing host_id or classes")
	}
	for name, class := range s.Classes {
		if name == "" || (class.Eligibility != "auto" && class.Eligibility != "review") || (class.Handler != "bounded_tree" && class.Handler != "worktree_artifacts") || class.Age.MinAgeHours < 0 || class.Coverage.MinDiscoveredItems < 0 || class.Coverage.MinMatchedItems < 0 || len(class.Roots) == 0 {
			return fmt.Errorf("invalid class")
		}
		if class.Age.Source != "self" && class.Age.Source != "recursive" && class.Age.Source != "recursive_excluding" {
			return fmt.Errorf("class %s has invalid age source", name)
		}
		if class.Age.Source != "recursive_excluding" && len(class.Age.ExcludeGlobs) != 0 {
			return fmt.Errorf("class %s age exclusions require recursive_excluding", name)
		}
		if class.HandlerParameters.Discovery.Mode != "bounded" && class.HandlerParameters.Discovery.Mode != "staged_worktrees" {
			return fmt.Errorf("class %s has invalid discovery mode", name)
		}
		discovery := class.HandlerParameters.Discovery
		if (class.Handler == "bounded_tree") != (discovery.Mode == "bounded") {
			return fmt.Errorf("class %s handler and discovery mode disagree", name)
		}
		if discovery.Mode == "staged_worktrees" && (discovery.WorktreeMarker == "" || discovery.WorktreeMaxDepth < 0 || len(discovery.ArtifactNames) == 0 || discovery.ArtifactMaxDepth < 0 || !discovery.PruneAtArtifactMatch) {
			return fmt.Errorf("class %s has incomplete staged discovery", name)
		}
		if discovery.Mode == "staged_worktrees" {
			if !safeName(discovery.WorktreeMarker) {
				return fmt.Errorf("class %s has invalid worktree marker", name)
			}
			for _, artifact := range discovery.ArtifactNames {
				if !safeName(artifact) {
					return fmt.Errorf("class %s has invalid artifact name", name)
				}
			}
		}
		for _, action := range class.HandlerParameters.SubActions {
			if action.Type != "prune_matching_descendants" || len(action.RelativeGlobs) == 0 {
				return fmt.Errorf("class %s has invalid retained-item sub-action", name)
			}
		}
		if class.Retention != nil && (class.Retention.KeepMostRecent < 0 || class.Retention.SizeFloorMiB < 0 || class.Retention.BelowFloorMinAgeHours < 0) {
			return fmt.Errorf("class %s has invalid retention", name)
		}
		if class.Coverage.AllowNoMatches != nil {
			expires, err := time.Parse(time.RFC3339, class.Coverage.AllowNoMatches.ExpiresAt)
			if err != nil || !strings.HasSuffix(class.Coverage.AllowNoMatches.ExpiresAt, "Z") || class.Coverage.AllowNoMatches.Reason == "" || expires.IsZero() {
				return fmt.Errorf("class %s has invalid no-match exception", name)
			}
		} else if class.Coverage.MinMatchedItems <= 0 {
			return fmt.Errorf("class %s requires a positive matched floor", name)
		}
		for _, required := range class.RequireSentinels {
			if _, ok := class.Sentinels[required]; !ok {
				return fmt.Errorf("class %s requires undefined sentinel %s", name, required)
			}
		}
		for sentinelName, sentinel := range class.Sentinels {
			switch sentinel.Type {
			case "git_ignored", "git_tracked_empty":
			case "parent_has_file":
				if len(sentinel.ParentFilesByCandidate) == 0 {
					return fmt.Errorf("class %s sentinel %s has no candidate mapping", name, sentinelName)
				}
				for candidate, files := range sentinel.ParentFilesByCandidate {
					if !safeName(candidate) || (len(files.AllOf) == 0 && len(files.AnyOf) == 0) {
						return fmt.Errorf("class %s sentinel %s has invalid candidate mapping", name, sentinelName)
					}
					for _, file := range append(append([]string{}, files.AllOf...), files.AnyOf...) {
						if !safeName(file) {
							return fmt.Errorf("class %s sentinel %s has invalid parent file", name, sentinelName)
						}
					}
				}
			default:
				return fmt.Errorf("class %s sentinel %s has invalid type", name, sentinelName)
			}
		}
		for _, marker := range append(append([]string{}, class.ProtectMarkers...), class.DisposableMarkers...) {
			if !safeName(marker) {
				return fmt.Errorf("class %s has invalid marker name", name)
			}
		}
		for _, marker := range class.ProtectMarkers {
			if stringSliceContains(class.DisposableMarkers, marker) {
				return fmt.Errorf("class %s gives marker %s both polarities", name, marker)
			}
		}
		for _, pin := range class.ExactPins {
			if !safeName(pin) {
				return fmt.Errorf("class %s has invalid exact pin", name)
			}
		}
		for _, root := range class.Roots {
			if !filepath.IsAbs(root.Path) || filepath.Clean(root.Path) != root.Path || root.MaxDepth < 0 {
				return fmt.Errorf("non-canonical root")
			}
			for _, excluded := range root.ExcludeNames {
				if !safeName(excluded) {
					return fmt.Errorf("class %s has invalid excluded name", name)
				}
			}
		}
	}
	return nil
}

func safeName(name string) bool {
	return name != "" && name != "." && name != ".." && filepath.Base(name) == name
}

func stringSliceContains(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func contentDigest(root string) (string, error) {
	var paths []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return relErr
		}
		if rel == ".git" || strings.HasPrefix(rel, ".git"+string(filepath.Separator)) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("config symlink not allowed: %s", rel)
		}
		if d.Type().IsRegular() {
			paths = append(paths, rel)
		} else if !d.IsDir() {
			return fmt.Errorf("unsupported config file type: %s", rel)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(paths)
	h := sha256.New()
	for _, rel := range paths {
		data, readErr := os.ReadFile(filepath.Join(root, rel))
		if readErr != nil {
			return "", readErr
		}
		fmt.Fprintf(h, "%d:%s:%d:", len(rel), rel, len(data))
		_, _ = h.Write(data)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

func gitIdentity(root string) (*bool, *string, error) {
	if _, err := os.Stat(filepath.Join(root, ".git")); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil, nil
		}
		return nil, nil, err
	}
	cmd := exec.Command("git", "--no-optional-locks", "-c", "core.fsmonitor=false", "-c", "core.untrackedCache=false", "-C", root, "status", "--porcelain=v1", "--untracked-files=all")
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0")
	out, err := cmd.Output()
	if err != nil {
		return nil, nil, fmt.Errorf("read Git cleanliness: %w", err)
	}
	clean := len(out) == 0
	head := exec.Command("git", "--no-optional-locks", "-c", "core.fsmonitor=false", "-c", "core.untrackedCache=false", "-C", root, "rev-parse", "HEAD")
	head.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0")
	headOut, err := head.Output()
	if err != nil {
		return &clean, nil, fmt.Errorf("read Git commit: %w", err)
	}
	commit := strings.TrimSpace(string(headOut))
	return &clean, &commit, nil
}
