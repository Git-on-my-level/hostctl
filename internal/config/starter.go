package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/contract"
)

// StarterSchemaVersion is the storage schema the starter prescription is
// written in. It is pinned rather than following StorageSchemaVersion so the
// starter's bytes (and the committed examples that mirror them) change only
// when someone deliberately changes the starter.
const StarterSchemaVersion = "2.6"

// StarterValidity is how long a starter prescription stays ready before a
// person must review it again. Every allow_no_matches exception it carries
// expires at the same instant.
const StarterValidity = 90 * 24 * time.Hour

// StarterProtectMarker is the protect marker every starter class honours: a
// file of this name inside a candidate keeps it, whatever else is true.
const StarterProtectMarker = "DISK_SPACE_KEEP"

// StarterParams are the host facts a starter prescription is rendered from.
// Every path must already be canonical and absolute; the renderer does not
// touch the filesystem.
type StarterParams struct {
	// GOOS selects the platform's cache layout: "darwin" or "linux".
	GOOS   string
	HostID string
	// Home is the account's home directory. Darwin cache roots and the npm
	// cache are derived from it.
	Home string
	// CacheHome is the platform cache directory: Home/Library/Caches on
	// Darwin, $XDG_CACHE_HOME or Home/.cache on Linux.
	CacheHome string
	// DerivedData is Xcode's default DerivedData directory (Darwin only).
	DerivedData string
	// NPMHome is the npm cache parent, normally Home/.npm.
	NPMHome string
	// WorktreeRoots are the directories that hold git checkouts and linked
	// worktrees. At least one is required.
	WorktreeRoots []string
	// ClaimsDocument is where the built-in claims publisher writes: a
	// per-account state path outside every class root.
	ClaimsDocument string
	ReviewedAt     time.Time
}

// StarterInvalidError carries the validator's diagnostics for a starter
// document that the shipped validator rejects, for example because a worktree
// root overlaps a cache root. A starter is never written in that state.
type StarterInvalidError struct {
	Diagnostics []contract.ConfigDiagnostic
}

func (e *StarterInvalidError) Error() string {
	return fmt.Sprintf("starter storage prescription failed validation (%d diagnostics)", len(e.Diagnostics))
}

// StarterCacheNames are the per-platform tool cache directories the starter
// selects under CacheHome: each is re-created by its tool on demand. Caches a
// tool cannot silently refill (browser downloads, toolchains) are left out.
func StarterCacheNames(goos string) []string {
	if goos == "darwin" {
		return []string{"Yarn", "go-build", "node-gyp", "pip"}
	}
	return []string{"go-build", "node-gyp", "pip", "yarn"}
}

// starterBuildManifests is the closed set of build-output directory names the
// starter reclaims inside worktrees, each with the manifest that must sit next
// to it. Without the manifest the directory is not provably that tool's output.
var starterBuildManifests = map[string]string{
	".build":       "Package.swift",
	".next":        "package.json",
	"node_modules": "package.json",
	"target":       "Cargo.toml",
}

