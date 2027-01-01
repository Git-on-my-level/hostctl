package config

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/Git-on-my-level/hostctl/internal/boundedexec"
	"github.com/Git-on-my-level/hostctl/internal/configsource"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/fixtureproof"
	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
)

const DefaultPointer = "/etc/hostctl/config-source"
const MaxDiagnostics = 50
const StorageSchemaVersion = "2.6"

func AcceptedStorageSchemaVersions() []string {
	return []string{"2.0", "2.1", "2.2", "2.3", "2.4", "2.5", StorageSchemaVersion}
}

// storageSchemaAtLeast reports whether an accepted version is minimum or newer.
// A vocabulary member stays valid on every later minor version.
func storageSchemaAtLeast(version, minimum string) bool {
	accepted := AcceptedStorageSchemaVersions()
	at, min := -1, -1
	for i, v := range accepted {
		if v == version {
			at = i
		}
		if v == minimum {
			min = i
		}
	}
	return at >= 0 && min >= 0 && at >= min
}

func acceptedStorageSchema(version string) bool {
	for _, accepted := range AcceptedStorageSchemaVersions() {
		if version == accepted {
			return true
		}
	}
	return false
}

type Root struct {
	Optional       bool     `json:"optional,omitempty"`
	Lifecycle      string   `json:"lifecycle,omitempty"`
	Path           string   `json:"path"`
	MaxDepth       int      `json:"max_depth"`
	AllChildren    bool     `json:"all_children"`
	ExcludeNames   []string `json:"exclude_names"`
	ExcludeGlobs   []string `json:"exclude_globs,omitempty"`
	ExcludeMarkers []string `json:"exclude_markers,omitempty"`
}

type NoMatchesException struct {
	Reason    string `json:"reason"`
	ExpiresAt string `json:"expires_at"`
}

type Coverage struct {
	MinDiscoveredItems int                 `json:"min_discovered_items"`
	MinMatchedItems    int                 `json:"min_matched_items,omitempty"`
	MinEligibleItems   int                 `json:"min_eligible_items,omitempty"`
	AllowNoMatches     *NoMatchesException `json:"allow_no_matches,omitempty"`
}

