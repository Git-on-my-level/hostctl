package supervisor

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/Git-on-my-level/hostctl/internal/config"
)

func TestRunUsesNativeNonblockingStorageUnitOnly(t *testing.T) {
	for _, platform := range []string{"darwin", "linux"} {
		t.Run(platform, func(t *testing.T) {
			spec, paths := fixture()
			paths.Home = t.TempDir()
			adapter := New(platform, &fakeRunner{})
			artifacts, err := adapter.Derive(spec, paths)
			if err != nil {
				t.Fatal(err)
			}
			if err = install(artifacts); err != nil {
				t.Fatal(err)
			}
			runner := &fakeRunner{replies: runNativeReplies(platform, spec, paths, artifacts)}
			adapter = New(platform, runner)
			if _, err = BuildPlan("run", adapter, spec, paths); err != nil {
				t.Fatal(err)
			}
			if err = adapter.Apply("run", spec, paths, artifacts); err != nil {
				t.Fatal(err)
			}
			calls := strings.Join(runner.calls, "\n")
			expected := fmt.Sprintf("launchctl kickstart gui/%d/dev.hostctl.storage-auto", os.Getuid())
			if platform == "linux" {
				expected = "systemctl --user start --no-block hostctl-storage-auto.service"
			}
			if !strings.Contains(calls, expected) || strings.Contains(calls, " -k ") {
				t.Fatal(calls)
			}
			// Re-check on every submission: an old reviewed plan is not permission to
			// execute an artifact whose actual bytes have since changed.
			if err = os.WriteFile(artifacts[0].Path, []byte("drift"), 0600); err != nil {
				t.Fatal(err)
			}
			runner.calls = nil
			if err = adapter.Apply("run", spec, paths, artifacts); err == nil {
				t.Fatal("drift accepted")
			}
			for _, call := range runner.calls {
				if strings.Contains(call, "kickstart") || strings.Contains(call, "--no-block") {
					t.Fatal(call)
				}
			}
		})
	}
}

func TestRunRefusesUnavailableNativeAdmission(t *testing.T) {
	for _, platform := range []string{"darwin", "linux"} {
		t.Run(platform, func(t *testing.T) {
			spec, paths := fixture()
			paths.Home = t.TempDir()
			adapter := New(platform, &fakeRunner{})
			artifacts, err := adapter.Derive(spec, paths)
			if err != nil {
				t.Fatal(err)
			}
			if err = install(artifacts); err != nil {
				t.Fatal(err)
			}
			replies := runNativeReplies(platform, spec, paths, artifacts)
			key := fmt.Sprintf("launchctl print gui/%d/dev.hostctl.storage-auto", os.Getuid())
			if platform == "linux" {
				key = "systemctl --user show hostctl-storage-auto.timer --property=LoadState,ActiveState,FragmentPath,NeedDaemonReload,DropInPaths --no-pager"
			}
			replies[key] = struct {
				out string
				err error
			}{err: errors.New("unavailable")}
			runner := &fakeRunner{replies: replies}
			if err = adapter.Apply("run", spec, paths, artifacts); err == nil {
				t.Fatal("unavailable accepted")
			}
			for _, call := range runner.calls {
				if strings.Contains(call, "kickstart") || strings.Contains(call, "--no-block") {
					t.Fatal(call)
				}
			}
		})
	}
}

func TestRunRefusesLoadedIncumbent(t *testing.T) {
	for _, platform := range []string{"darwin", "linux"} {
		t.Run(platform, func(t *testing.T) {
			spec, paths := fixture()
			paths.Home = t.TempDir()
			adapter := New(platform, &fakeRunner{})
			artifacts, err := adapter.Derive(spec, paths)
			if err != nil {
				t.Fatal(err)
			}
			if err = install(artifacts); err != nil {
				t.Fatal(err)
			}
			replies := runNativeReplies(platform, spec, paths, artifacts)
			if platform == "darwin" {
				replies["launchctl print "+spec.PreviousAuthority.Unit] = struct {
					out string
					err error
				}{out: "previous.timer = {\n\tstate = not running\n}\n"}
			} else {
				replies["systemctl --user show "+spec.PreviousAuthority.Unit+" --property=LoadState,ActiveState,UnitFileState --no-pager"] = struct {
					out string
					err error
				}{out: "LoadState=loaded\nActiveState=active\nUnitFileState=disabled\n"}
			}
			runner := &fakeRunner{replies: replies}
			if err = New(platform, runner).Apply("run", spec, paths, artifacts); err == nil {
				t.Fatal("loaded incumbent accepted")
			}
			for _, call := range runner.calls {
				if strings.Contains(call, "kickstart") || strings.Contains(call, "--no-block") {
					t.Fatal(call)
				}
			}
		})
	}
}

