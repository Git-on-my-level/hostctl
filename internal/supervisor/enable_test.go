package supervisor

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Git-on-my-level/hostctl/internal/config"
)

// launchdPrintOutput renders the top-level `launchctl print` fields enable
// relies on for a service loaded from plistPath, in native headered form.
func launchdPrintOutput(target, plistPath string) ([]byte, error) {
	content, err := os.ReadFile(plistPath)
	if err != nil {
		return nil, err
	}
	args, ok := launchdProgramArguments(string(content))
	if !ok {
		return nil, errors.New("plist has no program arguments")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s = {\n\tactive count = 0\n\tpath = %s\n\ttype = LaunchAgent\n\tstate = not running\n\n\tprogram = %s\n\targuments = {\n", target, plistPath, args[0])
	for _, arg := range args {
		fmt.Fprintf(&b, "\t\t%s\n", arg)
	}
	b.WriteString("\t}\n}\n")
	return []byte(b.String()), nil
}

func systemdTimerShowOutput(path string, enabled bool) []byte {
	if enabled {
		return []byte("LoadState=loaded\nActiveState=active\nUnitFileState=enabled\nFragmentPath=" + path + "\nNeedDaemonReload=no\n")
	}
	return []byte("LoadState=loaded\nActiveState=inactive\nUnitFileState=disabled\nFragmentPath=" + path + "\nNeedDaemonReload=no\n")
}

// launchdSim models the launchd behaviour enable depends on: print of an
// absent service exits 113 and bootstrap of an already-loaded service exits 5,
// which is the failure observed on a real host.
type launchdSim struct {
	calls        []string
	loaded       map[string]string // label -> plist path it was loaded from
	printErr     map[string]error  // forced print failure per label
	printOut     map[string]string // forced print output per label
	bootstrapNop bool              // bootstrap succeeds without loading
}

func newLaunchdSim() *launchdSim {
	return &launchdSim{loaded: map[string]string{}, printErr: map[string]error{}, printOut: map[string]string{}}
}

func (s *launchdSim) Run(name string, args ...string) ([]byte, error) {
	s.calls = append(s.calls, name+" "+strings.Join(args, " "))
	if name != "launchctl" || len(args) == 0 {
		return nil, fmt.Errorf("unexpected command %s %v", name, args)
	}
	switch args[0] {
	case "print":
		target := args[1]
		if strings.Count(target, "/") == 1 {
			return []byte("domain active"), nil
		}
		label := target[strings.LastIndex(target, "/")+1:]
		if err, ok := s.printErr[label]; ok {
			return nil, err
		}
		if out, ok := s.printOut[label]; ok {
			return []byte(out), nil
		}
		path, ok := s.loaded[label]
		if !ok {
			return nil, launchdProbeExit(113)
		}
		return launchdPrintOutput(target, path)
	case "bootstrap":
		path := args[2]
		label := strings.TrimSuffix(filepath.Base(path), ".plist")
		if _, ok := s.loaded[label]; ok {
			return nil, launchdProbeExit(5)
		}
		if !s.bootstrapNop {
			s.loaded[label] = path
		}
		return nil, nil
	case "bootout":
		label := args[1][strings.LastIndex(args[1], "/")+1:]
		delete(s.loaded, label)
		return nil, nil
	}
	return nil, fmt.Errorf("unexpected launchctl %v", args)
}

func (s *launchdSim) count(verb string) []string {
	var out []string
	for _, call := range s.calls {
		if strings.HasPrefix(call, "launchctl "+verb+" ") {
			out = append(out, call)
		}
	}
	return out
}

func judgmentFixture(t *testing.T, goos string, runner Runner) (Adapter, []Artifact, Paths) {
	t.Helper()
	spec, paths := fixture()
	spec.PreviousAuthority = config.PreviousAuthority{}
	paths.Home = t.TempDir()
	adapter := WithJudgment(New(goos, runner), false)
	artifacts, err := adapter.Derive(spec, paths)
	if err != nil {
		t.Fatal(err)
	}
	if err := adapter.Apply("install", spec, paths, artifacts); err != nil {
		t.Fatal(err)
	}
	return adapter, artifacts, paths
}

func TestLaunchdEnableSkipsLoadedUnitAndBootstrapsOnlyMissing(t *testing.T) {
	sim := newLaunchdSim()
	adapter, artifacts, paths := judgmentFixture(t, "darwin", sim)
	spec, _ := fixture()
	spec.PreviousAuthority = config.PreviousAuthority{}
	// The storage unit was enabled earlier; the judge unit was just added.
	sim.loaded["dev.hostctl.storage-auto"] = artifacts[0].Path
	sim.calls = nil

	outcomes, err := ApplyReport(adapter, "enable", spec, paths, artifacts)
	if err != nil {
		t.Fatalf("enable with one loaded unit failed: %v (calls %v)", err, sim.calls)
	}
	want := []string{"dev.hostctl.storage-auto=" + UnitAlreadyEnabled, "dev.hostctl.storage-judge=" + UnitBootstrapped}
	if got := outcomeStrings(outcomes); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("outcomes=%v want %v", got, want)
	}
	bootstraps := sim.count("bootstrap")
	if len(bootstraps) != 1 || !strings.Contains(bootstraps[0], "dev.hostctl.storage-judge.plist") {
		t.Fatalf("bootstrap calls=%v", bootstraps)
	}
	if bootouts := sim.count("bootout"); len(bootouts) != 0 {
		t.Fatalf("enable booted out a unit: %v", bootouts)
	}
	if Mutated("enable", outcomes) != true {
		t.Fatal("a bootstrap was reported as no mutation")
	}

	// A second enable is a positive no-op.
	sim.calls = nil
	outcomes, err = ApplyReport(adapter, "enable", spec, paths, artifacts)
	if err != nil {
		t.Fatalf("repeat enable failed: %v", err)
	}
	for _, outcome := range outcomes {
		if outcome.Outcome != UnitAlreadyEnabled {
			t.Fatalf("repeat enable outcome=%+v", outcome)
		}
	}
	if len(outcomes) != 2 || len(sim.count("bootstrap")) != 0 || Mutated("enable", outcomes) {
		t.Fatalf("repeat enable outcomes=%v calls=%v", outcomes, sim.calls)
	}
}

func TestLaunchdEnableFailsClosedOnUnverifiableState(t *testing.T) {
	cases := map[string]func(*launchdSim, []Artifact){
		"probe error": func(s *launchdSim, _ []Artifact) { s.printErr["dev.hostctl.storage-auto"] = launchdProbeExit(1) },
		"probe no exit": func(s *launchdSim, _ []Artifact) {
			s.printErr["dev.hostctl.storage-auto"] = errors.New("signal: killed")
		},
		"malformed output": func(s *launchdSim, _ []Artifact) { s.printOut["dev.hostctl.storage-auto"] = "state = running\n" },
		"loaded from another path": func(s *launchdSim, a []Artifact) {
			other := filepath.Join(filepath.Dir(a[0].Path), "elsewhere.plist")
			if err := os.WriteFile(other, []byte(a[0].Content), 0o600); err != nil {
				panic(err)
			}
			s.loaded["dev.hostctl.storage-auto"] = other
		},
		"loaded with other arguments": func(s *launchdSim, a []Artifact) {
			out, _ := launchdPrintOutput(fmt.Sprintf("gui/%d/dev.hostctl.storage-auto", os.Getuid()), a[0].Path)
			s.printOut["dev.hostctl.storage-auto"] = strings.Replace(string(out), "\t\tauto\n", "\t\tapply\n", 1)
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			sim := newLaunchdSim()
			adapter, artifacts, paths := judgmentFixture(t, "darwin", sim)
			spec, _ := fixture()
			spec.PreviousAuthority = config.PreviousAuthority{}
			setup(sim, artifacts)
			sim.calls = nil
			outcomes, err := ApplyReport(adapter, "enable", spec, paths, artifacts)
			if err == nil {
				t.Fatalf("unverifiable state accepted: outcomes=%v", outcomes)
			}
			if len(outcomes) != 0 {
				t.Fatalf("outcomes reported for a refused unit: %v", outcomes)
			}
			if len(sim.count("bootstrap")) != 0 || len(sim.count("bootout")) != 0 {
				t.Fatalf("mutated despite unverifiable state: %v", sim.calls)
			}
		})
	}
}

func TestLaunchdEnableRequiresLoadedStateAfterBootstrap(t *testing.T) {
	sim := newLaunchdSim()
	sim.bootstrapNop = true
	adapter, artifacts, paths := judgmentFixture(t, "darwin", sim)
	spec, _ := fixture()
	spec.PreviousAuthority = config.PreviousAuthority{}
	_, err := ApplyReport(adapter, "enable", spec, paths, artifacts)
	if err == nil || !strings.Contains(err.Error(), "not loaded") {
		t.Fatalf("err=%v", err)
	}
}

func TestLaunchdEnableReportsCompletedUnitsWhenLaterUnitFails(t *testing.T) {
	sim := newLaunchdSim()
	adapter, artifacts, paths := judgmentFixture(t, "darwin", sim)
	spec, _ := fixture()
	spec.PreviousAuthority = config.PreviousAuthority{}
	sim.printErr["dev.hostctl.storage-judge"] = launchdProbeExit(1)
	outcomes, err := ApplyReport(adapter, "enable", spec, paths, artifacts)
	if err == nil {
		t.Fatal("judge probe failure accepted")
	}
	if got := outcomeStrings(outcomes); len(got) != 1 || got[0] != "dev.hostctl.storage-auto="+UnitBootstrapped {
		t.Fatalf("outcomes=%v", got)
	}
}

func TestLaunchdEnableRefusesInstalledPlistDrift(t *testing.T) {
	sim := newLaunchdSim()
	adapter, artifacts, paths := judgmentFixture(t, "darwin", sim)
	spec, _ := fixture()
	spec.PreviousAuthority = config.PreviousAuthority{}
	sim.loaded["dev.hostctl.storage-auto"] = artifacts[0].Path
	if err := os.WriteFile(artifacts[0].Path, []byte(artifacts[0].Content+"<!-- edited -->\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sim.calls = nil
	if _, err := ApplyReport(adapter, "enable", spec, paths, artifacts); err == nil || !strings.Contains(err.Error(), "drift") {
		t.Fatalf("err=%v", err)
	}
	if len(sim.count("bootstrap")) != 0 {
		t.Fatalf("bootstrapped despite drift: %v", sim.calls)
	}
}

// systemdSim models systemctl --user for the derived timers only.
type systemdSim struct {
	home    string
	calls   []string
	enabled map[string]bool
	showErr map[string]error
}

func (s *systemdSim) Run(name string, args ...string) ([]byte, error) {
	joined := strings.Join(args, " ")
	s.calls = append(s.calls, name+" "+joined)
	switch {
	case strings.HasPrefix(joined, "--user show ") && strings.Contains(joined, "UnitFileState,FragmentPath,NeedDaemonReload"):
		unit := args[2]
		if err, ok := s.showErr[unit]; ok {
			return nil, err
		}
		return systemdTimerShowOutput(filepath.Join(s.home, ".config/systemd/user", unit), s.enabled[unit]), nil
	case strings.HasPrefix(joined, "--user enable --now "):
		s.enabled[args[3]] = true
		return nil, nil
	case joined == "--user daemon-reload":
		return nil, nil
	}
	return nil, errors.New("inactive")
}

func TestSystemdEnableSkipsEnabledTimerAndEnablesOnlyMissing(t *testing.T) {
	sim := &systemdSim{enabled: map[string]bool{}, showErr: map[string]error{}}
	spec, paths := fixture()
	spec.PreviousAuthority = config.PreviousAuthority{}
	paths.Home = t.TempDir()
	sim.home = paths.Home
	adapter := WithJudgment(New("linux", sim), false)
	artifacts, err := adapter.Derive(spec, paths)
	if err != nil {
		t.Fatal(err)
	}
	if err := adapter.Apply("install", spec, paths, artifacts); err != nil {
		t.Fatal(err)
	}
	sim.enabled["hostctl-storage-auto.timer"] = true
	sim.calls = nil
	outcomes, err := ApplyReport(adapter, "enable", spec, paths, artifacts)
	if err != nil {
		t.Fatal(err)
	}
	want := "hostctl-storage-auto.timer=" + UnitAlreadyEnabled + ",hostctl-storage-judge.timer=" + UnitEnabled
	if got := strings.Join(outcomeStrings(outcomes), ","); got != want {
		t.Fatalf("outcomes=%s want %s", got, want)
	}
	for _, call := range sim.calls {
		if strings.Contains(call, "enable --now hostctl-storage-auto.timer") {
			t.Fatalf("already enabled timer was re-enabled: %v", sim.calls)
		}
	}

	// An unreadable state is never taken as enabled: the idempotent native
	// enable runs and its result must then be positively verified.
	sim.showErr["hostctl-storage-auto.timer"] = errors.New("bus unavailable")
	sim.calls = nil
	if _, err := ApplyReport(adapter, "enable", spec, paths, artifacts); err == nil {
		t.Fatal("unverifiable timer state accepted")
	}
	if !strings.Contains(strings.Join(sim.calls, "\n"), "enable --now hostctl-storage-auto.timer") {
		t.Fatalf("ambiguous state was treated as enabled: %v", sim.calls)
	}
}

func TestLaunchdProgramArgumentsUnescapesAndRejectsMalformed(t *testing.T) {
	args, ok := launchdProgramArguments("<key>ProgramArguments</key><array><string>/a &amp; b</string><string>x&lt;y</string></array>")
	if !ok || strings.Join(args, "|") != "/a & b|x<y" {
		t.Fatalf("args=%v ok=%v", args, ok)
	}
	for _, bad := range []string{"", "<key>ProgramArguments</key><array></array>", "<key>ProgramArguments</key><array><string>a</array>", "<key>ProgramArguments</key><array><integer>1</integer></array>"} {
		if _, ok := launchdProgramArguments(bad); ok {
			t.Fatalf("accepted %q", bad)
		}
	}
}

func outcomeStrings(outcomes []UnitOutcome) []string {
	var out []string
	for _, outcome := range outcomes {
		out = append(out, outcome.Unit+"="+outcome.Outcome)
	}
	return out
}
