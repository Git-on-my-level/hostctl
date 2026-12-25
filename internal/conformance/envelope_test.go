package conformance

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/app"
	"github.com/Git-on-my-level/hostctl/internal/configsource"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/schema"
)

// TestParsedGrammarMatchesContractTable proves the accepted grammar and the
// normative table are the same set.
//
// Direction 1: every table argv parses to the command it is filed under.
// Direction 2: every argv drawn from the table's own token vocabulary (all
// sequences of length 1..3) that the parser accepts must be in the table. That
// is what makes a command added to the CLI but not to the table a suite failure,
// rather than something the suite silently ignores.
func TestParsedGrammarMatchesContractTable(t *testing.T) {
	table := harnessLoadContract(t)
	a := app.New()

	accepted := map[string]string{}
	for _, name := range harnessCommandNames(table) {
		command := table.Commands[name]
		argv := append([]string{}, command.Argv...)
		argv = append(argv, harnessRequiredFlagArgs(command)...)
		request, err := a.Parse(argv)
		if err != nil {
			t.Errorf("table argv %v does not parse: %v", argv, err)
			continue
		}
		if request.Command != name {
			t.Errorf("table argv %v parsed to %q, filed under %q", argv, request.Command, name)
		}

		// help_topics: `help` takes any command, or any leading part of one.
		for i := range command.Argv {
			topic := command.Argv[:i+1]
			argv := append([]string{"help"}, topic...)
			request, err := a.Parse(argv)
			if err != nil || request.Command != "help" || request.Topic != strings.Join(topic, ".") {
				t.Errorf("help topic %v: request=%+v err=%v", argv, request, err)
			}
			accepted[strings.Join(argv, " ")] = "help"
		}
		if len(command.RequiredFlags) == 0 {
			accepted[strings.Join(command.Argv, " ")] = name
		}
	}

	vocabulary := map[string]bool{}
	for _, command := range table.Commands {
		for _, token := range command.Argv {
			vocabulary[token] = true
		}
	}
	tokens := make([]string, 0, len(vocabulary))
	for token := range vocabulary {
		tokens = append(tokens, token)
	}
	var probe func(prefix []string)
	surprises := 0
	probe = func(prefix []string) {
		if len(prefix) > 0 {
			request, err := a.Parse(prefix)
			key := strings.Join(prefix, " ")
			if err == nil {
				if name, ok := accepted[key]; !ok {
					surprises++
					t.Errorf("parser accepts %v as %q but the contract table does not list it", prefix, request.Command)
				} else if request.Command != name {
					t.Errorf("parser maps %v to %q, table says %q", prefix, request.Command, name)
				}
			} else if _, ok := accepted[key]; ok {
				t.Errorf("parser rejects table argv %v: %v", prefix, err)
			}
		}
		if len(prefix) == 3 {
			return
		}
		for _, token := range tokens {
			probe(append(append([]string{}, prefix...), token))
		}
	}
	probe(nil)
	if surprises > 0 {
		t.Logf("token vocabulary: %v", tokens)
	}

	// Near-miss argvs outside the table vocabulary must also be refused.
	for _, argv := range [][]string{
		{}, {"storage", "apply"}, {"secrets", "get"}, {"storage", "status", "--config"},
		{"config", "source", "fetch"}, {"config", "source", "schedule"}, {"Version"},
		{"storage", "doctor", "extra"}, {"--class", "cache", "storage", "status"},
		{"--require", "class_plan.status=supported", "version"},
		{"--plan", "config", "source", "status"},
		{"--config", "/tmp/x", "config", "source", "status"},
		{"config", "source", "init", "--remote", "/tmp/repo"},
		{"config", "source", "init", "--ref", "main"},
		{"install"}, {"install", "status"},
	} {
		if request, err := a.Parse(argv); err == nil {
			t.Errorf("parser accepted out-of-contract argv %v as %q", argv, request.Command)
		}
	}
}