func TestRunRefusesAmbiguousIncumbentProbe(t *testing.T) {
	for _, platform := range []string{"darwin", "linux"} {
		t.Run(platform, func(t *testing.T) {
			spec, paths := fixture()
			paths.Home = t.TempDir()
			adapter := New(platform, &fakeRunner{})
			artifacts, err := adapter.Derive(spec, paths)
			if err != nil {
				t.Fatal(err)
			}
			if err = install(artifacts); err != nil {
				t.Fatal(err)
			}
			replies := runNativeReplies(platform, spec, paths, artifacts)
			key := "launchctl print " + spec.PreviousAuthority.Unit
			if platform == "linux" {
				key = "systemctl --user show " + spec.PreviousAuthority.Unit + " --property=LoadState,ActiveState,UnitFileState --no-pager"
			}
			replies[key] = struct {
				out string
				err error
			}{out: "LoadState=loaded\nActiveState=inactive\n"}
			if platform == "darwin" {
				replies[key] = struct {
					out string
					err error
				}{err: errors.New("operation not permitted")}
			}
			runner := &fakeRunner{replies: replies}
			if err = New(platform, runner).Apply("run", spec, paths, artifacts); err == nil {
				t.Fatal("ambiguous incumbent state accepted")
			}
			for _, call := range runner.calls {
				if strings.Contains(call, "kickstart") || strings.Contains(call, "--no-block") {
					t.Fatal(call)
				}
			}
		})
	}
}

func TestRunRefusesMismatchedLoadedAssociation(t *testing.T) {
	for _, platform := range []string{"darwin", "linux"} {
		t.Run(platform, func(t *testing.T) {
			spec, paths := fixture()
			paths.Home = t.TempDir()
			adapter := New(platform, &fakeRunner{})
			artifacts, err := adapter.Derive(spec, paths)
			if err != nil {
				t.Fatal(err)
			}
			if err = install(artifacts); err != nil {
				t.Fatal(err)
			}
			replies := runNativeReplies(platform, spec, paths, artifacts)
			if platform == "darwin" {
				key := fmt.Sprintf("launchctl print gui/%d/dev.hostctl.storage-auto", os.Getuid())
				replies[key] = struct {
					out string
					err error
				}{out: fmt.Sprintf("gui/%d/dev.hostctl.storage-auto = {\n\tpath = /wrong/unit.plist\n\tprogram = %s\n\targuments = {\n\t\t%s\n\t\t--config\n\t\t%s\n\t\tstorage\n\t\tauto\n\t}\n}\n", os.Getuid(), paths.Binary, paths.Binary, paths.Config)}
			} else {
				key := "systemctl --user show hostctl-storage-auto.timer --property=LoadState,ActiveState,FragmentPath,NeedDaemonReload,DropInPaths --no-pager"
				replies[key] = struct {
					out string
					err error
				}{out: "LoadState=loaded\nActiveState=active\nFragmentPath=/wrong/unit.timer\n"}
			}
			runner := &fakeRunner{replies: replies}
			if err = New(platform, runner).Apply("run", spec, paths, artifacts); err == nil {
				t.Fatal("mismatched loaded association accepted")
			}
			for _, call := range runner.calls {
				if strings.Contains(call, "kickstart") || strings.Contains(call, "--no-block") {
					t.Fatal(call)
				}
			}
		})
	}
}

func TestRunRefusesSpawnFailedLoadedUnit(t *testing.T) {
	spec, paths := fixture()
	paths.Home = t.TempDir()
	adapter := New("darwin", &fakeRunner{})
	artifacts, err := adapter.Derive(spec, paths)
	if err != nil {
		t.Fatal(err)
	}
	if err = install(artifacts); err != nil {
		t.Fatal(err)
	}
	replies := runNativeReplies("darwin", spec, paths, artifacts)
	key := fmt.Sprintf("launchctl print gui/%d/dev.hostctl.storage-auto", os.Getuid())
	good := replies[key].out
	replies[key] = struct {
		out string
		err error
	}{out: strings.Replace(good, "state = not running", "job state = spawn failed", 1)}
	runner := &fakeRunner{replies: replies}
	if err = New("darwin", runner).Apply("run", spec, paths, artifacts); err == nil {
		t.Fatal("spawn-failed loaded unit accepted")
	}
	for _, call := range runner.calls {
		if strings.Contains(call, "kickstart") {
			t.Fatal(call)
		}
	}
}