// RenderStarter returns the starter storage prescription for params as
// indented JSON with a trailing newline. The document is validated by the same
// decoder and validator runtime loading uses; a document they reject is never
// returned. Every class is eligibility:review, so the starter can plan no
// action until a person acknowledges specific candidates.
func RenderStarter(params StarterParams) ([]byte, error) {
	if params.GOOS != "darwin" && params.GOOS != "linux" {
		return nil, fmt.Errorf("starter prescription is defined for darwin and linux, not %q", params.GOOS)
	}
	if params.HostID == "" {
		return nil, fmt.Errorf("starter prescription requires a host id")
	}
	if len(params.WorktreeRoots) == 0 {
		return nil, fmt.Errorf("starter prescription requires at least one worktree root")
	}
	paths := append([]string{params.Home, params.CacheHome, params.NPMHome, params.ClaimsDocument}, params.WorktreeRoots...)
	if params.GOOS == "darwin" {
		paths = append(paths, params.DerivedData)
	}
	for _, path := range paths {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path {
			return nil, fmt.Errorf("starter path %q must be canonical and absolute", path)
		}
	}
	reviewed := params.ReviewedAt.UTC().Truncate(time.Second)
	validUntil := reviewed.Add(StarterValidity).Format(time.RFC3339)
	noMatches := func(reason string) Coverage {
		return Coverage{AllowNoMatches: &NoMatchesException{Reason: reason, ExpiresAt: validUntil}}
	}
	worktreeRoots := make([]Root, 0, len(params.WorktreeRoots))
	for _, path := range params.WorktreeRoots {
		worktreeRoots = append(worktreeRoots, Root{Path: path, MaxDepth: 4, ExcludeNames: []string{}})
	}
	artifactNames := make([]string, 0, len(starterBuildManifests))
	for name := range starterBuildManifests {
		artifactNames = append(artifactNames, name)
	}
	sort.Strings(artifactNames)
	manifests := map[string]ParentFiles{}
	for _, name := range artifactNames {
		manifests[name] = ParentFiles{AllOf: []string{starterBuildManifests[name]}, AnyOf: []string{}}
	}

	// Both worktree classes read the built-in process observer: their
	// candidates live where an agent may be working. A missing or stale
	// document keeps every candidate, so claims are on from the first run.
	claim := func() *ActiveClaim {
		return &ActiveClaim{AuthorityID: ProcessClaimsAuthorityID, Document: params.ClaimsDocument}
	}
	classes := map[string]Class{}
	classes["worktree-build-output"] = starterClass(Class{
		Handler:     "worktree_artifacts",
		ActiveClaim: claim(),
		HandlerParameters: HandlerParameters{
			Discovery: Discovery{
				Mode:                 "staged_worktrees",
				WorktreeMarker:       ".git",
				WorktreeMaxDepth:     4,
				ArtifactNames:        artifactNames,
				ArtifactMaxDepth:     6,
				PruneAtArtifactMatch: true,
			},
		},
		Roots: worktreeRoots,
		Sentinels: map[string]Sentinel{
			"ignored":   {Type: "git_ignored"},
			"untracked": {Type: "git_tracked_empty"},
			"manifest":  {Type: "parent_has_file", ParentFilesByCandidate: manifests},
		},
		RequireSentinels: []string{"ignored", "manifest", "untracked"},
		// Recursive, not self: a build rewrites files deep inside target or
		// node_modules without touching the directory's own timestamp.
		Age:         AgePolicy{Source: "recursive", MinAgeHours: 168},
		Coverage:    noMatches("starter prescription: this host's normal count of build output directories is not known yet; replace this exception with a min_discovered_items floor once plans show it"),
		Description: "Build output (node_modules, .next, target, .build) inside git checkouts and worktrees under the declared roots: git-ignored, holding no tracked file, next to the manifest that regenerates it, with nothing inside changed for a week. Review only.",
	})
	classes["linked-worktrees"] = starterClass(Class{
		Handler:     "worktree_reclaim",
		ActiveClaim: claim(),
		HandlerParameters: HandlerParameters{
			Discovery: Discovery{Mode: "linked_worktrees", WorktreeMaxDepth: 4},
		},
		Roots: worktreeRoots,
		// Recursive: a file written inside the worktree does not refresh the
		// worktree directory's own timestamp.
		Age:         AgePolicy{Source: "recursive", MinAgeHours: 336},
		Coverage:    noMatches("starter prescription: this host's normal count of linked worktrees is not known yet; replace this exception with a min_discovered_items floor once plans show it"),
		Description: "Whole linked git worktrees under the declared roots, when nothing inside has changed for two weeks. Removed only through native git worktree removal, only when clean, holding no unique ignored content, and with HEAD contained in a ref the origin remote advertises. Review only.",
		Destroy:     &Destroy{Scope: "worktree"},
		VcsSynced:   &VcsSynced{Remote: "origin"},
	})
	cacheRoots := []Root{
		{Path: params.CacheHome, MaxDepth: 1, ExcludeNames: []string{}, Optional: true},
		{Path: params.NPMHome, MaxDepth: 1, ExcludeNames: []string{}, Optional: true},
	}
	cacheNames := append(StarterCacheNames(params.GOOS), "_cacache")
	sort.Strings(cacheNames)
	classes["tool-caches"] = starterClass(Class{
		Handler:     "bounded_tree",
		Roots:       cacheRoots,
		NameGlobs:   cacheNames,
		EntryTypes:  []string{"directory"},
		Age:         AgePolicy{Source: "recursive", MinAgeHours: 720},
		Coverage:    noMatches("starter prescription: a tool cache is absent until its tool first runs"),
		Description: "Package and build caches that their tools re-create on demand (" + strings.Join(cacheNames, ", ") + "), when nothing inside has changed for thirty days. Review only.",
	})
	if params.GOOS == "darwin" {
		classes["xcode-derived-data"] = starterClass(Class{
			Handler:     "bounded_tree",
			Roots:       []Root{{Path: params.DerivedData, MaxDepth: 1, AllChildren: true, ExcludeNames: []string{}, Optional: true}},
			EntryTypes:  []string{"directory"},
			Age:         AgePolicy{Source: "recursive", MinAgeHours: 336},
			Coverage:    noMatches("starter prescription: Xcode DerivedData is absent until Xcode first builds a project"),
			Description: "Per-project Xcode DerivedData folders, which Xcode rebuilds, when nothing inside has changed for two weeks. Review only.",
		})
	}

	storage := Storage{
		SchemaVersion: StarterSchemaVersion,
		HostID:        params.HostID,
		ReviewedAt:    reviewed.Format(time.RFC3339),
		ValidUntil:    validUntil,
		Classes:       classes,
		ClaimsPublisher: &ClaimsPublisher{
			Document:      params.ClaimsDocument,
			CoverageRoots: append([]string(nil), params.WorktreeRoots...),
		},
	}
	storage.Headroom.WarnFreeGiB = 50
	storage.Headroom.CriticalFreeGiB = 20
	storage.Headroom.ProtectedReserveGiB = 10
	storage.Headroom.GrowthWarnGiBHour = 10
	storage.Plans.MaxAgeMinutes = 30
	storage.Automatic.MaxItems = 500
	storage.Automatic.MaxBytesGiB = 100

	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(storage); err != nil {
		return nil, fmt.Errorf("encode starter prescription: %w", err)
	}
	data := buffer.Bytes()
	if diagnostics := ValidateStorageDocument(data); len(diagnostics) != 0 {
		return nil, &StarterInvalidError{Diagnostics: diagnostics}
	}
	return data, nil
}

