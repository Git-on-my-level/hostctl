package comparison

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"hostctl/internal/canonical"
)

// RecipeSchemaVersion is the only recipe shape this harness records from.
// A recipe is not a config file that grows options over time; it is a dated
// claim about one run, so an unrecognized version is a refusal rather than a
// best-effort read.
const RecipeSchemaVersion = "1.0"

// A Recipe is the plan for one comparison run, written and committed BEFORE the
// run happens.
//
// It exists for one reason: the bundle schema lets a run assert
// tolerance.fixed_before_run = true, and an assertion nobody can check is
// decoration. The recipe is the checkable form of that assertion. Every number
// and field name a finding depends on -- the free-space tolerance, which fields
// are volatile, which classes are compared, which incumbent argv is the
// authority -- is chosen here, in a file whose sha256 and git cleanliness the
// recorder writes into the bundle notes. A tolerance widened after seeing the
// result moves the recipe digest, and a recipe that was dirty in git at record
// time says so in the bundle.
type Recipe struct {
	SchemaVersion string `json:"schema_version"`
	// Milestone is the PLAN.md milestone this run is offered as evidence for.
	Milestone string `json:"milestone"`
	// HostID must equal the host id hostctl reports during the run. The
	// recorder refuses a run whose host disagrees with the recipe, because a
	// bundle recorded on the wrong machine is worse than no bundle.
	HostID string `json:"host_id"`
	// HostNick is a human label only. Nothing keys on it.
	HostNick string `json:"host_nick"`
	// HostctlBinary is the hostctl under test. It may be relative (./hostctl)
	// because it is normally the just-built binary in the working tree; the
	// recorder resolves it and records both the resolved path and its sha256.
	HostctlBinary string `json:"hostctl_binary"`
	// ConfigPath is the prescription in force, passed to every hostctl call.
	ConfigPath string `json:"config_path"`

	Quiescence Quiescence     `json:"quiescence"`
	FreeSpace  FreeSpaceStep  `json:"free_space"`
	Classes    []ClassStep    `json:"classes"`
	Evidence   []EvidenceStep `json:"evidence"`

	// SourcePath and SourceDigest are filled in by LoadRecipe. They are not
	// part of the recipe document: a document cannot honestly state its own
	// digest.
	SourcePath   string `json:"-"`
	SourceDigest string `json:"-"`
}

// Quiescence names the structural claim the window rests on.
//
// The naive claim -- "the host was quiescent" -- is unachievable on a machine
// whose TMPDIR is one of the classes under test. What is achievable is that the
// *structure* of the inventory (containers, devices, mount points, thresholds)
// did not change, with the genuinely volatile members named in advance and
// removed before digesting. Naming them in advance is the whole point: a
// pointer added after seeing an unequal digest would be an explanation, not
// evidence.
type Quiescence struct {
	// Basis says why the remaining fields are the stable ones.
	Basis string `json:"basis"`
	// VolatilePointers are RFC 6901 JSON pointers into the storage inventory
	// result that are expected to move within the window and are removed
	// before the before/after digests are taken.
	VolatilePointers []string `json:"volatile_pointers"`
}

// FreeSpaceStep is the free-bytes comparison: hostctl's inventory capacity
// against the incumbent's own free-space reporter.
type FreeSpaceStep struct {
	IncumbentArgv []string `json:"incumbent_argv"`
	// ToleranceBytes is the absolute difference at or under which the two
	// readings are called within_tolerance rather than unequal.
	ToleranceBytes int64 `json:"tolerance_bytes"`
	// ToleranceBasis says why that number, and is copied verbatim into the
	// bundle's tolerance object. It is required: within_tolerance without a
	// stated basis is an unearned pass.
	ToleranceBasis         string `json:"tolerance_basis"`
	IncumbentTimeoutSecond int    `json:"incumbent_timeout_seconds,omitempty"`
}

// ClassStep is one storage class compared against one incumbent reaper.
type ClassStep struct {
	Class  string `json:"class"`
	Parser string `json:"parser"`
	// IncumbentArgv must be the reaper's DRY-RUN invocation. The recorder
	// cannot verify that from argv alone, which is exactly why the argv is
	// committed in advance and reproduced in the bundle's commands[].
	IncumbentArgv           []string `json:"incumbent_argv"`
	IncumbentTimeoutSeconds int      `json:"incumbent_timeout_seconds"`
}