// harnessRequiredFlagArgs supplies placeholder values for a command's mandatory
// flags so the table argv can be parsed at all. The values are deliberately
// fabricated: a command whose required flag names a directory, a code, or a
// remote must still produce a well-formed envelope for a value that means
// nothing on this host.
func harnessRequiredFlagArgs(command harnessCommand) []string {
	var args []string
	for _, flag := range command.RequiredFlags {
		switch flag {
		case "--owner":
			args = append(args, "--owner", "conformance-owner")
		case "--bytes":
			args = append(args, "--bytes", "1024")
		case "--remote":
			args = append(args, "--remote", "/nonexistent/conformance-remote.git")
		case "--ref":
			args = append(args, "--ref", "main")
		case "--config":
			// Overwritten by harnessArgv whenever a real fixture is available.
			args = append(args, "--config", "/nonexistent/conformance-config")
		case "--code":
			args = append(args, "--code", "conformance-fabricated-code")
		case "--root":
			// storage init's worktree root. A directory that does not exist
			// makes even the mutating variant refuse before any write, so
			// the shared config fixtures stay untouched.
			args = append(args, "--root", "/nonexistent/conformance-root")
		case "--plan":
			// storage apply's --plan takes exactly one plan artifact path
			// (SPEC §5). A path that names nothing is deliberate: apply must
			// produce a well-formed envelope for a plan that is not there.
			args = append(args, "--plan", "/nonexistent/conformance-plan.json")
		case "--operation":
			args = append(args, "--operation", "install")
		case "--class":
			// A class name no fixture prescribes. `storage review` must produce
			// a well-formed envelope for a class that is not there, exactly as
			// apply must for a plan file that is not there.
			args = append(args, "--class", "conformance-fabricated-class")
		default:
			args = append(args, flag)
		}
	}
	return args
}

// harnessInvocation is one cell of the conformance matrix.
type harnessInvocation struct {
	command harnessCommand
	variant harnessVariant
	state   string // config state, or "" when the command takes no --config
	probeOK bool
}

func (i harnessInvocation) label() string {
	parts := []string{i.command.name}
	if i.variant != variantBase {
		parts = append(parts, string(i.variant))
	}
	if i.state != "" {
		parts = append(parts, i.state)
	}
	if i.probeOK {
		parts = append(parts, "probe_ok")
	} else {
		parts = append(parts, "probe_fail")
	}
	return strings.Join(parts, "/")
}