func TestRunRefusesWrongNativeArgumentVector(t *testing.T) {
	for _, platform := range []string{"darwin", "linux"} {
		t.Run(platform, func(t *testing.T) {
			spec, paths := fixture()
			paths.Home = t.TempDir()
			adapter := New(platform, &fakeRunner{})
			artifacts, err := adapter.Derive(spec, paths)
			if err != nil {
				t.Fatal(err)
			}
			if err = install(artifacts); err != nil {
				t.Fatal(err)
			}
			replies := runNativeReplies(platform, spec, paths, artifacts)
			if platform == "darwin" {
				key := fmt.Sprintf("launchctl print gui/%d/dev.hostctl.storage-auto", os.Getuid())
				replies[key] = struct {
					out string
					err error
				}{out: fmt.Sprintf("gui/%d/dev.hostctl.storage-auto = {\n\tpath = %s\n\tprogram = %s\n\targuments = {\n\t\t%s\n\t\tstorage\n\t\t--config\n\t\t%s\n\t\tauto\n\t}\n}\n", os.Getuid(), artifacts[0].Path, paths.Binary, paths.Binary, paths.Config)}
			} else {
				key := "systemctl --user show hostctl-storage-auto.service --property=LoadState,FragmentPath,ExecStart,NeedDaemonReload,DropInPaths --no-pager"
				replies[key] = struct {
					out string
					err error
				}{out: "LoadState=loaded\nFragmentPath=" + artifacts[0].Path + "\nNeedDaemonReload=no\nDropInPaths=\nExecStart={ path=" + paths.Binary + " ; argv[]=" + paths.Binary + " --config " + paths.Config + " storage auto ; argv[]=" + paths.Binary + " extra ; }\n"}
			}
			runner := &fakeRunner{replies: replies}
			if err = New(platform, runner).Apply("run", spec, paths, artifacts); err == nil {
				t.Fatal("wrong native argument vector accepted")
			}
			for _, call := range runner.calls {
				if strings.Contains(call, "kickstart") || strings.Contains(call, "--no-block") {
					t.Fatal(call)
				}
			}
		})
	}
}

func TestRunRefusesSystemScope(t *testing.T) {
	spec, paths := fixture()
	adapter := NewSystem("linux", &fakeRunner{}, SystemOwner{Home: paths.Home, UID: 501, GID: 20, Name: "alice"})
	artifacts, err := adapter.Derive(spec, paths)
	if err != nil {
		t.Fatal(err)
	}
	if err = adapter.Apply("run", spec, paths, artifacts); !errors.Is(err, errAdminInstallUnavailable) {
		t.Fatalf("system scope run error=%v", err)
	}
}

func TestJudgmentOnlyRefusesRun(t *testing.T) {
	spec, paths := fixture()
	adapter := WithJudgment(New("darwin", &fakeRunner{}), true)
	artifacts, err := adapter.Derive(spec, paths)
	if err != nil {
		t.Fatal(err)
	}
	if err = adapter.Apply("run", spec, paths, artifacts); err == nil {
		t.Fatal("judgment-only run accepted")
	}
}

func runNativeReplies(platform string, spec config.Supervisor, paths Paths, artifacts []Artifact) map[string]struct {
	out string
	err error
} {
	replies := map[string]struct {
		out string
		err error
	}{}
	if platform == "darwin" {
		previous := "launchctl print " + spec.PreviousAuthority.Unit
		unit := fmt.Sprintf("gui/%d/dev.hostctl.storage-auto", os.Getuid())
		replies[previous] = struct {
			out string
			err error
		}{err: launchdProbeExit(113)}
		replies["launchctl print "+unit] = struct {
			out string
			err error
		}{out: fmt.Sprintf(`%s = {
	path = %s
	program = %s
	arguments = {
		%s
		--config
		%s
		storage
		auto
	}
	state = not running
}
`, unit, artifacts[0].Path, paths.Binary, paths.Binary, paths.Config)}
		return replies
	}
	replies["systemctl --user show "+spec.PreviousAuthority.Unit+" --property=LoadState,ActiveState,UnitFileState --no-pager"] = struct {
		out string
		err error
	}{out: "LoadState=not-found\nActiveState=inactive\nUnitFileState=not-found\n"}
	replies["systemctl --user show hostctl-storage-auto.timer --property=LoadState,ActiveState,FragmentPath,NeedDaemonReload,DropInPaths --no-pager"] = struct {
		out string
		err error
	}{out: "LoadState=loaded\nActiveState=active\nFragmentPath=" + artifacts[1].Path + "\nNeedDaemonReload=no\nDropInPaths=\n"}
	replies["systemctl --user show hostctl-storage-auto.service --property=LoadState,FragmentPath,ExecStart,NeedDaemonReload,DropInPaths --no-pager"] = struct {
		out string
		err error
	}{out: "LoadState=loaded\nFragmentPath=" + artifacts[0].Path + "\nNeedDaemonReload=no\nDropInPaths=\nExecStart={ path=" + paths.Binary + " ; argv[]=" + paths.Binary + " --config " + paths.Config + " storage auto ; }\n"}
	return replies
}

func TestRunRejectsSystemdExecutableWithSpoofedArgvZero(t *testing.T) {
	want := []string{"/bin/hostctl", "--config", "/config", "storage", "auto"}
	if systemdExecStartMatches("{ path=/bin/other ; argv[]=/bin/hostctl --config /config storage auto ; }", want) {
		t.Fatal("foreign executable with expected argv accepted")
	}
	if !systemdExecStartMatches("{ path=/bin/hostctl ; argv[]=/bin/hostctl --config /config storage auto ; }", want) {
		t.Fatal("exact native executable rejected")
	}
}

func TestRunRejectsNativeDropInsOrMissingObservation(t *testing.T) {
	for _, fields := range []map[string]string{{}, {"DropInPaths": "/foreign/override.conf"}} {
		if emptyNativeDropIns(fields) {
			t.Fatal("unreviewed native overlay accepted")
		}
	}
	if !emptyNativeDropIns(map[string]string{"DropInPaths": ""}) {
		t.Fatal("verified absence rejected")
	}
}
