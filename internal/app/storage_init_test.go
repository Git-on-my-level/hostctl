package app

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/configsource"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/host"
)

type storageInitFixture struct {
	home      string
	configDir string
	root      string
	source    configsource.Paths
	hostID    string
	now       time.Time
}

func newStorageInitFixture(t *testing.T) storageInitFixture {
	t.Helper()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("storage init renders starters for darwin and linux only")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := storageInitFixture{
		home:   filepath.Join(base, "home"),
		hostID: "darwin:STORAGE-INIT",
		now:    time.Date(2026, 12, 9, 12, 30, 15, 0, time.UTC),
	}
	if runtime.GOOS == "linux" {
		f.hostID = "linux:0123456789abcdef0123456789abcdef"
	}
	f.configDir = filepath.Join(f.home, "hostctl-config")
	f.root = filepath.Join(f.home, "code")
	for _, dir := range []string{f.configDir, f.root} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	f.source = configsource.Paths{Base: filepath.Join(f.home, "managed"), Checkout: filepath.Join(f.home, "managed", "checkout"), State: filepath.Join(f.home, "managed", "state.json")}
	t.Setenv("HOME", f.home)
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("XDG_STATE_HOME", "")
	return f
}

func (f storageInitFixture) app() *App {
	id := f.hostID
	return &App{
		Now:         func() time.Time { return f.now },
		Sleep:       func(time.Duration) {},
		Host:        func() contract.Host { return contract.Host{ID: &id, Basis: "probe"} },
		SourcePaths: func() (configsource.Paths, error) { return f.source, nil },
	}
}

func (f storageInitFixture) argv(extra ...string) []string {
	return append([]string{"storage", "init", "--config", f.configDir, "--root", f.root}, extra...)
}

func (f storageInitFixture) prescription() string {
	return filepath.Join(f.configDir, "storage", "ephemeral.json")
}

func TestStorageInitPlanWritesNothingAndShowsTheDocument(t *testing.T) {
	f := newStorageInitFixture(t)
	before := appSnapshot(t, f.home)
	envelope, exit := runArgv(t, f.app(), f.argv("--plan"))
	if exit != contract.ExitOK || !envelope.OK {
		t.Fatalf("exit=%d errors=%+v", exit, envelope.Errors)
	}
	if envelope.SideEffectClass != "read_only" {
		t.Fatalf("side_effect_class=%s", envelope.SideEffectClass)
	}
	if after := appSnapshot(t, f.home); after != before {
		t.Fatalf("--plan mutated the host:\nbefore %s\nafter  %s", before, after)
	}
	result := envelope.Result.(storageInitResult)
	if result.Written || result.PrescriptionPath != f.prescription() || result.Directory != f.configDir {
		t.Fatalf("result=%+v", result)
	}
	if len(result.WorktreeRoots) != 1 || result.WorktreeRoots[0] != f.root {
		t.Fatalf("roots=%v", result.WorktreeRoots)
	}
	if len(envelope.NextActions) != 1 || envelope.NextActions[0].Code != "next_storage_init" {
		t.Fatalf("next actions=%+v", envelope.NextActions)
	}
	argv := envelope.NextActions[0].Details["argv"].([]string)
	if _, err := f.app().Parse(argv[1:]); err != nil || !strings.Contains(strings.Join(argv, " "), "--config "+f.configDir) {
		t.Fatalf("follow-up argv %v does not reproduce the write: %v", argv, err)
	}
}

