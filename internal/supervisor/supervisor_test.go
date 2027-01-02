package supervisor

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/maintenance"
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

func darwinLaunchdReplies(extra map[string]struct {
	out string
	err error
}) map[string]struct {
	out string
	err error
} {
	domain := fmt.Sprintf("launchctl print gui/%d", os.Getuid())
	replies := map[string]struct {
		out string
		err error
	}{domain: {out: "domain active"}}
	for key, reply := range extra {
		replies[key] = reply
	}
	return replies
}

func TestLaunchdObservationInstalledPlistAbsentGUIDomain(t *testing.T) {
	now := time.Date(2026, 9, 8, 12, 0, 0, 0, time.UTC)
	spec, paths := fixture()
	home := t.TempDir()
	paths.Home = home
	paths.ReceiptPath = filepath.Join(home, "runtime", "storage-auto.json")
	artifacts, err := New("darwin", &fakeRunner{replies: darwinLaunchdReplies(map[string]struct {
		out string
		err error
	}{fmt.Sprintf("launchctl print gui/%d", os.Getuid()): {err: errors.New("domain absent")}})}).Derive(spec, paths)
	if err != nil {
		t.Fatal(err)
	}
	if err := install(artifacts); err != nil {
		t.Fatal(err)
	}
	state := ObserveAt(New("darwin", &fakeRunner{replies: darwinLaunchdReplies(map[string]struct {
		out string
		err error
	}{fmt.Sprintf("launchctl print gui/%d", os.Getuid()): {err: errors.New("domain absent")}})}), spec, paths, artifacts, now)
	if state.Available || state.Loaded || state.WillSurviveReboot {
		t.Fatalf("state=%+v", state)
	}
	if !state.Writable || !state.Installed {
		t.Fatalf("installed observation lost: %+v", state)
	}
	if !strings.Contains(state.Evidence, "login") {
		t.Fatalf("evidence=%q", state.Evidence)
	}
}

func TestLaunchdObservationLoadedHealthyHeadedJob(t *testing.T) {
	now := time.Date(2026, 9, 8, 12, 0, 0, 0, time.UTC)
	spec, paths := fixture()
	home := t.TempDir()
	paths.Home = home
	paths.ReceiptPath = filepath.Join(home, "runtime", "storage-auto.json")
	writeMaintenanceReceipt(t, paths.ReceiptPath, "succeeded", now.Add(-time.Hour), now.Add(-30*time.Minute), 0)
	artifacts, err := New("darwin", &fakeRunner{}).Derive(spec, paths)
	if err != nil {
		t.Fatal(err)
	}
	if err := install(artifacts); err != nil {
		t.Fatal(err)
	}
	unitKey := fmt.Sprintf("launchctl print gui/%d/dev.hostctl.storage-auto", os.Getuid())
	r := &fakeRunner{replies: darwinLaunchdReplies(map[string]struct {
		out string
		err error
	}{unitKey: {out: "active count = 1\nstate = running"}})}
	state := ObserveAt(New("darwin", r), spec, paths, artifacts, now)
	if !state.Available || !state.Installed || !state.Loaded || !state.Active || state.WillSurviveReboot {
		t.Fatalf("state=%+v", state)
	}
	if state.Run.Status != "healthy" {
		t.Fatalf("run=%+v", state.Run)
	}
}