// EvidenceKind mirrors the bundle schema's evidence kind enum. It is duplicated
// here rather than derived so that an unknown kind is rejected when the recipe
// is loaded -- before any command runs -- instead of when the finished bundle
// fails validation and the window is already gone.
type EvidenceKind string

const (
	EvidenceFilesystemSnapshot EvidenceKind = "filesystem_snapshot"
	EvidenceProcessSnapshot    EvidenceKind = "process_snapshot"
	EvidenceInventory          EvidenceKind = "inventory"
	EvidenceFreeSpace          EvidenceKind = "free_space"
	EvidenceLaunchdDomain      EvidenceKind = "launchd_domain"
	EvidenceCommandOutput      EvidenceKind = "command_output"
	EvidenceOther              EvidenceKind = "other"
)

// EvidenceKinds returns the kinds the bundle schema accepts, sorted.
func EvidenceKinds() []EvidenceKind {
	return []EvidenceKind{
		EvidenceCommandOutput,
		EvidenceFilesystemSnapshot,
		EvidenceFreeSpace,
		EvidenceInventory,
		EvidenceLaunchdDomain,
		EvidenceOther,
		EvidenceProcessSnapshot,
	}
}

// EvidenceMethod is how an evidence item is captured.
type EvidenceMethod string

const (
	// MethodListingDigest walks a directory to a stated depth and digests the
	// resulting listing.
	MethodListingDigest EvidenceMethod = "listing_digest"
	// MethodCommand runs a command and digests its stdout.
	MethodCommand EvidenceMethod = "command"
)

// EvidenceStep is one before/after observation to bracket the window with.
type EvidenceStep struct {
	Kind        EvidenceKind   `json:"kind"`
	Description string         `json:"description"`
	Path        string         `json:"path,omitempty"`
	Method      EvidenceMethod `json:"method"`
	// MaxDepth bounds a listing_digest walk. 0 means the named directory
	// itself only; it is not "unlimited", because an unbounded walk of a
	// scratch volume is not a bounded observation.
	MaxDepth       int      `json:"max_depth,omitempty"`
	Argv           []string `json:"argv,omitempty"`
	TimeoutSeconds int      `json:"timeout_seconds,omitempty"`
}

