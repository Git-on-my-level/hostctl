package app

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/secrets"
	secretconfig "github.com/Git-on-my-level/hostctl/internal/secrets/config"
	"github.com/Git-on-my-level/hostctl/internal/secrets/linuxstore"
)

func TestInstallCheckParse(t *testing.T) {
	request, err := New().Parse([]string{"install", "check"})
	if err != nil || request.Command != "install.check" {
		t.Fatalf("parse install check: %+v err=%v", request, err)
	}
	if _, err := New().Parse([]string{"install"}); err == nil {
		t.Fatal("bare install must be a parse failure")
	}
}

func TestInstallCheckUnenrolledAndStorageOnlyPass(t *testing.T) {
	now := time.Date(2026, 9, 7, 12, 0, 0, 0, time.UTC)
	hostID := "darwin:LIVE"
	a := installApp(t, now, hostID, linuxstore.NewFileStore())
	absent := filepath.Join(t.TempDir(), "absent")
	envelope, exit := a.Run(Request{Command: "install.check", ConfigPath: absent})
	if exit != 0 || !envelope.OK {
		t.Fatalf("unenrolled exit=%d envelope=%+v", exit, envelope)
	}
	assertInstallResult(t, envelope, true, 0)

	root := writeInstallFixture(t, hostID, now, "")
	envelope, exit = a.Run(Request{Command: "install.check", ConfigPath: root})
	if exit != 0 || !envelope.OK {
		t.Fatalf("storage-only exit=%d envelope=%+v", exit, envelope)
	}
	assertInstallResult(t, envelope, true, 0)
}

func TestInstallCheckFileBackingPassesWithoutCredentialIO(t *testing.T) {
	now := time.Date(2026, 9, 7, 12, 0, 0, 0, time.UTC)
	hostID := "darwin:LIVE"
	spy := &credentialIOAdapter{Adapter: linuxstore.NewFileStore()}
	root := writeInstallFixture(t, hostID, now, fileSecretJSON(hostID, filepath.Join(t.TempDir(), "absent-secret")))
	a := installApp(t, now, hostID, spy)
	envelope, exit := a.Run(Request{Command: "install.check", ConfigPath: root})
	if exit != 0 || !envelope.OK {
		t.Fatalf("file backing exit=%d envelope=%+v", exit, envelope)
	}
	assertInstallResult(t, envelope, true, 1)
	if spy.presence+spy.get+spy.set != 0 {
		t.Fatalf("credential IO during metadata admission: presence=%d get=%d set=%d", spy.presence, spy.get, spy.set)
	}
}

func TestInstallCheckLockedKeychainPassesWithoutCredentialIO(t *testing.T) {
	now := time.Date(2026, 9, 7, 12, 0, 0, 0, time.UTC)
	hostID := "darwin:LIVE"
	spy := &credentialIOAdapter{Adapter: lockedKeychainAdapter{}}
	root := writeInstallFixture(t, hostID, now, keychainSecretJSON(hostID))
	a := installApp(t, now, hostID, spy)
	envelope, exit := a.Run(Request{Command: "install.check", ConfigPath: root})
	if exit != 0 || !envelope.OK {
		t.Fatalf("locked keychain exit=%d envelope=%+v", exit, envelope)
	}
	assertInstallResult(t, envelope, true, 1)
	if spy.presence+spy.get+spy.set != 0 {
		t.Fatalf("credential IO during locked-keychain admission: presence=%d get=%d set=%d", spy.presence, spy.get, spy.set)
	}
}

func TestInstallCheckUnsupportedFileBackingRefuses(t *testing.T) {
	now := time.Date(2026, 9, 7, 12, 0, 0, 0, time.UTC)
	hostID := "darwin:LIVE"
	root := writeInstallFixture(t, hostID, now, fileSecretJSON(hostID, filepath.Join(t.TempDir(), "absent-secret")))
	a := installApp(t, now, hostID, lockedKeychainAdapter{})
	envelope, exit := a.Run(Request{Command: "install.check", ConfigPath: root})
	if exit != contract.ExitRefusal || envelope.OK || envelope.Result != nil {
		t.Fatalf("unsupported backing exit=%d envelope=%+v", exit, envelope)
	}
	if len(envelope.Errors) == 0 || envelope.Errors[0].Code != "install_secret_backing_unsupported" {
		t.Fatalf("errors=%+v", envelope.Errors)
	}
}

