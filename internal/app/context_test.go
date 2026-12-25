package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/schema"
	"github.com/Git-on-my-level/hostctl/internal/secrets"
	secretconfig "github.com/Git-on-my-level/hostctl/internal/secrets/config"
)

type forbiddenSecretReads struct{ fakeSecretsAdapter }

func (*forbiddenSecretReads) Presence(secretconfig.Reference) (secrets.Presence, error) {
	panic("document inspection must not access native secrets")
}
func (*forbiddenSecretReads) Get(secretconfig.Reference) (*secrets.Value, error) {
	panic("document inspection must not read secret values")
}

func TestContextIndexLeadsToHostRootLint(t *testing.T) {
	now := time.Date(2026, 9, 12, 0, 0, 0, 0, time.UTC)
	root := t.TempDir()
	header := `"schema_version":"1.0","host_id":"fixture","reviewed_at":"2026-01-01T00:00:00Z","valid_until":"2027-01-01T00:00:00Z"`
	write := func(path, contents string) {
		t.Helper()
		full := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("host.json", `{`+header+`}`)
	write("secrets/secrets.json", `{`+header+`,"audit":{"record_accesses":true},"references":{"api":{"backing":"file","item":{"path":"/var/tmp/not-read-by-lint"},"expect":{},"receipt":"none","verify":"non_interactive","require":{},"description":"API"}},"coverage":{"min_present":1}}`)
	a := doctorTestApp(t, now, "fixture")
	a.Secrets = &forbiddenSecretReads{}
	envelope, exit := a.Run(Request{Command: "context", ConfigPath: root})
	if exit != 0 {
		t.Fatalf("context: %d %+v", exit, envelope)
	}
	result := envelope.Result.(map[string]any)
	rows := result["prescriptions"].([]map[string]any)
	if len(rows) != 7 {
		t.Fatalf("index: %+v", rows)
	}
	validator, err := schema.NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(result)
	if findings := validator.ValidateJSON("hostctl/context-result/1.0", encoded); len(findings) != 0 {
		t.Fatal(findings)
	}
	for _, row := range rows {
		argv := row["inspect_argv"].([]string)
		request, err := a.Parse(argv[1:])
		if err != nil || request.ConfigPath != root {
			t.Fatalf("lost selected config: %v %v", argv, err)
		}
		if request.Command == "config.lint" {
			lint, code := a.Run(request)
			if code != contract.ExitOK {
				t.Fatalf("index to lint: %d %+v", code, lint)
			}
		} else if row["class"] == "secrets" && request.Command != "secrets.status" {
			t.Fatal("index suggests an audited secret read")
		}
	}
	// Existing identity metadata must not let lint overlook another document.
	write("packages/packages.json", `{malformed`)
	failed, code := a.Run(Request{Command: "config.lint", ConfigPath: root})
	if code != contract.ExitConfig || failed.OK || failed.Result.(map[string]any)["documents"] == nil {
		t.Fatalf("malformed package not reported: %+v", failed)
	}
	// The fixed workspace byte bound must also reach the envelope's limits.
	write("workspace/workspace.json", string(make([]byte, (64<<10)+1)))
	limited, code := a.Run(Request{Command: "config.lint", ConfigPath: root})
	if code != contract.ExitConfig || !limited.Limits.Limited || limited.Limits.Reason == nil {
		t.Fatalf("missing limit: %+v", limited)
	}
}

func TestContextUnknownSourceDoesNotInventCommands(t *testing.T) {
	for _, row := range contextPrescriptions("") {
		if row["state"] != "not_inspected" || len(row["inspect_argv"].([]string)) != 0 {
			t.Fatal(row)
		}
	}
}
