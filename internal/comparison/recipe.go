package comparison

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Git-on-my-level/hostctl/internal/canonical"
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

	Quiescence Quiescence `json:"quiescence"`
	// FreeSpace, Classes, and Status are each optional, and a recipe with none
	// of them is refused: a run that compares nothing is not evidence. They are
	// optional rather than required because which of them is available is a
	// property of the incumbent, not of the harness. An incumbent with no
	// per-class dry run has no classes to compare; an incumbent whose free-byte
	// reading comes out of its own status output has no separate free-space
	// reporter, and declaring one would mean inventing a measurement it does
	// not make.
	FreeSpace *FreeSpaceStep `json:"free_space,omitempty"`
	Classes   []ClassStep    `json:"classes,omitempty"`
	Status    *StatusStep    `json:"status,omitempty"`
	Evidence  []EvidenceStep `json:"evidence"`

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

// StatusStep is the whole-host comparison: what hostctl says about the host
// itself, held against what the incumbent says about it, field by field.
//
// It exists because a class-level comparison is not always available. An
// incumbent with no per-class dry run has no candidate set to be held to, and
// one whose plan takes half an hour cannot be bracketed by an observation
// window at all. What is still comparable on such a host is the description
// each tool gives of the host: which container it is looking at, how large it
// is, how full, how fast it is filling, which volumes it counts as part of it.
//
// The fields, their pointers, and their tolerances are named in the recipe
// before the run for the same reason every other number here is: choosing after
// the fact which fields to report turns a comparison into a search for whichever
// fields happened to agree.
type StatusStep struct {
	// HostctlCommand is the hostctl subcommand argv -- ["storage", "status"] --
	// without the binary and without --config. The recorder supplies both, so
	// the status step cannot name a different hostctl or a different
	// prescription than the rest of the run.
	HostctlCommand []string `json:"hostctl_command"`
	// IncumbentArgv is the incumbent's whole-host status invocation. It must be
	// read-only; as with the class reapers, the harness cannot verify that from
	// argv alone, which is why the argv is committed in advance and reproduced
	// in the bundle's commands[].
	IncumbentArgv           []string `json:"incumbent_argv"`
	IncumbentTimeoutSeconds int      `json:"incumbent_timeout_seconds,omitempty"`
	// Fields are the comparisons to make. An empty list is refused.
	Fields []StatusField `json:"fields"`
}

// StatusFieldKind is how one status field is compared.
//
// There are three kinds and there will not be more without a reason written
// down here. The temptation is to add an expression language so any two shapes
// can be related; the cost is that the recipe stops being a claim a reviewer can
// read and starts being a program a reviewer has to run. Each kind below
// corresponds to a claim that is true or false about the two tools, not to a
// transformation that makes them look alike.
type StatusFieldKind string

const (
	// StatusExact is JSON equality after decoding. It is for identity: the
	// container reference, a UUID, a mount point. Two tools naming the same
	// thing differently is a real disagreement, not a formatting difference.
	StatusExact StatusFieldKind = "exact"
	// StatusNumeric is a numeric comparison with an optional pre-declared
	// tolerance and an optional unit conversion.
	StatusNumeric StatusFieldKind = "numeric"
	// StatusCount compares how many members each side reports, not which.
	// hostctl names volumes disk3s1, an incumbent may name them "Macintosh HD"; the two
	// vocabularies are not comparable as sets, and pretending otherwise would
	// manufacture a disagreement out of naming. The entry records both actual
	// collections next to the counts so a reader can see what was not compared.
	StatusCount StatusFieldKind = "count"
)

// StatusFieldKinds returns the kinds a recipe may declare, sorted.
func StatusFieldKinds() []StatusFieldKind {
	return []StatusFieldKind{StatusCount, StatusExact, StatusNumeric}
}

// StatusField is one declared whole-host comparison.
type StatusField struct {
	// Field is the comparison entry's name in the bundle, used verbatim. Status
	// entries are host-level, so unlike the class entries they carry no prefix.
	Field string          `json:"field"`
	Kind  StatusFieldKind `json:"kind"`
	// HostctlPointer and IncumbentPointer are RFC 6901 pointers into each
	// tool's decoded output -- for hostctl, into the envelope's result member.
	// A pointer that does not resolve is recorded as unavailable rather than
	// skipped: a field nobody could read is not a field that agreed.
	HostctlPointer   string `json:"hostctl_pointer"`
	IncumbentPointer string `json:"incumbent_pointer"`
	// Tolerance is the absolute difference at or under which two numeric
	// readings are called within_tolerance. numeric only, non-negative, and a
	// non-zero value requires ToleranceBasis: within_tolerance without a stated
	// basis is an unearned pass. It is a json.Number so the value recorded in
	// the bundle is the one written in the recipe, digit for digit.
	Tolerance      *json.Number `json:"tolerance,omitempty"`
	ToleranceBasis string       `json:"tolerance_basis,omitempty"`
	// IncumbentScale multiplies the incumbent's reading before comparing, for
	// the case where the two tools report the same quantity in different units.
	// It requires IncumbentScaleBasis, because a unit conversion is a claim
	// about what the other tool's numbers mean -- if that claim is wrong, the
	// comparison is wrong in a way no finding code will show.
	IncumbentScale      *json.Number `json:"incumbent_scale,omitempty"`
	IncumbentScaleBasis string       `json:"incumbent_scale_basis,omitempty"`
}