func TestStorageInitWritesTheStarterOnce(t *testing.T) {
	f := newStorageInitFixture(t)
	planned, exit := runArgv(t, f.app(), f.argv("--plan"))
	if exit != contract.ExitOK {
		t.Fatalf("plan exit=%d errors=%+v", exit, planned.Errors)
	}
	envelope, exit := runArgv(t, f.app(), f.argv())
	if exit != contract.ExitOK || !envelope.OK {
		t.Fatalf("exit=%d errors=%+v", exit, envelope.Errors)
	}
	if envelope.SideEffectClass != "local_operational_write" {
		t.Fatalf("side_effect_class=%s", envelope.SideEffectClass)
	}
	result := envelope.Result.(storageInitResult)
	written, err := os.ReadFile(f.prescription())
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(written)
	if !result.Written || result.Digest != "sha256:"+hex.EncodeToString(digest[:]) {
		t.Fatalf("result digest %s does not match the written file", result.Digest)
	}
	if string(written) != string(result.Document) || result.Digest != planned.Result.(storageInitResult).Digest {
		t.Fatal("--plan did not show the exact document that was written")
	}
	info, err := os.Stat(f.prescription())
	if err != nil || info.Mode().Perm() != 0o644 {
		t.Fatalf("prescription mode=%v err=%v", info.Mode(), err)
	}
	if strays, _ := filepath.Glob(filepath.Join(f.configDir, "storage", ".ephemeral.json.init-*")); len(strays) != 0 {
		t.Fatalf("temporary files left behind: %v", strays)
	}
	if envelope.Config.State != "ready" || envelope.Config.HostID == nil || *envelope.Config.HostID != f.hostID {
		t.Fatalf("written host root is not ready: %+v", envelope.Config)
	}
	if got := *envelope.Config.ReviewedAt; got != "2026-12-09T12:30:15Z" {
		t.Fatalf("reviewed_at=%s", got)
	}
	codes := []string{}
	for _, action := range envelope.NextActions {
		codes = append(codes, action.Code)
		argv := action.Details["argv"].([]string)
		if !strings.Contains(strings.Join(argv, " "), "--config "+f.configDir) {
			t.Errorf("%s lost the host root: %v", action.Code, argv)
		}
	}
	if strings.Join(codes, ",") != "next_config_lint,next_storage_publish_claims,next_claims_publisher_supervisor,next_storage_plan" {
		t.Fatalf("next actions=%v", codes)
	}
	for _, class := range result.Classes {
		if class.Eligibility != "review" {
			t.Fatalf("class %s is %s", class.Name, class.Eligibility)
		}
	}
	if report := config.Lint(f.configDir, f.now); len(report.Diagnostics) != 0 {
		t.Fatalf("written host root fails lint: %+v", report.Diagnostics)
	}

	// A second init must refuse and leave the first prescription untouched.
	again, exit := runArgv(t, f.app(), f.argv())
	if exit != contract.ExitRefusal || envelopeCode(again) != "storage_init_prescription_exists" || again.Result != nil {
		t.Fatalf("second init exit=%d errors=%+v", exit, again.Errors)
	}
	if after, _ := os.ReadFile(f.prescription()); string(after) != string(written) {
		t.Fatal("second init changed the prescription")
	}
}