// TestEnvelopeConformanceMatrix runs every table command against every config
// state and both probe outcomes, asserting the whole SPEC §8 envelope contract
// in-process.
func TestEnvelopeConformanceMatrix(t *testing.T) {
	table := harnessLoadContract(t)
	if table.SchemaVersion != contract.SchemaVersion {
		t.Fatalf("contract table schema_version=%q want %q", table.SchemaVersion, contract.SchemaVersion)
	}
	resultValidator, err := schema.NewValidator()
	if err != nil {
		t.Fatalf("load bundled result schemas: %v", err)
	}

	// Fixtures are expensive (git); build one per state and share them, which is
	// safe because every command under test is read-only against --config.
	fixtures := map[string]string{}
	for _, state := range harnessConfigStates {
		fixtures[state] = harnessFixture(t, state)
	}

	var invocations []harnessInvocation
	for _, name := range harnessCommandNames(table) {
		command := table.Commands[name]
		states := []string{""}
		if command.allows("--config") {
			states = harnessConfigStates
		}
		for _, variant := range command.variants() {
			for _, state := range states {
				for _, probeOK := range []bool{true, false} {
					invocations = append(invocations, harnessInvocation{command: command, variant: variant, state: state, probeOK: probeOK})
				}
			}
		}
	}

	requestIDs := map[string]string{}
	for _, invocation := range invocations {
		t.Run(invocation.label(), func(t *testing.T) {
			command := invocation.command
			configPath := ""
			if invocation.state != "" {
				configPath = fixtures[invocation.state]
			}
			argv := harnessArgv(command, invocation.variant, configPath)

			// SourcePaths always points inside a private temp dir so the managed
			// config source can never be the host's real one.
			sandbox := t.TempDir()
			paths := configsource.Paths{
				Base:     filepath.Join(sandbox, "config-source"),
				Checkout: filepath.Join(sandbox, "config-source", "checkout"),
				State:    filepath.Join(sandbox, "config-source", "state.json"),
			}
			// Mutating commands resolve the class lock under HOME. Without a
			// private HOME, storage auto would plan-and-apply against the
			// real runtime inode. Apply itself fails first on a missing --plan
			// file; auto has no such early exit.
			if command.effectiveSideEffectClass(invocation.variant) != "read_only" {
				t.Setenv("HOME", filepath.Join(sandbox, "home"))
				t.Setenv("XDG_STATE_HOME", filepath.Join(sandbox, "state"))
			}
			a := &app.App{
				Now:         func() time.Time { return harnessNow() },
				Sleep:       func(time.Duration) {}, // determinism: no wall-clock waits
				Storage:     &harnessStorage{failProbe: !invocation.probeOK},
				Host:        harnessHost,
				SourcePaths: func() (configsource.Paths, error) { return paths, nil },
			}
			request, err := a.Parse(argv)
			if err != nil {
				t.Fatalf("argv %v did not parse: %v", argv, err)
			}
			if request.Command != command.name {
				t.Fatalf("argv %v parsed to %q", argv, request.Command)
			}

			envelope, exit := a.Run(request)
			for _, action := range envelope.NextActions {
				argv, ok := action.Details["argv"].([]string)
				if !ok {
					continue
				}
				if len(argv) < 2 || argv[0] != "hostctl" {
					t.Fatalf("invalid follow-up argv: %v", argv)
				}
				followup, err := a.Parse(argv[1:])
				if err != nil {
					t.Fatalf("follow-up %s does not parse: %v", action.Code, err)
				}
				target, ok := table.Commands[followup.Command]
				if !ok {
					t.Fatalf("follow-up command %q is undeclared", followup.Command)
				}
				if request.ConfigPath != "" && target.allows("--config") && followup.ConfigPath != request.ConfigPath {
					t.Errorf("%s lost explicit config: %v", action.Code, argv)
				}
			}
			t.Logf("argv=%v exit=%d ok=%v side_effect=%s config_state=%s", argv, exit, envelope.OK, envelope.SideEffectClass, envelope.Config.State)

			resultRequired := command.effectiveResultSchema(invocation.variant) != ""
			harnessAssertEnvelope(t, command, envelope, exit, invocation.variant, resultRequired)
			harnessAssertDeclaredResultSchema(t, resultValidator, command, envelope, invocation.variant)

			// requires_ready_config is a fail-closed promise: outside the ready
			// state the command must refuse with the config exit and no result.
			if command.RequiresReadyConfig && invocation.state != "" && invocation.state != "ready" {
				if exit != contract.ExitConfig || envelope.OK {
					t.Errorf("requires_ready_config command in state %s: exit=%d ok=%v errors=%+v", invocation.state, exit, envelope.OK, envelope.Errors)
				}
				if envelope.Result != nil {
					t.Errorf("config refusal carried a result: %+v", envelope.Result)
				}
			}
			// A self-describing command answers from the binary alone, so it
			// must not claim to have looked at a config source.
			if harnessSelfDescribing(command.name) {
				if envelope.Config.State != "" || envelope.Host.ID != nil {
					t.Errorf("self-describing command reports host or config: %+v %+v", envelope.Host, envelope.Config)
				}
			} else if invocation.state != "" && envelope.Config.State != harnessExpectedConfigState(invocation.state) {
				t.Errorf("config.state=%q want %q", envelope.Config.State, harnessExpectedConfigState(invocation.state))
			}
			if envelope.Config.Diagnostics == nil {
				t.Error("config.diagnostics must never be null")
			}

			data, err := contract.Marshal(envelope)
			if err != nil {
				t.Fatalf("marshal envelope: %v", err)
			}
			object := harnessAssertSingleJSONObject(t, invocation.label(), data)
			keys := []string{"schema_version", "command", "request_id", "generated_at", "host", "config", "side_effect_class", "ok", "result", "warnings", "errors", "next_actions", "limits"}
			if harnessSelfDescribing(command.name) {
				keys = []string{"schema_version", "command", "ok"}
			}
			for _, key := range keys {
				if _, ok := object[key]; !ok {
					t.Errorf("marshalled envelope is missing %q", key)
				}
			}
			if object["ok"] != (exit == contract.ExitOK) {
				t.Errorf("marshalled ok=%v exit=%d", object["ok"], exit)
			}
			compact, err := contract.MarshalCompact(envelope)
			if err != nil {
				t.Fatalf("marshal compact envelope: %v", err)
			}
			harnessAssertCompact(t, resultValidator, command, compact, exit, invocation.variant)
			if previous, clash := requestIDs[envelope.RequestID]; clash {
				t.Errorf("request_id %s reused by %s and %s", envelope.RequestID, previous, invocation.label())
			}
			requestIDs[envelope.RequestID] = invocation.label()
		})
	}
}

