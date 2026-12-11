package app

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/configsource"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/supervisor"
)

type scheduleRunner struct{}

func (scheduleRunner) Run(string, ...string) ([]byte, error) { return nil, nil }

func TestParseConfigSourceSchedule(t *testing.T) {
	a := New()
	request, err := a.Parse([]string{"config", "source", "schedule", "plan", "--operation", "install"})
	if err != nil || request.Command != "config.source.schedule.plan" || request.Operation != "install" {
		t.Fatalf("plan parse=%+v err=%v", request, err)
	}
	request, err = a.Parse([]string{"config", "source", "schedule", "apply", "--plan", "/tmp/plan.json"})
	if err != nil || request.Command != "config.source.schedule.apply" || request.PlanPath != "/tmp/plan.json" {
		t.Fatalf("apply parse=%+v err=%v", request, err)
	}
	if _, err := a.Parse([]string{"config", "source", "schedule"}); err == nil {
		t.Fatal("bare schedule parsed")
	}
	if _, err := a.Parse([]string{"config", "source", "schedule", "plan"}); err == nil {
		t.Fatal("schedule plan accepted without --operation")
	}
	if _, err := a.Parse([]string{"config", "source", "init", "--remote", "/tmp/repo", "--ref", "main", "--operation", "install"}); err == nil {
		t.Fatal("--operation leaked onto config source init")
	}
}

func TestConfigSourceSchedulePlanRefusesUnenrolledWithoutUnits(t *testing.T) {
	home := t.TempDir()
	base := t.TempDir()
	paths := configsource.Paths{Base: filepath.Join(base, "source"), Checkout: filepath.Join(base, "source", "checkout"), State: filepath.Join(base, "source", "state.json")}
	hostID := "linux:TEST"
	a := &App{
		Now:         func() time.Time { return time.Date(2026, 9, 7, 12, 0, 0, 0, time.UTC) },
		Host:        func() contract.Host { return contract.Host{ID: &hostID, Basis: "fixture"} },
		SourcePaths: func() (configsource.Paths, error) { return paths, nil },
		Supervisor:  supervisor.New("darwin", scheduleRunner{}),
		ConfigSourceSchedulePaths: func() (supervisor.Paths, error) {
			return supervisor.Paths{Home: home, Binary: "/bin/hostctl"}, nil
		},
	}
	envelope, exit := a.Run(Request{Command: "config.source.schedule.plan", Operation: "install"})
	if exit != contract.ExitConfig || envelope.OK {
		t.Fatalf("exit=%d envelope=%+v", exit, envelope)
	}
	if _, err := os.Stat(filepath.Join(home, "Library/LaunchAgents")); !os.IsNotExist(err) {
		t.Fatalf("unenrolled plan created supervisor domain: %v", err)
	}
}

func TestConfigSourceSchedulePlanDerivesUpdateArgvWhenEnrolled(t *testing.T) {
	now := time.Date(2026, 9, 7, 12, 0, 0, 0, time.UTC)
	remote := scheduleRemote(t, scheduleHostOnlyStorageJSON())
	base := t.TempDir()
	paths := configsource.Paths{Base: filepath.Join(base, "source"), Checkout: filepath.Join(base, "source", "checkout"), State: filepath.Join(base, "source", "state.json")}
	if _, err := configsource.Init(paths, remote, "main", now); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	hostID := "linux:TEST"
	a := &App{
		Now:         func() time.Time { return now },
		Host:        func() contract.Host { return contract.Host{ID: &hostID, Basis: "fixture"} },
		SourcePaths: func() (configsource.Paths, error) { return paths, nil },
		Supervisor:  supervisor.New("linux", scheduleRunner{}),
		ConfigSourceSchedulePaths: func() (supervisor.Paths, error) {
			return supervisor.Paths{Home: home, Binary: "/opt/hostctl/bin/hostctl"}, nil
		},
	}
	envelope, exit := a.Run(Request{Command: "config.source.schedule.plan", Operation: "install"})
	if exit != 0 || !envelope.OK {
		t.Fatalf("exit=%d envelope=%+v", exit, envelope)
	}
	data, err := json.Marshal(envelope.Result)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if !strings.Contains(text, "config source update") {
		t.Fatalf("plan omitted update argv: %s", text)
	}
	for _, forbidden := range []string{"storage auto", "source init", "--remote", "--ref", "--config"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("plan contains %q: %s", forbidden, text)
		}
	}
}

