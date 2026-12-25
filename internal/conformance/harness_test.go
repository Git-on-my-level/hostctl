// Package conformance holds the executable form of the SPEC §8 output contract.
//
// The normative table is internal/schema/json/command-contract.json. Nothing in
// this package hard-codes the command list: the table is parsed at test time and
// every command in it is exercised. A command that exists in the CLI but not in
// the table fails TestParsedGrammarMatchesContractTable; a command in the table
// the CLI cannot parse fails the same test.
//
// Helpers shared by envelope_test.go and readonly_test.go are prefixed "harness"
// so they cannot collide with the parallel-owned codes_test.go.
package conformance

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/schema"
	"github.com/Git-on-my-level/hostctl/internal/storage/darwinapfs"
	"github.com/Git-on-my-level/hostctl/internal/storage/model"
)

// harnessVariant is one shape a table command can be invoked in. A command may
// declare a flag that changes its side effect class and result schema:
// `config source init|update --plan` is the read-only projection of a write,
// and `storage apply --dry-run` is the read-only projection of a mutation.
type harnessVariant string

const (
	variantBase   harnessVariant = ""
	variantPlan   harnessVariant = "plan"
	variantDryRun harnessVariant = "dry_run"
)

// harnessCommand mirrors one entry of the normative command table.
type harnessCommand struct {
	Argv                  []string `json:"argv"`
	SideEffectClass       string   `json:"side_effect_class"`
	PlanSideEffectClass   string   `json:"plan_flag_side_effect_class"`
	DryRunSideEffectClass string   `json:"dry_run_flag_side_effect_class"`
	RequiresReadyConfig   bool     `json:"requires_ready_config"`
	AllowedExits          []int    `json:"allowed_exits"`
	Flags                 []string `json:"flags"`
	RequiredFlags         []string `json:"required_flags"`
	ResultSchema          string   `json:"result_schema"`
	PlanResultSchema      string   `json:"plan_flag_result_schema"`
	DryRunResultSchema    string   `json:"dry_run_flag_result_schema"`

	name string
}

func (c harnessCommand) allows(flag string) bool {
	for _, f := range c.Flags {
		if f == flag {
			return true
		}
	}
	return false
}

func (c harnessCommand) exitAllowed(exit int) bool {
	for _, e := range c.AllowedExits {
		if e == exit {
			return true
		}
	}
	return false
}

// effectiveSideEffectClass is the class the table declares for this invocation:
// the variant flag's override when the command declares one, the base class
// otherwise.
func (c harnessCommand) effectiveSideEffectClass(variant harnessVariant) string {
	switch variant {
	case variantPlan:
		if c.PlanSideEffectClass != "" {
			return c.PlanSideEffectClass
		}
	case variantDryRun:
		if c.DryRunSideEffectClass != "" {
			return c.DryRunSideEffectClass
		}
	}
	return c.SideEffectClass
}

// effectiveResultSchema is the result schema the table promises for this
// invocation. Empty means the table promises no result, so a null result is not
// a contract violation.
func (c harnessCommand) effectiveResultSchema(variant harnessVariant) string {
	switch variant {
	case variantPlan:
		return c.PlanResultSchema
	case variantDryRun:
		return c.DryRunResultSchema
	}
	return c.ResultSchema
}

// variants enumerates the invocation shapes the table declares for a command.
// A variant exists only when the table gives that flag its own side effect
// class, which is what separates a mode-changing flag from an ordinary one:
// `storage apply --plan` takes a path and changes nothing about the command's
// shape, while `--dry-run` makes the same command read-only.
func (c harnessCommand) variants() []harnessVariant {
	out := []harnessVariant{variantBase}
	if c.PlanSideEffectClass != "" {
		out = append(out, variantPlan)
	}
	if c.DryRunSideEffectClass != "" {
		out = append(out, variantDryRun)
	}
	return out
}

type harnessContract struct {
	SchemaVersion    string `json:"schema_version"`
	ArgvParseFailure struct {
		Exit         int        `json:"exit"`
		Stdout       string     `json:"stdout"`
		Stderr       string     `json:"stderr"`
		RejectedArgv [][]string `json:"rejected_argv"`
	} `json:"argv_parse_failure"`
	GlobalFlags []string                  `json:"global_flags"`
	Commands    map[string]harnessCommand `json:"commands"`
}