func TestLaunchdObservationHealthyReceiptUnloadedJob(t *testing.T) {
	now := time.Date(2026, 9, 8, 12, 0, 0, 0, time.UTC)
	spec, paths := fixture()
	home := t.TempDir()
	paths.Home = home
	paths.ReceiptPath = filepath.Join(home, "runtime", "storage-auto.json")
	writeMaintenanceReceipt(t, paths.ReceiptPath, "succeeded", now.Add(-time.Hour), now.Add(-30*time.Minute), 0)
	artifacts, err := New("darwin", &fakeRunner{}).Derive(spec, paths)
	if err != nil {
		t.Fatal(err)
	}
	if err := install(artifacts); err != nil {
		t.Fatal(err)
	}
	unitKey := fmt.Sprintf("launchctl print gui/%d/dev.hostctl.storage-auto", os.Getuid())
	r := &fakeRunner{replies: darwinLaunchdReplies(map[string]struct {
		out string
		err error
	}{unitKey: {err: launchdProbeExit(113)}})}
	state := ObserveAt(New("darwin", r), spec, paths, artifacts, now)
	if !state.Available || !state.Installed || state.Loaded || state.WillSurviveReboot {
		t.Fatalf("state=%+v", state)
	}
	if state.Run.Status != "healthy" {
		t.Fatalf("run=%+v", state.Run)
	}
}