// TestDeclaredResultSchemasResolveToIDs ensures every schema filename named by
// the command table has a corresponding bundled document and $id. The matrix
// validates emitted instances; this structural check also covers a declared
// schema whose invocation currently emits only null results on refusals.
func TestDeclaredResultSchemasResolveToIDs(t *testing.T) {
	table := harnessLoadContract(t)
	validator, err := schema.NewValidator()
	if err != nil {
		t.Fatalf("load bundled result schemas: %v", err)
	}
	seen := map[string]string{}
	for _, name := range harnessCommandNames(table) {
		command := table.Commands[name]
		for _, variant := range command.variants() {
			filename := command.effectiveResultSchema(variant)
			if filename == "" {
				continue
			}
			id := harnessSchemaIDForFile(t, validator, filename)
			if previous, ok := seen[filename]; ok && previous != id {
				t.Errorf("schema file %q resolves inconsistently: %q and %q", filename, previous, id)
			}
			seen[filename] = id
		}
	}
}

// TestStorageCensusPartialResultMatchesDeclaredSchema exercises a non-success
// result branch through the command dispatcher. It protects the regression in
// which an incomplete census lost its root evidence before being marshalled.
func TestStorageCensusPartialResultMatchesDeclaredSchema(t *testing.T) {
	table := harnessLoadContract(t)
	command := table.Commands["storage.census"]
	validator, err := schema.NewValidator()
	if err != nil {
		t.Fatalf("load bundled result schemas: %v", err)
	}
	configPath := harnessCensusPartialFixture(t)
	a := &app.App{
		Now:   func() time.Time { return harnessNow() },
		Sleep: func(time.Duration) {},
		Host:  harnessHost,
		SourcePaths: func() (configsource.Paths, error) {
			return configsource.Paths{}, fmt.Errorf("managed source unused by explicit config")
		},
	}
	request, err := a.Parse([]string{"storage", "census", "--class", "cache", "--config", configPath})
	if err != nil {
		t.Fatalf("parse census argv: %v", err)
	}
	envelope, exit := a.Run(request)
	if exit != contract.ExitPartial || envelope.OK || envelope.Result == nil {
		t.Fatalf("partial census exit=%d ok=%v result=%T errors=%+v", exit, envelope.OK, envelope.Result, envelope.Errors)
	}
	harnessAssertEnvelope(t, command, envelope, exit, variantBase, true)
	harnessAssertDeclaredResultSchema(t, validator, command, envelope, variantBase)
	data, err := json.Marshal(envelope.Result)
	if err != nil {
		t.Fatalf("marshal census result: %v", err)
	}
	if len(data) == 0 {
		t.Fatal("partial census result marshalled empty")
	}
}