type AgePolicy struct {
	Source              string   `json:"source"`
	MinAgeHours         float64  `json:"min_age_hours"`
	CriticalMinAgeHours *float64 `json:"critical_min_age_hours,omitempty"`
	ExcludeGlobs        []string `json:"exclude_globs"`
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

// ParentDirs names project-bundle directories in a candidate's immediate parent.
// Patterns are a leading "*" plus a literal dot-suffix, such as "*.xcodeproj".
type ParentDirs struct {
	AllOf []string `json:"all_of"`
	AnyOf []string `json:"any_of"`
}

type Sentinel struct {
	Type                   string                 `json:"type"`
	ParentFilesByCandidate map[string]ParentFiles `json:"parent_files_by_candidate,omitempty"`
	ParentDirsByCandidate  map[string]ParentDirs  `json:"parent_dirs_by_candidate,omitempty"`
	ContainerNames         []string               `json:"container_names,omitempty"`
}

type Discovery struct {
	Mode                 string   `json:"mode"`
	WorktreeMarker       string   `json:"worktree_marker,omitempty"`
	WorktreeMaxDepth     int      `json:"worktree_max_depth,omitempty"`
	ArtifactNames        []string `json:"artifact_names,omitempty"`
	ArtifactMaxDepth     int      `json:"artifact_max_depth,omitempty"`
	PruneAtArtifactMatch bool     `json:"prune_at_artifact_match,omitempty"`
	PruneAtMatch         bool     `json:"prune_at_match,omitempty"`
}

type SubAction struct {
	Type          string   `json:"type"`
	RelativeGlobs []string `json:"relative_globs"`
}

type HandlerParameters struct {
	Discovery  Discovery   `json:"discovery"`
	SubActions []SubAction `json:"sub_actions"`
}

type Judgment struct {
	AuthorityID   string `json:"authority_id"`
	Document      string `json:"document"`
	Policy        string `json:"policy"`
	MaxItems      int    `json:"max_items,omitempty"`
	MaxAgeSeconds int64  `json:"max_age_seconds,omitempty"`
	// RunTimeoutSeconds is the judge run's deadline in seconds (60–3600);
	// zero means the default ten minutes.
	RunTimeoutSeconds int64 `json:"run_timeout_seconds,omitempty"`
	// Publisher names the adapter that publishes model verdicts. Omission is
	// the legacy omp adapter, unchanged.
	Publisher  *JudgmentPublisher `json:"publisher,omitempty"`
	PolicyRoot string             `json:"-"`
}

// publisherSelectorToken matches the bundled schema's selector value pattern.
var publisherSelectorToken = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,127}$`)

// JudgmentPublisher selects a shipped publisher adapter. With agentctl the
// selector is passed through and agentctl resolves harness, model and
// provider; hostctl names no model. host runs no model: candidates host
// evidence cannot decide are retained.
type JudgmentPublisher struct {
	Adapter  string             `json:"adapter"`
	Selector *PublisherSelector `json:"selector,omitempty"`
}

// PublisherSelector is an agent-supervisor selector; family or model is
// required.
type PublisherSelector struct {
	Family  string `json:"family,omitempty"`
	Model   string `json:"model,omitempty"`
	Harness string `json:"harness,omitempty"`
	Version string `json:"version,omitempty"`
}

type GeneratedFixtureProof = fixtureproof.Proof

type Class struct {
	GeneratedFixtureProofs   []GeneratedFixtureProof `json:"generated_fixture_proofs,omitempty"`
	Judgment                 *Judgment               `json:"judgment,omitempty"`
	EvaluationTimeoutSeconds *int                    `json:"evaluation_timeout_seconds,omitempty"`
	Eligibility              string                  `json:"eligibility"`
	Handler                  string                  `json:"handler"`
	HandlerParameters        HandlerParameters       `json:"handler_parameters"`
	Roots                    []Root                  `json:"roots"`
	NameGlobs                []string                `json:"name_globs"`
	MinSizeBytes             int64                   `json:"min_size_bytes,omitempty"`
	EntryTypes               []string                `json:"entry_types,omitempty"`
	ProtectMarkers           []string                `json:"protect_markers"`
	DisposableMarkers        []string                `json:"disposable_markers"`
	Sentinels                map[string]Sentinel     `json:"sentinels"`
	RequireSentinels         []string                `json:"require_sentinels"`
	Age                      AgePolicy               `json:"age"`
	Retention                *RetentionPolicy        `json:"retention,omitempty"`
	ExactPins                []string                `json:"exact_pins"`
	Coverage                 Coverage                `json:"coverage"`
	Description              string                  `json:"description"`
	// ActiveClaim is the §11.3 document the class asks before auto-reclaiming
	// a worktree-scoped candidate. Required when eligibility is auto and the
	// handler discovers worktrees.
	ActiveClaim *ActiveClaim `json:"active_claim,omitempty"`
	Destroy     *Destroy     `json:"destroy,omitempty"`
	// VcsSynced names the remote whose advertised refs must contain a
	// destroy-scoped candidate's head before the worktree is destroyable:
	// clean proves nothing uncommitted would be lost, synced proves
	// everything committed survives the deletion. Required when destroy
	// scope is worktree.
	VcsSynced *VcsSynced `json:"vcs_synced,omitempty"`
}

type VcsSynced struct {
	Remote string `json:"remote"`
	// MergedWork extends the sync gate for destroy-scoped candidates whose
	// commits were delivered to the default branch by a squash or rebase
	// merge: the branch's commits never appear in a remote ref again, so
	// containment alone would keep such trees forever. When set, a candidate
	// whose head fails containment may still pass by exact tip-tree equality
	// against the live default branch, and optionally by a merged GitHub
	// pull request for its head. Delivered work counts as pushed.
	MergedWork *MergedWork `json:"merged_work,omitempty"`
}

type MergedWork struct {
	// PatchEquivalence enables exact whole-tree equality against the live
	// default branch tip. It uses only prescribed-remote evidence.
	PatchEquivalence bool `json:"patch_equivalence,omitempty"`
	// GitHubPulls enables the merged-pull-request proof (head preserved by an
	// advertised pull ref whose merge is contained in the live default branch)
	// for GitHub-hosted remotes. It reads bounded `gh api` metadata.
	GitHubPulls bool `json:"github_pulls,omitempty"`
}

// RecoveryReview names the authority asked about retained recoveries and the
// bounds on acting on its answers. It is data: the reader is shipped here.
type RecoveryReview struct {
	AuthorityID string `json:"authority_id"`
	// Workspace and SubjectRef route an anx ask; the exchange takes neither.
	Workspace  string `json:"workspace,omitempty"`
	SubjectRef string `json:"subject_ref,omitempty"`
	// ExchangeDir is where the exchange authority writes asks.json and reads
	// answers.json; only the exchange takes it.
	ExchangeDir         string   `json:"exchange_dir,omitempty"`
	Document            string   `json:"document"`
	RegenerableNames    []string `json:"regenerable_names"`
	MaxItems            int      `json:"max_items,omitempty"`
	DecisionMaxAgeHours int      `json:"decision_max_age_hours,omitempty"`
	// CompactAfterHours, when positive, lets the prescription itself release
	// a retained recovery's worktree/ once its salvage is this old and the
	// bundle provably holds everything the tree would lose: the same HEAD,
	// the byte-identical tracked patch and deletions, every untracked file,
	// and every ignored file outside regenerable artifacts. HEAD stays pinned.
	// Zero (the default) leaves every whole recovery to the decider.
	CompactAfterHours int `json:"compact_after_hours,omitempty"`
}

// RecoveryCompaction lets the prescription alone release a retained
// recovery's worktree/ once its salvage is CompactAfterHours old and the
// bundle provably holds everything the tree would lose, exactly as
// RecoveryReview.CompactAfterHours does, but with no review authority: no
// question is ever filed and no document is read. A recovery the proof
// refuses keeps its tree; only its regenerable artifacts are stripped.
type RecoveryCompaction struct {
	DisposableIgnored bool     `json:"disposable_ignored,omitempty"`
	CompactAfterHours int      `json:"compact_after_hours"`
	RegenerableNames  []string `json:"regenerable_names"`
}

// RecoveryPolicy is a class's prescribed handling of retained recoveries,
// from either recovery_review or recovery_compaction. Review is nil for a
// compaction-only class, which has no decider and files nothing.
type RecoveryPolicy struct {
	DisposableIgnored bool
	RegenerableNames  []string
	CompactAfterHours int
	Review            *RecoveryReview
}

// RecoveryPolicy reports how retained recoveries of d may be released, and
// false when d prescribes neither recovery_review nor recovery_compaction.
func (d *Destroy) RecoveryPolicy() (RecoveryPolicy, bool) {
	switch {
	case d == nil:
		return RecoveryPolicy{}, false
	case d.RecoveryReview != nil:
		r := d.RecoveryReview
		return RecoveryPolicy{RegenerableNames: r.RegenerableNames, CompactAfterHours: r.CompactAfterHours, Review: r}, true
	case d.RecoveryCompaction != nil:
		c := d.RecoveryCompaction
		return RecoveryPolicy{RegenerableNames: c.RegenerableNames, CompactAfterHours: c.CompactAfterHours, DisposableIgnored: c.DisposableIgnored}, true
	}
	return RecoveryPolicy{}, false
}

// PinRetention expires the HEAD pins worktree removal leaves under
// refs/hostctl/reclaimed/ and refs/hostctl/recovered/ in the named
// repositories. A pin whose commit the remote's default branch contains is
// redundant and always pruned; with MaxAgeHours, a pin whose reflog shows it
// was created longer ago than that is pruned too. A pin without a readable
// creation time is kept unless redundant.
type PinRetention struct {
	Repositories []string `json:"repositories"`
	Remote       string   `json:"remote,omitempty"`
	MaxAgeHours  int      `json:"max_age_hours,omitempty"`
}

// EffectiveRemote is the remote whose HEAD names the default branch.
func (p PinRetention) EffectiveRemote() string {
	if p.Remote == "" {
		return "origin"
	}
	return p.Remote
}

// EffectiveMaxItems is the number of new asks one judge run may file.
func (r RecoveryReview) EffectiveMaxItems() int {
	if r.MaxItems == 0 {
		return 10
	}
	return r.MaxItems
}

// EffectiveDecisionMaxAgeHours bounds how long an answer authorises action.
func (r RecoveryReview) EffectiveDecisionMaxAgeHours() int {
	if r.DecisionMaxAgeHours == 0 {
		return 24
	}
	return r.DecisionMaxAgeHours
}

type Destroy struct {
	EphemeralTTLReclaim bool     `json:"ephemeral_ttl_reclaim,omitempty"`
	IgnoredDisposal     string   `json:"ignored_disposal,omitempty"`
	Scope               string   `json:"scope"`
	ArtifactNames       []string `json:"artifact_names,omitempty"`
	// IgnoredCopiesOf names the reference an ignored file is compared with at
	// apply time. The only value is "primary_worktree": an ignored file that is
	// byte-identical to the same path in the primary checkout, or a symlink
	// pointing outside the candidate, is not unique content and does not keep
	// the whole worktree. Omission keeps every ignored-content veto.
	IgnoredCopiesOf string `json:"ignored_copies_of,omitempty"`
	// Salvage, when "patch", preserves a judged worktree's unique local
	// content before removal: its tracked diff against HEAD and its untracked,
	// non-ignored files, written and verified under SalvageRoot. Only then may
	// a tree with tracked modifications be removed. Omission keeps such trees.
	Salvage     string `json:"salvage,omitempty"`
	SalvageRoot string `json:"salvage_root,omitempty"`
	// SalvageIgnored preserves non-generated ignored regular files in the same
	// verified bundle, excluding credentials. Its independent allocated-byte cap
	// defaults to 256 MiB; explicit bounds are positive and at most 1 GiB.
	SalvageIgnored         bool  `json:"salvage_ignored,omitempty"`
	SalvageIgnoredMaxBytes int64 `json:"salvage_ignored_max_bytes,omitempty"`
	// IgnorableUntracked lists untracked path patterns that are known agent or
	// tooling artifacts rather than unique work: a brief directory, a marker
	// file, build output ignored elsewhere. An untracked set in which every
	// path matches does not keep a destroy-scoped worktree; any other
	// untracked or dirty content still blocks or salvages exactly as before.
	// Patterns are relative to the worktree root; one ending in "/" matches a
	// directory and everything under it, any other is a filepath.Match that
	// never crosses "/".
	IgnorableUntracked []string `json:"ignorable_untracked,omitempty"`
	// UniqueWorkSalvageAfterHours, when positive on a salvaging class, lets a
	// clean worktree whose committed work is provably neither on the remote
	// nor delivered to the default branch be reclaimed past this age: its
	// unique commits and local content are bundled to SalvageRoot first, and
	// a removal that cannot produce that bundle fails closed and keeps the
	// tree. Zero (the default) keeps such trees forever, as before.
	UniqueWorkSalvageAfterHours int `json:"unique_work_salvage_after_hours,omitempty"`
	// RecoveryReview lets a named decider release retained recoveries: whole
	// worktrees salvage kept because they held unique work. Omission keeps
	// every retained recovery until someone removes it by hand.
	RecoveryReview *RecoveryReview `json:"recovery_review,omitempty"`
	// RecoveryCompaction releases provably covered recoveries with no
	// decider. It excludes RecoveryReview, which can carry the same
	// compaction alongside its questions.
	RecoveryCompaction *RecoveryCompaction `json:"recovery_compaction,omitempty"`
	// PinRetention prunes the recovery pins this class's removals created.
	// Omission keeps every pin forever, as before.
	PinRetention *PinRetention `json:"pin_retention,omitempty"`
}

// EphemeralReclaim reports whether this class opts into TTL and patch-only removal.
func (c Class) EphemeralReclaim() bool {
	return c.Handler == "worktree_reclaim" && c.Destroy != nil && c.Destroy.Scope == "worktree" && c.Destroy.EphemeralTTLReclaim
}

type ActiveClaim struct {
	AuthorityID string `json:"authority_id"`
	Document    string `json:"document"`
}

// Supervisor is the data-only prescription from which the platform adapter
// derives hostctl's scheduled one-shot. It names the previous authority as a
// host fact; no incumbent executable or platform-specific policy is built into
// hostctl. A zero PreviousAuthority means the host has no earlier scheduler for
// the class: there is nothing to cut over from or reverse to.
type Supervisor struct {
	ResourcePriority  *string           `json:"resource_priority,omitempty"`
	Scope             *string           `json:"scope,omitempty"`
	Owner             *string           `json:"owner,omitempty"`
	WrapperArgv       []string          `json:"wrapper_argv,omitempty"`
	Schedule          Schedule          `json:"schedule"`
	PreviousAuthority PreviousAuthority `json:"previous_authority,omitzero"`
	Freshness         *Freshness        `json:"freshness,omitempty"`
}

type Schedule struct {
	IntervalMinutes *int `json:"interval_minutes,omitempty"`
	Hour            int  `json:"hour"`
	Minute          int  `json:"minute"`
}

type PreviousAuthority struct {
	Unit string `json:"unit"`
	Path string `json:"path"`
}

// Freshness is an optional expectation for the last complete unscoped
// hostctl-owned run. It does not alter the derived supervisor unit.
type Freshness struct {
	MaxAgeSeconds int64 `json:"max_age_seconds"`
}

type Storage struct {
	SchemaVersion string `json:"schema_version"`
	HostID        string `json:"host_id"`
	ReviewedAt    string `json:"reviewed_at"`
	ValidUntil    string `json:"valid_until"`
	Headroom      struct {
		TargetFreeGiB       float64  `json:"target_free_gib,omitempty"`
		GoalFreeGiB         *float64 `json:"goal_free_gib,omitempty"`
		WarnFreeGiB         float64  `json:"warn_free_gib"`
		CriticalFreeGiB     float64  `json:"critical_free_gib"`
		ProtectedReserveGiB float64  `json:"protected_reserve_gib"`
		GrowthWarnGiBHour   float64  `json:"growth_warn_gib_per_hour"`
	} `json:"headroom"`
	Plans struct {
		MaxAgeMinutes int `json:"max_age_minutes"`
	} `json:"plans"`
	Automatic struct {
		MaxItems               int     `json:"max_items"`
		MaxBytesGiB            float64 `json:"max_bytes_gib"`
		PlanningTimeoutSeconds *int    `json:"planning_timeout_seconds,omitempty"`
		// EvaluationTimeoutSeconds bounds the unattended parent class
		// evaluation deadline; EvaluationWorkers sizes its read-only pool.
		EvaluationTimeoutSeconds *int `json:"evaluation_timeout_seconds,omitempty"`
		EvaluationWorkers        *int `json:"evaluation_workers,omitempty"`
		SharedDiscoveryReaders   *int `json:"shared_discovery_readers,omitempty"`
		// SelectionOrder is optional for backwards compatibility.  An empty
		// value keeps the original deterministic path order; the planner may
		// opt into a pressure-time largest-candidate order explicitly.
		SelectionOrder string `json:"selection_order,omitempty"`
	} `json:"automatic"`
	Supervisor *Supervisor `json:"supervisor,omitempty"`
	// ClaimsPublisher enables hostctl's built-in process-observation claims
	// publisher and its derived scheduled unit. See claims_publisher.go.
	ClaimsPublisher *ClaimsPublisher `json:"claims_publisher,omitempty"`
	Classes         map[string]Class `json:"classes"`
}

type Source struct {
	Identity contract.Config
	Storage  *Storage
}

func Resolve(explicit string, liveHostID *string, now time.Time) Source {
	return ResolveClass(explicit, liveHostID, now, "storage")
}

// ResolveClass separates host provenance from class validation. A host manifest
// is optional; legacy class prescriptions remain their own identity envelope.
func ResolveClass(explicit string, liveHostID *string, now time.Time, class string) Source {
	path := explicit
	if path == "" {
		data, err := os.ReadFile(DefaultPointer)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return absent(nil)
			}
			return unavailable(pointer(DefaultPointer), "", diagnostic("config_pointer_unreadable", fmt.Sprintf("config source pointer could not be read: %v", err), "/source", nil))
		}
		path = strings.TrimSpace(string(data))
		if path == "" {
			return malformed(pointer(DefaultPointer), "", diagnostic("config_pointer_empty", "config source pointer must not be empty", "/source", safeValue(path)))
		}
		if strings.ContainsAny(path, "\r\n") {
			return malformed(pointer(DefaultPointer), "", diagnostic("config_pointer_multiline", "config source pointer must contain exactly one path", "/source", nil))
		}
		if !filepath.IsAbs(path) {
			return malformed(pointer(DefaultPointer), "", diagnostic("config_pointer_not_absolute", "config source pointer path must be absolute", "/source", safeValue(path)))
		}
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return absent(pointer(path))
		}
		return unavailable(pointer(path), "", diagnostic("config_source_unresolvable", fmt.Sprintf("config source path could not be resolved: %v", err), "/source", safeValue(path)))
	}
	canonical, err = filepath.Abs(canonical)
	if err != nil {
		return unavailable(pointer(path), "", diagnostic("config_source_unresolvable", fmt.Sprintf("config source path could not be made absolute: %v", err), "/source", safeValue(path)))
	}
	info, err := os.Stat(canonical)
	if err != nil {
		return unavailable(pointer(canonical), "", diagnostic("config_source_unreadable", fmt.Sprintf("config source could not be inspected: %v", err), "/source", safeValue(canonical)))
	}
	if !info.IsDir() {
		return malformed(pointer(canonical), "", diagnostic("config_source_not_directory", "config source must be a directory", "/source", safeValue(canonical)))
	}
	digest, err := contentDigest(canonical)
	if err != nil {
		var pathErr *fs.PathError
		if !errors.As(err, &pathErr) {
			return malformed(pointer(canonical), "", diagnostic("config_source_unreadable", err.Error(), "/source", safeValue(canonical)))
		}
		return unavailable(pointer(canonical), "", diagnostic("config_source_unreadable", fmt.Sprintf("config source content could not be read deterministically: %v", err), "/source", safeValue(canonical)))
	}
	identity := contract.Config{State: "malformed", Source: pointer(canonical), Digest: pointer(digest), RemoteFreshness: "unknown", Diagnostics: []contract.ConfigDiagnostic{}}
	clean, commit, gitErr := gitIdentity(canonical)
	identity.Clean = clean
	identity.Commit = commit
	if gitErr != nil {
		identity.State = "unavailable"
		identity.Diagnostics = boundedDiagnostics([]contract.ConfigDiagnostic{diagnostic("config_git_identity_unavailable", fmt.Sprintf("config source Git identity could not be verified: %v", gitErr), "/source", safeValue(canonical))})
		return Source{Identity: identity}
	}
	if class != "storage" {
		return resolveClassIdentity(canonical, class, identity, liveHostID, now)
	}
	configPath, prescriptionDiagnostics := prescriptionFile(canonical)
	if len(prescriptionDiagnostics) != 0 {
		if prescriptionDiagnostics[0].Code == "config_file_unreadable" {
			identity.State = "unavailable"
		}
		identity.Diagnostics = boundedDiagnostics(prescriptionDiagnostics)
		return Source{Identity: identity}
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		identity.State = "unavailable"
		identity.Diagnostics = boundedDiagnostics([]contract.ConfigDiagnostic{diagnostic("config_file_unreadable", fmt.Sprintf("storage prescription could not be read: %v", err), "/storage", nil)})
		return Source{Identity: identity}
	}
	storage, diagnostics := decodeStorage(data)
	if len(diagnostics) == 0 {
		diagnostics = validateStorage(&storage)
	}
	if len(diagnostics) != 0 {
		identity.Diagnostics = boundedDiagnostics(diagnostics)
		return Source{Identity: identity}
	}
	for _, cl := range storage.Classes {
		if cl.Judgment != nil {
			// A selected host directory may be nested below the source checkout.
			out, err := boundedexec.Run(context.Background(), "", append(os.Environ(), "GIT_OPTIONAL_LOCKS=0"), 10*time.Second, gittool.Path, "-C", canonical, "rev-parse", "--show-toplevel")
			if err == nil {
				cl.Judgment.PolicyRoot = strings.TrimSpace(string(out))
			}
		}
	}
	timeDiagnostics := validityDiagnostics(&storage)
	if len(timeDiagnostics) != 0 {
		identity.Diagnostics = boundedDiagnostics(timeDiagnostics)
		return Source{Identity: identity}
	}
	// validityDiagnostics has already proven both timestamps parse.
	validUntil, _ := time.Parse(time.RFC3339, storage.ValidUntil)
	identity.HostID = pointer(storage.HostID)
	identity.ReviewedAt = pointer(storage.ReviewedAt)
	identity.ValidUntil = pointer(storage.ValidUntil)
	if liveHostID == nil || storage.HostID != *liveHostID {
		identity.State = "host_mismatch"
		if liveHostID == nil {
			identity.Diagnostics = boundedDiagnostics([]contract.ConfigDiagnostic{diagnostic("live_host_id_unavailable", "live host identity could not be verified", "/host/id", nil)})
		} else {
			identity.Diagnostics = boundedDiagnostics([]contract.ConfigDiagnostic{diagnostic("config_host_mismatch", "prescription host_id does not match the live host", "/host_id", safeValue(storage.HostID))})
		}
		return Source{Identity: identity, Storage: &storage}
	}
	if clean != nil && !*clean {
		identity.State = "dirty"
		identity.Diagnostics = boundedDiagnostics([]contract.ConfigDiagnostic{diagnostic("config_source_dirty", "config source has uncommitted changes", "/clean", false)})
		return Source{Identity: identity, Storage: &storage}
	}
	if !now.Before(validUntil) {
		identity.State = "stale"
		identity.Diagnostics = boundedDiagnostics([]contract.ConfigDiagnostic{diagnostic("config_expired", "prescription validity has expired", "/valid_until", safeValue(storage.ValidUntil))})
		return Source{Identity: identity, Storage: &storage}
	}
	identity.State = "ready"
	return Source{Identity: identity, Storage: &storage}
}

// ResolveWithManagedClass preserves the explicit path as the highest authority.
// When no explicit path is supplied, a configured managed source is authoritative
// and no legacy pointer fallback is allowed for a missing host prescription.
func ResolveWithManagedClass(explicit string, liveHostID *string, now time.Time, paths configsource.Paths, class string) (Source, configsource.Status) {
	status := configsource.Inspect(paths, liveHostID)
	if explicit != "" {
		return ResolveClass(explicit, liveHostID, now, class), status
	}
	if !status.Configured {
		return ResolveClass("", liveHostID, now, class), status
	}
	if status.State == "unavailable" {
		return unavailable(pointer(paths.Checkout), "", diagnostic("config_source_inspection_unavailable", "managed config source could not be inspected: "+strings.Join(status.Diagnostics, "; "), "/source", nil)), status
	}
	if status.State == "malformed" {
		return Source{Identity: contract.Config{State: "malformed", Source: pointer(paths.Checkout), Commit: status.CheckoutCommit, Clean: status.CheckoutClean, RemoteFreshness: "unknown", Diagnostics: []contract.ConfigDiagnostic{diagnostic("config_source_state_invalid", "managed config source state or checkout has invalid content or a verified provenance mismatch", "/source", safeValue(paths.Checkout))}}}, status
	}
	if liveHostID == nil {
		return Source{Identity: contract.Config{State: "host_mismatch", Source: pointer(paths.Checkout), RemoteFreshness: "unknown", Diagnostics: []contract.ConfigDiagnostic{diagnostic("live_host_id_unavailable", "live host identity could not be verified for managed source selection", "/host/id", nil)}}}, status
	}
	if status.PrescriptionPath == nil {
		if status.State == "dirty" {
			return Source{Identity: contract.Config{State: "dirty", Source: pointer(paths.Checkout), Commit: status.CheckoutCommit, Clean: status.CheckoutClean, RemoteFreshness: "unknown", Diagnostics: []contract.ConfigDiagnostic{diagnostic("config_source_dirty", "managed config source checkout has uncommitted changes", "/clean", false)}}}, status
		}
		if status.State == "unapplied_checkout" {
			return Source{Identity: contract.Config{State: "malformed", Source: pointer(paths.Checkout), Commit: status.CheckoutCommit, Clean: status.CheckoutClean, RemoteFreshness: "unknown", Diagnostics: []contract.ConfigDiagnostic{diagnostic("config_source_unapplied_checkout", "managed checkout commit differs from its applied provenance record", "/commit", safeValue(pointerString(status.CheckoutCommit)))}}}, status
		}
		return Source{Identity: contract.Config{State: "host_mismatch", Source: pointer(paths.Checkout), HostID: pointer(*liveHostID), Commit: status.CheckoutCommit, Clean: status.CheckoutClean, RemoteFreshness: "unknown", Diagnostics: []contract.ConfigDiagnostic{diagnostic("config_host_not_enrolled", fmt.Sprintf("managed config source has no prescription for host id %s", *liveHostID), "/host/id", safeValue(*liveHostID))}}}, status
	}
	hostRoot := configsource.HostRoot(*status.PrescriptionPath)
	source := ResolveClass(hostRoot, liveHostID, now, class)
	if source.Identity.State == "unavailable" {
		return source, status
	}
	switch status.State {
	case "dirty":
		// Resolve observes repository-wide cleanliness and normally reaches this
		// state itself. Keep the override as a fail-closed cross-check.
		source.Identity.State = "dirty"
		source.Identity.Diagnostics = boundedDiagnostics([]contract.ConfigDiagnostic{diagnostic("config_source_dirty", "managed config source checkout has uncommitted changes", "/clean", false)})
	case "unapplied_checkout":
		source.Identity.State = "malformed"
		source.Identity.Diagnostics = boundedDiagnostics([]contract.ConfigDiagnostic{diagnostic("config_source_unapplied_checkout", "managed checkout commit differs from its applied provenance record", "/commit", safeValue(pointerString(status.CheckoutCommit)))})
	case "malformed":
		source.Identity.State = "malformed"
		source.Identity.Diagnostics = boundedDiagnostics([]contract.ConfigDiagnostic{diagnostic("config_source_state_invalid", "managed config source state or checkout has invalid content or a verified provenance mismatch", "/source", safeValue(paths.Checkout))})
	}
	if status.State == "ready" && !status.InSync {
		source.Identity.State = "malformed"
		source.Identity.Diagnostics = boundedDiagnostics([]contract.ConfigDiagnostic{diagnostic("config_source_reviewed_ref_mismatch", "managed checkout differs from the last explicitly fetched reviewed ref", "/commit", safeValue(pointerString(status.CheckoutCommit)))})
	}
	return source, status
}

func absent(source *string) Source {
	return Source{Identity: contract.Config{State: "absent", Source: source, RemoteFreshness: "unknown", Diagnostics: []contract.ConfigDiagnostic{}}}
}

func unavailable(source *string, digest string, diagnostics ...contract.ConfigDiagnostic) Source {
	result := malformed(source, digest, diagnostics...)
	result.Identity.State = "unavailable"
	return result
}

func malformed(source *string, digest string, diagnostics ...contract.ConfigDiagnostic) Source {
	var d *string
	if digest != "" {
		d = &digest
	}
	return Source{Identity: contract.Config{State: "malformed", Source: source, Digest: d, RemoteFreshness: "unknown", Diagnostics: boundedDiagnostics(diagnostics)}}
}

func pointer[T any](v T) *T { return &v }

func decodeStorage(data []byte) (Storage, []contract.ConfigDiagnostic) {
	jsonData := data
	var generic any
	if firstNonSpace(data) != '{' {
		value, err := parseYAML(data)
		if err != nil {
			return Storage{}, []contract.ConfigDiagnostic{diagnostic("config_yaml_invalid", err.Error(), "$", nil)}
		}
		generic = value
		jsonData, err = json.Marshal(value)
		if err != nil {
			return Storage{}, []contract.ConfigDiagnostic{diagnostic("config_decode_failed", "parsed YAML could not be represented as JSON", "$", nil)}
		}
	} else if err := rejectDuplicateJSONKeys(data); err != nil {
		path := "$"
		var located *locatedConfigError
		if errors.As(err, &located) {
			path = located.path
		}
		return Storage{}, []contract.ConfigDiagnostic{diagnostic("config_json_invalid", err.Error(), path, nil)}
	} else if err := json.Unmarshal(data, &generic); err != nil {
		return Storage{}, []contract.ConfigDiagnostic{diagnostic("config_json_invalid", err.Error(), "$", nil)}
	}
	if diagnostics := validateConfigShape(generic); len(diagnostics) != 0 {
		return Storage{}, diagnostics
	}
	var out Storage
	decoder := json.NewDecoder(bytes.NewReader(jsonData))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&out); err != nil {
		return Storage{}, []contract.ConfigDiagnostic{decodeDiagnostic(err)}
	}
	if decoder.More() {
		return Storage{}, []contract.ConfigDiagnostic{diagnostic("config_multiple_documents", "config source contains multiple documents", "$", nil)}
	}
	return out, nil
}

// validityDiagnostics holds the prescription-window checks Resolve applies after
// decodeStorage and validateStorage succeed. It was extracted verbatim from
// Resolve so the schema-agreement corpus can exercise the same document-level
// validation Resolve performs, without also invoking Resolve's filesystem, Git,
// and live-host-identity checks. No behavior change.
func validityDiagnostics(storage *Storage) []contract.ConfigDiagnostic {
	reviewed, reviewedErr := time.Parse(time.RFC3339, storage.ReviewedAt)
	validUntil, validErr := time.Parse(time.RFC3339, storage.ValidUntil)
	var diagnostics []contract.ConfigDiagnostic
	if reviewedErr != nil || !strings.HasSuffix(storage.ReviewedAt, "Z") {
		diagnostics = append(diagnostics, diagnostic("config_time_invalid", "reviewed_at must be a UTC RFC 3339 timestamp", "/reviewed_at", safeValue(storage.ReviewedAt)))
	}
	if validErr != nil || !strings.HasSuffix(storage.ValidUntil, "Z") {
		diagnostics = append(diagnostics, diagnostic("config_time_invalid", "valid_until must be a UTC RFC 3339 timestamp", "/valid_until", safeValue(storage.ValidUntil)))
	}
	if reviewedErr == nil && validErr == nil && !validUntil.After(reviewed) {
		diagnostics = append(diagnostics, diagnostic("config_time_order_invalid", "valid_until must be later than reviewed_at", "/valid_until", safeValue(storage.ValidUntil)))
	}
	return diagnostics
}

// prescriptionFile returns the single storage prescription inside a resolved
// config source directory. Exactly one of the accepted names may exist; zero and
// more than one are both fail-closed conditions with their own diagnostics.
func prescriptionFile(canonical string) (string, []contract.ConfigDiagnostic) {
	configPath := ""
	for _, candidate := range []string{"storage/ephemeral.yaml", "storage/ephemeral.yml", "storage/ephemeral.json"} {
		candidatePath := filepath.Join(canonical, candidate)
		st, statErr := os.Stat(candidatePath)
		if statErr != nil && !errors.Is(statErr, fs.ErrNotExist) {
			return "", []contract.ConfigDiagnostic{diagnostic("config_file_unreadable", fmt.Sprintf("storage prescription could not be inspected: %v", statErr), "/storage", nil)}
		}
		if statErr == nil && st.Mode().IsRegular() {
			if configPath != "" {
				return "", []contract.ConfigDiagnostic{diagnostic("config_file_ambiguous", "config source contains more than one storage prescription", "/storage", nil)}
			}
			configPath = candidatePath
		}
	}
	if configPath == "" {
		return "", []contract.ConfigDiagnostic{diagnostic("config_file_missing", "config source has no storage prescription", "/storage", nil)}
	}
	return configPath, nil
}

// LintClass is the per-class summary a clean lint reports.
type LintClass struct {
	Name        string `json:"name"`
	Eligibility string `json:"eligibility"`
	Handler     string `json:"handler"`
	RootCount   int    `json:"root_count"`
}

// LintReport is the verdict of an off-host prescription lint. Diagnostics are
// the failures that make the document invalid anywhere; Warnings are conditions
// that are true only of this moment (an elapsed validity window) and therefore
// never fail a document review.
type LintReport struct {
	Documents     []Prescription              `json:"documents"`
	Limited       bool                        `json:"-"`
	Directory     string                      `json:"directory"`
	Prescription  string                      `json:"prescription_path"`
	SchemaVersion string                      `json:"schema_version"`
	HostID        string                      `json:"host_id"`
	ReviewedAt    string                      `json:"reviewed_at"`
	ValidUntil    string                      `json:"valid_until"`
	Expired       bool                        `json:"expired"`
	ClassCount    int                         `json:"class_count"`
	Classes       []LintClass                 `json:"classes"`
	Warnings      []contract.ConfigDiagnostic `json:"warnings"`
	Diagnostics   []contract.ConfigDiagnostic `json:"-"`
}

// lintStorageData shares the runtime's storage validation and preserves the
// original lint storage summary fields.
func lintStorageData(data []byte, now time.Time) LintReport {
	report := LintReport{Classes: []LintClass{}, Warnings: []contract.ConfigDiagnostic{}}
	fail := func(diagnostics ...contract.ConfigDiagnostic) LintReport {
		report.Diagnostics = boundedDiagnostics(diagnostics)
		return report
	}
	storage, diagnostics := decodeStorage(data)
	if len(diagnostics) == 0 {
		diagnostics = validateStorage(&storage)
	}
	if len(diagnostics) != 0 {
		return fail(diagnostics...)
	}
	if timeDiagnostics := validityDiagnostics(&storage); len(timeDiagnostics) != 0 {
		return fail(timeDiagnostics...)
	}
	// validityDiagnostics has already proven both timestamps parse.
	validUntil, _ := time.Parse(time.RFC3339, storage.ValidUntil)
	if !now.Before(validUntil) {
		report.Expired = true
		report.Warnings = append(report.Warnings, diagnostic("config_expired", "prescription validity has expired; lint reports this as a warning because it judges the document, not the moment", "/valid_until", safeValue(storage.ValidUntil)))
	}
	report.SchemaVersion = storage.SchemaVersion
	report.HostID = storage.HostID
	report.ReviewedAt = storage.ReviewedAt
	report.ValidUntil = storage.ValidUntil
	report.ClassCount = len(storage.Classes)
	for _, name := range sortedClassNames(storage.Classes) {
		class := storage.Classes[name]
		report.Classes = append(report.Classes, LintClass{Name: name, Eligibility: class.Eligibility, Handler: class.Handler, RootCount: len(class.Roots)})
	}
	return report
}

func sortedClassNames(classes map[string]Class) []string {
	names := make([]string, 0, len(classes))
	for name := range classes {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func validateConfigShape(value any) []contract.ConfigDiagnostic {
	c := newDiagnosticCollector()
	top, ok := value.(map[string]any)
	if !ok {
		c.add("config_type_invalid", "config root must be an object", "$", safeValue(value))
		return c.finish()
	}
	requireKeys(c, top, "/", "schema_version", "host_id", "reviewed_at", "valid_until", "headroom", "plans", "automatic", "classes")
	rejectUnknown(c, top, "/", "schema_version", "host_id", "reviewed_at", "valid_until", "headroom", "plans", "automatic", "supervisor", "claims_publisher", "classes")
	checkStrings(c, top, "/", "schema_version", "host_id", "reviewed_at", "valid_until")
	headroom, ok := top["headroom"].(map[string]any)
	if !ok {
		if _, exists := top["headroom"]; exists {
			c.add("config_type_invalid", "headroom must be an object", "/headroom", safeValue(top["headroom"]))
		}
	} else {
		requireKeys(c, headroom, "/headroom", "warn_free_gib", "critical_free_gib", "protected_reserve_gib", "growth_warn_gib_per_hour")
		rejectUnknown(c, headroom, "/headroom", "goal_free_gib", "target_free_gib", "warn_free_gib", "critical_free_gib", "protected_reserve_gib", "growth_warn_gib_per_hour")
		checkNumbers(c, headroom, "/headroom", "goal_free_gib", "target_free_gib", "warn_free_gib", "critical_free_gib", "protected_reserve_gib", "growth_warn_gib_per_hour")
		if v, present := headroom["goal_free_gib"]; present && v == nil {
			c.add("config_type_invalid", "goal_free_gib must be a number when present", "/headroom/goal_free_gib", nil)
		}
	}
	plans, ok := top["plans"].(map[string]any)
	if !ok {
		if _, exists := top["plans"]; exists {
			c.add("config_type_invalid", "plans must be an object", "/plans", safeValue(top["plans"]))
		}
	} else {
		requireKeys(c, plans, "/plans", "max_age_minutes")
		rejectUnknown(c, plans, "/plans", "max_age_minutes")
		checkIntegers(c, plans, "/plans", "max_age_minutes")
	}
	automatic, ok := top["automatic"].(map[string]any)
	if !ok {
		if _, exists := top["automatic"]; exists {
			c.add("config_type_invalid", "automatic must be an object", "/automatic", safeValue(top["automatic"]))
		}
	} else {
		requireKeys(c, automatic, "/automatic", "max_items", "max_bytes_gib")
		rejectUnknown(c, automatic, "/automatic", "max_items", "max_bytes_gib", "planning_timeout_seconds", "evaluation_timeout_seconds", "evaluation_workers", "shared_discovery_readers", "selection_order")
		checkIntegers(c, automatic, "/automatic", "max_items", "planning_timeout_seconds", "evaluation_timeout_seconds", "evaluation_workers", "shared_discovery_readers")
		if value, present := automatic["planning_timeout_seconds"]; present && value == nil {
			c.add("config_type_invalid", "planning timeout must be an integer", "/automatic/planning_timeout_seconds", nil)
		}
		if value, present := automatic["evaluation_timeout_seconds"]; present && value == nil {
			c.add("config_type_invalid", "evaluation timeout must be an integer", "/automatic/evaluation_timeout_seconds", nil)
		}
		if value, present := automatic["evaluation_workers"]; present && value == nil {
			c.add("config_type_invalid", "evaluation workers must be an integer", "/automatic/evaluation_workers", nil)
		}
		if value, present := automatic["shared_discovery_readers"]; present && value == nil {
			c.add("config_type_invalid", "shared discovery readers must be an integer", "/automatic/shared_discovery_readers", nil)
		}

		checkNumbers(c, automatic, "/automatic", "max_bytes_gib")
		if value, present := automatic["selection_order"]; present {
			order, ok := value.(string)
			if !ok {
				c.add("config_type_invalid", "selection order must be a string", "/automatic/selection_order", safeValue(value))
			} else if order != "" && order != "largest_candidate_bytes" && order != "candidate_path_lexicographic" {
				c.add("config_value_invalid", "selection order must be candidate_path_lexicographic or largest_candidate_bytes", "/automatic/selection_order", order)
			}
		}
	}
	if raw, exists := top["supervisor"]; exists {
		sup, ok := raw.(map[string]any)
		if !ok {
			c.add("config_type_invalid", "supervisor must be an object", "/supervisor", safeValue(raw))
		} else {
			requireKeys(c, sup, "/supervisor", "schedule")
			rejectUnknown(c, sup, "/supervisor", "schedule", "previous_authority", "freshness", "resource_priority", "scope", "owner", "wrapper_argv")
			if value, present := sup["wrapper_argv"]; present {
				validateSupervisorWrapperArgv(c, value, "/supervisor/wrapper_argv")
			}
			if value, present := sup["scope"]; present {
				if scope, ok := value.(string); !ok {
					c.add("config_type_invalid", "supervisor scope must be a string", "/supervisor/scope", safeValue(value))
				} else if scope != "user" && scope != "system" {
					c.add("config_value_out_of_range", "supervisor scope must be user or system", "/supervisor/scope", scope)
				}
			}
			if value, present := sup["owner"]; present {
				if _, ok := value.(string); !ok {
					c.add("config_type_invalid", "supervisor owner must be a string", "/supervisor/owner", safeValue(value))
				}
			}
			validateSupervisorPlacement(c, sup, "/supervisor")
			if value, present := sup["resource_priority"]; present {
				if priority, ok := value.(string); !ok {
					c.add("config_type_invalid", "resource priority must be a string", "/supervisor/resource_priority", safeValue(value))
				} else if priority != "background" && priority != "normal" {
					c.add("config_value_out_of_range", "resource priority must be background or normal", "/supervisor/resource_priority", priority)
				}
			}
			if schedule, ok := sup["schedule"].(map[string]any); !ok {
				c.add("config_type_invalid", "supervisor schedule must be an object", "/supervisor/schedule", safeValue(sup["schedule"]))
			} else {
				requireKeys(c, schedule, "/supervisor/schedule", "hour", "minute")
				rejectUnknown(c, schedule, "/supervisor/schedule", "hour", "minute", "interval_minutes")
				checkIntegers(c, schedule, "/supervisor/schedule", "hour", "minute", "interval_minutes")
				if value, present := schedule["interval_minutes"]; present && value == nil {
					c.add("config_type_invalid", "supervisor interval must be an integer", "/supervisor/schedule/interval_minutes", nil)
				}
			}
			// previous_authority is optional: absent means this host has no
			// earlier scheduler for the class, so there is nothing to cut over
			// from or reverse to. Present, it must name one completely.
			if raw, present := sup["previous_authority"]; !present {
			} else if previous, ok := raw.(map[string]any); !ok {
				c.add("config_type_invalid", "previous_authority must be an object", "/supervisor/previous_authority", safeValue(raw))
			} else {
				requireKeys(c, previous, "/supervisor/previous_authority", "unit", "path")
				rejectUnknown(c, previous, "/supervisor/previous_authority", "unit", "path")
				checkStrings(c, previous, "/supervisor/previous_authority", "unit", "path")
				// Checked here, where presence is known: a present but empty
				// member decodes to the same zero value as an absent one.
				if unit, ok := previous["unit"].(string); ok && strings.TrimSpace(unit) == "" {
					c.add("config_value_required", "previous authority unit is required", "/supervisor/previous_authority/unit", unit)
				}
				if path, ok := previous["path"].(string); ok && !filepath.IsAbs(path) {
					c.add("config_previous_authority_path_not_absolute", "previous authority path must be absolute", "/supervisor/previous_authority/path", path)
				}
			}
			if freshness, exists := sup["freshness"]; exists {
				freshnessObject, ok := freshness.(map[string]any)
				if !ok {
					c.add("config_type_invalid", "supervisor freshness must be an object", "/supervisor/freshness", safeValue(freshness))
				} else {
					requireKeys(c, freshnessObject, "/supervisor/freshness", "max_age_seconds")
					rejectUnknown(c, freshnessObject, "/supervisor/freshness", "max_age_seconds")
					checkIntegers(c, freshnessObject, "/supervisor/freshness", "max_age_seconds")
				}
			}
		}
	}
	checkClaimsPublisherShape(c, top)
	classes, ok := top["classes"].(map[string]any)
	if !ok || len(classes) == 0 {
		if _, exists := top["classes"]; exists {
			c.add("config_classes_invalid", "classes must be a non-empty object", "/classes", safeValue(top["classes"]))
		}
		return c.finish()
	}
	for _, name := range sortedKeys(classes) {
		raw := classes[name]
		classPath := joinPointer("/classes", name)
		class, ok := raw.(map[string]any)
		if !ok {
			c.add("config_type_invalid", fmt.Sprintf("class %s must be an object", name), classPath, safeValue(raw))
			continue
		}
		requireKeys(c, class, classPath, "eligibility", "handler", "handler_parameters", "roots", "name_globs", "protect_markers", "disposable_markers", "sentinels", "require_sentinels", "age", "exact_pins", "coverage", "description")
		rejectUnknown(c, class, classPath, "eligibility", "handler", "handler_parameters", "roots", "name_globs", "min_size_bytes", "entry_types", "protect_markers", "disposable_markers", "sentinels", "require_sentinels", "age", "retention", "exact_pins", "coverage", "description", "active_claim", "destroy", "vcs_synced", "evaluation_timeout_seconds", "judgment", "generated_fixture_proofs")
		checkStrings(c, class, classPath, "eligibility", "handler", "description")
		checkStringArrays(c, class, classPath, "name_globs", "protect_markers", "disposable_markers", "require_sentinels", "exact_pins", "entry_types")
		checkIntegers(c, class, classPath, "min_size_bytes", "evaluation_timeout_seconds")
		if value, present := class["evaluation_timeout_seconds"]; present && value == nil {
			c.add("config_type_invalid", "evaluation timeout must be an integer", classPath+"/evaluation_timeout_seconds", nil)
		}
		roots, ok := class["roots"].([]any)
		if !ok || len(roots) == 0 {
			if _, exists := class["roots"]; exists {
				c.add("config_roots_invalid", fmt.Sprintf("class %s roots must be a non-empty array", name), classPath+"/roots", safeValue(class["roots"]))
			}
		} else {
			for i, rawRoot := range roots {
				rootPath := fmt.Sprintf("%s/roots/%d", classPath, i)
				root, objectOK := rawRoot.(map[string]any)
				if !objectOK {
					c.add("config_type_invalid", fmt.Sprintf("class %s root %d must be an object", name, i), rootPath, safeValue(rawRoot))
					continue
				}
				requireKeys(c, root, rootPath, "path", "max_depth", "all_children", "exclude_names")
				rejectUnknown(c, root, rootPath, "path", "max_depth", "all_children", "exclude_names", "exclude_globs", "exclude_markers", "lifecycle", "optional")
				checkStrings(c, root, rootPath, "path", "lifecycle")
				if v, present := root["lifecycle"]; present && v != "ephemeral" && v != "durable" {
					c.add("config_value_invalid", "root lifecycle must be ephemeral or durable", rootPath+"/lifecycle", nil)
				}
				checkIntegers(c, root, rootPath, "max_depth")
				checkBools(c, root, rootPath, "all_children", "optional")
				checkStringArrays(c, root, rootPath, "exclude_names", "exclude_globs", "exclude_markers")
			}
		}
		coverage, ok := class["coverage"].(map[string]any)
		if !ok {
			if _, exists := class["coverage"]; exists {
				c.add("config_type_invalid", fmt.Sprintf("class %s coverage must be an object", name), classPath+"/coverage", safeValue(class["coverage"]))
			}
		} else {
			requireKeys(c, coverage, classPath+"/coverage", "min_discovered_items")
			rejectUnknown(c, coverage, classPath+"/coverage", "min_discovered_items", "min_matched_items", "min_eligible_items", "allow_no_matches")
			checkIntegers(c, coverage, classPath+"/coverage", "min_discovered_items", "min_matched_items", "min_eligible_items")
			// SPEC §7: min_eligible_items is optional and >= 1 when prescribed. The
			// decoded struct cannot distinguish an explicit 0 from absence, so the
			// raw document is the only place this rule can be enforced.
			if raw, exists := coverage["min_eligible_items"]; exists {
				if value, ok := raw.(float64); ok && value < 1 {
					c.add("config_value_out_of_range", fmt.Sprintf("class %s min_eligible_items must be at least 1 when present", name), classPath+"/coverage/min_eligible_items", safeValue(raw))
				}
			}
			_, hasFloor := coverage["min_matched_items"]
			_, hasException := coverage["allow_no_matches"]
			if hasFloor == hasException {
				c.add("config_coverage_choice_invalid", fmt.Sprintf("class %s coverage must contain exactly one of min_matched_items or allow_no_matches", name), classPath+"/coverage", nil)
			}
		}
		validateGeneratedFixtureProofs(c, classPath, class)
		validateKnownNestedObjects(c, name, classPath, class)
	}
	return c.finish()
}

func requireKeys(c *diagnosticCollector, object map[string]any, path string, keys ...string) {
	for _, key := range keys {
		if _, ok := object[key]; !ok {
			c.add("config_required_field_missing", fmt.Sprintf("missing required field %s", key), joinPointer(path, key), nil)
		}
	}
}

func validateKnownNestedObjects(c *diagnosticCollector, className, classPath string, class map[string]any) {
	objects := []struct {
		key     string
		allowed []string
	}{
		{"handler_parameters", []string{"discovery", "sub_actions"}},
		{"age", []string{"source", "min_age_hours", "critical_min_age_hours", "exclude_globs"}},
		{"retention", []string{"keep_most_recent", "size_floor_mib", "below_floor_min_age_hours"}},
		{"destroy", []string{"scope", "ephemeral_ttl_reclaim", "artifact_names", "ignored_copies_of", "ignored_disposal", "salvage", "salvage_root", "salvage_ignored", "salvage_ignored_max_bytes", "ignorable_untracked", "unique_work_salvage_after_hours", "recovery_review", "recovery_compaction", "pin_retention"}},
		{"active_claim", []string{"authority_id", "document"}},
		{"vcs_synced", []string{"remote", "merged_work"}},
		{"judgment", []string{"authority_id", "document", "policy", "max_items", "max_age_seconds", "run_timeout_seconds", "publisher"}},
	}
	for _, item := range objects {
		raw, exists := class[item.key]
		if !exists || (item.key == "retention" && raw == nil) {
			continue
		}
		object, ok := raw.(map[string]any)
		path := classPath + "/" + item.key
		if !ok {
			c.add("config_type_invalid", fmt.Sprintf("class %s %s must be an object", className, item.key), path, safeValue(raw))
			continue
		}
		rejectUnknown(c, object, path, item.allowed...)
		switch item.key {
		case "destroy":
			if v, present := object["ignored_disposal"]; present && v != "credentials_and_symlinks" {
				c.add("config_value_invalid", "ignored_disposal must be credentials_and_symlinks", path+"/ignored_disposal", nil)
			}
			// The decoded integer uses zero for omission; inspect presence here so
			// explicit zero cannot silently disable a prescribed salvage age.
			checkBools(c, object, path, "salvage_ignored", "ephemeral_ttl_reclaim")
			checkIntegers(c, object, path, "salvage_ignored_max_bytes")
			if raw, present := object["salvage_ignored_max_bytes"]; present && (raw == float64(0) || raw == int64(0) || raw == nil) {
				c.add("config_value_out_of_range", "salvage_ignored_max_bytes must be positive when present", path+"/salvage_ignored_max_bytes", raw)
			}
			if raw, present := object["recovery_review"]; present {
				review, ok := raw.(map[string]any)
				reviewPath := path + "/recovery_review"
				if !ok {
					c.add("config_type_invalid", "recovery_review must be an object", reviewPath, safeValue(raw))
				} else {
					rejectUnknown(c, review, reviewPath, "authority_id", "workspace", "subject_ref", "exchange_dir", "document", "regenerable_names", "max_items", "decision_max_age_hours", "compact_after_hours")
					// The exchange authority routes by directory; anx by
					// workspace and subject.
					if review["authority_id"] == "exchange" {
						requireKeys(c, review, reviewPath, "authority_id", "exchange_dir", "document", "regenerable_names")
					} else {
						requireKeys(c, review, reviewPath, "authority_id", "workspace", "subject_ref", "document", "regenerable_names")
					}
					checkStrings(c, review, reviewPath, "authority_id", "workspace", "subject_ref", "exchange_dir", "document")
					checkIntegers(c, review, reviewPath, "max_items", "decision_max_age_hours", "compact_after_hours")
					for _, key := range []string{"max_items", "decision_max_age_hours", "compact_after_hours"} {
						if v, present := review[key]; present && (v == nil || v == float64(0) || v == int64(0)) {
							c.add("config_value_out_of_range", key+" must be positive when present", reviewPath+"/"+key, v)
						}
					}
				}
			}
			if raw, present := object["recovery_compaction"]; present {
				compaction, ok := raw.(map[string]any)
				compactionPath := path + "/recovery_compaction"
				if !ok {
					c.add("config_type_invalid", "recovery_compaction must be an object", compactionPath, safeValue(raw))
				} else {
					rejectUnknown(c, compaction, compactionPath, "compact_after_hours", "regenerable_names", "disposable_ignored")
					checkBools(c, compaction, compactionPath, "disposable_ignored")
					requireKeys(c, compaction, compactionPath, "compact_after_hours", "regenerable_names")
					checkIntegers(c, compaction, compactionPath, "compact_after_hours")
				}
			}
			if raw, present := object["pin_retention"]; present {
				retention, ok := raw.(map[string]any)
				retentionPath := path + "/pin_retention"
				if !ok {
					c.add("config_type_invalid", "pin_retention must be an object", retentionPath, safeValue(raw))
				} else {
					rejectUnknown(c, retention, retentionPath, "repositories", "remote", "max_age_hours")
					requireKeys(c, retention, retentionPath, "repositories")
					checkStrings(c, retention, retentionPath, "remote")
					checkStringArrays(c, retention, retentionPath, "repositories")
					checkIntegers(c, retention, retentionPath, "max_age_hours")
					if v, present := retention["max_age_hours"]; present && (v == nil || v == float64(0) || v == int64(0)) {
						c.add("config_value_out_of_range", "max_age_hours must be positive when present", retentionPath+"/max_age_hours", v)
					}
				}
			}
			if raw, present := object["unique_work_salvage_after_hours"]; present {
				if raw == nil {
					c.add("config_type_invalid", "unique_work_salvage_after_hours must be an integer", path+"/unique_work_salvage_after_hours", nil)
				} else if raw == float64(0) || raw == int64(0) {
					c.add("config_value_out_of_range", "unique_work_salvage_after_hours must be at least 1 when present", path+"/unique_work_salvage_after_hours", raw)
				}
			}
		case "judgment":
			if raw, present := object["publisher"]; present {
				pub, ok := raw.(map[string]any)
				pubPath := path + "/publisher"
				if !ok {
					c.add("config_type_invalid", "judgment publisher must be an object", pubPath, safeValue(raw))
				} else {
					rejectUnknown(c, pub, pubPath, "adapter", "selector")
					requireKeys(c, pub, pubPath, "adapter")
					checkStrings(c, pub, pubPath, "adapter")
					if sel, present := pub["selector"]; present {
						if selector, ok := sel.(map[string]any); !ok {
							c.add("config_type_invalid", "judgment publisher selector must be an object", pubPath+"/selector", safeValue(sel))
						} else {
							rejectUnknown(c, selector, pubPath+"/selector", "family", "model", "harness", "version")
							checkStrings(c, selector, pubPath+"/selector", "family", "model", "harness", "version")
						}
					}
				}
			}
			requireKeys(c, object, path, "authority_id", "document", "policy")
			checkStrings(c, object, path, "authority_id", "document", "policy")
			checkIntegers(c, object, path, "max_items", "max_age_seconds", "run_timeout_seconds")
			for _, key := range []string{"max_items", "max_age_seconds", "run_timeout_seconds"} {
				if n, ok := object[key].(float64); ok && n <= 0 {
					c.add("config_value_out_of_range", "judgment limits must be positive", path+"/"+key, n)
				}
			}
		case "age":
			checkStrings(c, object, path, "source")
			checkNumbers(c, object, path, "min_age_hours", "critical_min_age_hours")
			checkStringArrays(c, object, path, "exclude_globs")
		case "retention":
			checkIntegers(c, object, path, "keep_most_recent")
			checkNumbers(c, object, path, "size_floor_mib", "below_floor_min_age_hours")
		case "handler_parameters":
			if discovery, ok := object["discovery"].(map[string]any); ok {
				rejectUnknown(c, discovery, path+"/discovery", "mode", "worktree_marker", "worktree_max_depth", "artifact_names", "artifact_max_depth", "prune_at_artifact_match", "prune_at_match")
				checkStrings(c, discovery, path+"/discovery", "mode", "worktree_marker")
				checkIntegers(c, discovery, path+"/discovery", "worktree_max_depth", "artifact_max_depth")
				checkStringArrays(c, discovery, path+"/discovery", "artifact_names")
				checkBools(c, discovery, path+"/discovery", "prune_at_artifact_match", "prune_at_match")
			} else if rawDiscovery, exists := object["discovery"]; exists {
				c.add("config_type_invalid", fmt.Sprintf("class %s discovery must be an object", className), path+"/discovery", safeValue(rawDiscovery))
			}
			if actions, ok := object["sub_actions"].([]any); ok {
				for i, rawAction := range actions {
					actionPath := fmt.Sprintf("%s/sub_actions/%d", path, i)
					if action, ok := rawAction.(map[string]any); ok {
						rejectUnknown(c, action, actionPath, "type", "relative_globs")
						checkStrings(c, action, actionPath, "type")
						checkStringArrays(c, action, actionPath, "relative_globs")
					} else {
						c.add("config_type_invalid", fmt.Sprintf("class %s sub-action must be an object", className), actionPath, safeValue(rawAction))
					}
				}
			} else if rawActions, exists := object["sub_actions"]; exists {
				c.add("config_type_invalid", fmt.Sprintf("class %s sub_actions must be an array", className), path+"/sub_actions", safeValue(rawActions))
			}
		}
	}
	if sentinels, ok := class["sentinels"].(map[string]any); ok {
		for _, sentinelName := range sortedKeys(sentinels) {
			sentinelPath := joinPointer(classPath+"/sentinels", sentinelName)
			if sentinel, ok := sentinels[sentinelName].(map[string]any); ok {
				rejectUnknown(c, sentinel, sentinelPath, "type", "parent_files_by_candidate", "parent_dirs_by_candidate", "container_names")
				checkStrings(c, sentinel, sentinelPath, "type")
				checkStringArrays(c, sentinel, sentinelPath, "container_names")
				if candidates, ok := sentinel["parent_files_by_candidate"].(map[string]any); ok {
					for _, candidate := range sortedKeys(candidates) {
						if files, ok := candidates[candidate].(map[string]any); ok {
							candidatePath := joinPointer(sentinelPath+"/parent_files_by_candidate", candidate)
							rejectUnknown(c, files, candidatePath, "all_of", "any_of")
							checkStringArrays(c, files, candidatePath, "all_of", "any_of")
						} else {
							c.add("config_type_invalid", fmt.Sprintf("class %s sentinel candidate mapping must be an object", className), joinPointer(sentinelPath+"/parent_files_by_candidate", candidate), safeValue(candidates[candidate]))
						}
					}
				} else if rawCandidates, exists := sentinel["parent_files_by_candidate"]; exists {
					c.add("config_type_invalid", fmt.Sprintf("class %s parent_files_by_candidate must be an object", className), sentinelPath+"/parent_files_by_candidate", safeValue(rawCandidates))
				}
				if candidates, ok := sentinel["parent_dirs_by_candidate"].(map[string]any); ok {
					for _, candidate := range sortedKeys(candidates) {
						if dirs, ok := candidates[candidate].(map[string]any); ok {
							candidatePath := joinPointer(sentinelPath+"/parent_dirs_by_candidate", candidate)
							rejectUnknown(c, dirs, candidatePath, "all_of", "any_of")
							checkStringArrays(c, dirs, candidatePath, "all_of", "any_of")
						} else {
							c.add("config_type_invalid", fmt.Sprintf("class %s sentinel candidate mapping must be an object", className), joinPointer(sentinelPath+"/parent_dirs_by_candidate", candidate), safeValue(candidates[candidate]))
						}
					}
				} else if rawCandidates, exists := sentinel["parent_dirs_by_candidate"]; exists {
					c.add("config_type_invalid", fmt.Sprintf("class %s parent_dirs_by_candidate must be an object", className), sentinelPath+"/parent_dirs_by_candidate", safeValue(rawCandidates))
				}
			} else {
				c.add("config_type_invalid", fmt.Sprintf("class %s sentinel must be an object", className), sentinelPath, safeValue(sentinels[sentinelName]))
			}
		}
	} else if rawSentinels, exists := class["sentinels"]; exists {
		c.add("config_type_invalid", fmt.Sprintf("class %s sentinels must be an object", className), classPath+"/sentinels", safeValue(rawSentinels))
	}
	if coverage, ok := class["coverage"].(map[string]any); ok {
		if exception, ok := coverage["allow_no_matches"].(map[string]any); ok {
			path := classPath + "/coverage/allow_no_matches"
			rejectUnknown(c, exception, path, "reason", "expires_at")
			checkStrings(c, exception, path, "reason", "expires_at")
		} else if rawException, exists := coverage["allow_no_matches"]; exists {
			c.add("config_type_invalid", fmt.Sprintf("class %s allow_no_matches must be an object", className), classPath+"/coverage/allow_no_matches", safeValue(rawException))
		}
	}
}

func checkStrings(c *diagnosticCollector, object map[string]any, path string, keys ...string) {
	checkPrimitiveTypes(c, object, path, "string", func(value any) bool { _, ok := value.(string); return ok }, keys...)
}

func checkNumbers(c *diagnosticCollector, object map[string]any, path string, keys ...string) {
	checkPrimitiveTypes(c, object, path, "number", func(value any) bool {
		switch value.(type) {
		case float64, int64:
			return true
		default:
			return false
		}
	}, keys...)
}

func checkIntegers(c *diagnosticCollector, object map[string]any, path string, keys ...string) {
	checkPrimitiveTypes(c, object, path, "integer", func(value any) bool {
		switch number := value.(type) {
		case int64:
			return true
		case float64:
			return math.Trunc(number) == number
		default:
			return false
		}
	}, keys...)
}

func checkBools(c *diagnosticCollector, object map[string]any, path string, keys ...string) {
	checkPrimitiveTypes(c, object, path, "boolean", func(value any) bool { _, ok := value.(bool); return ok }, keys...)
}

func checkPrimitiveTypes(c *diagnosticCollector, object map[string]any, path, wanted string, valid func(any) bool, keys ...string) {
	for _, key := range keys {
		value, exists := object[key]
		if exists && value != nil && !valid(value) {
			c.add("config_type_invalid", fmt.Sprintf("%s must be a %s", key, wanted), joinPointer(path, key), safeValue(value))
		}
	}
}

func checkStringArrays(c *diagnosticCollector, object map[string]any, path string, keys ...string) {
	for _, key := range keys {
		value, exists := object[key]
		if !exists || value == nil {
			continue
		}
		items, ok := value.([]any)
		if !ok {
			c.add("config_type_invalid", fmt.Sprintf("%s must be an array", key), joinPointer(path, key), safeValue(value))
			continue
		}
		for i, item := range items {
			if _, ok := item.(string); !ok {
				c.add("config_type_invalid", fmt.Sprintf("%s item must be a string", key), fmt.Sprintf("%s/%d", joinPointer(path, key), i), safeValue(item))
			}
		}
	}
}

type diagnosticCollector struct {
	items   []contract.ConfigDiagnostic
	omitted int
}

func newDiagnosticCollector() *diagnosticCollector {
	return &diagnosticCollector{items: make([]contract.ConfigDiagnostic, 0, MaxDiagnostics)}
}

func (c *diagnosticCollector) add(code, message, path string, value any) {
	if len(c.items) < MaxDiagnostics {
		c.items = append(c.items, diagnostic(code, message, path, value))
		return
	}
	c.omitted++
}

func (c *diagnosticCollector) finish() []contract.ConfigDiagnostic {
	if c.omitted != 0 {
		c.items[MaxDiagnostics-1] = diagnostic("config_diagnostics_truncated", fmt.Sprintf("additional diagnostics omitted; at most %d diagnostics are reported", MaxDiagnostics), "$", MaxDiagnostics)
	}
	if c.items == nil {
		return []contract.ConfigDiagnostic{}
	}
	return c.items
}

func boundedDiagnostics(values []contract.ConfigDiagnostic) []contract.ConfigDiagnostic {
	c := newDiagnosticCollector()
	for _, value := range values {
		c.add(value.Code, value.Message, value.Path, value.Value)
	}
	return c.finish()
}

func diagnostic(code, message, path string, value any) contract.ConfigDiagnostic {
	return contract.ConfigDiagnostic{Code: code, Message: message, Path: path, Value: value}
}

func safeValue(value any) any {
	switch value.(type) {
	case string, bool, float64, float32, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return value
	default:
		return nil
	}
}

func decodeDiagnostic(err error) contract.ConfigDiagnostic {
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) {
		path := "$"
		if typeErr.Field != "" {
			parts := strings.Split(strings.ToLower(typeErr.Field), ".")
			path = ""
			for _, part := range parts {
				path = joinPointer(path, part)
			}
		}
		return diagnostic("config_type_invalid", err.Error(), path, nil)
	}
	return diagnostic("config_decode_failed", err.Error(), "$", nil)
}

func rejectUnknown(c *diagnosticCollector, object map[string]any, path string, allowed ...string) {
	known := make(map[string]bool, len(allowed))
	for _, key := range allowed {
		known[key] = true
	}
	for _, key := range sortedKeys(object) {
		if !known[key] {
			c.add("config_unknown_field", fmt.Sprintf("unknown field %s", key), joinPointer(path, key), safeValue(object[key]))
		}
	}
}

func sortedKeys(object map[string]any) []string {
	keys := make([]string, 0, len(object))
	for key := range object {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func joinPointer(base, element string) string {
	escaped := strings.ReplaceAll(strings.ReplaceAll(element, "~", "~0"), "/", "~1")
	if base == "" || base == "/" {
		return "/" + escaped
	}
	return base + "/" + escaped
}

type locatedConfigError struct {
	message string
	path    string
}

func (e *locatedConfigError) Error() string { return e.message }

func rejectDuplicateJSONKeys(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	var walk func(string) error
	walk = func(path string) error {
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
					duplicatePath := joinPointer(path, key)
					return &locatedConfigError{message: fmt.Sprintf("duplicate JSON key %q", key), path: duplicatePath}
				}
				seen[key] = true
				if err := walk(joinPointer(path, key)); err != nil {
					return err
				}
			}
			_, err = decoder.Token()
			return err
		case '[':
			index := 0
			for decoder.More() {
				if err := walk(fmt.Sprintf("%s/%d", path, index)); err != nil {
					return err
				}
				index++
			}
			_, err = decoder.Token()
			return err
		default:
			return fmt.Errorf("unexpected JSON delimiter")
		}
	}
	return walk("")
}

func firstNonSpace(data []byte) byte {
	for _, b := range data {
		if b != ' ' && b != '\t' && b != '\r' && b != '\n' {
			return b
		}
	}
	return 0
}

func validateStorage(s *Storage) []contract.ConfigDiagnostic {
	c := newDiagnosticCollector()
	check := func(failed bool, code, message, path string, value any) {
		if failed {
			c.add(code, message, path, safeValue(value))
		}
	}
	check(!acceptedStorageSchema(s.SchemaVersion), "config_schema_version_invalid", "schema_version must be one of "+strings.Join(AcceptedStorageSchemaVersions(), ", "), "/schema_version", s.SchemaVersion)
	check(s.HostID == "", "config_value_required", "host_id must not be empty", "/host_id", s.HostID)
	check(len(s.Classes) == 0, "config_classes_invalid", "classes must be a non-empty object", "/classes", nil)
	check(s.Plans.MaxAgeMinutes <= 0, "config_value_out_of_range", "max_age_minutes must be positive", "/plans/max_age_minutes", s.Plans.MaxAgeMinutes)
	check(s.Automatic.MaxItems <= 0 || s.Automatic.MaxItems > 10_000_000, "config_value_out_of_range", "max_items must be between 1 and 10000000", "/automatic/max_items", s.Automatic.MaxItems)
	check(s.Automatic.MaxBytesGiB < 0 || s.Automatic.MaxBytesGiB > 8_388_607, "config_value_out_of_range", "max_bytes_gib must be between 0 and 8388607", "/automatic/max_bytes_gib", s.Automatic.MaxBytesGiB)
	check(s.Automatic.SelectionOrder != "" && s.Automatic.SelectionOrder != "candidate_path_lexicographic" && s.Automatic.SelectionOrder != "largest_candidate_bytes", "config_value_invalid", "selection order must be candidate_path_lexicographic or largest_candidate_bytes", "/automatic/selection_order", s.Automatic.SelectionOrder)
	if s.Automatic.PlanningTimeoutSeconds != nil {
		v := *s.Automatic.PlanningTimeoutSeconds
		check(v < 1 || v > 900, "config_value_out_of_range", "planning timeout must be between 1 and 900 seconds", "/automatic/planning_timeout_seconds", v)
	}
	if s.Automatic.EvaluationTimeoutSeconds != nil {
		v := *s.Automatic.EvaluationTimeoutSeconds
		check(v < 1 || v > 2700, "config_value_out_of_range", "automatic evaluation timeout must be between 1 and 2700 seconds", "/automatic/evaluation_timeout_seconds", v)
	}
	if s.Automatic.EvaluationWorkers != nil {
		v := *s.Automatic.EvaluationWorkers
		check(v < 1 || v > 8, "config_value_out_of_range", "automatic evaluation workers must be between 1 and 8", "/automatic/evaluation_workers", v)
	}
	if s.Automatic.SharedDiscoveryReaders != nil {
		v := *s.Automatic.SharedDiscoveryReaders
		check(v < 1 || v > 16, "config_value_out_of_range", "shared discovery readers must be between 1 and 16", "/automatic/shared_discovery_readers", v)
	}

	validateClaimsPublisher(s, check)
	if s.Supervisor != nil {
		if s.Supervisor.ResourcePriority != nil {
			v := *s.Supervisor.ResourcePriority
			check(v != "background" && v != "normal", "config_value_out_of_range", "resource priority must be background or normal", "/supervisor/resource_priority", v)
		}
		if s.Supervisor.Schedule.IntervalMinutes != nil {
			v := *s.Supervisor.Schedule.IntervalMinutes
			check(v < 5 || v > 1440, "config_value_out_of_range", "supervisor interval must be between 5 and 1440 minutes", "/supervisor/schedule/interval_minutes", v)
		}
		check(s.Supervisor.Schedule.Hour < 0 || s.Supervisor.Schedule.Hour > 23, "config_value_out_of_range", "supervisor schedule hour must be between 0 and 23", "/supervisor/schedule/hour", s.Supervisor.Schedule.Hour)
		check(s.Supervisor.Schedule.Minute < 0 || s.Supervisor.Schedule.Minute > 59, "config_value_out_of_range", "supervisor schedule minute must be between 0 and 59", "/supervisor/schedule/minute", s.Supervisor.Schedule.Minute)
		if s.Supervisor.PreviousAuthority != (PreviousAuthority{}) {
			check(strings.TrimSpace(s.Supervisor.PreviousAuthority.Unit) == "", "config_value_required", "previous authority unit is required", "/supervisor/previous_authority/unit", s.Supervisor.PreviousAuthority.Unit)
			check(!filepath.IsAbs(s.Supervisor.PreviousAuthority.Path), "config_previous_authority_path_not_absolute", "previous authority path must be absolute", "/supervisor/previous_authority/path", s.Supervisor.PreviousAuthority.Path)
		}
		if s.Supervisor.Freshness != nil {
			check(s.Supervisor.Freshness.MaxAgeSeconds <= 0, "config_value_out_of_range", "supervisor freshness max_age_seconds must be positive", "/supervisor/freshness/max_age_seconds", s.Supervisor.Freshness.MaxAgeSeconds)
			check(s.Supervisor.Freshness.MaxAgeSeconds > math.MaxInt64/int64(time.Second), "config_value_out_of_range", "supervisor freshness max_age_seconds is too large", "/supervisor/freshness/max_age_seconds", s.Supervisor.Freshness.MaxAgeSeconds)
		}
		validateSupervisorPlacementStruct(check, s.Supervisor)
		validateSupervisorWrapperArgvStruct(check, s.Supervisor.WrapperArgv)
	}
	if goal := s.Headroom.GoalFreeGiB; goal != nil {
		check(*goal < 0 || *goal > 8_388_607, "config_value_out_of_range", "goal_free_gib must be between 0 and 8388607", "/headroom/goal_free_gib", *goal)
		check(*goal < s.Headroom.TargetFreeGiB, "config_value_out_of_range", "goal_free_gib must be at least target_free_gib", "/headroom/goal_free_gib", *goal)
	}
	check(s.Headroom.TargetFreeGiB < 0 || s.Headroom.TargetFreeGiB > 8_388_607, "config_value_out_of_range", "target_free_gib must be between 0 and 8388607", "/headroom/target_free_gib", s.Headroom.TargetFreeGiB)
	check(s.Headroom.TargetFreeGiB > 0 && s.Headroom.TargetFreeGiB <= s.Headroom.CriticalFreeGiB, "config_value_out_of_range", "target_free_gib must exceed critical_free_gib when configured", "/headroom/target_free_gib", s.Headroom.TargetFreeGiB)
	check(s.Headroom.WarnFreeGiB < 0, "config_value_out_of_range", "warn_free_gib must not be negative", "/headroom/warn_free_gib", s.Headroom.WarnFreeGiB)
	check(s.Headroom.CriticalFreeGiB < 0, "config_value_out_of_range", "critical_free_gib must not be negative", "/headroom/critical_free_gib", s.Headroom.CriticalFreeGiB)
	check(s.Headroom.ProtectedReserveGiB < 0, "config_value_out_of_range", "protected_reserve_gib must not be negative", "/headroom/protected_reserve_gib", s.Headroom.ProtectedReserveGiB)
	check(s.Headroom.GrowthWarnGiBHour < 0, "config_value_out_of_range", "growth_warn_gib_per_hour must not be negative", "/headroom/growth_warn_gib_per_hour", s.Headroom.GrowthWarnGiBHour)

	classNames := make([]string, 0, len(s.Classes))
	for name := range s.Classes {
		classNames = append(classNames, name)
	}
	sort.Strings(classNames)
	judgmentDocuments := map[string]bool{}
	for _, name := range classNames {
		class := s.Classes[name]
		classPath := joinPointer("/classes", name)
		if class.EvaluationTimeoutSeconds != nil {
			v := *class.EvaluationTimeoutSeconds
			check(v < 1 || v > 900, "config_value_out_of_range", "class evaluation timeout must be between 1 and 900 seconds", classPath+"/evaluation_timeout_seconds", v)
		}
		check(name == "", "config_class_name_invalid", "class name must not be empty", "/classes", name)
		check(class.Eligibility != "auto" && class.Eligibility != "review", "config_eligibility_invalid", fmt.Sprintf("class %s eligibility must be auto or review", name), classPath+"/eligibility", class.Eligibility)
		if class.Eligibility == "auto" && class.Handler == "worktree_reclaim" && (class.ActiveClaim == nil || class.ActiveClaim.Document == "") {
			check(true, "config_auto_worktree_claim_required", fmt.Sprintf("class %s is eligibility:auto on worktree_reclaim and must declare active_claim; absence of a human is not approval", name), classPath+"/active_claim", nil)
		}
		check(class.Handler != "bounded_tree" && class.Handler != "worktree_artifacts" && class.Handler != "worktree_reclaim", "config_handler_invalid", fmt.Sprintf("class %s handler is not supported", name), classPath+"/handler", class.Handler)
		check(class.Age.MinAgeHours < 0, "config_value_out_of_range", fmt.Sprintf("class %s min_age_hours must not be negative", name), classPath+"/age/min_age_hours", class.Age.MinAgeHours)
		if class.Age.CriticalMinAgeHours != nil {
			check(*class.Age.CriticalMinAgeHours < 0, "config_value_out_of_range", fmt.Sprintf("class %s critical_min_age_hours must not be negative", name), classPath+"/age/critical_min_age_hours", *class.Age.CriticalMinAgeHours)
			check(*class.Age.CriticalMinAgeHours > class.Age.MinAgeHours, "config_value_out_of_range", fmt.Sprintf("class %s critical_min_age_hours must not exceed min_age_hours", name), classPath+"/age/critical_min_age_hours", *class.Age.CriticalMinAgeHours)
		}
		check(class.Coverage.MinDiscoveredItems < 0, "config_value_out_of_range", fmt.Sprintf("class %s min_discovered_items must not be negative", name), classPath+"/coverage/min_discovered_items", class.Coverage.MinDiscoveredItems)
		check(class.Coverage.MinMatchedItems < 0, "config_value_out_of_range", fmt.Sprintf("class %s min_matched_items must not be negative", name), classPath+"/coverage/min_matched_items", class.Coverage.MinMatchedItems)
		check(class.Coverage.MinEligibleItems < 0, "config_value_out_of_range", fmt.Sprintf("class %s min_eligible_items must not be negative", name), classPath+"/coverage/min_eligible_items", class.Coverage.MinEligibleItems)
		check(len(class.Roots) == 0, "config_roots_invalid", fmt.Sprintf("class %s roots must be a non-empty array", name), classPath+"/roots", nil)
		check(class.Age.Source != "self" && class.Age.Source != "recursive" && class.Age.Source != "recursive_excluding", "config_age_source_invalid", fmt.Sprintf("class %s age source is not supported", name), classPath+"/age/source", class.Age.Source)
		check(class.Age.Source != "recursive_excluding" && len(class.Age.ExcludeGlobs) != 0, "config_age_exclusions_invalid", fmt.Sprintf("class %s age exclusions require recursive_excluding", name), classPath+"/age/exclude_globs", nil)
		check(hasDuplicates(class.ExactPins), "config_value_invalid", fmt.Sprintf("class %s exact_pins entries must be unique", name), classPath+"/exact_pins", nil)
		check(hasDuplicates(class.ProtectMarkers), "config_value_invalid", fmt.Sprintf("class %s protect_markers entries must be unique", name), classPath+"/protect_markers", nil)
		check(hasDuplicates(class.DisposableMarkers), "config_value_invalid", fmt.Sprintf("class %s disposable_markers entries must be unique", name), classPath+"/disposable_markers", nil)

		if j := class.Judgment; j != nil {
			check(judgmentDocuments[j.Document], "config_value_invalid", "judgment documents must be distinct per class", classPath+"/judgment/document", nil)
			judgmentDocuments[j.Document] = true
			check(class.Handler != "worktree_reclaim" || class.Destroy == nil || class.Destroy.Scope != "worktree" || class.Age.Source != "self", "config_value_invalid", "judgment requires whole-worktree reclaim with self age", classPath+"/judgment", nil)
			check(strings.TrimSpace(j.AuthorityID) == "" || !filepath.IsAbs(j.Document) || filepath.Clean(j.Document) != j.Document || !filepath.IsLocal(j.Policy) || j.Policy == "." || filepath.Clean(j.Policy) != j.Policy, "config_value_invalid", "judgment requires an authority, canonical absolute document and checkout-relative policy", classPath+"/judgment", nil)
			check(j.MaxItems < 0 || j.MaxItems > 200 || j.MaxAgeSeconds < 0 || j.MaxAgeSeconds > 21600 || (j.RunTimeoutSeconds != 0 && (j.RunTimeoutSeconds < 60 || j.RunTimeoutSeconds > 3600)), "config_value_out_of_range", "judgment limits exceed protocol bounds", classPath+"/judgment", nil)
			if p := j.Publisher; p != nil {
				pubPath := classPath + "/judgment/publisher"
				check(p.Adapter != "agentctl" && p.Adapter != "omp" && p.Adapter != "host", "config_value_invalid", fmt.Sprintf("class %s judgment publisher adapter must be agentctl, omp or host", name), pubPath+"/adapter", p.Adapter)
				check(p.Adapter == "agentctl" && (p.Selector == nil || (p.Selector.Family == "" && p.Selector.Model == "")), "config_value_required", fmt.Sprintf("class %s agentctl publisher needs a selector naming a family or model", name), pubPath+"/selector", nil)
				check(p.Adapter == "omp" && p.Selector != nil, "config_value_invalid", fmt.Sprintf("class %s legacy omp publisher takes no selector", name), pubPath+"/selector", nil)
				check(p.Adapter == "host" && p.Selector != nil, "config_value_invalid", fmt.Sprintf("class %s host publisher runs no model and takes no selector", name), pubPath+"/selector", nil)
				if sel := p.Selector; sel != nil {
					for field, value := range map[string]string{"family": sel.Family, "model": sel.Model, "harness": sel.Harness, "version": sel.Version} {
						check(value != "" && !publisherSelectorToken.MatchString(value), "config_value_invalid", fmt.Sprintf("class %s publisher selector %s must be a plain identifier", name, field), pubPath+"/selector/"+field, value)
					}
				}
			}
		}
		discovery := class.HandlerParameters.Discovery
		discoveryPath := classPath + "/handler_parameters/discovery"
		check(discovery.Mode != "bounded" && discovery.Mode != "staged_worktrees" && discovery.Mode != "linked_worktrees", "config_discovery_mode_invalid", fmt.Sprintf("class %s discovery mode is not supported", name), discoveryPath+"/mode", discovery.Mode)
		check((class.Handler == "bounded_tree") != (discovery.Mode == "bounded"), "config_handler_discovery_mismatch", fmt.Sprintf("class %s handler and discovery mode disagree", name), discoveryPath+"/mode", discovery.Mode)
		check((class.Handler == "worktree_reclaim") != (discovery.Mode == "linked_worktrees"), "config_handler_discovery_mismatch", fmt.Sprintf("class %s handler and discovery mode disagree", name), discoveryPath+"/mode", discovery.Mode)
		if class.Handler == "worktree_reclaim" {
			if class.Destroy == nil || (class.Destroy.Scope != "worktree" && class.Destroy.Scope != "artifacts") {
				check(true, "config_destroy_scope_invalid", fmt.Sprintf("class %s worktree_reclaim requires destroy.scope worktree or artifacts", name), classPath+"/destroy/scope", nil)
			}
			if class.Destroy != nil && class.Destroy.Scope == "worktree" && discovery.WorktreeMaxDepth < 0 {
				check(true, "config_value_out_of_range", fmt.Sprintf("class %s worktree_max_depth must not be negative", name), discoveryPath+"/worktree_max_depth", discovery.WorktreeMaxDepth)
			}
			if class.Destroy != nil && class.Destroy.Scope == "worktree" && !class.EphemeralReclaim() && (class.VcsSynced == nil || strings.TrimSpace(class.VcsSynced.Remote) == "") {
				check(true, "config_vcs_synced_required", fmt.Sprintf("class %s destroys whole worktrees and must name the remote whose advertised refs prove the head is recoverable", name), classPath+"/vcs_synced", nil)
			}
		}
		if len(class.GeneratedFixtureProofs) != 0 {
			check(class.Handler == "worktree_reclaim", "config_value_invalid", "generated_fixture_proofs applies only to generated artifact classes", classPath+"/generated_fixture_proofs", nil)
		}
		if class.Destroy != nil && class.Destroy.IgnoredCopiesOf != "" {
			check(class.Destroy.IgnoredCopiesOf != "primary_worktree", "config_value_invalid", fmt.Sprintf("class %s destroy.ignored_copies_of must be primary_worktree", name), classPath+"/destroy/ignored_copies_of", class.Destroy.IgnoredCopiesOf)
			check(class.Handler != "worktree_reclaim" || class.Destroy.Scope != "worktree", "config_value_invalid", fmt.Sprintf("class %s destroy.ignored_copies_of applies only to whole-worktree reclaim", name), classPath+"/destroy/ignored_copies_of", nil)
		}
		if d := class.Destroy; d != nil {
			if d.IgnoredDisposal != "" {
				check(d.IgnoredDisposal != "credentials_and_symlinks", "config_value_invalid", "ignored_disposal must be credentials_and_symlinks", classPath+"/destroy/ignored_disposal", nil)
				check(class.Handler != "worktree_reclaim" || d.Scope != "worktree", "config_value_invalid", "ignored_disposal requires whole-worktree reclaim", classPath+"/destroy/ignored_disposal", nil)
				for i, root := range class.Roots {
					check(root.Lifecycle != "ephemeral", "config_value_invalid", "ignored_disposal requires explicitly ephemeral roots", fmt.Sprintf("%s/roots/%d/lifecycle", classPath, i), nil)
				}
			}
			check(d.SalvageIgnoredMaxBytes < 0 || d.SalvageIgnoredMaxBytes > 1<<30, "config_value_out_of_range", "salvage_ignored_max_bytes must be between 1 and 1073741824 when present", classPath+"/destroy/salvage_ignored_max_bytes", d.SalvageIgnoredMaxBytes)
			check(d.SalvageIgnoredMaxBytes != 0 && !d.SalvageIgnored, "config_value_invalid", "salvage_ignored_max_bytes requires salvage_ignored", classPath+"/destroy/salvage_ignored_max_bytes", nil)
			check(d.SalvageIgnored && (d.Salvage != "patch" || d.Scope != "worktree" || class.Handler != "worktree_reclaim"), "config_value_invalid", "salvage_ignored requires whole-worktree patch salvage", classPath+"/destroy/salvage_ignored", nil)
		}

		if d := class.Destroy; d != nil && d.EphemeralTTLReclaim {
			check(!class.EphemeralReclaim() || class.Age.Source != "self" || d.SalvageRoot == "" || d.Salvage != "patch", "config_value_invalid", "ephemeral_ttl_reclaim requires whole-worktree reclaim with self age and a patch salvage root", classPath+"/destroy/ephemeral_ttl_reclaim", nil)
		}
		if class.Destroy != nil && (class.Destroy.Salvage != "" || class.Destroy.SalvageRoot != "") {
			d := class.Destroy
			check(d.Salvage != "patch", "config_value_invalid", fmt.Sprintf("class %s destroy.salvage must be patch", name), classPath+"/destroy/salvage", d.Salvage)
			check(!filepath.IsAbs(d.SalvageRoot) || filepath.Clean(d.SalvageRoot) != d.SalvageRoot || d.SalvageRoot == "/", "config_value_invalid", fmt.Sprintf("class %s destroy.salvage_root must be a canonical absolute directory", name), classPath+"/destroy/salvage_root", d.SalvageRoot)
			check(class.Handler != "worktree_reclaim" || d.Scope != "worktree" || (class.Judgment == nil && !class.EphemeralReclaim()), "config_value_invalid", fmt.Sprintf("class %s destroy.salvage requires judged or ephemeral whole-worktree reclaim", name), classPath+"/destroy/salvage", nil)
			for _, root := range class.Roots {
				check(root.Path == d.SalvageRoot || strings.HasPrefix(d.SalvageRoot, strings.TrimSuffix(root.Path, "/")+"/"), "config_value_invalid", fmt.Sprintf("class %s destroy.salvage_root must not lie inside a root it reclaims", name), classPath+"/destroy/salvage_root", d.SalvageRoot)
			}
			check(d.Salvage != "patch" || d.SalvageRoot == "", "config_value_required", fmt.Sprintf("class %s destroy.salvage patch requires salvage_root", name), classPath+"/destroy/salvage_root", nil)
		}
		if class.Destroy != nil && len(class.Destroy.IgnorableUntracked) != 0 {
			check(class.Handler != "worktree_reclaim" || class.Destroy.Scope != "worktree", "config_value_invalid", fmt.Sprintf("class %s destroy.ignorable_untracked applies only to whole-worktree reclaim", name), classPath+"/destroy/ignorable_untracked", nil)
			check(hasDuplicates(class.Destroy.IgnorableUntracked), "config_value_invalid", fmt.Sprintf("class %s destroy.ignorable_untracked entries must be unique", name), classPath+"/destroy/ignorable_untracked", nil)
			for i, pattern := range class.Destroy.IgnorableUntracked {
				check(!validUntrackedPattern(pattern), "config_value_invalid", fmt.Sprintf("class %s destroy.ignorable_untracked entry must be a literal relative artifact path or *.marker, without .. or absolute form", name), fmt.Sprintf("%s/destroy/ignorable_untracked/%d", classPath, i), pattern)
			}
		}
		if class.Destroy != nil && class.Destroy.RecoveryReview != nil {
			r := class.Destroy.RecoveryReview
			reviewPath := classPath + "/destroy/recovery_review"
			check(class.Handler != "worktree_reclaim" || class.Destroy.Scope != "worktree" || class.Judgment == nil || class.Destroy.Salvage != "patch" || class.Destroy.SalvageRoot == "", "config_value_invalid", fmt.Sprintf("class %s destroy.recovery_review applies only to judged whole-worktree reclaim with patch salvage", name), reviewPath, nil)
			check(r.AuthorityID != "anx" && r.AuthorityID != "exchange", "config_value_invalid", fmt.Sprintf("class %s recovery_review.authority_id must name a shipped reader (anx or exchange)", name), reviewPath+"/authority_id", r.AuthorityID)
			if r.AuthorityID == "exchange" {
				check(r.Workspace != "" || r.SubjectRef != "", "config_value_invalid", fmt.Sprintf("class %s recovery_review.workspace and subject_ref route anx asks; the exchange takes neither", name), reviewPath, nil)
				check(!filepath.IsAbs(r.ExchangeDir) || filepath.Clean(r.ExchangeDir) != r.ExchangeDir || r.ExchangeDir == "/", "config_value_invalid", fmt.Sprintf("class %s recovery_review.exchange_dir must be a canonical absolute directory", name), reviewPath+"/exchange_dir", r.ExchangeDir)
				check(r.ExchangeDir != "" && (r.Document == r.ExchangeDir || strings.HasPrefix(r.Document, strings.TrimSuffix(r.ExchangeDir, "/")+"/")), "config_value_invalid", fmt.Sprintf("class %s recovery_review.document must not lie inside the exchange directory deciders write to", name), reviewPath+"/document", r.Document)
				check(r.ExchangeDir != "" && class.Destroy.SalvageRoot != "" && (r.ExchangeDir == class.Destroy.SalvageRoot || strings.HasPrefix(r.ExchangeDir, strings.TrimSuffix(class.Destroy.SalvageRoot, "/")+"/")), "config_value_invalid", fmt.Sprintf("class %s recovery_review.exchange_dir must not lie inside the salvage root it reviews", name), reviewPath+"/exchange_dir", r.ExchangeDir)
			} else {
				check(r.ExchangeDir != "", "config_value_invalid", fmt.Sprintf("class %s recovery_review.exchange_dir applies only to the exchange authority", name), reviewPath+"/exchange_dir", r.ExchangeDir)
				check(!safeName(r.Workspace), "config_name_invalid", fmt.Sprintf("class %s recovery_review.workspace must be a safe name", name), reviewPath+"/workspace", r.Workspace)
				check(!strings.HasPrefix(r.SubjectRef, "card:") || !safeName(strings.TrimPrefix(r.SubjectRef, "card:")), "config_value_invalid", fmt.Sprintf("class %s recovery_review.subject_ref must be card:<slug>", name), reviewPath+"/subject_ref", r.SubjectRef)
			}
			check(!filepath.IsAbs(r.Document) || filepath.Clean(r.Document) != r.Document || r.Document == "/", "config_value_invalid", fmt.Sprintf("class %s recovery_review.document must be a canonical absolute path", name), reviewPath+"/document", r.Document)
			check(class.Destroy.SalvageRoot != "" && (r.Document == class.Destroy.SalvageRoot || strings.HasPrefix(r.Document, strings.TrimSuffix(class.Destroy.SalvageRoot, "/")+"/")), "config_value_invalid", fmt.Sprintf("class %s recovery_review.document must not lie inside the salvage root it reviews", name), reviewPath+"/document", r.Document)
			check(len(r.RegenerableNames) == 0 || len(r.RegenerableNames) > 32 || hasDuplicates(r.RegenerableNames), "config_value_invalid", fmt.Sprintf("class %s recovery_review.regenerable_names must list 1 to 32 unique names", name), reviewPath+"/regenerable_names", nil)
			for i, n := range r.RegenerableNames {
				check(!safeName(n), "config_name_invalid", fmt.Sprintf("class %s recovery_review.regenerable_names entry must be a safe basename", name), fmt.Sprintf("%s/regenerable_names/%d", reviewPath, i), n)
			}
			check(r.MaxItems < 0 || r.MaxItems > 20, "config_value_out_of_range", fmt.Sprintf("class %s recovery_review.max_items must be between 1 and 20", name), reviewPath+"/max_items", r.MaxItems)
			check(r.DecisionMaxAgeHours < 0 || r.DecisionMaxAgeHours > 168, "config_value_out_of_range", fmt.Sprintf("class %s recovery_review.decision_max_age_hours must be between 1 and 168", name), reviewPath+"/decision_max_age_hours", r.DecisionMaxAgeHours)
			check(r.CompactAfterHours < 0 || r.CompactAfterHours > 8760, "config_value_out_of_range", fmt.Sprintf("class %s recovery_review.compact_after_hours must be between 1 and 8760", name), reviewPath+"/compact_after_hours", r.CompactAfterHours)
		}
		if class.Destroy != nil && class.Destroy.RecoveryCompaction != nil {
			r := class.Destroy.RecoveryCompaction
			compactionPath := classPath + "/destroy/recovery_compaction"
			check(class.Handler != "worktree_reclaim" || class.Destroy.Scope != "worktree" || (class.Judgment == nil && !class.EphemeralReclaim()) || class.Destroy.Salvage != "patch" || class.Destroy.SalvageRoot == "", "config_value_invalid", fmt.Sprintf("class %s destroy.recovery_compaction requires judged or ephemeral whole-worktree reclaim with patch salvage", name), compactionPath, nil)
			check(class.Destroy.RecoveryReview != nil, "config_value_invalid", fmt.Sprintf("class %s destroy.recovery_compaction excludes recovery_review; set compact_after_hours inside recovery_review instead", name), compactionPath, nil)
			check(r.CompactAfterHours < 1 || r.CompactAfterHours > 8760, "config_value_out_of_range", fmt.Sprintf("class %s recovery_compaction.compact_after_hours must be between 1 and 8760", name), compactionPath+"/compact_after_hours", r.CompactAfterHours)
			check(len(r.RegenerableNames) == 0 || len(r.RegenerableNames) > 32 || hasDuplicates(r.RegenerableNames), "config_value_invalid", fmt.Sprintf("class %s recovery_compaction.regenerable_names must list 1 to 32 unique names", name), compactionPath+"/regenerable_names", nil)
			for i, n := range r.RegenerableNames {
				check(!safeName(n), "config_name_invalid", fmt.Sprintf("class %s recovery_compaction.regenerable_names entry must be a safe basename", name), fmt.Sprintf("%s/regenerable_names/%d", compactionPath, i), n)
			}
		}
		if class.Destroy != nil && class.Destroy.PinRetention != nil {
			p := class.Destroy.PinRetention
			pinPath := classPath + "/destroy/pin_retention"
			check(class.Handler != "worktree_reclaim" || class.Destroy.Scope != "worktree", "config_value_invalid", fmt.Sprintf("class %s destroy.pin_retention applies only to whole-worktree reclaim", name), pinPath, nil)
			check(len(p.Repositories) == 0 || len(p.Repositories) > 32 || hasDuplicates(p.Repositories), "config_value_invalid", fmt.Sprintf("class %s pin_retention.repositories must list 1 to 32 unique repositories", name), pinPath+"/repositories", nil)
			for i, repo := range p.Repositories {
				check(!filepath.IsAbs(repo) || filepath.Clean(repo) != repo || repo == "/", "config_value_invalid", fmt.Sprintf("class %s pin_retention.repositories entry must be a canonical absolute Git directory", name), fmt.Sprintf("%s/repositories/%d", pinPath, i), repo)
			}
			check(p.Remote != "" && !safeName(p.Remote), "config_name_invalid", fmt.Sprintf("class %s pin_retention.remote must be a safe remote name", name), pinPath+"/remote", p.Remote)
			check(p.MaxAgeHours != 0 && (p.MaxAgeHours < 168 || p.MaxAgeHours > 87600), "config_value_out_of_range", fmt.Sprintf("class %s pin_retention.max_age_hours must be between 168 and 87600", name), pinPath+"/max_age_hours", p.MaxAgeHours)
		}
		if class.Destroy != nil && class.Destroy.UniqueWorkSalvageAfterHours != 0 {
			check(class.Destroy.UniqueWorkSalvageAfterHours < 0 || class.Destroy.UniqueWorkSalvageAfterHours > 8760, "config_value_out_of_range", fmt.Sprintf("class %s destroy.unique_work_salvage_after_hours must be between 1 and 8760", name), classPath+"/destroy/unique_work_salvage_after_hours", class.Destroy.UniqueWorkSalvageAfterHours)
			check(class.Destroy.Salvage != "patch" || class.Destroy.SalvageRoot == "", "config_value_invalid", fmt.Sprintf("class %s destroy.unique_work_salvage_after_hours requires patch salvage: unique work is never dropped without a salvage artifact", name), classPath+"/destroy/unique_work_salvage_after_hours", nil)
			check(class.Handler != "worktree_reclaim" || class.Destroy.Scope != "worktree" || class.Judgment == nil, "config_value_invalid", fmt.Sprintf("class %s destroy.unique_work_salvage_after_hours applies only to judged whole-worktree reclaim", name), classPath+"/destroy/unique_work_salvage_after_hours", nil)
		}
		if mw := class.VcsSynced; mw != nil && mw.MergedWork != nil {
			check(!mw.MergedWork.PatchEquivalence && !mw.MergedWork.GitHubPulls, "config_value_invalid", fmt.Sprintf("class %s vcs_synced.merged_work must enable patch_equivalence or github_pulls", name), classPath+"/vcs_synced/merged_work", nil)
		}
		if class.VcsSynced != nil && (class.Handler != "worktree_reclaim" || class.Destroy == nil || class.Destroy.Scope != "worktree") {
			check(true, "config_value_invalid", fmt.Sprintf("class %s declares vcs_synced but only destroy-scope worktree_reclaim evaluates it", name), classPath+"/vcs_synced", nil)
		}
		if discovery.Mode == "staged_worktrees" {
			check(discovery.WorktreeMarker == "", "config_value_required", fmt.Sprintf("class %s worktree_marker must not be empty", name), discoveryPath+"/worktree_marker", discovery.WorktreeMarker)
			check(discovery.WorktreeMaxDepth < 0, "config_value_out_of_range", fmt.Sprintf("class %s worktree_max_depth must not be negative", name), discoveryPath+"/worktree_max_depth", discovery.WorktreeMaxDepth)
			check(len(discovery.ArtifactNames) == 0, "config_value_required", fmt.Sprintf("class %s artifact_names must not be empty", name), discoveryPath+"/artifact_names", nil)
			check(discovery.ArtifactMaxDepth < 0, "config_value_out_of_range", fmt.Sprintf("class %s artifact_max_depth must not be negative", name), discoveryPath+"/artifact_max_depth", discovery.ArtifactMaxDepth)
			check(!discovery.PruneAtArtifactMatch, "config_value_invalid", fmt.Sprintf("class %s prune_at_artifact_match must be true", name), discoveryPath+"/prune_at_artifact_match", discovery.PruneAtArtifactMatch)
			check(!safeName(discovery.WorktreeMarker), "config_name_invalid", fmt.Sprintf("class %s worktree marker must be a safe name", name), discoveryPath+"/worktree_marker", discovery.WorktreeMarker)
			for i, artifact := range discovery.ArtifactNames {
				check(!safeName(artifact), "config_name_invalid", fmt.Sprintf("class %s artifact name must be a safe name", name), fmt.Sprintf("%s/artifact_names/%d", discoveryPath, i), artifact)
			}
		}
		for i, action := range class.HandlerParameters.SubActions {
			actionPath := fmt.Sprintf("%s/handler_parameters/sub_actions/%d", classPath, i)
			check(action.Type != "prune_matching_descendants", "config_sub_action_type_invalid", fmt.Sprintf("class %s retained-item sub-action type is not supported", name), actionPath+"/type", action.Type)
			check(len(action.RelativeGlobs) == 0, "config_value_required", fmt.Sprintf("class %s retained-item sub-action requires relative_globs", name), actionPath+"/relative_globs", nil)
		}
		check(class.MinSizeBytes < 0, "config_value_out_of_range", fmt.Sprintf("class %s min_size_bytes must not be negative", name), classPath+"/min_size_bytes", class.MinSizeBytes)
		check(class.EntryTypes != nil && len(class.EntryTypes) == 0, "config_value_required", fmt.Sprintf("class %s entry_types must not be empty when present", name), classPath+"/entry_types", class.EntryTypes)
		check(hasDuplicates(class.EntryTypes), "config_value_invalid", fmt.Sprintf("class %s entry_types entries must be unique", name), classPath+"/entry_types", nil)
		for i, kind := range class.EntryTypes {
			check(kind != "directory" && kind != "file", "config_entry_type_invalid", fmt.Sprintf("class %s entry_types value is not directory or file", name), fmt.Sprintf("%s/entry_types/%d", classPath, i), kind)
		}
		if class.Retention != nil {
			check(class.Retention.KeepMostRecent < 0, "config_value_out_of_range", fmt.Sprintf("class %s keep_most_recent must not be negative", name), classPath+"/retention/keep_most_recent", class.Retention.KeepMostRecent)
			check(class.Retention.SizeFloorMiB < 0, "config_value_out_of_range", fmt.Sprintf("class %s size_floor_mib must not be negative", name), classPath+"/retention/size_floor_mib", class.Retention.SizeFloorMiB)
			check(class.Retention.BelowFloorMinAgeHours < 0, "config_value_out_of_range", fmt.Sprintf("class %s below_floor_min_age_hours must not be negative", name), classPath+"/retention/below_floor_min_age_hours", class.Retention.BelowFloorMinAgeHours)
		}
		if exception := class.Coverage.AllowNoMatches; exception != nil {
			expires, err := time.Parse(time.RFC3339, exception.ExpiresAt)
			check(err != nil || !strings.HasSuffix(exception.ExpiresAt, "Z") || expires.IsZero(), "config_no_match_expiry_invalid", fmt.Sprintf("class %s no-match exception expiry must be a UTC RFC 3339 timestamp", name), classPath+"/coverage/allow_no_matches/expires_at", exception.ExpiresAt)
			check(exception.Reason == "", "config_value_required", fmt.Sprintf("class %s no-match exception reason must not be empty", name), classPath+"/coverage/allow_no_matches/reason", exception.Reason)
		} else {
			check(class.Coverage.MinMatchedItems <= 0, "config_matched_floor_invalid", fmt.Sprintf("class %s requires a positive matched floor or an explicit allow_no_matches exception", name), classPath+"/coverage/min_matched_items", class.Coverage.MinMatchedItems)
		}
		for i, required := range class.RequireSentinels {
			sentinel, defined := class.Sentinels[required]
			check(!defined, "config_sentinel_undefined", fmt.Sprintf("class %s requires undefined sentinel %s", name, required), fmt.Sprintf("%s/require_sentinels/%d", classPath, i), required)
			if !defined || discovery.Mode != "staged_worktrees" {
				continue
			}
			switch sentinel.Type {
			case "parent_has_file", "enclosing_container_has_file":
				for j, artifact := range discovery.ArtifactNames {
					_, mapped := sentinel.ParentFilesByCandidate[artifact]
					check(!mapped, "config_artifact_sentinel_unmapped", fmt.Sprintf("class %s artifact name %s has no parent-file rule in required sentinel %s", name, artifact, required), fmt.Sprintf("%s/artifact_names/%d", discoveryPath, j), artifact)
					if sentinel.Type == "enclosing_container_has_file" && stringSliceContains(sentinel.ContainerNames, artifact) {
						check(true, "config_artifact_container_overlap", fmt.Sprintf("class %s artifact name %s is also a container name of required sentinel %s", name, artifact, required), fmt.Sprintf("%s/artifact_names/%d", discoveryPath, j), artifact)
					}
				}
			case "parent_has_dir":
				for j, artifact := range discovery.ArtifactNames {
					_, mapped := sentinel.ParentDirsByCandidate[artifact]
					check(!mapped, "config_artifact_sentinel_unmapped", fmt.Sprintf("class %s artifact name %s has no parent-dir rule in required sentinel %s", name, artifact, required), fmt.Sprintf("%s/artifact_names/%d", discoveryPath, j), artifact)
				}
			}
		}
		sentinelNames := make([]string, 0, len(class.Sentinels))
		for sentinelName := range class.Sentinels {
			sentinelNames = append(sentinelNames, sentinelName)
		}
		sort.Strings(sentinelNames)
		for _, sentinelName := range sentinelNames {
			sentinel := class.Sentinels[sentinelName]
			sentinelPath := joinPointer(classPath+"/sentinels", sentinelName)
			switch sentinel.Type {
			case "git_ignored", "git_tracked_empty":
				check(len(sentinel.ContainerNames) != 0, "config_value_invalid", fmt.Sprintf("class %s sentinel %s container_names is only valid on enclosing_container_has_file", name, sentinelName), sentinelPath+"/container_names", sentinel.ContainerNames)
				check(len(sentinel.ParentDirsByCandidate) != 0, "config_value_invalid", fmt.Sprintf("class %s sentinel %s parent_dirs_by_candidate is only valid on parent_has_dir", name, sentinelName), sentinelPath+"/parent_dirs_by_candidate", nil)
			case "parent_has_file":
				check(len(sentinel.ContainerNames) != 0, "config_value_invalid", fmt.Sprintf("class %s sentinel %s container_names is only valid on enclosing_container_has_file", name, sentinelName), sentinelPath+"/container_names", sentinel.ContainerNames)
				check(len(sentinel.ParentDirsByCandidate) != 0, "config_value_invalid", fmt.Sprintf("class %s sentinel %s parent_dirs_by_candidate is only valid on parent_has_dir", name, sentinelName), sentinelPath+"/parent_dirs_by_candidate", nil)
				validateParentFilesByCandidate(check, name, sentinelName, sentinelPath, sentinel.ParentFilesByCandidate)
			case "enclosing_container_has_file":
				check(len(sentinel.ContainerNames) == 0, "config_container_names_missing", fmt.Sprintf("class %s sentinel %s requires container_names", name, sentinelName), sentinelPath+"/container_names", nil)
				check(hasDuplicates(sentinel.ContainerNames), "config_value_invalid", fmt.Sprintf("class %s sentinel %s container_names entries must be unique", name, sentinelName), sentinelPath+"/container_names", nil)
				for i, container := range sentinel.ContainerNames {
					check(!safeName(container), "config_name_invalid", fmt.Sprintf("class %s sentinel %s container name must be a safe name", name, sentinelName), fmt.Sprintf("%s/container_names/%d", sentinelPath, i), container)
				}
				check(len(sentinel.ParentDirsByCandidate) != 0, "config_value_invalid", fmt.Sprintf("class %s sentinel %s parent_dirs_by_candidate is only valid on parent_has_dir", name, sentinelName), sentinelPath+"/parent_dirs_by_candidate", nil)
				validateParentFilesByCandidate(check, name, sentinelName, sentinelPath, sentinel.ParentFilesByCandidate)
			case "parent_has_dir":
				check(!storageSchemaAtLeast(s.SchemaVersion, "2.5"), "config_sentinel_type_invalid", fmt.Sprintf("class %s sentinel %s parent_has_dir requires schema_version 2.5 or later", name, sentinelName), sentinelPath+"/type", sentinel.Type)
				check(discovery.Mode != "staged_worktrees", "config_value_invalid", fmt.Sprintf("class %s sentinel %s parent_has_dir is only valid on staged_worktrees discovery", name, sentinelName), sentinelPath+"/type", sentinel.Type)
				check(len(sentinel.ContainerNames) != 0, "config_value_invalid", fmt.Sprintf("class %s sentinel %s container_names is only valid on enclosing_container_has_file", name, sentinelName), sentinelPath+"/container_names", sentinel.ContainerNames)
				check(len(sentinel.ParentFilesByCandidate) != 0, "config_value_invalid", fmt.Sprintf("class %s sentinel %s parent_files_by_candidate is only valid on parent_has_file and enclosing_container_has_file", name, sentinelName), sentinelPath+"/parent_files_by_candidate", nil)
				validateParentDirsByCandidate(check, name, sentinelName, sentinelPath, sentinel.ParentDirsByCandidate)
			case "git_object_garbage":
				check(!storageSchemaAtLeast(s.SchemaVersion, "2.6"), "config_sentinel_type_invalid", fmt.Sprintf("class %s sentinel %s git_object_garbage requires schema_version 2.6 or later", name, sentinelName), sentinelPath+"/type", sentinel.Type)
				check(class.Handler != "bounded_tree" || discovery.Mode != "bounded", "config_value_invalid", fmt.Sprintf("class %s sentinel %s git_object_garbage is only valid on bounded_tree with bounded discovery", name, sentinelName), sentinelPath+"/type", sentinel.Type)
				check(len(class.EntryTypes) != 1 || class.EntryTypes[0] != "file", "config_value_invalid", fmt.Sprintf("class %s sentinel %s git_object_garbage requires entry_types [file]", name, sentinelName), classPath+"/entry_types", class.EntryTypes)
				check(len(sentinel.ContainerNames) != 0, "config_value_invalid", fmt.Sprintf("class %s sentinel %s container_names is only valid on enclosing_container_has_file", name, sentinelName), sentinelPath+"/container_names", sentinel.ContainerNames)
				check(len(sentinel.ParentFilesByCandidate) != 0, "config_value_invalid", fmt.Sprintf("class %s sentinel %s parent_files_by_candidate is only valid on parent_has_file and enclosing_container_has_file", name, sentinelName), sentinelPath+"/parent_files_by_candidate", nil)
				check(len(sentinel.ParentDirsByCandidate) != 0, "config_value_invalid", fmt.Sprintf("class %s sentinel %s parent_dirs_by_candidate is only valid on parent_has_dir", name, sentinelName), sentinelPath+"/parent_dirs_by_candidate", nil)
			default:
				check(true, "config_sentinel_type_invalid", fmt.Sprintf("class %s sentinel %s type is not supported", name, sentinelName), sentinelPath+"/type", sentinel.Type)
			}
		}
		for i, marker := range class.ProtectMarkers {
			check(!safeName(marker), "config_name_invalid", fmt.Sprintf("class %s protect marker must be a safe name", name), fmt.Sprintf("%s/protect_markers/%d", classPath, i), marker)
			check(stringSliceContains(class.DisposableMarkers, marker), "config_marker_polarity_conflict", fmt.Sprintf("class %s gives marker %s both polarities", name, marker), fmt.Sprintf("%s/protect_markers/%d", classPath, i), marker)
		}
		for i, marker := range class.DisposableMarkers {
			check(!safeName(marker), "config_name_invalid", fmt.Sprintf("class %s disposable marker must be a safe name", name), fmt.Sprintf("%s/disposable_markers/%d", classPath, i), marker)
		}
		for i, pin := range class.ExactPins {
			check(!safeName(pin), "config_name_invalid", fmt.Sprintf("class %s exact pin must be a safe name", name), fmt.Sprintf("%s/exact_pins/%d", classPath, i), pin)
		}
		for i, root := range class.Roots {
			rootPath := fmt.Sprintf("%s/roots/%d", classPath, i)
			check(root.Lifecycle != "" && root.Lifecycle != "ephemeral" && root.Lifecycle != "durable", "config_value_invalid", "root lifecycle must be ephemeral or durable", rootPath+"/lifecycle", nil)
			check(!filepath.IsAbs(root.Path), "config_root_not_absolute", fmt.Sprintf("class %s root path must be absolute", name), rootPath+"/path", root.Path)
			check(filepath.Clean(root.Path) != root.Path, "config_root_not_canonical", fmt.Sprintf("class %s root path must be canonical", name), rootPath+"/path", root.Path)
			check(root.MaxDepth < 0, "config_value_out_of_range", fmt.Sprintf("class %s root max_depth must not be negative", name), rootPath+"/max_depth", root.MaxDepth)
			for j, excluded := range root.ExcludeNames {
				check(!safeName(excluded), "config_name_invalid", fmt.Sprintf("class %s excluded root name must be a safe name", name), fmt.Sprintf("%s/exclude_names/%d", rootPath, j), excluded)
			}
			for j, pattern := range root.ExcludeGlobs {
				_, err := filepath.Match(pattern, "probe")
				check(err != nil, "config_glob_invalid", fmt.Sprintf("class %s root exclude_globs pattern is not a valid glob", name), fmt.Sprintf("%s/exclude_globs/%d", rootPath, j), pattern)
			}
			check(hasDuplicates(root.ExcludeMarkers), "config_value_invalid", fmt.Sprintf("class %s root exclude_markers entries must be unique", name), rootPath+"/exclude_markers", nil)
			for j, marker := range root.ExcludeMarkers {
				check(!safeName(marker), "config_name_invalid", fmt.Sprintf("class %s excluded root marker must be a safe name", name), fmt.Sprintf("%s/exclude_markers/%d", rootPath, j), marker)
			}
		}
	}
	for leftIndex, leftName := range classNames {
		leftClass := s.Classes[leftName]
		for _, rightName := range classNames[leftIndex+1:] {
			rightClass := s.Classes[rightName]
			for _, leftRoot := range leftClass.Roots {
				for rightRootIndex, rightRoot := range rightClass.Roots {
					if !rootsProvablyOverlap(leftRoot, leftClass, rightRoot, rightClass) {
						continue
					}
					rightPath := fmt.Sprintf("%s/roots/%d/path", joinPointer("/classes", rightName), rightRootIndex)
					c.add("config_cross_class_root_overlap", fmt.Sprintf("classes %q and %q declare overlapping roots %q and %q", leftName, rightName, leftRoot.Path, rightRoot.Path), rightPath, map[string]any{
						"classes": []string{leftName, rightName}, "roots": []string{leftRoot.Path, rightRoot.Path},
					})
				}
			}
		}
	}
	return c.finish()
}

const (
	maxProjectDirCandidates = 32
	maxProjectDirPatterns   = 8
	maxProjectDirPatternLen = 64
)

func validateParentDirsByCandidate(check func(bool, string, string, string, any), className, sentinelName, sentinelPath string, dirs map[string]ParentDirs) {
	check(len(dirs) == 0, "config_candidate_mapping_missing", fmt.Sprintf("class %s sentinel %s requires a candidate mapping", className, sentinelName), sentinelPath+"/parent_dirs_by_candidate", nil)
	check(len(dirs) > maxProjectDirCandidates, "config_value_out_of_range", fmt.Sprintf("class %s sentinel %s candidate mapping exceeds %d keys", className, sentinelName, maxProjectDirCandidates), sentinelPath+"/parent_dirs_by_candidate", len(dirs))
	candidates := make([]string, 0, len(dirs))
	for candidate := range dirs {
		candidates = append(candidates, candidate)
	}
	sort.Strings(candidates)
	for _, candidate := range candidates {
		mapping := dirs[candidate]
		candidatePath := joinPointer(sentinelPath+"/parent_dirs_by_candidate", candidate)
		check(!safeName(candidate), "config_name_invalid", fmt.Sprintf("class %s sentinel %s candidate must be a safe name", className, sentinelName), candidatePath, candidate)
		check(len(mapping.AllOf) == 0 && len(mapping.AnyOf) == 0, "config_candidate_mapping_empty", fmt.Sprintf("class %s sentinel %s candidate mapping must name at least one project directory pattern", className, sentinelName), candidatePath, nil)
		check(len(mapping.AllOf) > maxProjectDirPatterns, "config_value_out_of_range", fmt.Sprintf("class %s sentinel %s all_of exceeds %d patterns", className, sentinelName, maxProjectDirPatterns), candidatePath+"/all_of", len(mapping.AllOf))
		check(len(mapping.AnyOf) > maxProjectDirPatterns, "config_value_out_of_range", fmt.Sprintf("class %s sentinel %s any_of exceeds %d patterns", className, sentinelName, maxProjectDirPatterns), candidatePath+"/any_of", len(mapping.AnyOf))
		reportProjectDirPatterns(check, className, sentinelName, candidatePath+"/all_of", candidates, mapping.AllOf)
		reportProjectDirPatterns(check, className, sentinelName, candidatePath+"/any_of", candidates, mapping.AnyOf)
	}
}

func reportProjectDirPatterns(check func(bool, string, string, string, any), className, sentinelName, listPath string, candidates, patterns []string) {
	for i, pattern := range patterns {
		patternPath := fmt.Sprintf("%s/%d", listPath, i)
		check(!validProjectDirPattern(pattern), "config_project_dir_pattern_invalid", fmt.Sprintf("class %s sentinel %s project directory pattern must be a leading * and a literal dot-suffix of at most %d bytes", className, sentinelName, maxProjectDirPatternLen), patternPath, pattern)
		if !validProjectDirPattern(pattern) {
			continue
		}
		for _, candidate := range candidates {
			matched, err := filepath.Match(pattern, candidate)
			if err != nil || !matched {
				continue
			}
			check(true, "config_project_dir_candidate_overlap", fmt.Sprintf("class %s sentinel %s pattern %s matches candidate %s", className, sentinelName, pattern, candidate), patternPath, pattern)
			break
		}
	}
}

// validProjectDirPattern admits "*.xcodeproj" and "*.xcworkspace" and rejects
// bare wildcards, path separators, and suffixes that still contain globs.
func validProjectDirPattern(pattern string) bool {
	if len(pattern) < 3 || len(pattern) > maxProjectDirPatternLen {
		return false
	}
	rest, ok := strings.CutPrefix(pattern, "*.")
	if !ok || rest == "" {
		return false
	}
	for i, r := range rest {
		switch {
		case r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z', r >= '0' && r <= '9':
		case i > 0 && (r == '.' || r == '_' || r == '-'):
		default:
			return false
		}
	}
	_, err := filepath.Match(pattern, "Name"+pattern[1:])
	return err == nil
}

func validateParentFilesByCandidate(check func(bool, string, string, string, any), className, sentinelName, sentinelPath string, files map[string]ParentFiles) {
	check(len(files) == 0, "config_candidate_mapping_missing", fmt.Sprintf("class %s sentinel %s requires a candidate mapping", className, sentinelName), sentinelPath+"/parent_files_by_candidate", nil)
	candidates := make([]string, 0, len(files))
	for candidate := range files {
		candidates = append(candidates, candidate)
	}
	sort.Strings(candidates)
	for _, candidate := range candidates {
		mapping := files[candidate]
		candidatePath := joinPointer(sentinelPath+"/parent_files_by_candidate", candidate)
		check(!safeName(candidate), "config_name_invalid", fmt.Sprintf("class %s sentinel %s candidate must be a safe name", className, sentinelName), candidatePath, candidate)
		check(len(mapping.AllOf) == 0 && len(mapping.AnyOf) == 0, "config_candidate_mapping_empty", fmt.Sprintf("class %s sentinel %s candidate mapping must name at least one parent file", className, sentinelName), candidatePath, nil)
		for i, file := range mapping.AllOf {
			check(!safeName(file), "config_name_invalid", fmt.Sprintf("class %s sentinel %s parent file must be a safe name", className, sentinelName), fmt.Sprintf("%s/all_of/%d", candidatePath, i), file)
		}
		for i, file := range mapping.AnyOf {
			check(!safeName(file), "config_name_invalid", fmt.Sprintf("class %s sentinel %s parent file must be a safe name", className, sentinelName), fmt.Sprintf("%s/any_of/%d", candidatePath, i), file)
		}
	}
}

func rootsProvablyOverlap(left Root, leftClass Class, right Root, rightClass Class) bool {
	if !rootWindowsOverlap(left, right) {
		return false
	}
	// Path windows overlap. Only treat the pair as disjoint when one root's
	// exclusions provably cover everything the other class could select.
	// Unprovable covering keeps the overlap: a false disjointness is a safety
	// failure.
	if selectionCoveredByExclusions(left, right, rightClass) || selectionCoveredByExclusions(right, left, leftClass) {
		return false
	}
	// Artifact strip and whole-tree reclaim are sequential phases on the
	// same worktree root: one selects generated artifact basenames, the
	// other selects linked worktree roots. That pair is disjoint by
	// handler, not by exclude_globs.
	if complementaryWorktreePhases(leftClass, rightClass) {
		return false
	}
	// Two staged artifact classes on one window are a subtree partition
	// only when a required enclosing-container class and the other class
	// mutually prune by literal exclude_names. Glob covering, an
	// unrequired sentinel, or a missing name keeps the overlap.
	if partitionedStagedWorktreeArtifacts(left, leftClass, right, rightClass) {
		return false
	}
	return true
}

func complementaryWorktreePhases(left, right Class) bool {
	return (worktreeArtifactPhase(left) && worktreeReclaimPhase(right)) || (worktreeArtifactPhase(right) && worktreeReclaimPhase(left))
}

func worktreeArtifactPhase(class Class) bool {
	return class.Handler == "worktree_artifacts" && class.HandlerParameters.Discovery.Mode == "staged_worktrees"
}

func worktreeReclaimPhase(class Class) bool {
	return class.Handler == "worktree_reclaim" && class.Destroy != nil && class.Destroy.Scope == "worktree" && class.HandlerParameters.Discovery.Mode == "linked_worktrees"
}

// partitionedStagedWorktreeArtifacts reports whether two staged artifact
// classes rooted at the same path cannot select inside each other's targets.
//
// Proven, in either orientation:
//   - roots start at the same path; nested roots could bypass ancestor pruning
//   - both handlers are worktree_artifacts / staged_worktrees
//   - the inner class requires enclosing_container_has_file with a non-empty
//     container_names list
//   - every inner container name is a literal member of the outer root's
//     exclude_names (outer walk SkipDir at those basenames at every depth)
//   - every outer discovery.artifact_names entry is a literal member of the
//     inner root's exclude_names (inner walk SkipDir at those basenames)
//
// excludedByRoot matches entry.Name() with no depth bound, so the outer
// scanner never enters the named containers and the inner scanner never
// enters an outer artifact directory. The required sentinel then confines
// inner eligibility to those containers. That is a document-stated subtree
// partition, not glob inference and not a filesystem probe.
func partitionedStagedWorktreeArtifacts(left Root, leftClass Class, right Root, rightClass Class) bool {
	if left.Path != right.Path || !worktreeArtifactPhase(leftClass) || !worktreeArtifactPhase(rightClass) {
		return false
	}
	return stagedArtifactSubtreePartition(left, leftClass, right, rightClass) || stagedArtifactSubtreePartition(right, rightClass, left, leftClass)
}

func stagedArtifactSubtreePartition(innerRoot Root, inner Class, outerRoot Root, outer Class) bool {
	containers := requiredEnclosingContainerNames(inner)
	artifacts := outer.HandlerParameters.Discovery.ArtifactNames
	if len(containers) == 0 || len(artifacts) == 0 {
		return false
	}
	return literalNamesCover(outerRoot.ExcludeNames, containers) && literalNamesCover(innerRoot.ExcludeNames, artifacts)
}

func requiredEnclosingContainerNames(class Class) []string {
	var names []string
	seen := map[string]struct{}{}
	for _, required := range class.RequireSentinels {
		sentinel, ok := class.Sentinels[required]
		if !ok || sentinel.Type != "enclosing_container_has_file" {
			continue
		}
		for _, name := range sentinel.ContainerNames {
			if name == "" {
				continue
			}
			if _, dup := seen[name]; dup {
				continue
			}
			seen[name] = struct{}{}
			names = append(names, name)
		}
	}
	return names
}

func literalNamesCover(exclude, selected []string) bool {
	if len(selected) == 0 {
		return false
	}
	for _, name := range selected {
		if !stringSliceContains(exclude, name) {
			return false
		}
	}
	return true
}

func rootWindowsOverlap(left, right Root) bool {
	if left.Path == right.Path {
		return validRootForOverlap(left) && validRootForOverlap(right)
	}
	return rootReaches(left, right.Path) || rootReaches(right, left.Path)
}

// selectionCoveredByExclusions reports whether excluder's exclude_globs and
// exclude_markers together provably cover everything the other class could
// select at otherRoot.
//
// Proven:
//   - all_children only if some exclude_glob is "*"
//   - every other name_glob is the same string as some exclude_glob, or "*"
//   - every other disposable_marker is the same string as some exclude_marker
//
// A class that selects by glob OR by marker is only disjoint if both sides of
// that union are excluded. An empty selector (no all_children, no name_globs,
// no disposable_markers) is not treated as covered: there is nothing to prove
// against, so the overlap stands.
//
// Not proven: glob-language covering (foo* vs *bar), complementary exclusions,
// or any covering that would require seeing the filesystem at validation.
func selectionCoveredByExclusions(excluder, otherRoot Root, other Class) bool {
	if otherRoot.AllChildren {
		return globListCoversAnyName(excluder.ExcludeGlobs)
	}
	hasName := len(other.NameGlobs) > 0
	hasMarkers := len(other.DisposableMarkers) > 0
	if !hasName && !hasMarkers {
		return false
	}
	if hasName && !excludeGlobsCoverPatterns(excluder.ExcludeGlobs, other.NameGlobs) {
		return false
	}
	if hasMarkers && !excludeMarkersCover(excluder.ExcludeMarkers, other.DisposableMarkers) {
		return false
	}
	return true
}

func excludeGlobsCoverPatterns(excludeGlobs, patterns []string) bool {
	if len(excludeGlobs) == 0 {
		return false
	}
	for _, pattern := range patterns {
		if !globListCoversPattern(excludeGlobs, pattern) {
			return false
		}
	}
	return true
}

func excludeMarkersCover(excludeMarkers, selected []string) bool {
	if len(excludeMarkers) == 0 {
		return false
	}
	for _, marker := range selected {
		if !stringSliceContains(excludeMarkers, marker) {
			return false
		}
	}
	return true
}

func globListCoversPattern(excludeGlobs []string, pattern string) bool {
	for _, glob := range excludeGlobs {
		if glob == "*" || glob == pattern {
			return true
		}
	}
	return false
}

func globListCoversAnyName(excludeGlobs []string) bool {
	for _, glob := range excludeGlobs {
		if glob == "*" {
			return true
		}
	}
	return false
}

func validRootForOverlap(root Root) bool {
	return root.MaxDepth >= 0 && filepath.IsAbs(root.Path) && filepath.Clean(root.Path) == root.Path
}

func rootReaches(root Root, descendant string) bool {
	if !validRootForOverlap(root) || !filepath.IsAbs(descendant) || filepath.Clean(descendant) != descendant {
		return false
	}
	relative, err := filepath.Rel(root.Path, descendant)
	if err != nil || relative == "." || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return false
	}
	for _, excluded := range root.ExcludeNames {
		for _, component := range strings.Split(relative, string(filepath.Separator)) {
			if component == excluded {
				return false
			}
		}
	}
	for _, pattern := range root.ExcludeGlobs {
		for _, component := range strings.Split(relative, string(filepath.Separator)) {
			ok, err := filepath.Match(pattern, component)
			if err != nil {
				continue
			}
			if ok {
				return false
			}
		}
	}
	// Without all_children, selection depends on globs or filesystem markers;
	// path ancestry alone cannot prove that this class claims the descendant.
	return root.AllChildren && pathComponentCount(relative) <= root.MaxDepth
}

func pathComponentCount(path string) int {
	if path == "." || path == "" {
		return 0
	}
	return len(strings.Split(path, string(filepath.Separator)))
}

func safeName(name string) bool {
	return name != "" && name != "." && name != ".." && filepath.Base(name) == name
}

// validUntrackedPattern accepts a relative worktree-root pattern for the
// ignorable-untracked allowlist: no absolute form, no parent traversal, no
// empty or dot entries, and no malformed glob.
func validUntrackedPattern(pattern string) bool {
	if pattern == "" || pattern == "." || pattern == ".." || strings.HasSuffix(pattern, "/") && strings.TrimSuffix(pattern, "/") == "" {
		return false
	}
	if filepath.IsAbs(pattern) {
		return false
	}
	// Only literal artifact paths and the narrow marker-file glob are admitted.
	// General globs cannot distinguish agent artifacts from unique source.
	if strings.ContainsAny(pattern, "*?[]\\") && pattern != "*.marker" {
		return false
	}
	clean := filepath.Clean(pattern)
	if clean == "" || clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return false
	}
	for _, segment := range strings.Split(strings.TrimSuffix(clean, string(filepath.Separator)), string(filepath.Separator)) {
		if segment == "" || segment == "." || segment == ".." {
			return false
		}
		if _, err := filepath.Match(segment, "probe"); err != nil {
			return false
		}
	}
	return true
}

func supervisorEffectiveScope(scope *string) string {
	if scope == nil {
		return "user"
	}
	return *scope
}

func validateSupervisorPlacement(c *diagnosticCollector, sup map[string]any, path string) {
	scope := supervisorEffectiveScope(nil)
	if raw, present := sup["scope"]; present {
		if typed, ok := raw.(string); ok {
			scope = typed
		}
	}
	ownerPresent := false
	var owner string
	if raw, present := sup["owner"]; present {
		if typed, ok := raw.(string); ok {
			ownerPresent = true
			owner = typed
		}
	}
	switch scope {
	case "user":
		if ownerPresent {
			c.add("config_value_invalid", "supervisor owner must be absent when scope is user or omitted", path+"/owner", owner)
		}
	case "system":
		if !ownerPresent {
			c.add("config_value_required", "supervisor owner is required when scope is system", path+"/owner", nil)
		} else if !posixAccountName(owner) {
			c.add("config_name_invalid", "supervisor owner must be a non-root POSIX account name", path+"/owner", owner)
		}
	}
}

func validateSupervisorPlacementStruct(check func(bool, string, string, string, any), spec *Supervisor) {
	if spec.Scope != nil {
		scope := *spec.Scope
		check(scope != "user" && scope != "system", "config_value_out_of_range", "supervisor scope must be user or system", "/supervisor/scope", scope)
	}
	scope := supervisorEffectiveScope(spec.Scope)
	switch scope {
	case "user":
		check(spec.Owner != nil, "config_value_invalid", "supervisor owner must be absent when scope is user or omitted", "/supervisor/owner", pointerString(spec.Owner))
	case "system":
		if spec.Owner == nil {
			check(true, "config_value_required", "supervisor owner is required when scope is system", "/supervisor/owner", nil)
			return
		}
		check(!posixAccountName(*spec.Owner), "config_name_invalid", "supervisor owner must be a non-root POSIX account name", "/supervisor/owner", *spec.Owner)
	}
}

func validateSupervisorWrapperArgv(c *diagnosticCollector, raw any, ptr string) {
	items, ok := raw.([]any)
	if !ok {
		c.add("config_type_invalid", "supervisor wrapper_argv must be an array of strings", ptr, safeValue(raw))
		return
	}
	if len(items) < 1 || len(items) > 16 {
		c.add("config_value_out_of_range", "supervisor wrapper_argv must contain between 1 and 16 entries", ptr, len(items))
		return
	}
	for i, item := range items {
		itemPtr := fmt.Sprintf("%s/%d", ptr, i)
		arg, ok := item.(string)
		if !ok {
			c.add("config_type_invalid", "supervisor wrapper_argv entries must be strings", itemPtr, safeValue(item))
			return
		}
		if arg == "" {
			c.add("config_value_required", "supervisor wrapper_argv entries must be non-empty", itemPtr, arg)
			continue
		}
		if !validSupervisorWrapperArg(arg) {
			c.add("config_value_invalid", "supervisor wrapper_argv entries must be printable ASCII without surrounding whitespace, quotes, commas, semicolons, backslashes, or systemd specifiers", itemPtr, safeValue(arg))
		}
		if i == 0 && (!filepath.IsAbs(arg) || filepath.Clean(arg) != arg) {
			c.add("config_value_invalid", "supervisor wrapper_argv[0] must be a canonical absolute path", itemPtr, arg)
		}
	}
}

func validateSupervisorWrapperArgvStruct(check func(bool, string, string, string, any), argv []string) {
	if len(argv) == 0 {
		return
	}
	check(len(argv) > 16, "config_value_out_of_range", "supervisor wrapper_argv must contain between 1 and 16 entries", "/supervisor/wrapper_argv", len(argv))
	for i, arg := range argv {
		itemPtr := fmt.Sprintf("/supervisor/wrapper_argv/%d", i)
		if arg == "" {
			check(true, "config_value_required", "supervisor wrapper_argv entries must be non-empty", itemPtr, arg)
			continue
		}
		if !validSupervisorWrapperArg(arg) {
			check(true, "config_value_invalid", "supervisor wrapper_argv entries must be printable ASCII without surrounding whitespace, quotes, commas, semicolons, backslashes, or systemd specifiers", itemPtr, safeValue(arg))
		}
		if i == 0 && (!filepath.IsAbs(arg) || filepath.Clean(arg) != arg) {
			check(true, "config_value_invalid", "supervisor wrapper_argv[0] must be a canonical absolute path", itemPtr, arg)
		}
	}
}

func validSupervisorWrapperArg(s string) bool {
	if s == "" || s[0] == ' ' || s[len(s)-1] == ' ' {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r > 0x7e || unicode.IsControl(r) {
			return false
		}
		switch r {
		case '"', '\'', '`', '$', '%', ',', ';', '\\':
			return false
		}
	}
	return true
}

