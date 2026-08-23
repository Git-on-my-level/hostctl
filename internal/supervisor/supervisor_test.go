package supervisor

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"hostctl/internal/config"
)

type fakeRunner struct {
	calls   []string
	replies map[string]struct {
		out string
		err error
	}
}

func (f *fakeRunner) Run(name string, args ...string) ([]byte, error) {
	key := name + " " + strings.Join(args, " ")
	f.calls = append(f.calls, key)
	r := f.replies[key]
	return []byte(r.out), r.err
}

func fixture() (config.Supervisor, Paths) {
	return config.Supervisor{Schedule: config.Schedule{Hour: 4, Minute: 15}, PreviousAuthority: config.PreviousAuthority{Unit: "previous.timer", Path: "/host/previous.unit"}}, Paths{Home: "/home/alice", Binary: "/opt/hostctl/bin/hostctl", Config: "/etc/hostctl/prescription"}
}

func TestDerivedArtifactsGoldenModuloHostPaths(t *testing.T) {
	spec, paths := fixture()
	tests := []struct{ name, goos, want string }{
		{"darwin", "darwin", `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<!-- hostctl-derived-v1 -->
<key>Label</key><string>dev.hostctl.storage-auto</string>
<key>ProgramArguments</key><array><string>__BINARY__</string><string>--config</string><string>__CONFIG__</string><string>storage</string><string>auto</string></array>
<key>StartCalendarInterval</key><dict><key>Hour</key><integer>4</integer><key>Minute</key><integer>15</integer></dict>
<key>WorkingDirectory</key><string>__HOME__</string>
<key>EnvironmentVariables</key><dict><key>PATH</key><string>/usr/bin:/bin:/usr/sbin:/sbin</string></dict>
<key>ProcessType</key><string>Background</string>
<key>LowPriorityIO</key><true/>
<key>StandardOutPath</key><string>__HOME__/Library/Logs/hostctl/storage-auto.log</string><key>StandardErrorPath</key><string>__HOME__/Library/Logs/hostctl/storage-auto.err.log</string>
</dict></plist>
`},
		{"linux", "linux", `# hostctl-derived-v1
[Unit]
Description=hostctl storage scheduled one-shot
[Service]
Type=oneshot
WorkingDirectory="__HOME__"
ExecStart="__BINARY__" --config "__CONFIG__" storage auto
Nice=10
IOSchedulingClass=idle
StandardOutput=append:"__HOME__/.local/state/hostctl/storage-auto.log"
StandardError=append:"__HOME__/.local/state/hostctl/storage-auto.err.log"
` + "\x00" + `# hostctl-derived-v1
[Unit]
Description=hostctl storage schedule
[Timer]
OnCalendar=*-*-* 04:15:00
Persistent=true
Unit=hostctl-storage-auto.service
[Install]
WantedBy=timers.target
`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, err := New(tt.goos, &fakeRunner{}).Derive(spec, paths)
			if err != nil {
				t.Fatal(err)
			}
			parts := []string{}
			for _, x := range a {
				v := strings.NewReplacer(paths.Home, "__HOME__", paths.Binary, "__BINARY__", paths.Config, "__CONFIG__").Replace(x.Content)
				parts = append(parts, v)
			}
			if got := strings.Join(parts, "\x00"); got != tt.want {
				t.Fatalf("derived bytes changed:\n%s", got)
			}
		})
	}
}

func TestRecordedDarwinArtifactMatchesDerivation(t *testing.T) {
	spec := config.Supervisor{Schedule: config.Schedule{Hour: 4, Minute: 15}, PreviousAuthority: config.PreviousAuthority{Unit: "gui/501/com.dazheng.mac-cleanup", Path: "/Users/dazheng/Library/LaunchAgents/com.dazheng.mac-cleanup.plist"}}
	paths := Paths{Home: "/Users/dazheng", Binary: "/Users/dazheng/.local/bin/hostctl", Config: "/Users/dazheng/Library/Application Support/hostctl/config-source/checkout/hosts/m5-mbp"}
	artifacts, err := New("darwin", &fakeRunner{}).Derive(spec, paths)
	if err != nil {
		t.Fatal(err)
	}
	recorded, err := os.ReadFile(filepath.Join("..", "..", "docs", "comparison", "m5-mbp-m4-supervisor.raw", "derived.plist"))
	if err != nil {
		t.Fatal(err)
	}
	if len(artifacts) != 1 || artifacts[0].Content != string(recorded) {
		t.Fatal("recorded Darwin artifact does not match pure derivation")
	}
}