// harnessArgv builds a full command line for one table entry. A command that
// declares --config as a required flag already carries the placeholder from
// harnessRequiredFlagArgs; its value is replaced rather than appended, because
// the parser rejects a repeated --config.
func harnessArgv(command harnessCommand, variant harnessVariant, configPath string) []string {
	argv := append([]string{}, command.Argv...)
	argv = append(argv, harnessRequiredFlagArgs(command)...)
	switch variant {
	case variantPlan:
		argv = append(argv, "--plan")
	case variantDryRun:
		argv = append(argv, "--dry-run")
	}
	if configPath != "" && command.allows("--config") {
		replaced := false
		for i, token := range argv {
			if token == "--config" && i+1 < len(argv) {
				argv[i+1] = configPath
				replaced = true
				break
			}
		}
		if !replaced {
			argv = append(argv, "--config", configPath)
		}
	}
	return argv
}

// harnessExpectedConfigState maps a fixture name to the state the resolver must
// report for it.
func harnessExpectedConfigState(fixture string) string { return fixture }

// TestDoctorDriftFailureKeepsItsResult pins the exact shape of the "result is
// null iff ok is false" question. It is NOT an invariant: Envelope.Fail nils the
// result, but the prescription-drift refusal deliberately reports ok=false with a
// full doctor result so an agent can see what drifted. The contract the suite
// enforces is therefore the weaker pair: errors non-empty iff ok is false, and a
// result present whenever ok is true.
func TestDoctorDriftFailureKeepsItsResult(t *testing.T) {
	// Doctor takes a shared runtime lock; isolate it from host maintenance.
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	table := harnessLoadContract(t)
	command := table.Commands["storage.doctor"]
	validator, err := schema.NewValidator()
	if err != nil {
		t.Fatalf("load bundled result schemas: %v", err)
	}
	now := harnessNow()
	root := t.TempDir()
	// critical_free_gib above the fake adapter's 500 GiB free forces drift.
	harnessWriteConfig(t, root, strings.Replace(
		harnessConfigJSON(harnessHostID, now.Add(-time.Hour), now.Add(time.Hour), ""),
		`"critical_free_gib":150`, `"critical_free_gib":900`, 1))
	harnessInitGit(t, root)

	a := &app.App{
		Now:     func() time.Time { return now },
		Sleep:   func(time.Duration) {},
		Storage: &harnessStorage{},
		Host:    harnessHost,
	}
	request, err := a.Parse([]string{"storage", "doctor", "--config", root})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	envelope, exit := a.Run(request)
	if exit != contract.ExitRefusal {
		t.Fatalf("drift exit=%d want %d errors=%+v", exit, contract.ExitRefusal, envelope.Errors)
	}
	harnessAssertEnvelope(t, command, envelope, exit, variantBase, false)
	harnessAssertDeclaredResultSchema(t, validator, command, envelope, variantBase)
	if envelope.Result == nil {
		t.Error("drift refusal dropped its doctor result")
	}
	// A refusal that names no way forward is a dead end for an agent caller.
	// codes.json already records a remediation command for each finding, so the
	// envelope has no excuse to omit it.
	if len(envelope.NextActions) == 0 {
		t.Error("drift refusal carried no next_actions")
	}
	for _, action := range envelope.NextActions {
		if argv, ok := action.Details["argv"].([]string); !ok || len(argv) == 0 || argv[0] != "hostctl" {
			t.Errorf("next action %q has no executable argv: %+v", action.Code, action)
		}
	}
	if _, err := contract.Marshal(envelope); err != nil {
		t.Fatalf("marshal: %v", err)
	}
}