func scheduleRemote(t *testing.T, storageJSON string) string {
	t.Helper()
	root := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_CONFIG_NOSYSTEM=1",
			"GIT_CONFIG_GLOBAL=/dev/null",
			"GIT_AUTHOR_NAME=hostctl-test",
			"GIT_AUTHOR_EMAIL=hostctl@example.invalid",
			"GIT_COMMITTER_NAME=hostctl-test",
			"GIT_COMMITTER_EMAIL=hostctl@example.invalid",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	run("init", "-b", "main")
	dir := filepath.Join(root, "hosts", "fixture", "storage")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ephemeral.json"), []byte(storageJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", ".")
	run("-c", "user.name=hostctl-test", "-c", "user.email=hostctl@example.invalid", "commit", "-m", "initial")
	return root
}

func scheduleHostOnlyStorageJSON() string {
	return `{
  "schema_version": "2.0",
  "host_id": "linux:TEST",
  "reviewed_at": "2026-08-01T00:00:00Z",
  "valid_until": "2027-08-01T00:00:00Z",
  "headroom": {"warn_free_gib": 120, "critical_free_gib": 60, "protected_reserve_gib": 60, "growth_warn_gib_per_hour": 8},
  "plans": {"max_age_minutes": 30},
  "automatic": {"max_items": 500, "max_bytes_gib": 200},
  "classes": {
    "cache": {
      "eligibility": "auto",
      "handler": "bounded_tree",
      "handler_parameters": {"discovery": {"mode": "bounded"}, "sub_actions": []},
      "roots": [{"path": "/var/tmp/hostctl-cache", "max_depth": 2, "all_children": false, "exclude_names": []}],
      "name_globs": ["cache-*"],
      "protect_markers": [],
      "disposable_markers": [],
      "sentinels": {},
      "require_sentinels": [],
      "age": {"source": "self", "min_age_hours": 0, "exclude_globs": []},
      "exact_pins": [],
      "coverage": {"min_discovered_items": 1, "min_matched_items": 1},
      "description": "host-only schedule fixture without supervisor placement"
    }
  }
}`
}

func scheduleInvalidSystemScopeStorageJSON() string {
	return strings.Replace(scheduleHostOnlyStorageJSON(), `"classes": {`, `"supervisor":{"scope":"system","schedule":{"hour":4,"minute":15},"previous_authority":{"unit":"previous.timer","path":"/host/previous.unit"}},"classes": {`, 1)
}