// ToleranceValue returns the declared tolerance, or 0 when none was declared.
// It assumes Validate has run; an undeclared or unparsable tolerance is 0,
// which makes only exact equality agreeable.
func (f StatusField) ToleranceValue() float64 {
	if f.Tolerance == nil {
		return 0
	}
	value, err := f.Tolerance.Float64()
	if err != nil {
		return 0
	}
	return value
}

// ScaleValue returns the declared incumbent scale, or 1 when none was declared.
func (f StatusField) ScaleValue() float64 {
	if f.IncumbentScale == nil {
		return 1
	}
	value, err := f.IncumbentScale.Float64()
	if err != nil || value == 0 {
		return 1
	}
	return value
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

// EvidenceCapture controls which side of the comparison captures an item.
// Most evidence brackets the window. Attended or mutating fixtures run once,
// after the read-only comparison, so a recipe cannot multiply a human gate.
type EvidenceCapture string

const (
	EvidenceCaptureBoth  EvidenceCapture = "both"
	EvidenceCaptureAfter EvidenceCapture = "after"
)

// EvidenceStep is one observation associated with the comparison window.
type EvidenceStep struct {
	Kind        EvidenceKind   `json:"kind"`
	Description string         `json:"description"`
	Path        string         `json:"path,omitempty"`
	Method      EvidenceMethod `json:"method"`
	// Capture defaults to both. "after" is reserved for a fixture that has a
	// side effect or human gate and therefore must execute exactly once.
	Capture EvidenceCapture `json:"capture,omitempty"`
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
	if r.FreeSpace != nil {
		if err := validateArgv("free_space.incumbent_argv", r.FreeSpace.IncumbentArgv); err != nil {
			return err
		}
		if r.FreeSpace.ToleranceBytes < 0 {
			return fmt.Errorf("free_space.tolerance_bytes is negative")
		}
		if strings.TrimSpace(r.FreeSpace.ToleranceBasis) == "" {
			return fmt.Errorf("free_space.tolerance_basis is empty: a tolerance without a stated basis cannot be recorded as fixed before the run")
		}
	}
	if len(r.Classes) == 0 && r.Status == nil && r.FreeSpace == nil {
		return fmt.Errorf("the recipe declares no classes, no status, and no free_space: a run that compares nothing is not evidence")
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
	if err := r.validateStatus(); err != nil {
		return err
	}
	if len(r.Evidence) == 0 {
		return fmt.Errorf("evidence is empty: the bundle schema requires at least one before and after observation")
	}
	kinds := map[EvidenceKind]bool{}
	for _, kind := range EvidenceKinds() {
		kinds[kind] = true
	}
	beforeEvidence := false
	for index, item := range r.Evidence {
		label := fmt.Sprintf("evidence[%d]", index)
		if !kinds[item.Kind] {
			return fmt.Errorf("%s: unknown kind %q", label, item.Kind)
		}
		if strings.TrimSpace(item.Description) == "" {
			return fmt.Errorf("%s.description is empty", label)
		}
		if item.Capture != "" && item.Capture != EvidenceCaptureBoth && item.Capture != EvidenceCaptureAfter {
			return fmt.Errorf("%s.capture %q is not both or after", label, item.Capture)
		}
		if item.Capture != EvidenceCaptureAfter {
			beforeEvidence = true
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
	if !beforeEvidence {
		return fmt.Errorf("evidence has no before observation: at least one item must bracket the comparison window")
	}
	return nil
}

// validateStatus checks the status step, if there is one.
//
// Every rule here is checkable before anything runs, and that is the point: the
// status step's output is a live host reading, so a recipe that turns out to be
// unusable -- a pointer that cannot be resolved, a tolerance with no basis, a
// field name that collides with an entry the recorder already emits -- must be
// refused while the window is still ahead of us rather than after it is spent.
func (r Recipe) validateStatus() error {
	if r.Status == nil {
		return nil
	}
	status := *r.Status
	if len(status.HostctlCommand) == 0 {
		return fmt.Errorf("status.hostctl_command is empty: the status step has no hostctl side")
	}
	for index, token := range status.HostctlCommand {
		if strings.TrimSpace(token) == "" {
			return fmt.Errorf("status.hostctl_command[%d] is empty", index)
		}
	}
	// hostctl_command is subcommand argv, not a program: the recorder prepends
	// the recipe's hostctl_binary and appends --config. A leading path would
	// mean the run compared some other binary than the one whose digest the
	// bundle records, and a leading flag would mean it ran no subcommand at all.
	if filepath.IsAbs(status.HostctlCommand[0]) {
		return fmt.Errorf("status.hostctl_command[0] %q is an absolute path; this is hostctl subcommand argv, and the binary comes from hostctl_binary", status.HostctlCommand[0])
	}
	if strings.HasPrefix(status.HostctlCommand[0], "--") {
		return fmt.Errorf("status.hostctl_command[0] %q is a flag, not a subcommand", status.HostctlCommand[0])
	}
	if err := validateArgv("status.incumbent_argv", status.IncumbentArgv); err != nil {
		return err
	}
	if len(status.Fields) == 0 {
		return fmt.Errorf("status.fields is empty: a status step that compares no field is not evidence")
	}
	kinds := map[StatusFieldKind]bool{}
	for _, kind := range StatusFieldKinds() {
		kinds[kind] = true
	}
	// Names the recorder emits outside the status step. A status field reusing
	// one of them would put two entries with the same name and two different
	// findings in the same bundle, with no rule for choosing between them.
	reserved := map[string]string{}
	if r.FreeSpace != nil {
		reserved[freeBytesField] = "the free_space step"
	}
	for _, class := range r.Classes {
		for _, field := range classFieldOrder() {
			reserved[class.Class+"."+field] = "class " + class.Class
		}
	}
	seen := map[string]bool{}
	for index, field := range status.Fields {
		label := fmt.Sprintf("status.fields[%d]", index)
		name := strings.TrimSpace(field.Field)
		if name == "" {
			return fmt.Errorf("%s.field is empty", label)
		}
		if seen[name] {
			return fmt.Errorf("%s: field %q appears twice; a field compared twice has two answers and no rule for choosing", label, name)
		}
		seen[name] = true
		if owner, taken := reserved[name]; taken {
			return fmt.Errorf("%s: field %q is already emitted by %s; two comparison entries with one name have no rule for choosing between them", label, name, owner)
		}
		if !kinds[field.Kind] {
			known := make([]string, 0, len(kinds))
			for _, kind := range StatusFieldKinds() {
				known = append(known, string(kind))
			}
			return fmt.Errorf("%s: unknown kind %q (known: %s)", label, field.Kind, strings.Join(known, ", "))
		}
		if err := validateReadPointer(label+".hostctl_pointer", field.HostctlPointer); err != nil {
			return err
		}
		if err := validateReadPointer(label+".incumbent_pointer", field.IncumbentPointer); err != nil {
			return err
		}
		if field.Tolerance != nil {
			if field.Kind != StatusNumeric {
				return fmt.Errorf("%s: tolerance is only meaningful for kind %q, not %q", label, StatusNumeric, field.Kind)
			}
			value, err := field.Tolerance.Float64()
			if err != nil {
				return fmt.Errorf("%s.tolerance %q is not a number: %w", label, field.Tolerance.String(), err)
			}
			if value < 0 {
				return fmt.Errorf("%s.tolerance is negative", label)
			}
			if value > 0 && strings.TrimSpace(field.ToleranceBasis) == "" {
				return fmt.Errorf("%s.tolerance_basis is empty: a tolerance without a stated basis cannot be recorded as fixed before the run", label)
			}
		} else if strings.TrimSpace(field.ToleranceBasis) != "" {
			return fmt.Errorf("%s.tolerance_basis states a basis for no tolerance", label)
		}
		if field.IncumbentScale != nil {
			if field.Kind != StatusNumeric {
				return fmt.Errorf("%s: incumbent_scale is only meaningful for kind %q, not %q", label, StatusNumeric, field.Kind)
			}
			value, err := field.IncumbentScale.Float64()
			if err != nil {
				return fmt.Errorf("%s.incumbent_scale %q is not a number: %w", label, field.IncumbentScale.String(), err)
			}
			if value == 0 {
				return fmt.Errorf("%s.incumbent_scale is zero, which would compare hostctl's reading against nothing", label)
			}
			if strings.TrimSpace(field.IncumbentScaleBasis) == "" {
				return fmt.Errorf("%s.incumbent_scale_basis is empty: a unit conversion is a claim about the other tool's output and must be stated", label)
			}
		} else if strings.TrimSpace(field.IncumbentScaleBasis) != "" {
			return fmt.Errorf("%s.incumbent_scale_basis states a basis for no scale", label)
		}
	}
	return nil
}

// validateReadPointer requires a pointer ReadPointer can actually resolve, so
// a recipe naming a shape the reader cannot address is refused at load rather
// than turning into an unavailable finding on a live host.
func validateReadPointer(label, pointer string) error {
	if strings.TrimSpace(pointer) == "" {
		return fmt.Errorf("%s is empty", label)
	}
	if !strings.HasPrefix(pointer, "/") {
		return fmt.Errorf("%s: %q is not an RFC 6901 pointer", label, pointer)
	}
	for _, token := range pointerTokens(pointer) {
		if token == wildcardToken {
			return fmt.Errorf("%s: %q contains the %q wildcard, which names a set of values rather than the one value a field is compared as", label, pointer, wildcardToken)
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