// posixAccountName validates a portable POSIX login name shape. Account
// existence, UID 0, and home resolution are runtime adapter concerns.
func posixAccountName(name string) bool {
	if name == "" || name == "root" {
		return false
	}
	if strings.ContainsAny(name, "/\\ \t\r\n\x00;|$`&<>(){}[]!#*?'\"") || strings.Contains(name, "..") {
		return false
	}
	if name[0] == '-' {
		return false
	}
	if len(name) > 32 {
		return false
	}
	allDigits := true
	for i, r := range name {
		switch {
		case r >= '0' && r <= '9':
		default:
			allDigits = false
		}
		if i == 0 {
			if r != '_' && (r < 'a' || r > 'z') {
				return false
			}
			continue
		}
		if r != '_' && r != '-' && (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			return false
		}
	}
	return !allDigits
}

func hasDuplicates(values []string) bool {
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		if _, ok := seen[value]; ok {
			return true
		}
		seen[value] = struct{}{}
	}
	return false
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
	insideGit, err := hasGitMarker(root)
	if err != nil {
		return nil, nil, err
	}
	if !insideGit {
		return nil, nil, nil
	}
	out, err := boundedexec.Run(context.Background(), "", append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0"), 10*time.Second, gittool.Path, "--no-optional-locks", "-c", "core.fsmonitor=false", "-c", "core.untrackedCache=false", "-c", "gc.auto=0", "-c", "maintenance.auto=false", "-C", root, "status", "--porcelain=v1", "--untracked-files=all")
	if err != nil {
		return nil, nil, fmt.Errorf("read Git cleanliness: %w", err)
	}
	clean := len(out) == 0
	headOut, err := boundedexec.Run(context.Background(), "", append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0"), 10*time.Second, gittool.Path, "--no-optional-locks", "-c", "core.fsmonitor=false", "-c", "core.untrackedCache=false", "-c", "gc.auto=0", "-c", "maintenance.auto=false", "-C", root, "rev-parse", "HEAD")
	if err != nil {
		return &clean, nil, fmt.Errorf("read Git commit: %w", err)
	}
	commit := strings.TrimSpace(string(headOut))
	return &clean, &commit, nil
}

func hasGitMarker(root string) (bool, error) {
	current, err := filepath.Abs(root)
	if err != nil {
		return false, fmt.Errorf("resolve config path for Git detection: %w", err)
	}
	for {
		if _, err := os.Lstat(filepath.Join(current, ".git")); err == nil {
			return true, nil
		} else if !errors.Is(err, fs.ErrNotExist) {
			return false, fmt.Errorf("inspect Git marker: %w", err)
		}
		parent := filepath.Dir(current)
		if parent == current {
			return false, nil
		}
		current = parent
	}
}

func pointerString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// CleanupGoalFreeGiB separates cleanup cadence from the target SLO. Omission
// retains the target as the cleanup threshold; zero disables threshold cadence.
func (s *Storage) CleanupGoalFreeGiB() float64 {
	if s.Headroom.GoalFreeGiB != nil {
		return *s.Headroom.GoalFreeGiB
	}
	return s.Headroom.TargetFreeGiB
}

// SharedDiscoveryReaders is the per-group I/O bound, independent of class workers.
func (s *Storage) SharedDiscoveryReaders() int {
	if s != nil && s.Automatic.SharedDiscoveryReaders != nil {
		return *s.Automatic.SharedDiscoveryReaders
	}
	return 4
}