// harnessLoadContract reads the normative table out of the bundled schema set,
// so the suite and the shipped binary can never read different tables.
func harnessLoadContract(t *testing.T) harnessContract {
	t.Helper()
	data, err := schema.Read("command-contract.json")
	if err != nil {
		t.Fatalf("read bundled command-contract.json: %v", err)
	}
	var parsed harnessContract
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("parse command-contract.json: %v", err)
	}
	if len(parsed.Commands) == 0 {
		t.Fatal("command contract lists no commands")
	}
	for name, command := range parsed.Commands {
		command.name = name
		if len(command.Argv) == 0 {
			t.Fatalf("command %s has no argv", name)
		}
		if len(command.AllowedExits) == 0 {
			t.Fatalf("command %s has no allowed_exits", name)
		}
		parsed.Commands[name] = command
	}
	for name, command := range parsed.Commands {
		for _, filename := range []string{command.ResultSchema, command.PlanResultSchema, command.DryRunResultSchema} {
			if filename != "" {
				if _, err := schema.Read(filename); err != nil {
					t.Fatalf("%s declares unavailable schema file %q: %v", name, filename, err)
				}
			}
		}
	}

	return parsed
}

func harnessCommandNames(table harnessContract) []string {
	names := make([]string, 0, len(table.Commands))
	for name := range table.Commands {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// ---------------------------------------------------------------- fake host

const harnessHostID = "darwin:CONFORMANCE"

func harnessHost() contract.Host {
	id := harnessHostID
	evidence := "conformance-fixture"
	return contract.Host{ID: &id, Basis: "probe", Evidence: &evidence}
}

func harnessNow() time.Time { return time.Date(2026, 8, 19, 12, 0, 0, 0, time.UTC) }

// ------------------------------------------------------------- fake storage

// harnessStorage is a deterministic StorageAdapter. When failProbe is set every
// observation fails, which is the in-process stand-in for a denied host probe.
type harnessStorage struct {
	failProbe bool
	calls     int
}

func (s *harnessStorage) AdapterID() string { return darwinapfs.AdapterID }

func (s *harnessStorage) Observe() (model.Observation, error) {
	if s.failProbe {
		return model.Observation{}, fmt.Errorf("conformance fake: capacity probe denied")
	}
	observed := time.Date(2026, 8, 19, 11, 0, s.calls, 0, time.UTC)
	s.calls++
	uuid := "container-uuid"
	mount := "/"
	volumeUUID := "volume-uuid"
	volumeUsed := int64(100 << 30)
	fsType := "apfs"
	return model.Observation{
		AdapterID: s.AdapterID(), AdapterVersion: darwinapfs.AdapterVersion,
		ObservedAt:   observed.Format(time.RFC3339Nano),
		CapacityKind: "apfs_container", CapacityReference: "disk3", CapacityUUID: &uuid,
		TotalBytes: 1000 << 30, FreeBytes: 500 << 30, UsedBytes: 500 << 30, AllocationUnit: 4096,
		Devices:  []model.Device{{DeviceIdentifier: "disk3s1", UUID: &volumeUUID, Name: "Root", MountPoint: &mount, FilesystemType: &fsType, UsedBytes: &volumeUsed}},
		Evidence: []string{"conformance-fixture"},
	}, nil
}

func (s *harnessStorage) Growth(start, end model.Observation) (model.Growth, error) {
	return darwinapfs.New().Growth(start, end)
}

func (s *harnessStorage) Capabilities(o *model.Observation, err error, now time.Time) contract.CapabilitySet {
	return darwinapfs.New().Capabilities(o, err, now)
}

// ------------------------------------------------------------ config states

// harnessConfigStates are the prescription-source states every --config-taking
// command is exercised against. "absent" is a path that does not exist; the rest
// are built on disk. Only "ready" satisfies requires_ready_config.
var harnessConfigStates = []string{"absent", "ready", "malformed", "unavailable", "host_mismatch", "stale", "dirty"}

// harnessFixture materialises one config state and returns the directory to pass
// to --config. Layout: <dir>/storage/ephemeral.yaml holds the v2 prescription;
// git-backed states additionally carry a committed .git. "absent" returns a path
// under a fresh temp dir that is never created.
func harnessFixture(t *testing.T, state string) string {
	t.Helper()
	root := t.TempDir()
	now := harnessNow()
	switch state {
	case "absent":
		return filepath.Join(root, "no-such-config")
	case "ready":
		harnessWriteConfig(t, root, harnessConfigJSON(harnessHostID, now.Add(-time.Hour), now.Add(time.Hour), ""))
		harnessInitGit(t, root)
	case "unavailable":
		harnessWriteConfig(t, root, harnessConfigJSON(harnessHostID, now.Add(-time.Hour), now.Add(time.Hour), ""))
		// A Git marker whose target cannot be inspected works even as root.
		if err := os.WriteFile(filepath.Join(root, ".git"), []byte("gitdir: /nonexistent/hostctl-test-gitdir"), 0o600); err != nil {
			t.Fatal(err)
		}
	case "malformed":
		// Unknown top-level key; deliberately left uncommitted because malformed
		// is decided before cleanliness.
		harnessWriteConfig(t, root, harnessConfigJSON(harnessHostID, now.Add(-time.Hour), now.Add(time.Hour), `,"unknown":true`))
	case "host_mismatch":
		harnessWriteConfig(t, root, harnessConfigJSON("darwin:SOMEONE-ELSE", now.Add(-time.Hour), now.Add(time.Hour), ""))
		harnessInitGit(t, root)
	case "stale":
		harnessWriteConfig(t, root, harnessConfigJSON(harnessHostID, now.Add(-2*time.Hour), now.Add(-time.Hour), ""))
		harnessInitGit(t, root)
	case "dirty":
		harnessWriteConfig(t, root, harnessConfigJSON(harnessHostID, now.Add(-time.Hour), now.Add(time.Hour), ""))
		harnessInitGit(t, root)
		if err := os.WriteFile(filepath.Join(root, "uncommitted"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatalf("unknown config state %q", state)
	}
	return root
}

// harnessCensusPartialFixture is a ready config whose census class has one
// existing root and one absent root. The absent root gives the real command a
// deterministic partial result while preserving the result body for schema
// validation; a config-state refusal would correctly have no result to check.
func harnessCensusPartialFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	now := harnessNow()
	contents := harnessConfigJSON(harnessHostID, now.Add(-time.Hour), now.Add(time.Hour), "")
	missing, err := json.Marshal(filepath.Join(root, "missing-census-root"))
	if err != nil {
		t.Fatal(err)
	}
	oldRoots := `"roots":[{"path":"/tmp","max_depth":1,"all_children":false,"exclude_names":[]}]`
	newRoots := `"roots":[{"path":"/tmp","max_depth":1,"all_children":false,"exclude_names":[]},{"path":` + string(missing) + `,"max_depth":1,"all_children":false,"exclude_names":[]}]`
	if !strings.Contains(contents, oldRoots) {
		t.Fatalf("census fixture roots changed unexpectedly")
	}
	contents = strings.Replace(contents, oldRoots, newRoots, 1)
	harnessWriteConfig(t, root, contents)
	harnessInitGit(t, root)
	return root
}

func harnessWriteConfig(t *testing.T, root, contents string) {
	t.Helper()
	cache := filepath.Join(root, "fixture-cache")
	if err := os.MkdirAll(cache, 0o700); err != nil {
		t.Fatal(err)
	}
	quoted, err := json.Marshal(cache)
	if err != nil {
		t.Fatal(err)
	}
	contents = strings.ReplaceAll(contents, `"path":"/tmp"`, `"path":`+string(quoted))
	if err := os.MkdirAll(filepath.Join(root, "storage"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "storage", "ephemeral.yaml"), []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
}

// harnessConfigJSON is a minimal valid v2 prescription. The single class matches
// nothing on purpose (documented allow_no_matches) so evaluation is healthy and
// hermetic on any host.
func harnessConfigJSON(host string, reviewed, valid time.Time, extra string) string {
	return fmt.Sprintf(`{"schema_version":"2.0","host_id":%q,"reviewed_at":%q,"valid_until":%q,`+
		`"headroom":{"warn_free_gib":300,"critical_free_gib":150,"protected_reserve_gib":150,"growth_warn_gib_per_hour":100},`+
		`"plans":{"max_age_minutes":30},"automatic":{"max_items":500,"max_bytes_gib":200},`+
		`"classes":{"cache":{"eligibility":"auto","handler":"bounded_tree","handler_parameters":{"discovery":{"mode":"bounded"},"sub_actions":[]},`+
		`"roots":[{"path":"/tmp","max_depth":1,"all_children":false,"exclude_names":[]}],"name_globs":[],"protect_markers":[],"disposable_markers":[],`+
		`"sentinels":{},"require_sentinels":[],"age":{"source":"self","min_age_hours":24,"exclude_globs":[]},"exact_pins":[],`+
		`"coverage":{"min_discovered_items":0,"allow_no_matches":{"reason":"conformance fixture intentionally matches nothing","expires_at":"2099-01-01T00:00:00Z"}},`+
		`"description":"cache"}}%s}`, host, reviewed.Format(time.RFC3339), valid.Format(time.RFC3339), extra)
}

func harnessInitGit(t *testing.T, root string) {
	t.Helper()
	gitBinary := "git"
	if _, err := os.Stat("/usr/bin/git"); err == nil {
		gitBinary = "/usr/bin/git"
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=hostctl-test", "-c", "user.email=hostctl@example.invalid", "commit", "-qm", "conformance fixture"}} {
		cmd := exec.Command(gitBinary, append([]string{"-C", root, "-c", "gc.auto=0", "-c", "maintenance.auto=false"}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
}

// ------------------------------------------------------- envelope invariants

var harnessUUIDv4 = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// harnessAssertEnvelope checks every SPEC §8 invariant that does not depend on
// which command produced the envelope. resultRequired says whether the table
// promises a result schema for this invocation.
func harnessAssertEnvelope(t *testing.T, command harnessCommand, envelope contract.Envelope, exit int, variant harnessVariant, resultRequired bool) {
	t.Helper()
	if !command.exitAllowed(exit) {
		t.Errorf("%s: exit=%d not in allowed_exits=%v errors=%+v", command.name, exit, command.AllowedExits, envelope.Errors)
	}
	if envelope.OK != (exit == contract.ExitOK) {
		t.Errorf("%s: ok=%v exit=%d (ok must be true iff exit is 0)", command.name, envelope.OK, exit)
	}
	if envelope.SchemaVersion != contract.SchemaVersion {
		t.Errorf("%s: schema_version=%q want %q", command.name, envelope.SchemaVersion, contract.SchemaVersion)
	}
	if envelope.Command != command.name {
		t.Errorf("%s: envelope command=%q", command.name, envelope.Command)
	}
	if !harnessUUIDv4.MatchString(envelope.RequestID) {
		t.Errorf("%s: request_id=%q is not a UUIDv4", command.name, envelope.RequestID)
	}
	stamp, err := time.Parse(time.RFC3339, envelope.GeneratedAt)
	if err != nil {
		t.Errorf("%s: generated_at=%q is not RFC3339: %v", command.name, envelope.GeneratedAt, err)
	} else if _, offset := stamp.Zone(); offset != 0 {
		t.Errorf("%s: generated_at=%q is not UTC", command.name, envelope.GeneratedAt)
	}
	if envelope.Warnings == nil || envelope.Errors == nil || envelope.NextActions == nil {
		t.Errorf("%s: warnings/errors/next_actions must never be null: %+v", command.name, envelope)
	}
	if !envelope.OK && len(envelope.Errors) == 0 {
		t.Errorf("%s: failure envelope carries no errors", command.name)
	}
	if envelope.OK && len(envelope.Errors) != 0 {
		t.Errorf("%s: success envelope carries errors=%+v", command.name, envelope.Errors)
	}
	if envelope.OK && resultRequired && envelope.Result == nil {
		t.Errorf("%s: ok envelope has a declared result schema but a null result", command.name)
	}
	if want := command.effectiveSideEffectClass(variant); envelope.SideEffectClass != want {
		// SPEC §8: the class is declared by the command shape, including on
		// refusals that never reach the write.
		t.Errorf("%s (variant=%q): side_effect_class=%q want %q", command.name, variant, envelope.SideEffectClass, want)
	}
	if envelope.Limits.Limited && envelope.Limits.Reason == nil {
		t.Errorf("%s: limits.limited without a reason", command.name)
	}
}

// harnessAssertDeclaredResultSchema validates every result that an invocation
// actually emits, including results carried by refusal and partial envelopes.
// A declared schema is optional on failure (Envelope.Fail commonly clears the
// result), but a non-null result must always satisfy the schema for this exact
// command variant. Keeping this check here, beside the envelope matrix, makes
// it cover all branches the matrix can reach rather than only happy-path unit
// tests for individual result types.
func harnessAssertDeclaredResultSchema(t *testing.T, validator *schema.Validator, command harnessCommand, envelope contract.Envelope, variant harnessVariant) {
	t.Helper()
	if envelope.Result == nil {
		return
	}
	filename := command.effectiveResultSchema(variant)
	if filename == "" {
		t.Errorf("%s (variant=%q): emitted a result but declares no result schema: %T", command.name, variant, envelope.Result)
		return
	}
	id := harnessSchemaIDForFile(t, validator, filename)
	data, err := json.Marshal(envelope.Result)
	if err != nil {
		t.Errorf("%s (variant=%q): marshal result for %s: %v", command.name, variant, filename, err)
		return
	}
	if violations := validator.ValidateJSON(id, data); len(violations) != 0 {
		t.Errorf("%s (variant=%q): result violates %s (%s):\n  %s\n  result=%s", command.name, variant, filename, id, strings.Join(violations, "\n  "), harnessTrim(data))
	}
}

// harnessSelfDescribing names the commands that answer from the binary alone.
func harnessSelfDescribing(command string) bool {
	return command == "version" || command == "help" || command == "schema" || command == "explain"
}

// harnessAssertCompact checks the default stdout form of one envelope: one
// line, valid against the envelope and result schemas, and nothing about the
// host from a command that never looked at it.
func harnessAssertCompact(t *testing.T, validator *schema.Validator, command harnessCommand, data []byte, exit int, variant harnessVariant) {
	t.Helper()
	object := harnessAssertSingleJSONObject(t, command.name, data)
	if strings.Contains(strings.TrimSuffix(string(data), "\n"), "\n") {
		t.Errorf("%s: default output spans lines", command.name)
	}
	if violations := validator.ValidateJSON("hostctl/envelope/1.0", data); len(violations) != 0 {
		t.Errorf("%s: default output violates the envelope schema:\n  %s\n  %s", command.name, strings.Join(violations, "\n  "), harnessTrim(data))
	}
	if object["ok"] != (exit == contract.ExitOK) {
		t.Errorf("%s: default output ok=%v exit=%d", command.name, object["ok"], exit)
	}
	for key, value := range object {
		if value == nil {
			t.Errorf("%s: default output carries null %q", command.name, key)
		}
		if items, ok := value.([]any); ok && len(items) == 0 {
			t.Errorf("%s: default output carries empty %q", command.name, key)
		}
	}
	if harnessSelfDescribing(command.name) {
		for _, key := range []string{"host", "config", "request_id", "generated_at"} {
			if _, ok := object[key]; ok {
				t.Errorf("%s: default output carries %q", command.name, key)
			}
		}
	} else if object["generated_at"] == nil || object["side_effect_class"] == nil || object["limits"] == nil || object["config"] == nil {
		t.Errorf("%s: default output lost freshness, side effect, limits or config state: %s", command.name, harnessTrim(data))
	}
	harnessAssertDeclaredResultSchema(t, validator, command, contract.Envelope{Result: object["result"]}, variant)
}

// harnessAssertErrorLine checks the one stderr line of a failing command.
func harnessAssertErrorLine(t *testing.T, label, stderr string) contract.ErrorLine {
	t.Helper()
	line, rest, ended := strings.Cut(stderr, "\n")
	if !ended || rest != "" || len(line) > contract.ErrorLineLimit {
		t.Errorf("%s: stderr is not one line of at most %d bytes: %q", label, contract.ErrorLineLimit, stderr)
	}
	object := harnessAssertSingleJSONObject(t, label, []byte(line))
	for _, key := range []string{"code", "message", "retryable", "write_sent", "next"} {
		if _, ok := object[key]; !ok || len(object) != 5 {
			t.Errorf("%s: error line members are wrong: %s", label, line)
		}
	}
	var parsed contract.ErrorLine
	if err := json.Unmarshal([]byte(line), &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed.Code == "" || parsed.Message == "" || !strings.HasPrefix(parsed.Next, "hostctl ") {
		t.Errorf("%s: error line is incomplete: %s", label, line)
	}
	return parsed
}

// harnessSchemaIDForFile resolves the command table's filename to the schema
// document's $id. The command contract names files so the embedded bundle can
// be inspected by callers; the validator indexes documents by $id.
func harnessSchemaIDForFile(t *testing.T, validator *schema.Validator, filename string) string {
	t.Helper()
	for _, id := range validator.IDs() {
		if validator.File(id) == filename {
			return id
		}
	}
	t.Fatalf("result schema file %q is not indexed by any bundled schema $id", filename)
	return ""
}

// harnessAssertSingleJSONObject proves the bytes are exactly one JSON object and
// nothing else -- the "one envelope on stdout" half of the contract.
func harnessAssertSingleJSONObject(t *testing.T, label string, data []byte) map[string]any {
	t.Helper()
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	var first any
	if err := decoder.Decode(&first); err != nil {
		t.Fatalf("%s: stdout is not valid JSON: %v (bytes=%q)", label, err, harnessTrim(data))
	}
	object, ok := first.(map[string]any)
	if !ok {
		t.Fatalf("%s: stdout is a %T, not a JSON object", label, first)
	}
	if decoder.More() {
		t.Fatalf("%s: stdout carries more than one JSON document: %q", label, harnessTrim(data))
	}
	var trailing any
	if err := decoder.Decode(&trailing); err == nil {
		t.Fatalf("%s: stdout carries a trailing JSON document", label)
	}
	return object
}

func harnessTrim(data []byte) string {
	if len(data) > 400 {
		return string(data[:400]) + "..."
	}
	return string(data)
}

// ------------------------------------------------------------ tree snapshots

type harnessEntry struct {
	Rel    string
	Size   int64
	Mode   fs.FileMode
	Link   string
	Digest string
	IsDir  bool
}

// harnessSnapshot walks a tree recording path, size, mode, symlink target and the
// sha256 of regular files. Symlinks are never followed. A missing root snapshots
// as empty so "created out of nothing" still shows up as a delta.
func harnessSnapshot(t *testing.T, root string) []harnessEntry {
	t.Helper()
	var entries []harnessEntry
	if _, err := os.Lstat(root); os.IsNotExist(err) {
		return entries
	}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		record := harnessEntry{Rel: rel, Mode: info.Mode(), IsDir: entry.IsDir()}
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			record.Link = target
		case info.Mode().IsRegular():
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(data)
			record.Digest = hex.EncodeToString(sum[:])
			record.Size = info.Size()
		}
		entries = append(entries, record)
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot %s: %v", root, err)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Rel < entries[j].Rel })
	return entries
}

func harnessRender(entries []harnessEntry) string {
	lines := make([]string, 0, len(entries))
	for _, e := range entries {
		lines = append(lines, fmt.Sprintf("%s|%d|%v|%s|%s", e.Rel, e.Size, e.Mode, e.Link, e.Digest))
	}
	return strings.Join(lines, "\n")
}

// harnessAssertNoDelta fails with the exact added/removed/changed paths.
func harnessAssertNoDelta(t *testing.T, label string, before, after []harnessEntry) {
	t.Helper()
	index := func(entries []harnessEntry) map[string]string {
		out := make(map[string]string, len(entries))
		for _, e := range entries {
			out[e.Rel] = fmt.Sprintf("size=%d mode=%v link=%s sha=%s", e.Size, e.Mode, e.Link, e.Digest)
		}
		return out
	}
	first, second := index(before), index(after)
	for rel, want := range first {
		got, ok := second[rel]
		if !ok {
			t.Errorf("%s: removed %s", label, rel)
			continue
		}
		if got != want {
			t.Errorf("%s: changed %s\n  before %s\n  after  %s", label, rel, want, got)
		}
	}
	for rel := range second {
		if _, ok := first[rel]; !ok {
			t.Errorf("%s: created %s", label, rel)
		}
	}
	if t.Failed() {
		t.Logf("%s before:\n%s\nafter:\n%s", label, harnessRender(before), harnessRender(after))
	}
}

// harnessRepoRoot is the module root; the package lives at internal/conformance.
func harnessRepoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("repo root %s has no go.mod: %v", root, err)
	}
	return root
}