func TestInstallCheckDirtyAndUnreadableAreExplicit(t *testing.T) {
	now := time.Date(2026, 9, 7, 12, 0, 0, 0, time.UTC)
	hostID := "darwin:LIVE"
	a := installApp(t, now, hostID, linuxstore.NewFileStore())

	dirty := writeInstallFixture(t, hostID, now, fileSecretJSON(hostID, filepath.Join(t.TempDir(), "secret")))
	gitInit(t, dirty)
	if err := os.WriteFile(filepath.Join(dirty, "uncommitted"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	envelope, exit := a.Run(Request{Command: "install.check", ConfigPath: dirty})
	if exit != contract.ExitConfig || envelope.OK || envelope.Result != nil {
		t.Fatalf("dirty exit=%d envelope=%+v", exit, envelope)
	}
	if envelope.Config.State != "dirty" || envelope.Errors[0].Code != "config_not_ready" {
		t.Fatalf("dirty must be explicit, got state=%s errors=%+v", envelope.Config.State, envelope.Errors)
	}

	unreadable := writeInstallFixture(t, hostID, now, "")
	secretDir := filepath.Join(unreadable, "secrets")
	if err := os.MkdirAll(secretDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(secretDir, "secrets.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	envelope, exit = a.Run(Request{Command: "install.check", ConfigPath: unreadable})
	if exit != contract.ExitConfig || envelope.OK || envelope.Config.State == "absent" {
		t.Fatalf("unreadable secrets looked unenrolled: exit=%d envelope=%+v", exit, envelope)
	}

	mismatch := writeInstallFixture(t, hostID, now, fileSecretJSON("darwin:OTHER", filepath.Join(t.TempDir(), "secret")))
	envelope, exit = a.Run(Request{Command: "install.check", ConfigPath: mismatch})
	if exit != contract.ExitConfig || envelope.OK {
		t.Fatalf("host mismatch exit=%d envelope=%+v", exit, envelope)
	}
	if envelope.Errors[0].Code != "secrets_config_host_mismatch" {
		t.Fatalf("host mismatch errors=%+v", envelope.Errors)
	}
}

type credentialIOAdapter struct {
	secrets.Adapter
	presence, get, set int
}

func (a *credentialIOAdapter) Presence(ref secretconfig.Reference) (secrets.Presence, error) {
	a.presence++
	return a.Adapter.Presence(ref)
}
func (a *credentialIOAdapter) Get(ref secretconfig.Reference) (*secrets.Value, error) {
	a.get++
	return a.Adapter.Get(ref)
}
func (a *credentialIOAdapter) Set(ref secretconfig.Reference, value *secrets.Value, overwrite bool) error {
	a.set++
	return a.Adapter.Set(ref, value, overwrite)
}

type lockedKeychainAdapter struct{}

func (lockedKeychainAdapter) ID() string { return "secrets/test-keychain" }
func (lockedKeychainAdapter) Capabilities(now time.Time) contract.CapabilitySet {
	set := linuxstore.NewFileStore().Capabilities(now)
	for name, capability := range set {
		if constraint, ok := capability.Constraints["backing"]; ok {
			constraint.Value = "os_keychain"
			capability.Constraints["backing"] = constraint
		}
		if name == "secret_get" || name == "secret_set" || name == "secret_verify" {
			capability.Status, capability.Executable, capability.ProbeState = "unavailable", false, "failed"
		}
		set[name] = capability
	}
	return set
}
func (lockedKeychainAdapter) Assurance(secretconfig.Reference) map[string]contract.Constraint {
	panic("install check must not call Assurance")
}
func (lockedKeychainAdapter) WriteAssurance(secretconfig.Reference) map[string]contract.Constraint {
	panic("install check must not call WriteAssurance")
}
func (lockedKeychainAdapter) Presence(secretconfig.Reference) (secrets.Presence, error) {
	panic("install check must not call Presence")
}
func (lockedKeychainAdapter) Get(secretconfig.Reference) (*secrets.Value, error) {
	panic("install check must not call Get")
}
func (lockedKeychainAdapter) Set(secretconfig.Reference, *secrets.Value, bool) error {
	panic("install check must not call Set")
}

func installApp(t *testing.T, now time.Time, hostID string, adapter secrets.Adapter) *App {
	t.Helper()
	return &App{
		Now:     func() time.Time { return now },
		Secrets: adapter,
		Host:    func() contract.Host { return contract.Host{ID: &hostID, Basis: "probe"} },
	}
}

func assertInstallResult(t *testing.T, envelope contract.Envelope, compatible bool, wantRefs int) {
	t.Helper()
	result, _ := envelope.Result.(map[string]any)
	if result["compatible"] != compatible {
		t.Fatalf("compatible=%v want %v result=%v", result["compatible"], compatible, result)
	}
	refs, _ := result["references"].([]map[string]any)
	if refs == nil {
		if encoded, err := json.Marshal(result["references"]); err == nil {
			var decoded []map[string]any
			if err := json.Unmarshal(encoded, &decoded); err == nil {
				refs = decoded
			}
		}
	}
	if len(refs) != wantRefs {
		t.Fatalf("references=%v want %d", result["references"], wantRefs)
	}
}

func writeInstallFixture(t *testing.T, hostID string, now time.Time, secretsJSON string) string {
	t.Helper()
	root := t.TempDir()
	storageDir := filepath.Join(root, "storage")
	if err := os.MkdirAll(storageDir, 0o700); err != nil {
		t.Fatal(err)
	}
	storage := `{"schema_version":"2.0","host_id":"` + hostID + `","reviewed_at":"2026-08-24T00:00:00Z","valid_until":"2027-08-24T00:00:00Z","headroom":{"warn_free_gib":300,"critical_free_gib":150,"protected_reserve_gib":150,"growth_warn_gib_per_hour":100},"plans":{"max_age_minutes":30},"automatic":{"max_items":500,"max_bytes_gib":200},"classes":{"cache":{"eligibility":"auto","handler":"bounded_tree","handler_parameters":{"discovery":{"mode":"bounded"},"sub_actions":[]},"roots":[{"path":"` + filepath.Join(root, "cache") + `","max_depth":1,"all_children":false,"exclude_names":[]}],"name_globs":[],"protect_markers":[],"disposable_markers":[],"sentinels":{},"require_sentinels":[],"age":{"source":"self","min_age_hours":24,"exclude_globs":[]},"exact_pins":[],"coverage":{"min_discovered_items":0,"allow_no_matches":{"reason":"fixture","expires_at":"2099-01-01T00:00:00Z"}},"description":"fixture"}}}`
	if err := os.WriteFile(filepath.Join(storageDir, "ephemeral.json"), []byte(storage), 0o600); err != nil {
		t.Fatal(err)
	}
	host := `{"schema_version":"1.0","host_id":"` + hostID + `","reviewed_at":"2026-08-24T00:00:00Z","valid_until":"2027-08-24T00:00:00Z"}`
	if err := os.WriteFile(filepath.Join(root, "host.json"), []byte(host), 0o600); err != nil {
		t.Fatal(err)
	}
	if secretsJSON != "" {
		if err := os.MkdirAll(filepath.Join(root, "secrets"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "secrets", "secrets.json"), []byte(secretsJSON), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_ = now
	return root
}

func fileSecretJSON(hostID, path string) string {
	return `{"schema_version":"1.0","host_id":"` + hostID + `","reviewed_at":"2026-08-24T00:00:00Z","valid_until":"2027-08-24T00:00:00Z","audit":{"record_accesses":true},"references":{"api":{"backing":"file","item":{"path":"` + path + `"},"expect":{"min_length":1},"receipt":"none","verify":"never","require":{},"description":"fixture"}},"coverage":{"min_present":1}}`
}

func keychainSecretJSON(hostID string) string {
	return `{"schema_version":"1.0","host_id":"` + hostID + `","reviewed_at":"2026-08-24T00:00:00Z","valid_until":"2027-08-24T00:00:00Z","audit":{"record_accesses":true},"references":{"api":{"backing":"os_keychain","item":{"service":"hostctl.fixture","account":"fixture"},"expect":{"min_length":1},"receipt":"none","verify":"never","require":{},"description":"fixture"}},"coverage":{"min_present":1}}`
}

func gitInit(t *testing.T, root string) {
	t.Helper()
	git := "git"
	if _, err := os.Stat("/usr/bin/git"); err == nil {
		git = "/usr/bin/git"
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=hostctl-test", "-c", "user.email=hostctl@example.invalid", "commit", "-qm", "fixture"}} {
		cmd := exec.Command(git, append([]string{"-C", root, "-c", "gc.auto=0", "-c", "maintenance.auto=false"}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
}