func TestStorageInitRefusesAnyExistingStoragePrescription(t *testing.T) {
	for _, name := range []string{"ephemeral.json", "ephemeral.yaml", "ephemeral.yml"} {
		t.Run(name, func(t *testing.T) {
			f := newStorageInitFixture(t)
			existing := filepath.Join(f.configDir, "storage", name)
			if err := os.MkdirAll(filepath.Dir(existing), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(existing, []byte("keep me\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			before := appSnapshot(t, f.home)
			for _, extra := range [][]string{{"--plan"}, nil} {
				envelope, exit := runArgv(t, f.app(), f.argv(extra...))
				if exit != contract.ExitRefusal || envelopeCode(envelope) != "storage_init_prescription_exists" {
					t.Fatalf("%v: exit=%d errors=%+v", extra, exit, envelope.Errors)
				}
			}
			if after := appSnapshot(t, f.home); after != before {
				t.Fatal("a refused init changed the host")
			}
		})
	}
}

func TestStorageInitRefusesBadTargetsAndRoots(t *testing.T) {
	cases := map[string]struct {
		mutate func(*storageInitFixture) []string
		code   string
	}{
		"missing config dir": {func(f *storageInitFixture) []string {
			return []string{"storage", "init", "--config", filepath.Join(f.home, "absent"), "--root", f.root}
		}, "storage_init_config_dir_invalid"},
		"config dir is a file": {func(f *storageInitFixture) []string {
			file := filepath.Join(f.home, "file")
			if err := os.WriteFile(file, nil, 0o600); err != nil {
				panic(err)
			}
			return []string{"storage", "init", "--config", file, "--root", f.root}
		}, "storage_init_config_dir_invalid"},
		"managed checkout": {func(f *storageInitFixture) []string {
			if err := os.MkdirAll(f.source.Checkout, 0o755); err != nil {
				panic(err)
			}
			return []string{"storage", "init", "--config", f.source.Checkout, "--root", f.root}
		}, "storage_init_config_dir_invalid"},
		"missing root": {func(f *storageInitFixture) []string {
			return []string{"storage", "init", "--config", f.configDir, "--root", filepath.Join(f.home, "nope")}
		}, "storage_init_root_invalid"},
		"home as root": {func(f *storageInitFixture) []string {
			return []string{"storage", "init", "--config", f.configDir, "--root", f.root, "--root", f.home}
		}, "storage_init_root_invalid"},
		"ancestor of home as root": {func(f *storageInitFixture) []string {
			return []string{"storage", "init", "--config", f.configDir, "--root", filepath.Dir(f.home)}
		}, "storage_init_root_invalid"},
		"root holding the claims document": {func(f *storageInitFixture) []string {
			// ~/.local on Linux, ~/Library on macOS: each holds the default
			// claims document two or three levels down.
			holder := filepath.Join(f.home, ".local")
			if runtime.GOOS == "darwin" {
				holder = filepath.Join(f.home, "Library")
			}
			if err := os.MkdirAll(holder, 0o755); err != nil {
				panic(err)
			}
			return []string{"storage", "init", "--config", f.configDir, "--root", holder}
		}, "storage_init_root_invalid"},
	}
	if runtime.GOOS == "darwin" {
		cases["root overlapping DerivedData"] = struct {
			mutate func(*storageInitFixture) []string
			code   string
		}{func(f *storageInitFixture) []string {
			derived := filepath.Join(f.home, "Library", "Developer", "Xcode", "DerivedData", "project")
			if err := os.MkdirAll(derived, 0o755); err != nil {
				panic(err)
			}
			return []string{"storage", "init", "--config", f.configDir, "--root", derived}
		}, "storage_init_starter_invalid"}
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newStorageInitFixture(t)
			argv := tc.mutate(&f)
			before := appSnapshot(t, f.home)
			envelope, exit := runArgv(t, f.app(), argv)
			if exit != contract.ExitRefusal || envelopeCode(envelope) != tc.code || envelope.Result != nil {
				t.Fatalf("exit=%d errors=%+v", exit, envelope.Errors)
			}
			if tc.code == "storage_init_starter_invalid" && !strings.Contains(envelope.Errors[0].Message, "overlapping roots") {
				t.Fatalf("message=%q", envelope.Errors[0].Message)
			}
			if name == "root holding the claims document" && !strings.Contains(envelope.Errors[0].Message, "claims document") {
				t.Fatalf("message=%q", envelope.Errors[0].Message)
			}
			if envelope.SideEffectClass != "local_operational_write" {
				t.Fatalf("refusal side_effect_class=%s", envelope.SideEffectClass)
			}
			if after := appSnapshot(t, f.home); after != before {
				t.Fatal("a refused init changed the host")
			}
		})
	}
}

// An unresolvable managed base cannot be compared with the target, so init
// refuses and says that, instead of calling the target the managed checkout.
func TestStorageInitRefusesWhenTheManagedBaseCannotBeResolved(t *testing.T) {
	f := newStorageInitFixture(t)
	loop := filepath.Join(f.home, "loop")
	if err := os.Symlink("loop", loop); err != nil {
		t.Fatal(err)
	}
	f.source.Base = filepath.Join(loop, "config-source")
	f.source.Checkout = filepath.Join(f.source.Base, "checkout")
	f.source.State = filepath.Join(f.source.Base, "state.json")
	envelope, exit := runArgv(t, f.app(), f.argv())
	if exit != contract.ExitRefusal || envelopeCode(envelope) != "storage_init_config_dir_invalid" {
		t.Fatalf("exit=%d errors=%+v", exit, envelope.Errors)
	}
	if message := envelope.Errors[0].Message; !strings.Contains(message, "could not be resolved") || strings.Contains(message, "authoring repository") {
		t.Fatalf("message=%q", message)
	}
	if _, err := os.Lstat(f.prescription()); !os.IsNotExist(err) {
		t.Fatalf("a refused init wrote the prescription: %v", err)
	}
}

func TestStorageInitRefusesTheManagedCheckoutAsContainment(t *testing.T) {
	f := newStorageInitFixture(t)
	if err := os.MkdirAll(f.source.Checkout, 0o755); err != nil {
		t.Fatal(err)
	}
	envelope, exit := runArgv(t, f.app(), []string{"storage", "init", "--config", f.source.Checkout, "--root", f.root})
	if exit != contract.ExitRefusal || envelopeCode(envelope) != "storage_init_config_dir_invalid" {
		t.Fatalf("exit=%d errors=%+v", exit, envelope.Errors)
	}
	if !strings.Contains(envelope.Errors[0].Message, "authoring repository") {
		t.Fatalf("message=%q", envelope.Errors[0].Message)
	}
}

func TestStarterInvalidMessageReportsTheDiagnostic(t *testing.T) {
	host := starterInvalidMessage([]contract.ConfigDiagnostic{{
		Code: "config_value_required", Message: "host_id must not be empty", Path: "/host_id",
	}})
	if strings.Contains(host, "overlap") || !strings.Contains(host, "host_id must not be empty") {
		t.Fatalf("message=%q", host)
	}
	overlap := starterInvalidMessage([]contract.ConfigDiagnostic{{
		Code: "config_cross_class_root_overlap", Message: `classes "a" and "b" declare overlapping roots`, Path: "/classes",
	}})
	if !strings.Contains(overlap, "overlapping roots") || strings.Contains(overlap, "choose roots") {
		t.Fatalf("message=%q", overlap)
	}
}

func TestStorageInitRefusesWithoutAHostID(t *testing.T) {
	f := newStorageInitFixture(t)
	a := f.app()
	a.Host = func() contract.Host { return contract.Host{Basis: "unknown"} }
	envelope, exit := runArgv(t, a, f.argv())
	if exit != contract.ExitRefusal || envelopeCode(envelope) != "storage_init_host_id_unavailable" {
		t.Fatalf("exit=%d errors=%+v", exit, envelope.Errors)
	}
	// The refusal has to say where the id comes from: a container with no
	// /etc/machine-id is the first place a new user meets it.
	source, _ := envelope.Errors[0].Details["identity_source"].(string)
	if source == "" || source != host.IdentitySource() || !strings.Contains(envelope.Errors[0].Message, source) {
		t.Fatalf("refusal does not name the identity source: message=%q details=%+v", envelope.Errors[0].Message, envelope.Errors[0].Details)
	}
	if _, err := os.Lstat(filepath.Join(f.configDir, "storage")); !os.IsNotExist(err) {
		t.Fatalf("refused init created the storage directory: %v", err)
	}
}

func TestStorageInitInsideGitWarnsThatTheSourceIsDirty(t *testing.T) {
	f := newStorageInitFixture(t)
	if err := os.WriteFile(filepath.Join(f.configDir, "README"), []byte("host root\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	appInitGit(t, f.configDir)
	envelope, exit := runArgv(t, f.app(), f.argv())
	if exit != contract.ExitOK {
		t.Fatalf("exit=%d errors=%+v", exit, envelope.Errors)
	}
	if envelope.Config.State != "dirty" {
		t.Fatalf("config state=%s", envelope.Config.State)
	}
	found := false
	for _, warning := range envelope.Warnings {
		found = found || warning.Code == "storage_init_commit_required"
	}
	if !found {
		t.Fatalf("warnings=%+v", envelope.Warnings)
	}
	// A dirty source refuses every plan, so no plan is suggested.
	for _, action := range envelope.NextActions {
		if action.Code != "next_config_lint" {
			t.Fatalf("a dirty host root was told to do more than lint: %+v", envelope.NextActions)
		}
	}
}

// TestStorageInitRefusesAHomeDirectorySpelledDifferently covers a volume that
// ignores case: the home directory or an ancestor named in another case is the
// same directory and must be refused like the exact spelling.
func TestStorageInitRefusesAHomeDirectorySpelledDifferently(t *testing.T) {
	f := newStorageInitFixture(t)
	grand := filepath.Dir(filepath.Dir(f.home))
	for name, original := range map[string]string{"home": f.home, "ancestor": grand} {
		t.Run(name, func(t *testing.T) {
			alias := filepath.Join(filepath.Dir(original), swapCase(filepath.Base(original)))
			if alias == original {
				t.Skip("the name has no letters to respell")
			}
			want, err := os.Stat(original)
			if err != nil {
				t.Fatal(err)
			}
			if got, err := os.Stat(alias); err != nil || !os.SameFile(got, want) {
				t.Skip("this volume distinguishes case, so the other spelling names no directory")
			}
			before := appSnapshot(t, f.home)
			envelope, exit := runArgv(t, f.app(), []string{"storage", "init", "--config", f.configDir, "--root", alias})
			if exit != contract.ExitRefusal || envelopeCode(envelope) != "storage_init_root_invalid" {
				t.Fatalf("root %s: exit=%d errors=%+v", alias, exit, envelope.Errors)
			}
			if after := appSnapshot(t, f.home); after != before {
				t.Fatal("a refused init changed the host")
			}
		})
	}
}

// The directory that holds hostctl's claims document is refused under another
// spelling too, where the volume treats the two spellings as one directory.
func TestStorageInitRefusesTheClaimsHolderSpelledDifferently(t *testing.T) {
	f := newStorageInitFixture(t)
	holder := filepath.Join(f.home, ".local")
	if runtime.GOOS == "darwin" {
		holder = filepath.Join(f.home, "Library")
	}
	if err := os.MkdirAll(holder, 0o755); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(f.home, swapCase(filepath.Base(holder)))
	want, err := os.Stat(holder)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.Stat(alias); err != nil || !os.SameFile(got, want) {
		t.Skip("this volume distinguishes case, so the other spelling names no directory")
	}
	before := appSnapshot(t, f.home)
	envelope, exit := runArgv(t, f.app(), []string{"storage", "init", "--config", f.configDir, "--root", alias})
	if exit != contract.ExitRefusal || envelopeCode(envelope) != "storage_init_root_invalid" || !strings.Contains(envelope.Errors[0].Message, "claims document") {
		t.Fatalf("root %s: exit=%d errors=%+v", alias, exit, envelope.Errors)
	}
	if after := appSnapshot(t, f.home); after != before {
		t.Fatal("a refused init changed the host")
	}
}

func swapCase(value string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsUpper(r) {
			return unicode.ToLower(r)
		}
		return unicode.ToUpper(r)
	}, value)
}

func TestStorageInitParseRules(t *testing.T) {
	a := New()
	for _, argv := range [][]string{
		{"storage", "init"},
		{"storage", "init", "--config", "/tmp/x"},
		{"storage", "init", "--root", "/tmp/x"},
		{"storage", "init", "--config", "/tmp/x", "--root"},
		{"storage", "init", "--config", "/tmp/x", "--root", ""},
		{"storage", "plan", "--root", "/tmp/x"},
		{"storage", "init", "--config", "/tmp/x", "--root", "/tmp/y", "--dry-run"},
		{"storage", "init", "--config", "/tmp/x", "--root", "/tmp/y", "--plan", "--plan"},
	} {
		if request, err := a.Parse(argv); err == nil {
			t.Errorf("%v parsed as %+v", argv, request)
		}
	}
	request, err := a.Parse([]string{"storage", "init", "--root", "/a", "--config", "/c", "--root", "/b", "--plan"})
	if err != nil || request.Command != "storage.init" || !request.Plan || strings.Join(request.Roots, ",") != "/a,/b" {
		t.Fatalf("request=%+v err=%v", request, err)
	}
}