// LoadRecipe reads, validates, and digests a recipe.
//
// knownParsers is the incumbent parser registry (incumbent.Parsers()), passed
// in rather than imported so that this package -- which the hostctl binary must
// never link -- keeps no dependency on a parser registry at all.
//
// Validation is fail-closed in both directions: an unknown member in the JSON
// is an error, and every claim the recipe makes that the recorder will later
// rely on is checked here, while nothing has run yet.
func LoadRecipe(path string, knownParsers []string) (Recipe, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Recipe{}, fmt.Errorf("read recipe: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var recipe Recipe
	if err := decoder.Decode(&recipe); err != nil {
		return Recipe{}, fmt.Errorf("parse recipe %s: %w", path, err)
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return Recipe{}, fmt.Errorf("resolve recipe path: %w", err)
	}
	recipe.SourcePath = absolute
	recipe.SourceDigest = canonical.DigestBytes(data)
	if err := recipe.Validate(knownParsers); err != nil {
		return Recipe{}, fmt.Errorf("recipe %s: %w", path, err)
	}
	return recipe, nil
}

// Validate reports the first reason this recipe cannot be recorded from.
func (r Recipe) Validate(knownParsers []string) error {
	if r.SchemaVersion != RecipeSchemaVersion {
		return fmt.Errorf("schema_version %q is not %q", r.SchemaVersion, RecipeSchemaVersion)
	}
	if strings.TrimSpace(r.Milestone) == "" {
		return fmt.Errorf("milestone is empty: a bundle must say what it is evidence for")
	}
	if strings.TrimSpace(r.HostID) == "" {
		return fmt.Errorf("host_id is empty")
	}
	if strings.TrimSpace(r.HostctlBinary) == "" {
		return fmt.Errorf("hostctl_binary is empty")
	}
	if !filepath.IsAbs(r.ConfigPath) {
		return fmt.Errorf("config_path %q is not absolute", r.ConfigPath)
	}
	if strings.TrimSpace(r.Quiescence.Basis) == "" {
		return fmt.Errorf("quiescence.basis is empty: naming volatile fields without saying why is not a basis")
	}
	for _, pointer := range r.Quiescence.VolatilePointers {
		if !strings.HasPrefix(pointer, "/") {
			return fmt.Errorf("quiescence.volatile_pointers: %q is not an RFC 6901 pointer", pointer)
		}
	}
	if err := validateArgv("free_space.incumbent_argv", r.FreeSpace.IncumbentArgv); err != nil {
		return err
	}
	if r.FreeSpace.ToleranceBytes < 0 {
		return fmt.Errorf("free_space.tolerance_bytes is negative")
	}
	if strings.TrimSpace(r.FreeSpace.ToleranceBasis) == "" {
		return fmt.Errorf("free_space.tolerance_basis is empty: a tolerance without a stated basis cannot be recorded as fixed before the run")
	}
	if len(r.Classes) == 0 {
		return fmt.Errorf("classes is empty: a run that compares no class is not evidence")
	}
	parsers := map[string]bool{}
	for _, id := range knownParsers {
		parsers[id] = true
	}
	seen := map[string]bool{}
	for index, class := range r.Classes {
		label := fmt.Sprintf("classes[%d]", index)
		if strings.TrimSpace(class.Class) == "" {
			return fmt.Errorf("%s.class is empty", label)
		}
		if seen[class.Class] {
			return fmt.Errorf("%s: class %q appears twice; a class compared twice has two answers and no rule for choosing", label, class.Class)
		}
		seen[class.Class] = true
		if !parsers[class.Parser] {
			known := append([]string(nil), knownParsers...)
			sort.Strings(known)
			return fmt.Errorf("%s: unknown parser %q (registered: %s)", label, class.Parser, strings.Join(known, ", "))
		}
		if err := validateArgv(label+".incumbent_argv", class.IncumbentArgv); err != nil {
			return err
		}
		if class.IncumbentTimeoutSeconds <= 0 {
			return fmt.Errorf("%s.incumbent_timeout_seconds must be positive: an unbounded reaper run cannot be bracketed by a window", label)
		}
	}
	if len(r.Evidence) == 0 {
		return fmt.Errorf("evidence is empty: the bundle schema requires at least one before and after observation")
	}
	kinds := map[EvidenceKind]bool{}
	for _, kind := range EvidenceKinds() {
		kinds[kind] = true
	}
	for index, item := range r.Evidence {
		label := fmt.Sprintf("evidence[%d]", index)
		if !kinds[item.Kind] {
			return fmt.Errorf("%s: unknown kind %q", label, item.Kind)
		}
		if strings.TrimSpace(item.Description) == "" {
			return fmt.Errorf("%s.description is empty", label)
		}
		switch item.Method {
		case MethodListingDigest:
			if !filepath.IsAbs(item.Path) {
				return fmt.Errorf("%s.path %q is not absolute", label, item.Path)
			}
			if item.MaxDepth < 0 {
				return fmt.Errorf("%s.max_depth is negative", label)
			}
			if len(item.Argv) != 0 {
				return fmt.Errorf("%s: method listing_digest does not take argv", label)
			}
		case MethodCommand:
			if err := validateArgv(label+".argv", item.Argv); err != nil {
				return err
			}
			if item.Path != "" && !filepath.IsAbs(item.Path) {
				return fmt.Errorf("%s.path %q is not absolute", label, item.Path)
			}
		default:
			return fmt.Errorf("%s: unknown method %q", label, item.Method)
		}
	}
	return nil
}

// validateArgv requires a non-empty argv whose program is an absolute path.
//
// A relative program name is resolved against PATH at run time, so the bundle
// would record an argv that does not identify what actually ran. The incumbent
// is the authority this whole comparison is measured against; which binary it
// was cannot be left to the environment.
func validateArgv(label string, argv []string) error {
	if len(argv) == 0 {
		return fmt.Errorf("%s is empty", label)
	}
	if !filepath.IsAbs(argv[0]) {
		return fmt.Errorf("%s: program %q is not an absolute path; a PATH-resolved argv does not identify what ran", label, argv[0])
	}
	return nil
}