func TestLaunchdObservationCommandProbeFailure(t *testing.T) {
	now := time.Date(2026, 9, 8, 12, 0, 0, 0, time.UTC)
	spec, paths := fixture()
	home := t.TempDir()
	paths.Home = home
	paths.ReceiptPath = filepath.Join(home, "runtime", "storage-auto.json")
	artifacts, err := New("darwin", &fakeRunner{}).Derive(spec, paths)
	if err != nil {
		t.Fatal(err)
	}
	if err := install(artifacts); err != nil {
		t.Fatal(err)
	}
	unitKey := fmt.Sprintf("launchctl print gui/%d/dev.hostctl.storage-auto", os.Getuid())
	r := &fakeRunner{replies: darwinLaunchdReplies(map[string]struct {
		out string
		err error
	}{unitKey: {err: errors.New("launchctl: operation not permitted")}})}
	state := ObserveAt(New("darwin", r), spec, paths, artifacts, now)
	if state.Available || state.Loaded || !strings.Contains(state.Evidence, "could not be observed") {
		t.Fatalf("state=%+v", state)
	}
	if !state.Installed {
		t.Fatalf("installed observation lost: %+v", state)
	}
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
WorkingDirectory=__HOME__
ExecStart="__BINARY__" --config "__CONFIG__" storage auto
Nice=10
IOSchedulingClass=idle
StandardOutput=append:__HOME__/.local/state/hostctl/storage-auto.log
StandardError=append:__HOME__/.local/state/hostctl/storage-auto.err.log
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

// systemd parses WorkingDirectory= and the file target of StandardOutput=append:
// as raw absolute paths: quoting makes the value non-absolute, so on systemd 255
// the unit fails to load with bad-setting (WorkingDirectory) or silently drops
// the log target (StandardOutput/Error), while ExecStart= argv is shell-quoted.
// This pins the per-key escaping rule for every Linux derivation, for homes
// with and without a space.
func TestSystemdPathAssignmentQuotingRule(t *testing.T) {
	spec, _ := fixture()
	for _, home := range []string{
		filepath.Join(t.TempDir(), "home"),
		filepath.Join(t.TempDir(), "home with space"),
	} {
		paths := Paths{Home: home, Binary: "/opt/hostctl/bin/hostctl", Config: "/etc/hostctl/prescription"}
		owner := SystemOwner{Name: "alice", UID: 501, GID: 20, Home: home}
		cases := []struct {
			name   string
			log    string
			derive func() ([]Artifact, error)
		}{
			{"user-storage", "storage-auto", func() ([]Artifact, error) { return New("linux", &fakeRunner{}).Derive(spec, paths) }},
			{"user-config-source", "config-source-update", func() ([]Artifact, error) { return DeriveConfigSource(New("linux", &fakeRunner{}), paths) }},
			{"system-storage", "storage-auto", func() ([]Artifact, error) { return DeriveSystemStorage("linux", spec, paths, owner) }},
			{"system-config-source", "config-source-update", func() ([]Artifact, error) { return DeriveSystemConfigSource("linux", paths, owner) }},
		}
		for _, tc := range cases {
			t.Run(tc.name+" "+filepath.Base(home), func(t *testing.T) {
				artifacts, err := tc.derive()
				if err != nil {
					t.Fatal(err)
				}
				service := artifacts[0].Content
				if got := systemdField(service, "WorkingDirectory"); got != home {
					t.Fatalf("WorkingDirectory=%q want unquoted %q", got, home)
				}
				if got := systemdField(service, "StandardOutput"); got != "append:"+filepath.Join(home, ".local/state/hostctl", tc.log+".log") {
					t.Fatalf("StandardOutput=%q want unquoted append target", got)
				}
				if got := systemdField(service, "StandardError"); got != "append:"+filepath.Join(home, ".local/state/hostctl", tc.log+".err.log") {
					t.Fatalf("StandardError=%q want unquoted append target", got)
				}
				wantArgv := `"/opt/hostctl/bin/hostctl"`
				if tc.log == "storage-auto" {
					wantArgv += ` --config "/etc/hostctl/prescription" storage auto`
				} else {
					wantArgv += " config source update"
				}
				if got := systemdField(service, "ExecStart"); got != wantArgv {
					t.Fatalf("ExecStart=%q want quoted argv %q", got, wantArgv)
				}
			})
		}
	}
}

// TestRecordedDarwinArtifactMatchesDerivation pins the pure Darwin derivation
// to a plist recorded from a real host's cutover. The fixture is that recorded
// artifact byte for byte, with the account's home directory and host
// directory replaced by role names; the recording itself lives in the host
// owner's private config repository.
func TestRecordedDarwinArtifactMatchesDerivation(t *testing.T) {
	spec := config.Supervisor{Schedule: config.Schedule{Hour: 4, Minute: 15}, PreviousAuthority: config.PreviousAuthority{Unit: "gui/501/com.example.cleanup", Path: "/Users/operator/Library/LaunchAgents/com.example.cleanup.plist"}}
	paths := Paths{Home: "/Users/operator", Binary: "/Users/operator/.local/bin/hostctl", Config: "/Users/operator/Library/Application Support/hostctl/config-source/checkout/hosts/host-b"}
	artifacts, err := New("darwin", &fakeRunner{}).Derive(spec, paths)
	if err != nil {
		t.Fatal(err)
	}
	recorded, err := os.ReadFile(filepath.Join("testdata", "recorded-darwin-storage-auto.plist"))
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
	r := &fakeRunner{replies: darwinLaunchdReplies(map[string]struct {
		out string
		err error
	}{incumbentKey: {out: "state = not running"}})}
	a := New("darwin", r)
	artifacts, _ := a.Derive(spec, paths)
	if err := install(artifacts); err != nil {
		t.Fatal(err)
	}
	if state := a.Observe(spec, paths, artifacts); !state.Incumbent.Enabled || state.Incumbent.Active {
		t.Fatalf("incumbent state=%+v", state.Incumbent)
	}
	err := a.Apply("enable", spec, paths, artifacts)
	if err == nil || !strings.Contains(err.Error(), "remains loaded") {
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

func TestRunEvidenceDistinguishesReceiptStatesOnBothUserSupervisors(t *testing.T) {
	now := time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name      string
		write     func(t *testing.T, path string)
		want      string
		freshness string
	}{
		{name: "never inspected", want: "never_inspected", freshness: "unknown"},
		{name: "no receipt", write: func(t *testing.T, path string) {}, want: "no_receipt", freshness: "unknown"},
		{name: "successful", write: func(t *testing.T, path string) {
			writeMaintenanceReceipt(t, path, "succeeded", now.Add(-time.Hour), now.Add(-30*time.Minute), 0)
		}, want: "healthy", freshness: "fresh"},
		{name: "no progress after success", write: func(t *testing.T, path string) {
			writeMaintenanceReceiptStreak(t, path, "succeeded", now.Add(-time.Hour), now.Add(-30*time.Minute), 0, 3)
		}, want: "no_progress", freshness: "fresh"},
		{name: "no progress after partial", write: func(t *testing.T, path string) {
			writeMaintenanceReceiptStreak(t, path, "partial", now.Add(-time.Hour), now.Add(-30*time.Minute), 3, 3)
		}, want: "no_progress", freshness: "fresh"},
		{name: "progressing partial", write: func(t *testing.T, path string) {
			writeProgressingPartialReceipt(t, path, now.Add(-time.Hour), now.Add(-30*time.Minute))
		}, want: "partial", freshness: "fresh"},
		{name: "failed", write: func(t *testing.T, path string) {
			writeMaintenanceReceipt(t, path, "failed", now.Add(-time.Hour), now.Add(-30*time.Minute), 4)
		}, want: "failed", freshness: "fresh"},
		{name: "stale", write: func(t *testing.T, path string) {
			writeMaintenanceReceipt(t, path, "succeeded", now.Add(-49*time.Hour), now.Add(-48*time.Hour), 0)
		}, want: "stale", freshness: "stale"},
		{name: "unfinished", write: func(t *testing.T, path string) {
			writeMaintenanceReceipt(t, path, "running", now.Add(-time.Hour), time.Time{}, 0)
		}, want: "unfinished", freshness: "unknown"},
		{name: "corrupt", write: func(t *testing.T, path string) {
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("{broken"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, want: "indeterminate", freshness: "unknown"},
		{name: "inaccessible", write: func(t *testing.T, path string) {
			if err := os.MkdirAll(path, 0o700); err != nil {
				t.Fatal(err)
			}
		}, want: "indeterminate", freshness: "unknown"},
	}
	for _, goos := range []string{"darwin", "linux"} {
		for _, tc := range cases {
			t.Run(goos+"/"+tc.name, func(t *testing.T) {
				spec, paths := fixture()
				home := t.TempDir()
				paths.Home = home
				paths.ReceiptPath = filepath.Join(home, "runtime", "storage-auto.json")
				if tc.name == "never inspected" {
					paths.ReceiptPath = ""
				} else if tc.write != nil {
					tc.write(t, paths.ReceiptPath)
				}
				artifacts, err := New(goos, &fakeRunner{}).Derive(spec, paths)
				if err != nil {
					t.Fatal(err)
				}
				var runner Runner = &fakeRunner{}
				if goos == "darwin" {
					runner = &fakeRunner{replies: darwinLaunchdReplies(nil)}
				}
				state := ObserveAt(New(goos, runner), spec, paths, artifacts, now)
				if state.Run.Status != tc.want || state.Run.Freshness.Status != tc.freshness {
					t.Fatalf("run=%+v want status=%s freshness=%s", state.Run, tc.want, tc.freshness)
				}
				if tc.want == "never_inspected" && state.Run.Inspected {
					t.Fatal("missing receipt path was reported as inspected")
				}
				if tc.want != "never_inspected" && !state.Run.Inspected {
					t.Fatal("supplied receipt path was not inspected")
				}
				if tc.want == "no_progress" {
					if state.Run.Outcome != "succeeded" && state.Run.Outcome != "partial" {
						t.Fatalf("no_progress collapsed last outcome: %+v", state.Run)
					}
					for _, line := range state.Run.Evidence {
						if strings.Contains(line, "unsuccessful") {
							t.Fatalf("no_progress reported as unsuccessful run: %v", state.Run.Evidence)
						}
					}
				}
			})
		}
	}
}

func TestRunEvidenceUsesConfiguredFreshness(t *testing.T) {
	now := time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)
	spec, paths := fixture()
	spec.Freshness = &config.Freshness{MaxAgeSeconds: 60}
	paths.Home = t.TempDir()
	paths.ReceiptPath = filepath.Join(paths.Home, "runtime", "storage-auto.json")
	writeMaintenanceReceipt(t, paths.ReceiptPath, "succeeded", now.Add(-5*time.Minute), now.Add(-2*time.Minute), 0)
	artifacts, err := New("darwin", &fakeRunner{}).Derive(spec, paths)
	if err != nil {
		t.Fatal(err)
	}
	state := ObserveAt(New("darwin", &fakeRunner{replies: darwinLaunchdReplies(nil)}), spec, paths, artifacts, now)
	if state.Run.Status != "stale" || state.Run.Freshness.MaxAgeSeconds != 60 || !state.Run.Freshness.Configured {
		t.Fatalf("configured freshness was not applied: %+v", state.Run)
	}
}

func writeMaintenanceReceipt(t *testing.T, path, outcome string, started, completed time.Time, exitCode int) {
	writeMaintenanceReceiptStreak(t, path, outcome, started, completed, exitCode, 0)
}

func writeMaintenanceReceiptStreak(t *testing.T, path, outcome string, started, completed time.Time, exitCode, consecutiveNoProgress int) {
	t.Helper()
	state := maintenance.State{SchemaVersion: maintenance.SchemaVersion, ConsecutiveNoProgress: consecutiveNoProgress, Last: maintenance.Run{ID: "fixture", ConfigDigest: "sha256:fixture", StartedAt: started.UTC().Format(time.RFC3339Nano), Outcome: outcome}}
	if outcome != "running" {
		state.Last.CompletedAt = completed.UTC().Format(time.RFC3339Nano)
		state.Last.ExitCode = &exitCode
	}
	if outcome == "succeeded" {
		state.LastSuccessAt = state.Last.CompletedAt
	}
	b, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeProgressingPartialReceipt(t *testing.T, path string, started, completed time.Time) {
	t.Helper()
	exitCode := 3
	state := maintenance.State{SchemaVersion: maintenance.SchemaVersion, Last: maintenance.Run{
		ID: "fixture-progress", ConfigDigest: "sha256:fixture", StartedAt: started.UTC().Format(time.RFC3339Nano),
		CompletedAt: completed.UTC().Format(time.RFC3339Nano), Outcome: "partial", ExitCode: &exitCode,
		BacklogKnown: true, BacklogRemaining: true, Applied: 1, ObservedBytes: 1,
	}}
	b, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

type lifecycleRunner struct {
	goos              string
	home              string
	loaded, incumbent bool
	plist             string
}

func (r *lifecycleRunner) Run(name string, args ...string) ([]byte, error) {
	joined := strings.Join(args, " ")
	if r.goos == "darwin" {
		if strings.HasPrefix(joined, "print gui/") {
			target := strings.TrimPrefix(joined, "print ")
			if strings.Count(target, "/") == 1 {
				return []byte("domain active"), nil
			}
		}
		if strings.Contains(joined, "dev.hostctl.storage-auto") {
			if strings.Contains(joined, "bootstrap") {
				if r.loaded {
					return nil, launchdProbeExit(5)
				}
				r.loaded = true
				r.plist = args[len(args)-1]
				return nil, nil
			}
			if strings.Contains(joined, "bootout") {
				r.loaded = false
				return nil, nil
			}
			if r.loaded {
				return launchdPrintOutput(strings.TrimPrefix(joined, "print "), r.plist)
			}
			// launchd's explicit not-found result for an absent service.
			return nil, launchdProbeExit(113)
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
		return nil, launchdProbeExit(113)
	}
	if strings.Contains(joined, "previous.timer") {
		if strings.HasPrefix(joined, "--user show ") {
			if r.incumbent {
				return []byte("LoadState=loaded\nActiveState=active\nUnitFileState=enabled\n"), nil
			}
			return []byte("LoadState=loaded\nActiveState=inactive\nUnitFileState=disabled\n"), nil
		}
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
	if strings.HasPrefix(joined, "--user show hostctl-storage-auto.timer --property=LoadState,ActiveState,UnitFileState,FragmentPath,NeedDaemonReload") {
		return systemdTimerShowOutput(filepath.Join(r.home, ".config/systemd/user/hostctl-storage-auto.timer"), r.loaded), nil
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
			r := &lifecycleRunner{goos: goos, home: home}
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

// recordingLifecycle records every native call the lifecycle runner answers.
type recordingLifecycle struct {
	*lifecycleRunner
	calls [][]string
}

func (r *recordingLifecycle) Run(name string, args ...string) ([]byte, error) {
	r.calls = append(r.calls, append([]string{name}, args...))
	return r.lifecycleRunner.Run(name, args...)
}

// A prescription with no previous authority is a host with no earlier
// scheduler. install, enable, run state, disable and remove work on both
// platforms without probing an incumbent, and cutover and reverse are refused
// at planning and at apply because there is nothing to displace or restore.
func TestLifecycleWithoutPreviousAuthorityBothPlatforms(t *testing.T) {
	for _, goos := range []string{"darwin", "linux"} {
		t.Run(goos, func(t *testing.T) {
			home := t.TempDir()
			spec, paths := fixture()
			spec.PreviousAuthority = config.PreviousAuthority{}
			paths.Home = home
			paths.Binary = "/bin/hostctl"
			paths.Config = "/config"
			r := &recordingLifecycle{lifecycleRunner: &lifecycleRunner{goos: goos, home: home}}
			a := New(goos, r)
			for _, op := range []string{"cutover", "reverse"} {
				if _, err := BuildPlan(op, a, spec, paths); err == nil || !strings.Contains(err.Error(), "previous_authority") {
					t.Fatalf("BuildPlan(%s) err=%v, want a refusal naming previous_authority", op, err)
				}
			}
			for _, op := range []string{"install", "enable", "disable", "remove"} {
				p, err := BuildPlan(op, a, spec, paths)
				if err != nil {
					t.Fatalf("BuildPlan(%s): %v", op, err)
				}
				if p.Incumbent != (config.PreviousAuthority{}) {
					t.Fatalf("plan %s names an incumbent: %+v", op, p.Incumbent)
				}
			}
			artifacts, err := a.Derive(spec, paths)
			if err != nil {
				t.Fatal(err)
			}
			if err = a.Apply("install", spec, paths, artifacts); err != nil {
				t.Fatal(err)
			}
			for _, op := range []string{"cutover", "reverse"} {
				if err := a.Apply(op, spec, paths, artifacts); err == nil {
					t.Fatalf("Apply(%s) succeeded with no previous authority", op)
				}
			}
			if err = a.Apply("enable", spec, paths, artifacts); err != nil {
				t.Fatal(err)
			}
			state := a.Observe(spec, paths, artifacts)
			if !state.Installed || !state.Loaded || state.Incumbent != (UnitState{}) {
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
			for _, call := range r.calls {
				for _, arg := range call[1:] {
					if strings.TrimSpace(arg) == "" {
						t.Fatalf("native call with an empty unit argument: %q", call)
					}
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
			r := &lifecycleRunner{goos: goos, home: home, incumbent: true}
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

func TestAdditionalIntervalPreservesNativeCalendar(t *testing.T) {
	minutes := 60
	spec := config.Supervisor{Schedule: config.Schedule{Hour: 4, Minute: 15, IntervalMinutes: &minutes}}
	paths := Paths{Home: "/home/operator", Binary: "/opt/hostctl", Config: "/etc/hostctl"}
	for _, platform := range []string{"darwin", "linux"} {
		t.Run(platform, func(t *testing.T) {
			artifacts, err := New(platform, nil).Derive(spec, paths)
			if err != nil {
				t.Fatal(err)
			}
			all := ""
			for _, a := range artifacts {
				all += a.Content
			}
			if platform == "darwin" {
				if !strings.Contains(all, "<key>StartInterval</key><integer>3600</integer>") || !strings.Contains(all, "<key>StartCalendarInterval</key>") {
					t.Fatal(all)
				}
			} else if !strings.Contains(all, "OnUnitActiveSec=3600s") || !strings.Contains(all, "OnCalendar=*-*-* 04:15:00") {
				t.Fatal(all)
			}
		})
	}
}

func TestResourcePriorityIsExplicitAndDefaultBytesStayStable(t *testing.T) {
	for _, platform := range []string{"darwin", "linux"} {
		t.Run(platform, func(t *testing.T) {
			spec, paths := fixture()
			adapter := New(platform, &fakeRunner{})
			baseline, err := adapter.Derive(spec, paths)
			if err != nil {
				t.Fatal(err)
			}
			background := "background"
			spec.ResourcePriority = &background
			explicit, err := adapter.Derive(spec, paths)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(baseline, explicit) {
				t.Fatal("explicit background changed default artifact bytes")
			}
			normal := "normal"
			spec.ResourcePriority = &normal
			artifacts, err := adapter.Derive(spec, paths)
			if err != nil {
				t.Fatal(err)
			}
			if len(artifacts) != len(baseline) {
				t.Fatal("priority changed unit topology")
			}
			for i, a := range artifacts {
				if a.Path != baseline[i].Path {
					t.Fatal("priority changed unit path")
				}
			}
			content := artifacts[0].Content
			if platform == "darwin" {
				if !strings.Contains(content, "<key>ProcessType</key><string>Standard</string>") || !strings.Contains(content, "<key>LowPriorityIO</key><false/>") || strings.Contains(content, "<string>Background</string>") {
					t.Fatal(content)
				}
			} else {
				if !strings.Contains(content, "Nice=0\nIOSchedulingClass=best-effort\nIOSchedulingPriority=4\n") || strings.Contains(content, "IOSchedulingClass=idle") {
					t.Fatal(content)
				}
				if artifacts[1] != baseline[1] {
					t.Fatal("priority changed timer")
				}
			}
		})
	}
}

type launchdProbeExit int

func (e launchdProbeExit) Error() string { return fmt.Sprintf("exit status %d", e) }
func (e launchdProbeExit) ExitCode() int { return int(e) }

func TestDecodePlanRejectsTrailingData(t *testing.T) {
	spec, paths := fixture()
	plan, err := BuildPlan("install", New("linux", &fakeRunner{}), spec, paths)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodePlan(raw); err != nil {
		t.Fatalf("valid plan failed DecodePlan: %v", err)
	}
	if _, err := DecodePlan(append(append([]byte{}, raw...), []byte(" {}")...)); err == nil {
		t.Fatal("DecodePlan accepted trailing JSON data")
	}
}

func TestOwnedOrAbsentRefusesSymlinkAndDomainWritableRejectsFile(t *testing.T) {
	dir := t.TempDir()
	realUnit := filepath.Join(dir, "real.service")
	if err := os.WriteFile(realUnit, []byte("# "+Marker+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkUnit := filepath.Join(dir, "link.service")
	if err := os.Symlink(realUnit, linkUnit); err != nil {
		t.Fatal(err)
	}
	if err := ownedOrAbsent(Artifact{Path: linkUnit}); err == nil {
		t.Fatal("ownedOrAbsent accepted symlinked unit file")
	}
	if domainWritable(realUnit) {
		t.Fatal("domainWritable returned true for a regular file")
	}
	if os.Geteuid() != 0 {
		locked := filepath.Join(dir, "locked")
		if err := os.Mkdir(locked, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(locked, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
		if domainWritable(filepath.Join(locked, "child")) {
			t.Fatal("domainWritable walked past permission error to writable ancestor")
		}
	}
}

func TestLaunchdDisableEmptyArtifactsAndSystemdCutoverPrecheckAndSymlinkDrift(t *testing.T) {
	home := t.TempDir()
	spec, paths := fixture()
	paths.Home = home
	paths.Binary = "/bin/hostctl"
	paths.Config = "/config"

	// launchd disable with empty artifact slice must return an error, never panic.
	if err := New("darwin", &fakeRunner{}).Apply("disable", spec, paths, nil); err == nil {
		t.Fatal("launchd disable accepted empty artifact slice")
	}

	// systemd cutover must refuse BEFORE disabling the incumbent when derived units are absent.
	r := &lifecycleRunner{goos: "linux", home: home, incumbent: true}
	linuxAdapter := New("linux", r)
	artifacts, err := linuxAdapter.Derive(spec, paths)
	if err != nil {
		t.Fatal(err)
	}
	if err := linuxAdapter.Apply("cutover", spec, paths, artifacts); err == nil {
		t.Fatal("systemd cutover succeeded without installed derived artifacts")
	}
	if !r.incumbent {
		t.Fatal("systemd cutover disabled the incumbent before checking derived artifacts")
	}

	// drift and requireDerivedInstalled must refuse symlinked unit files.
	realUnit := filepath.Join(home, "outside.service")
	if err := os.WriteFile(realUnit, []byte(artifacts[0].Content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(artifacts[0].Path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realUnit, artifacts[0].Path); err != nil {
		t.Fatal(err)
	}
	if err := requireDerivedInstalled([]Artifact{artifacts[0]}); err == nil {
		t.Fatal("requireDerivedInstalled followed symlinked artifact")
	}
	gotDrift := drift([]Artifact{artifacts[0]})
	if len(gotDrift) != 1 || gotDrift[0].Property != "readable" {
		t.Fatalf("drift on symlinked artifact = %+v, want readable drift", gotDrift)
	}
}

func TestEnableRefusesAmbiguousIncumbent(t *testing.T) {
	for _, platform := range []string{"darwin", "linux"} {
		t.Run(platform, func(t *testing.T) {
			runner, err := applyWithAmbiguousIncumbent(t, platform, "enable")
			if err == nil || !strings.Contains(err.Error(), "could not be verified") {
				t.Fatalf("err=%v", err)
			}
			assertNothingStarted(t, runner.calls)
		})
	}
}

func TestCutoverDoesNotEnableWhenIncumbentProbeIsAmbiguous(t *testing.T) {
	for _, platform := range []string{"darwin", "linux"} {
		t.Run(platform, func(t *testing.T) {
			runner, err := applyWithAmbiguousIncumbent(t, platform, "cutover")
			if err == nil || !strings.Contains(err.Error(), "could not be verified") {
				t.Fatalf("err=%v", err)
			}
			assertNothingStarted(t, runner.calls)
		})
	}
}

func applyWithAmbiguousIncumbent(t *testing.T, platform, op string) (*fakeRunner, error) {
	t.Helper()
	spec, paths := fixture()
	paths.Home = t.TempDir()
	artifacts, err := New(platform, &fakeRunner{}).Derive(spec, paths)
	if err != nil {
		t.Fatal(err)
	}
	if err := install(artifacts); err != nil {
		t.Fatal(err)
	}
	key := "launchctl print " + spec.PreviousAuthority.Unit
	if platform == "linux" {
		key = "systemctl --user show " + spec.PreviousAuthority.Unit + " --property=LoadState,ActiveState,UnitFileState --no-pager"
	}
	replies := runNativeReplies(platform, spec, paths, artifacts)
	replies[key] = struct {
		out string
		err error
	}{err: errors.New("operation not permitted")}
	runner := &fakeRunner{replies: replies}
	return runner, New(platform, runner).Apply(op, spec, paths, artifacts)
}

func assertNothingStarted(t *testing.T, calls []string) {
	t.Helper()
	for _, call := range calls {
		if strings.Contains(call, " bootstrap ") || strings.Contains(call, "enable --now") {
			t.Fatalf("started beside an unverified incumbent: %v", calls)
		}
	}
}