// ValidateStorageDocument runs the runtime's document checks — decoding,
// semantic validation and the validity window's shape — on one storage
// prescription. It does not bind the document to a host, a clock or Git.
func ValidateStorageDocument(data []byte) []contract.ConfigDiagnostic {
	storage, diagnostics := decodeStorage(data)
	if len(diagnostics) == 0 {
		diagnostics = validateStorage(&storage)
	}
	if len(diagnostics) == 0 {
		diagnostics = validityDiagnostics(&storage)
	}
	return boundedDiagnostics(diagnostics)
}

// starterClass fills the members every starter class shares: review
// eligibility, the protect marker, and empty (never null) selection lists.
func starterClass(class Class) Class {
	class.Eligibility = "review"
	if class.HandlerParameters.Discovery.Mode == "" {
		class.HandlerParameters.Discovery.Mode = "bounded"
	}
	class.HandlerParameters.SubActions = []SubAction{}
	if class.NameGlobs == nil {
		class.NameGlobs = []string{}
	}
	class.ProtectMarkers = []string{StarterProtectMarker}
	class.DisposableMarkers = []string{}
	if class.Sentinels == nil {
		class.Sentinels = map[string]Sentinel{}
	}
	if class.RequireSentinels == nil {
		class.RequireSentinels = []string{}
	}
	class.Age.ExcludeGlobs = []string{}
	class.ExactPins = []string{}
	return class
}