func TestIrrelevantPrescriptionChangeDoesNotChangeUnit(t *testing.T) {
	spec, paths := fixture()
	a := New("darwin", &fakeRunner{})
	one, _ := a.Derive(spec, paths)
	spec.PreviousAuthority.Unit = "another.previous"
	spec.PreviousAuthority.Path = "/another/path"
	two, _ := a.Derive(spec, paths)
	if !reflect.DeepEqual(one, two) {
		t.Fatal("previous authority changed derived unit")
	}
}

func TestPlanDigestBindsOperationAndIncumbent(t *testing.T) {
	spec, paths := fixture()
	p, err := BuildPlan("install", New("darwin", &fakeRunner{}), spec, paths)
	if err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*Plan){func(p *Plan) { p.Operation = "cutover" }, func(p *Plan) { p.Incumbent.Unit = "other" }} {
		changed := p
		mutate(&changed)
		data, _ := json.Marshal(changed)
		if _, err := DecodePlan(data); err == nil {
			t.Fatal("tampered plan passed digest validation")
		}
	}
}

func TestAdversarialNearIdenticalUnitIsNeverTouched(t *testing.T) {
	home := t.TempDir()
	spec, paths := fixture()
	paths.Home = home
	paths.Binary = "/bin/hostctl"
	paths.Config = "/config"
	r := &fakeRunner{replies: map[string]struct {
		out string
		err error
	}{}}
	a := New("darwin", r)
	derived, _ := a.Derive(spec, paths)
	near := strings.Replace(derived[0].Content, "<!-- hostctl-derived-v1 -->", "<!-- somebody-else -->", 1)
	if err := os.MkdirAll(filepath.Dir(derived[0].Path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(derived[0].Path, []byte(near), 0600); err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"install", "enable", "disable", "remove"} {
		if err := a.Apply(op, spec, paths, derived); err == nil || (!strings.Contains(err.Error(), "ownership marker failed") && !strings.Contains(err.Error(), "content drift")) {
			t.Errorf("%s err=%v", op, err)
		}
	}
	b, _ := os.ReadFile(derived[0].Path)
	if string(b) != near {
		t.Fatal("adversarial unit changed")
	}
	if len(r.calls) != 0 {
		t.Fatalf("supervisor command ran: %v", r.calls)
	}
}

func TestEnableRefusesObservedIncumbent(t *testing.T) {
	home := t.TempDir()
	spec, paths := fixture()
	paths.Home = home
	paths.Binary = "/bin/hostctl"
	paths.Config = "/config"
	incumbentKey := "launchctl print " + spec.PreviousAuthority.Unit
	r := &fakeRunner{replies: map[string]struct {
		out string
		err error
	}{incumbentKey: {out: "state = not running"}}}
	a := New("darwin", r)
	artifacts, _ := a.Derive(spec, paths)
	if err := install(artifacts); err != nil {
		t.Fatal(err)
	}
	if state := a.Observe(spec, paths, artifacts); !state.Incumbent.Enabled || state.Incumbent.Active {
		t.Fatalf("incumbent state=%+v", state.Incumbent)
	}
	err := a.Apply("enable", spec, paths, artifacts)
	if err == nil || !strings.Contains(err.Error(), "still enabled") {
		t.Fatalf("err=%v", err)
	}
	for _, call := range r.calls {
		if strings.Contains(call, " bootstrap ") {
			t.Fatalf("enabled despite incumbent: %v", r.calls)
		}
	}
}

func TestUnavailableAdapterCarriesEvidence(t *testing.T) {
	spec, paths := fixture()
	a := New("plan9", nil)
	st := a.Observe(spec, paths, nil)
	if st.Available || st.Evidence == "" {
		t.Fatalf("state=%+v", st)
	}
	if err := a.Apply("install", spec, paths, nil); err == nil {
		t.Fatal("unavailable apply succeeded")
	}
}

func TestUnwritableSupervisorDomainIsUnavailable(t *testing.T) {
	home := t.TempDir()
	spec, paths := fixture()
	paths.Home = home
	if err := os.Chmod(home, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(home, 0o700)
	a := New("linux", &fakeRunner{})
	artifacts, _ := a.Derive(spec, paths)
	state := a.Observe(spec, paths, artifacts)
	if state.Available || state.Writable || !strings.Contains(state.Evidence, "not writable") {
		t.Fatalf("state=%+v", state)
	}
	if err := a.Apply("install", spec, paths, artifacts); err == nil {
		t.Fatal("install succeeded in unavailable domain")
	}
}

type lifecycleRunner struct {
	goos              string
	loaded, incumbent bool
}

func (r *lifecycleRunner) Run(name string, args ...string) ([]byte, error) {
	joined := strings.Join(args, " ")
	if r.goos == "darwin" {
		if strings.Contains(joined, "dev.hostctl.storage-auto") {
			if strings.Contains(joined, "bootstrap") {
				r.loaded = true
				return nil, nil
			}
			if strings.Contains(joined, "bootout") {
				r.loaded = false
				return nil, nil
			}
			if r.loaded {
				return []byte("active count = 0\nstate = not running"), nil
			}
		}
		if strings.Contains(joined, "previous") {
			if strings.Contains(joined, "bootstrap") {
				r.incumbent = true
				return nil, nil
			}
			if strings.Contains(joined, "bootout") {
				r.incumbent = false
				return nil, nil
			}
			if r.incumbent {
				return []byte("active count = 0\nstate = not running"), nil
			}
		}
		return nil, errors.New("not loaded")
	}
	if strings.Contains(joined, "previous.timer") {
		if strings.Contains(joined, "enable --now") {
			r.incumbent = true
			return nil, nil
		}
		if strings.Contains(joined, "disable --now") {
			r.incumbent = false
			return nil, nil
		}
		if r.incumbent {
			return []byte("enabled"), nil
		}
		return nil, errors.New("inactive")
	}
	if strings.Contains(joined, "enable --now hostctl-storage-auto.timer") {
		r.loaded = true
		return nil, nil
	}
	if strings.Contains(joined, "disable --now hostctl-storage-auto.timer") {
		r.loaded = false
		return nil, nil
	}
	if strings.Contains(joined, "daemon-reload") {
		return nil, nil
	}
	if strings.Contains(joined, "is-enabled hostctl-storage-auto.timer") && r.loaded {
		return []byte("enabled"), nil
	}
	return nil, errors.New("inactive")
}

func TestLifecycleInstallEnableInactiveDisableRemoveBothPlatforms(t *testing.T) {
	for _, goos := range []string{"darwin", "linux"} {
		t.Run(goos, func(t *testing.T) {
			home := t.TempDir()
			spec, paths := fixture()
			paths.Home = home
			paths.Binary = "/bin/hostctl"
			paths.Config = "/config"
			r := &lifecycleRunner{goos: goos}
			a := New(goos, r)
			artifacts, err := a.Derive(spec, paths)
			if err != nil {
				t.Fatal(err)
			}
			if err = a.Apply("install", spec, paths, artifacts); err != nil {
				t.Fatal(err)
			}
			if err = a.Apply("enable", spec, paths, artifacts); err != nil {
				t.Fatal(err)
			}
			state := a.Observe(spec, paths, artifacts)
			if !state.Installed || !state.Loaded || state.Active {
				t.Fatalf("enabled state=%+v", state)
			}
			if err = a.Apply("disable", spec, paths, artifacts); err != nil {
				t.Fatal(err)
			}
			if err = a.Apply("remove", spec, paths, artifacts); err != nil {
				t.Fatal(err)
			}
			for _, x := range artifacts {
				if _, err := os.Stat(x.Path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("artifact still exists: %s", x.Path)
				}
			}
		})
	}
}

func TestCutoverAndReverseNeverOverlapAuthorities(t *testing.T) {
	for _, goos := range []string{"darwin", "linux"} {
		t.Run(goos, func(t *testing.T) {
			home := t.TempDir()
			spec, paths := fixture()
			paths.Home = home
			paths.Binary = "/bin/hostctl"
			paths.Config = "/config"
			spec.PreviousAuthority.Path = filepath.Join(home, "previous.unit")
			if err := os.WriteFile(spec.PreviousAuthority.Path, []byte("incumbent"), 0o600); err != nil {
				t.Fatal(err)
			}
			r := &lifecycleRunner{goos: goos, incumbent: true}
			a := New(goos, r)
			artifacts, _ := a.Derive(spec, paths)
			if err := a.Apply("install", spec, paths, artifacts); err != nil {
				t.Fatal(err)
			}
			if err := a.Apply("cutover", spec, paths, artifacts); err != nil {
				t.Fatal(err)
			}
			if r.incumbent || !r.loaded {
				t.Fatalf("cutover state incumbent=%v hostctl=%v", r.incumbent, r.loaded)
			}
			if goos == "darwin" {
				if _, err := os.Stat(spec.PreviousAuthority.Path); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("incumbent plist still in the auto-load path after cutover")
				}
				if _, err := os.Stat(spec.PreviousAuthority.Path + ".hostctl-cutover-disabled"); err != nil {
					t.Fatalf("incumbent was not parked: %v", err)
				}
			}
			if err := a.Apply("reverse", spec, paths, artifacts); err != nil {
				t.Fatal(err)
			}
			if !r.incumbent || r.loaded {
				t.Fatalf("reverse state incumbent=%v hostctl=%v", r.incumbent, r.loaded)
			}
			if goos == "darwin" {
				if _, err := os.Stat(spec.PreviousAuthority.Path); err != nil {
					t.Fatalf("reverse did not restore incumbent plist: %v", err)
				}
			}
		})
	}
}
