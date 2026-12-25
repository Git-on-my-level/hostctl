package conformance

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/schema"
)

// TestRealBinaryStorageInitFlow is the first-run path a new user takes, run
// against the real binary in an empty home: write the starter prescription,
// then lint, plan and doctor against it. The starter is review-only and the
// tree is empty, so the plan must succeed with no action at all.
func TestRealBinaryStorageInitFlow(t *testing.T) {
	binary := harnessBuild(t)
	table := harnessLoadContract(t)
	validator, err := schema.NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	sandbox, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(sandbox, "home")
	tmp := filepath.Join(sandbox, "tmp")
	configDir := filepath.Join(home, "hostctl")
	code := filepath.Join(home, "code")
	for _, dir := range []string{home, tmp, configDir, code} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	run := func(argv ...string) (contract.Envelope, map[string]any, int) {
		t.Helper()
		stdout, stderr, exit := harnessRun(t, binary, home, tmp, append(append([]string{}, argv...), "--verbose"))
		if (exit == contract.ExitOK) != (stderr == "") {
			t.Fatalf("%v: exit=%d stderr=%q", argv, exit, stderr)
		}
		if stdout == "" {
			stdout = stderr
		}
		object := harnessAssertSingleJSONObject(t, argv[0], []byte(stdout))
		var envelope contract.Envelope
		if err := json.Unmarshal([]byte(stdout), &envelope); err != nil {
			t.Fatalf("%v: decode: %v", argv, err)
		}
		return envelope, object, exit
	}
	initArgv := []string{"storage", "init", "--config", configDir, "--root", code}
	command := table.Commands["storage.init"]

	context, _, exit := run("context")
	if exit != contract.ExitOK {
		t.Fatalf("context exit=%d errors=%+v", exit, context.Errors)
	}
	if context.Host.ID == nil {
		// A host with no verifiable identity cannot bind a prescription.
		refused, _, exit := run(initArgv...)
		if exit != contract.ExitRefusal || len(refused.Errors) == 0 || refused.Errors[0].Code != "storage_init_host_id_unavailable" {
			t.Fatalf("init without a host id: exit=%d errors=%+v", exit, refused.Errors)
		}
		t.Skip("this host has no verifiable host id; init refused as required and the flow cannot continue")
	}

	before := harnessSnapshot(t, sandbox)
	planned, plannedObject, exit := run(append(initArgv, "--plan")...)
	if exit != contract.ExitOK || !planned.OK {
		t.Fatalf("init --plan exit=%d errors=%+v", exit, planned.Errors)
	}
	harnessAssertEnvelope(t, command, planned, exit, variantPlan, true)
	harnessAssertNoDelta(t, "storage init --plan", before, harnessSnapshot(t, sandbox))

	written, writtenObject, exit := run(initArgv...)
	if exit != contract.ExitOK || !written.OK {
		t.Fatalf("init exit=%d errors=%+v", exit, written.Errors)
	}
	harnessAssertEnvelope(t, command, written, exit, variantBase, true)
	if written.Config.State != "ready" {
		t.Fatalf("written host root state=%s diagnostics=%+v", written.Config.State, written.Config.Diagnostics)
	}
	plannedResult := plannedObject["result"].(map[string]any)
	writtenResult := writtenObject["result"].(map[string]any)
	if writtenResult["written"] != true || plannedResult["written"] != false {
		t.Fatalf("written flags: planned=%v written=%v", plannedResult["written"], writtenResult["written"])
	}
	// The plan and the write are two invocations, each stamped with its own
	// clock, so their digests agree only when both land in the same second.
	// What must agree is everything the clock does not decide: the same
	// document with a timestamp wherever the other has one.
	var undated func(value any) any
	undated = func(value any) any {
		switch typed := value.(type) {
		case map[string]any:
			out := map[string]any{}
			for key, member := range typed {
				out[key] = undated(member)
			}
			return out
		case []any:
			out := make([]any, len(typed))
			for i, member := range typed {
				out[i] = undated(member)
			}
			return out
		case string:
			if _, err := time.Parse(time.RFC3339, typed); err == nil {
				return "<timestamp>"
			}
		}
		return value
	}
	if !reflect.DeepEqual(undated(plannedResult["document"]), undated(writtenResult["document"])) {
		t.Fatalf("plan and write disagree beyond their timestamps:\nplanned=%v\nwritten=%v", plannedResult["document"], writtenResult["document"])
	}
	for label, result := range map[string]any{"plan": plannedResult, "write": writtenResult} {
		data, _ := json.Marshal(result)
		if violations := validator.ValidateJSON(harnessSchemaIDForFile(t, validator, command.ResultSchema), data); len(violations) != 0 {
			t.Fatalf("%s result violates %s: %v", label, command.ResultSchema, violations)
		}
	}
	document, err := os.ReadFile(filepath.Join(configDir, "storage", "ephemeral.json"))
	if err != nil {
		t.Fatal(err)
	}
	if violations := validator.ValidateJSON("hostctl/storage-config/2.0", document); len(violations) != 0 {
		t.Fatalf("written prescription violates storage-config: %v", violations)
	}
	if sum := sha256.Sum256(document); writtenResult["digest"] != "sha256:"+hex.EncodeToString(sum[:]) {
		t.Fatalf("reported digest %v is not the digest of the written file", writtenResult["digest"])
	}

	lint, _, exit := run("config", "lint", "--config", configDir)
	if exit != contract.ExitOK || !lint.OK || len(lint.Warnings) != 0 {
		t.Fatalf("config lint exit=%d errors=%+v warnings=%+v", exit, lint.Errors, lint.Warnings)
	}

	treeBefore := harnessSnapshot(t, code)
	plan, planObject, exit := run("storage", "plan", "--config", configDir)
	if exit != contract.ExitOK || !plan.OK {
		t.Fatalf("storage plan exit=%d errors=%+v", exit, plan.Errors)
	}
	planResult := planObject["result"].(map[string]any)
	if actions, ok := planResult["actions"].([]any); !ok || len(actions) != 0 {
		t.Fatalf("the starter planned actions on an empty tree: %v", planResult["actions"])
	}
	counts := planResult["class_counts"].(map[string]any)
	for _, class := range writtenResult["classes"].([]any) {
		name := class.(map[string]any)["name"].(string)
		if _, ok := counts[name]; !ok {
			t.Errorf("plan did not evaluate starter class %s: %v", name, counts)
		}
	}

	// Doctor reports this host's real free space against the starter's
	// floors, so a nearly full test host may legitimately refuse. What it
	// must never do is fail to read the prescription.
	doctor, _, exit := run("storage", "doctor", "--config", configDir)
	if exit != contract.ExitOK && exit != contract.ExitRefusal {
		t.Fatalf("storage doctor exit=%d errors=%+v", exit, doctor.Errors)
	}
	if doctor.Config.State != "ready" {
		t.Fatalf("doctor config state=%s", doctor.Config.State)
	}
	harnessAssertNoDelta(t, "worktree root", treeBefore, harnessSnapshot(t, code))

	again, _, exit := run(initArgv...)
	if exit != contract.ExitRefusal || len(again.Errors) == 0 || again.Errors[0].Code != "storage_init_prescription_exists" {
		t.Fatalf("second init exit=%d errors=%+v", exit, again.Errors)
	}
	if after, _ := os.ReadFile(filepath.Join(configDir, "storage", "ephemeral.json")); string(after) != string(document) {
		t.Fatal("second init changed the prescription")
	}
}