// TestStorageDoctorWarningIsASuccessfulEnvelope is the conformance-side half of
// the severity/verdict split (SPEC §7). The matrix cannot reach this cell: it
// varies config state, not threshold placement, and the shared fixture's floors
// sit below the fake adapter's free space by design.
//
// Only the warning floor is raised here, so free space lands between the two
// floors with every class healthy — the exact live-host state that used to
// produce ok:false, exit 2 and an empty next_actions array.
func TestStorageDoctorWarningIsASuccessfulEnvelope(t *testing.T) {
	// Doctor takes a shared runtime lock; isolate it from host maintenance.
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	table := harnessLoadContract(t)
	command := table.Commands["storage.doctor"]
	now := harnessNow()
	root := t.TempDir()
	// warn_free_gib above the fake adapter's 500 GiB free, critical below it.
	harnessWriteConfig(t, root, strings.Replace(
		harnessConfigJSON(harnessHostID, now.Add(-time.Hour), now.Add(time.Hour), ""),
		`"warn_free_gib":300`, `"warn_free_gib":600`, 1))
	harnessInitGit(t, root)

	a := &app.App{
		Now:     func() time.Time { return now },
		Sleep:   func(time.Duration) {},
		Storage: &harnessStorage{},
		Host:    harnessHost,
	}
	request, err := a.Parse([]string{"storage", "doctor", "--config", root})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	envelope, exit := a.Run(request)
	if exit != contract.ExitOK {
		t.Fatalf("warning-only doctor exit=%d want %d errors=%+v", exit, contract.ExitOK, envelope.Errors)
	}
	harnessAssertEnvelope(t, command, envelope, exit, variantBase, command.ResultSchema != "")
	found := false
	for _, warning := range envelope.Warnings {
		if warning.Code == "storage_warn_free_space" {
			found = true
		}
	}
	if !found {
		t.Errorf("a successful doctor run swallowed its warning: warnings=%+v", envelope.Warnings)
	}
	if len(envelope.NextActions) == 0 {
		t.Error("doctor carried no next_actions")
	}
	if _, err := contract.Marshal(envelope); err != nil {
		t.Fatalf("marshal: %v", err)
	}
}

// TestEnvelopeFailurePathsStillCarryTheEnvelope pins the two envelope shapes the
// matrix cannot reach through --config alone: an unresolvable managed config
// source, and a probe denial on a command that requires a ready config.
func TestEnvelopeFailurePathsStillCarryTheEnvelope(t *testing.T) {
	table := harnessLoadContract(t)
	for _, name := range harnessCommandNames(table) {
		command := table.Commands[name]
		t.Run(name, func(t *testing.T) {
			a := &app.App{
				Now:     func() time.Time { return harnessNow() },
				Sleep:   func(time.Duration) {},
				Storage: &harnessStorage{},
				Host:    harnessHost,
				SourcePaths: func() (configsource.Paths, error) {
					return configsource.Paths{}, fmt.Errorf("conformance: managed source paths unavailable")
				},
			}
			request, err := a.Parse(harnessArgv(command, variantBase, ""))
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			envelope, exit := a.Run(request)
			if name == "context" || name == "storage.plan" {
				if envelope.Config.State != "unavailable" {
					t.Fatalf("unresolved source paths: config.state=%q, want unavailable", envelope.Config.State)
				}
				if len(envelope.Config.Diagnostics) != 1 || envelope.Config.Diagnostics[0].Code != "config_source_paths_unavailable" {
					t.Fatalf("missing source path diagnostic: %+v", envelope.Config.Diagnostics)
				}
			}
			if name == "context" {
				status := envelope.Result.(map[string]any)["config_source"].(configsource.Status)
				if status.State != "unavailable" || len(status.Diagnostics) != 1 {
					t.Fatalf("unresolved source status: %+v", status)
				}
				if len(envelope.Warnings) != 1 || envelope.Warnings[0].Code != "config_unavailable" {
					t.Fatalf("missing inspection warning: %+v", envelope.Warnings)
				}
				if exit != contract.ExitOK {
					t.Fatalf("context exit=%d, want %d", exit, contract.ExitOK)
				}
			}
			if name == "storage.plan" && exit != contract.ExitConfig {
				t.Fatalf("plan exit=%d, want %d", exit, contract.ExitConfig)
			}
			harnessAssertEnvelope(t, command, envelope, exit, variantBase, command.ResultSchema != "")
			if _, err := contract.Marshal(envelope); err != nil {
				t.Fatalf("marshal: %v", err)
			}
		})
	}
}