func TestConfigSourceScheduleRefusesInvalidSystemScope(t *testing.T) {
	now := time.Date(2026, 9, 7, 12, 0, 0, 0, time.UTC)
	remote := scheduleRemote(t, scheduleInvalidSystemScopeStorageJSON())
	base := t.TempDir()
	paths := configsource.Paths{Base: filepath.Join(base, "source"), Checkout: filepath.Join(base, "source", "checkout"), State: filepath.Join(base, "source", "state.json")}
	if _, err := configsource.Init(paths, remote, "main", now); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	hostID := "linux:TEST"
	tracker := &trackingScheduleSupervisor{}
	a := &App{
		Now:         func() time.Time { return now },
		Host:        func() contract.Host { return contract.Host{ID: &hostID, Basis: "fixture"} },
		SourcePaths: func() (configsource.Paths, error) { return paths, nil },
		Supervisor:  tracker,
		ConfigSourceSchedulePaths: func() (supervisor.Paths, error) {
			return supervisor.Paths{Home: home, Binary: "/opt/hostctl/bin/hostctl"}, nil
		},
	}
	envelope, exit := a.Run(Request{Command: "config.source.schedule.plan", Operation: "install"})
	if exit != contract.ExitConfig || envelope.OK {
		t.Fatalf("install plan exit=%d envelope=%+v", exit, envelope)
	}
	if len(tracker.applied) != 0 {
		t.Fatalf("apply called on refused placement: %v", tracker.applied)
	}
	plan, err := supervisor.BuildConfigSourcePlan("install", tracker, supervisor.Paths{Home: home, Binary: "/opt/hostctl/bin/hostctl"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	planPath := filepath.Join(t.TempDir(), "plan.json")
	if err := os.WriteFile(planPath, b, 0o600); err != nil {
		t.Fatal(err)
	}
	envelope, exit = a.Run(Request{Command: "config.source.schedule.apply", PlanPath: planPath})
	if exit != contract.ExitConfig || envelope.OK {
		t.Fatalf("apply exit=%d envelope=%+v", exit, envelope)
	}
	if len(tracker.applied) != 0 {
		t.Fatalf("apply invoked despite ambiguous placement: %v", tracker.applied)
	}
}

func TestConfigSourceScheduleHostOnlyRetainsUserScope(t *testing.T) {
	now := time.Date(2026, 9, 7, 12, 0, 0, 0, time.UTC)
	remote := scheduleRemote(t, scheduleHostOnlyStorageJSON())
	base := t.TempDir()
	paths := configsource.Paths{Base: filepath.Join(base, "source"), Checkout: filepath.Join(base, "source", "checkout"), State: filepath.Join(base, "source", "state.json")}
	if _, err := configsource.Init(paths, remote, "main", now); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	hostID := "linux:TEST"
	a := &App{
		Now:         func() time.Time { return now },
		Host:        func() contract.Host { return contract.Host{ID: &hostID, Basis: "fixture"} },
		SourcePaths: func() (configsource.Paths, error) { return paths, nil },
		Supervisor:  supervisor.New("linux", scheduleRunner{}),
		ConfigSourceSchedulePaths: func() (supervisor.Paths, error) {
			return supervisor.Paths{Home: home, Binary: "/opt/hostctl/bin/hostctl"}, nil
		},
	}
	envelope, exit := a.Run(Request{Command: "config.source.schedule.plan", Operation: "install"})
	if exit != 0 || !envelope.OK {
		t.Fatalf("exit=%d envelope=%+v", exit, envelope)
	}
	data, err := json.Marshal(envelope.Result)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"adapter":"supervisor/systemd-user"`) {
		t.Fatalf("host-only prescription should retain user scope: %s", data)
	}
}

type trackingScheduleSupervisor struct {
	applied []string
}

func (t *trackingScheduleSupervisor) ID() string { return "supervisor/systemd-user" }

func (t *trackingScheduleSupervisor) Derive(_ config.Supervisor, p supervisor.Paths) ([]supervisor.Artifact, error) {
	return supervisor.New("linux", scheduleRunner{}).Derive(config.Supervisor{}, p)
}

func (t *trackingScheduleSupervisor) Observe(_ config.Supervisor, _ supervisor.Paths, a []supervisor.Artifact) supervisor.State {
	return supervisor.State{Available: true, Writable: true, Adapter: t.ID(), Evidence: "fixture"}
}

func (t *trackingScheduleSupervisor) Apply(op string, _ config.Supervisor, _ supervisor.Paths, _ []supervisor.Artifact) error {
	t.applied = append(t.applied, op)
	return nil
}

func TestDefaultConfigScheduleUsesVerifiedStableLauncher(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	bin := filepath.Join(home, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	running, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	launcher := filepath.Join(bin, "hostctl")
	if err := os.Symlink(running, launcher); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	paths, err := New().configSourceSchedulePaths()
	if err != nil {
		t.Fatal(err)
	}
	if paths.Binary != launcher || paths.Config != "" {
		t.Fatalf("paths=%+v", paths)
	}
	if err := os.Remove(launcher); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(launcher, []byte("other executable"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := New().configSourceSchedulePaths(); err == nil {
		t.Fatal("different PATH binary accepted")
	}
}

func TestConfigSourceScheduleCanRetireOrphanWithoutEnrollment(t *testing.T) {
	home := t.TempDir()
	base := filepath.Join(t.TempDir(), "missing-source")
	paths := configsource.Paths{Base: base, Checkout: filepath.Join(base, "checkout"), State: filepath.Join(base, "state.json")}
	hostID := "linux:TEST"
	a := &App{Now: time.Now, Host: func() contract.Host { return contract.Host{ID: &hostID, Basis: "fixture"} }, SourcePaths: func() (configsource.Paths, error) { return paths, nil }, Supervisor: supervisor.New("darwin", orphanScheduleRunner{}), ConfigSourceSchedulePaths: func() (supervisor.Paths, error) { return supervisor.Paths{Home: home, Binary: "/bin/hostctl"}, nil }}
	for _, op := range []string{"disable", "remove"} {
		envelope, exit := a.Run(Request{Command: "config.source.schedule.plan", Operation: op})
		if exit != 0 || !envelope.OK {
			t.Fatalf("%s plan exit=%d errors=%v", op, exit, envelope.Errors)
		}
		b, err := json.Marshal(envelope.Result)
		if err != nil {
			t.Fatal(err)
		}
		planPath := filepath.Join(t.TempDir(), "plan.json")
		if err := os.WriteFile(planPath, b, 0600); err != nil {
			t.Fatal(err)
		}
		envelope, exit = a.Run(Request{Command: "config.source.schedule.apply", PlanPath: planPath})
		if exit != 0 || !envelope.OK {
			t.Fatalf("%s apply exit=%d errors=%v", op, exit, envelope.Errors)
		}
	}
	if _, err := os.Stat(base); !os.IsNotExist(err) {
		t.Fatalf("orphan retirement created source: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, "Library/LaunchAgents")); !os.IsNotExist(err) {
		t.Fatalf("orphan retirement created units: %v", err)
	}
}

type orphanScheduleRunner struct{}

func (orphanScheduleRunner) Run(command string, args ...string) ([]byte, error) {
	if command == "launchctl" && len(args) > 0 && args[0] == "print" {
		return nil, errors.New("Could not find service")
	}
	return nil, nil
}

func TestSchedulePlacementDistinguishesMissingStorageFromMalformed(t *testing.T) {
	root := t.TempDir()
	source := config.Source{Identity: contract.Config{State: "ready", Source: &root}}
	if !readyHostWithoutStorage(source) {
		t.Fatal("ready host without optional storage rejected")
	}
	if err := os.Mkdir(filepath.Join(root, "storage"), 0700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(root, "storage", "ephemeral.json")
	if err := os.WriteFile(p, []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if readyHostWithoutStorage(source) {
		t.Fatal("malformed storage treated as absence")
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "missing"), p); err != nil {
		t.Fatal(err)
	}
	if readyHostWithoutStorage(source) {
		t.Fatal("dangling storage symlink treated as absence")
	}
	source.Identity.State = "dirty"
	if readyHostWithoutStorage(source) {
		t.Fatal("dirty host accepted")
	}
}

func TestConfigSourceScheduleWithoutStorageDocumentRetainsUserScope(t *testing.T) {
	now := time.Date(2026, 9, 7, 12, 0, 0, 0, time.UTC)
	remote := scheduleRemote(t, scheduleHostOnlyStorageJSON())
	root := filepath.Join(remote, "hosts", "fixture")
	if err := os.Remove(filepath.Join(root, "storage", "ephemeral.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "host.json"), []byte(`{"schema_version":"1.0","host_id":"linux:TEST","reviewed_at":"2026-08-01T00:00:00Z","valid_until":"2027-08-01T00:00:00Z"}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "-A"}, {"-c", "user.name=hostctl-test", "-c", "user.email=hostctl@example.invalid", "-c", "core.hooksPath=/dev/null", "commit", "-m", "Host identity without storage"}} {
		cmd := exec.Command("git", append([]string{"-C", remote}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("fixture commit: %v %s", err, out)
		}
	}
	base := t.TempDir()
	paths := configsource.Paths{Base: filepath.Join(base, "source"), Checkout: filepath.Join(base, "source", "checkout"), State: filepath.Join(base, "source", "state.json")}
	if _, err := configsource.Init(paths, remote, "main", now); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	hostID := "linux:TEST"
	a := &App{
		Now:         func() time.Time { return now },
		Host:        func() contract.Host { return contract.Host{ID: &hostID, Basis: "fixture"} },
		SourcePaths: func() (configsource.Paths, error) { return paths, nil },
		Supervisor:  supervisor.New("linux", scheduleRunner{}),
		ConfigSourceSchedulePaths: func() (supervisor.Paths, error) {
			return supervisor.Paths{Home: home, Binary: "/opt/hostctl/bin/hostctl"}, nil
		},
	}
	envelope, exit := a.Run(Request{Command: "config.source.schedule.plan", Operation: "install"})
	if exit != 0 || !envelope.OK {
		t.Fatalf("exit=%d envelope=%+v", exit, envelope)
	}
	data, err := json.Marshal(envelope.Result)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"adapter":"supervisor/systemd-user"`) {
		t.Fatalf("host-only prescription should retain user scope: %s", data)
	}
}
