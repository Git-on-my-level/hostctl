package app

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/lock"
	"github.com/Git-on-my-level/hostctl/internal/schema"
	"github.com/Git-on-my-level/hostctl/internal/secrets"
	secretconfig "github.com/Git-on-my-level/hostctl/internal/secrets/config"
	"github.com/Git-on-my-level/hostctl/internal/secrets/linuxstore"
	"github.com/Git-on-my-level/hostctl/internal/workspace"
)

type noRetrieval struct{ *linuxstore.Adapter }

func (noRetrieval) Get(secretconfig.Reference) (*secrets.Value, error) {
	panic("metadata resolve must never retrieve a value")
}

func TestFreshAgentWorkspaceAndSecretWorkflow(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "home")
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	now := time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC)
	hostID := "linux:TEST"
	root := filepath.Join(base, "config")
	store := filepath.Join(base, "credentials")
	work := filepath.Join(base, "work")
	for _, dir := range []string{filepath.Join(root, "secrets"), filepath.Join(root, "workspace"), store, work} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, class := range []string{"storage", "secrets"} {
		lp, _ := lock.LockPath(class)
		os.MkdirAll(filepath.Dir(lp), 0700)
		os.WriteFile(lp, nil, 0600)
	}
	ref := secretconfig.Reference{Backing: "file", Item: secretconfig.Item{Path: filepath.Join(store, "api")}, Expect: secretconfig.Expect{MinLength: 1}, Receipt: "salted_digest", Verify: "non_interactive", Require: map[string]any{}, Description: "test", CreatePolicy: "unattended_if_absent"}
	cfg := secretconfig.Config{SchemaVersion: "1.0", HostID: hostID, ReviewedAt: "2026-09-01T00:00:00Z", ValidUntil: "2027-09-01T00:00:00Z", Audit: secretconfig.Audit{RecordAccesses: true}, Coverage: secretconfig.Coverage{MinPresent: 1}, References: map[string]secretconfig.Reference{"api": ref}}
	data, _ := json.Marshal(cfg)
	os.WriteFile(filepath.Join(root, "secrets", "secrets.json"), data, 0600)
	policy := workspace.Policy{SchemaVersion: "1.0", HostID: hostID, ReviewedAt: cfg.ReviewedAt, ValidUntil: cfg.ValidUntil, Root: work, MinFreeBytes: 1, MaxReservedBytes: 1 << 20, MaxWorkspaceBytes: 1 << 20, MaxWorkspaces: 4, LeaseSeconds: 60, RetentionSeconds: 30}
	data, _ = json.Marshal(policy)
	os.WriteFile(filepath.Join(root, "workspace", "workspace.json"), data, 0600)
	a := New()
	a.Now = func() time.Time { return now }
	a.Host = func() contract.Host { return contract.Host{ID: &hostID, Basis: "probe"} }
	a.Secrets = noRetrieval{linuxstore.New()}
	run := func(argv []string, expected int, id string) contract.Envelope {
		t.Helper()
		argv = append(argv, "--config", root)
		request, err := a.Parse(argv)
		if err != nil {
			t.Fatal(argv, err)
		}
		env, exit := a.Run(request)
		if exit != expected {
			t.Fatalf("%v exit=%d errors=%+v", argv, exit, env.Errors)
		}
		if id != "" {
			data, err := json.Marshal(env.Result)
			if err != nil {
				t.Fatal(err)
			}
			validator, err := schema.NewValidator()
			if err != nil {
				t.Fatal(err)
			}
			if findings := validator.ValidateJSON(id, data); len(findings) != 0 {
				t.Fatal(findings, string(data))
			}
		}
		return env
	}
	// No storage prescription exists: class-independent source resolution is real.
	for _, class := range []string{"secrets", "workspace", "host"} {
		if src := config.ResolveClass(root, &hostID, now, class); src.Identity.State != "ready" {
			t.Fatal(class, src.Identity)
		}
	}
	run([]string{"workspace", "status"}, 0, "hostctl/workspace-status-result/1.0")
	unknownPath := filepath.Join(work, "unknown-owner")
	if err := os.Mkdir(unknownPath, 0700); err != nil {
		t.Fatal(err)
	}
	run([]string{"workspace", "status"}, 2, "")
	if err := os.Remove(unknownPath); err != nil {
		t.Fatal(err)
	}
	a.Input = bytes.NewReader([]byte("synthetic-credential-not-for-output"))
	run([]string{"secrets", "set", "--ref", "api"}, 0, "https://hostctl.dev/schema/secrets-set.schema.json")
	env := run([]string{"secrets", "resolve", "--ref", "api"}, 0, "hostctl/secrets-resolve-result/1.0")
	data, _ = json.Marshal(env)
	if bytes.Contains(data, []byte("synthetic-credential-not-for-output")) {
		t.Fatal("credential leaked")
	}
	a.Input = bytes.NewReader([]byte("replacement"))
	run([]string{"secrets", "set", "--ref", "api"}, 2, "")
	run([]string{"secrets", "set", "--ref", "api", "--overwrite"}, 2, "")
	env = run([]string{"workspace", "acquire", "--ref", "job", "--owner", "execution-1", "--bytes", "1024"}, 0, "hostctl/workspace-mutation-result/1.0")
	record := env.Result.(map[string]any)["workspace"].(workspace.Record)
	run([]string{"workspace", "acquire", "--ref", "job", "--owner", "execution-1", "--bytes", "1024"}, 0, "")
	run([]string{"workspace", "renew", "--ref", "job", "--owner", "other-execution"}, 2, "")
	now = now.Add(time.Hour)
	status := run([]string{"workspace", "status"}, 0, "")
	if status.Result.(map[string]any)["expired_active_leases"].(int) != 1 {
		t.Fatal("lost expired ownership")
	}
	held, err := lock.AcquireExclusive("storage")
	if err != nil {
		t.Fatal(err)
	}
	source := config.ResolveClass(root, &hostID, now, "workspace")
	if verdict := applyWorkspaceVerdict(held, source, record.Path, now); verdict.safe {
		t.Fatal("cleanup admitted active workspace")
	}
	held.Close()
	run([]string{"workspace", "renew", "--ref", "job", "--owner", "execution-1"}, 0, "")
	run([]string{"workspace", "release", "--ref", "job", "--owner", "execution-1"}, 0, "hostctl/workspace-mutation-result/1.0")
	if _, err := os.Stat(record.Path); err != nil {
		t.Fatal("release deleted data")
	}
}

func TestNewCommandGrammarRefusesAmbiguousFlags(t *testing.T) {
	a := New()
	for _, argv := range [][]string{{"workspace", "acquire", "--ref", "x"}, {"workspace", "release", "--ref", "x", "--owner", "o", "--bytes", "2"}, {"workspace", "status", "--owner", "x"}, {"workspace", "acquire", "--ref", "x", "--owner", "o", "--bytes", "-1"}, {"secrets", "resolve"}, {"secrets", "resolve", "--ref", "x", "--overwrite"}} {
		if _, err := a.Parse(argv); err == nil {
			t.Fatal(argv)
		}
	}
}
