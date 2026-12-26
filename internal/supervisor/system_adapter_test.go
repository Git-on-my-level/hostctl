package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type recordingFiles struct {
	views map[string]artifactView
	errs  map[string]error
	paths []string
}

func (r *recordingFiles) inspect(path string) (artifactView, error) {
	r.paths = append(r.paths, path)
	if err := r.errs[path]; err != nil {
		return artifactView{}, err
	}
	view, ok := r.views[path]
	if !ok {
		return artifactView{}, os.ErrNotExist
	}
	return view, nil
}

func systemAdapterFor(t *testing.T, goos string, runner Runner, owner SystemOwner, files *recordingFiles) *systemAdapter {
	t.Helper()
	adapter := NewSystem(goos, runner, owner).(*systemAdapter)
	adapter.files = files
	return adapter
}

func exactRootFile(content string) artifactView {
	return artifactView{mode: 0o644, uid: 0, body: []byte(content)}
}

func installedFiles(artifacts []Artifact) *recordingFiles {
	views := map[string]artifactView{}
	for _, a := range artifacts {
		views[a.Path] = exactRootFile(a.Content)
	}
	return &recordingFiles{views: views, errs: map[string]error{}}
}

func linuxShow(load, active, unitFile, result string) string {
	return fmt.Sprintf("LoadState=%s\nActiveState=%s\nSubState=dead\nUnitFileState=%s\nResult=%s\n", load, active, unitFile, result)
}

func linuxShowReplies(artifacts []Artifact, timerOut, serviceOut string, timerErr, serviceErr error) *fakeRunner {
	return &fakeRunner{replies: map[string]struct {
		out string
		err error
	}{
		"systemctl show " + systemdTimerName(artifacts) + " --property=" + systemctlShowProperties + " --no-pager":   {out: timerOut, err: timerErr},
		"systemctl show " + systemdServiceName(artifacts) + " --property=" + systemctlShowProperties + " --no-pager": {out: serviceOut, err: serviceErr},
	}}
}

func TestNewSystemIDsAndUserAdapterUnchanged(t *testing.T) {
	owner := SystemOwner{Name: "alice", UID: 501, GID: 20, Home: "/Users/alice"}
	if got := NewSystem("darwin", &fakeRunner{}, owner).ID(); got != "supervisor/launchd-system" {
		t.Fatalf("darwin id=%q", got)
	}
	if got := NewSystem("linux", &fakeRunner{}, owner).ID(); got != "supervisor/systemd-system" {
		t.Fatalf("linux id=%q", got)
	}
	if got := NewSystem("plan9", &fakeRunner{}, owner).ID(); got != "unavailable" {
		t.Fatalf("unsupported id=%q", got)
	}
	if got := New("darwin", &fakeRunner{}).ID(); got != "supervisor/launchd-user" {
		t.Fatalf("user darwin changed: %q", got)
	}
	if got := New("linux", &fakeRunner{}).ID(); got != "supervisor/systemd-user" {
		t.Fatalf("user linux changed: %q", got)
	}
}

func TestSystemDeriveDelegatesAndConfigSourceMethod(t *testing.T) {
	spec, paths, owner := systemFixture("/Users/alice", 501)
	adapter := NewSystem("darwin", &fakeRunner{}, owner)
	got, err := adapter.Derive(spec, paths)
	if err != nil {
		t.Fatal(err)
	}
	want, err := DeriveSystemStorage("darwin", spec, paths, owner)
	if err != nil {
		t.Fatal(err)
	}
	if !artifactsIdentityEqual(got, want) {
		t.Fatalf("Derive did not delegate storage: %+v", got)
	}
	source, err := adapter.(*systemAdapter).DeriveConfigSource(paths)
	if err != nil {
		t.Fatal(err)
	}
	wantSource, err := DeriveSystemConfigSource("darwin", paths, owner)
	if err != nil {
		t.Fatal(err)
	}
	if !artifactsIdentityEqual(source, wantSource) {
		t.Fatalf("DeriveConfigSource did not delegate: %+v", source)
	}
	if source[0].Name != "dev.hostctl.config-source-update.501" {
		t.Fatalf("config-source name=%q", source[0].Name)
	}
}

func TestSystemObserveNonrootReadableExactDarwinTarget(t *testing.T) {
	now := time.Date(2026, 9, 8, 12, 0, 0, 0, time.UTC)
	spec, paths, owner := systemFixture("/Users/alice", 501)
	paths.ReceiptPath = filepath.Join(t.TempDir(), "runtime", "storage-auto.json")
	writeMaintenanceReceipt(t, paths.ReceiptPath, "succeeded", now.Add(-time.Hour), now.Add(-30*time.Minute), 0)
	artifacts, err := DeriveSystemStorage("darwin", spec, paths, owner)
	if err != nil {
		t.Fatal(err)
	}
	files := installedFiles(artifacts)
	runner := &fakeRunner{replies: map[string]struct {
		out string
		err error
	}{"launchctl print system/dev.hostctl.storage-auto.501": {out: "state = not running\nactive count = 0\n"}}}
	state := ObserveAt(systemAdapterFor(t, "darwin", runner, owner, files), spec, paths, artifacts, now)
	if !state.Available || !state.Installed || !state.Loaded || state.Active || state.WillSurviveReboot {
		t.Fatalf("state=%+v writable=%v (Available must not require Writable)", state, state.Writable)
	}
	if state.Run.Status != "healthy" {
		t.Fatalf("run=%+v", state.Run)
	}
	if state.Run.Unit != artifacts[0].Name {
		t.Fatalf("run unit=%q", state.Run.Unit)
	}
	assertSystemNativeTargets(t, runner.calls)
	if len(runner.calls) != 1 || runner.calls[0] != "launchctl print system/dev.hostctl.storage-auto.501" {
		t.Fatalf("calls=%v", runner.calls)
	}
	if !strings.Contains(state.Evidence, "reboot") {
		t.Fatalf("evidence omitted reboot uncertainty: %q", state.Evidence)
	}
}

func TestSystemObserveLinuxExactTimerAndService(t *testing.T) {
	now := time.Date(2026, 9, 8, 12, 0, 0, 0, time.UTC)
	spec, _, _ := systemFixture("/home/alice", 501)
	owner := SystemOwner{Name: "alice", UID: 501, GID: 20, Home: "/home/alice"}
	paths := Paths{Home: owner.Home, Binary: "/opt/hostctl/bin/hostctl", Config: "/etc/hostctl/prescription", ReceiptPath: filepath.Join(t.TempDir(), "runtime", "receipt.json")}
	artifacts, err := DeriveSystemStorage("linux", spec, paths, owner)
	if err != nil {
		t.Fatal(err)
	}
	runner := linuxShowReplies(artifacts, linuxShow("loaded", "active", "enabled", "success"), linuxShow("loaded", "inactive", "disabled", "success"), nil, nil)
	state := ObserveAt(systemAdapterFor(t, "linux", runner, owner, installedFiles(artifacts)), spec, paths, artifacts, now)
	if !state.Available || !state.Installed || !state.Loaded || state.Active || state.WillSurviveReboot {
		t.Fatalf("state=%+v", state)
	}
	assertSystemNativeTargets(t, runner.calls)
	if len(runner.calls) != 2 {
		t.Fatalf("calls=%v", runner.calls)
	}
	if !strings.Contains(runner.calls[0], "hostctl-storage-auto-501.timer") || !strings.Contains(runner.calls[1], "hostctl-storage-auto-501.service") {
		t.Fatalf("calls=%v", runner.calls)
	}
}

func TestSystemObserveMissingVsPermissionDarwin(t *testing.T) {
	now := time.Date(2026, 9, 8, 12, 0, 0, 0, time.UTC)
	spec, paths, owner := systemFixture("/Users/alice", 501)
	artifacts, err := DeriveSystemStorage("darwin", spec, paths, owner)
	if err != nil {
		t.Fatal(err)
	}
	files := installedFiles(artifacts)
	absent := &fakeRunner{replies: map[string]struct {
		out string
		err error
	}{"launchctl print system/dev.hostctl.storage-auto.501": {err: launchdProbeExit(113)}}}
	absentState := ObserveAt(systemAdapterFor(t, "darwin", absent, owner, files), spec, paths, artifacts, now)
	if !absentState.Available || absentState.Loaded || !absentState.Installed {
		t.Fatalf("absent=%+v", absentState)
	}

	denied := &fakeRunner{replies: map[string]struct {
		out string
		err error
	}{"launchctl print system/dev.hostctl.storage-auto.501": {err: &os.PathError{Op: "print", Path: "system/dev.hostctl.storage-auto.501", Err: os.ErrPermission}}}}
	deniedState := ObserveAt(systemAdapterFor(t, "darwin", denied, owner, files), spec, paths, artifacts, now)
	if deniedState.Available || deniedState.Loaded || !strings.Contains(deniedState.Evidence, "could not be observed") {
		t.Fatalf("denied=%+v", deniedState)
	}

	timeout := &fakeRunner{replies: map[string]struct {
		out string
		err error
	}{"launchctl print system/dev.hostctl.storage-auto.501": {err: fmt.Errorf("authority deadline/cancellation: %w", context.DeadlineExceeded)}}}
	timeoutState := ObserveAt(systemAdapterFor(t, "darwin", timeout, owner, files), spec, paths, artifacts, now)
	if timeoutState.Available || timeoutState.Loaded || !strings.Contains(timeoutState.Evidence, "timeout") {
		t.Fatalf("timeout=%+v", timeoutState)
	}
}

func TestSystemObserveFilePermissionVsMissing(t *testing.T) {
	now := time.Date(2026, 9, 8, 12, 0, 0, 0, time.UTC)
	spec, paths, owner := systemFixture("/Users/alice", 501)
	artifacts, err := DeriveSystemStorage("darwin", spec, paths, owner)
	if err != nil {
		t.Fatal(err)
	}
	runner := &fakeRunner{replies: map[string]struct {
		out string
		err error
	}{"launchctl print system/dev.hostctl.storage-auto.501": {err: launchdProbeExit(113)}}}
	missing := &recordingFiles{views: map[string]artifactView{}, errs: map[string]error{}}
	missingState := ObserveAt(systemAdapterFor(t, "darwin", runner, owner, missing), spec, paths, artifacts, now)
	if !missingState.Available || missingState.Installed || missingState.Loaded {
		t.Fatalf("missing file=%+v", missingState)
	}

	unreadable := &recordingFiles{views: map[string]artifactView{}, errs: map[string]error{artifacts[0].Path: &os.PathError{Op: "lstat", Path: artifacts[0].Path, Err: os.ErrPermission}}}
	unreadableState := ObserveAt(systemAdapterFor(t, "darwin", runner, owner, unreadable), spec, paths, artifacts, now)
	if unreadableState.Available || unreadableState.Installed || !strings.Contains(unreadableState.Evidence, "could not be observed") {
		t.Fatalf("unreadable=%+v", unreadableState)
	}
}

func TestSystemObserveArtifactDriftNeverInstalled(t *testing.T) {
	now := time.Date(2026, 9, 8, 12, 0, 0, 0, time.UTC)
	spec, paths, owner := systemFixture("/Users/alice", 501)
	artifacts, err := DeriveSystemStorage("darwin", spec, paths, owner)
	if err != nil {
		t.Fatal(err)
	}
	path := artifacts[0].Path
	cases := []struct {
		name string
		view artifactView
		prop string
	}{
		{"symlink", artifactView{mode: os.ModeSymlink | 0o644, uid: 0, body: []byte(artifacts[0].Content)}, "type"},
		{"mode", artifactView{mode: 0o600, uid: 0, body: []byte(artifacts[0].Content)}, "mode"},
		{"owner", artifactView{mode: 0o644, uid: 501, body: []byte(artifacts[0].Content)}, "owner"},
		{"content", artifactView{mode: 0o644, uid: 0, body: []byte("not-derived")}, "content"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			files := &recordingFiles{views: map[string]artifactView{path: tc.view}, errs: map[string]error{}}
			runner := &fakeRunner{replies: map[string]struct {
				out string
				err error
			}{"launchctl print system/dev.hostctl.storage-auto.501": {out: "state = not running\nactive count = 0\n"}}}
			state := ObserveAt(systemAdapterFor(t, "darwin", runner, owner, files), spec, paths, artifacts, now)
			if state.Installed {
				t.Fatalf("drift claimed installed: %+v", state)
			}
			found := false
			for _, d := range state.Drift {
				if d.Property == tc.prop {
					found = true
				}
			}
			if !found {
				t.Fatalf("missing %s drift: %+v", tc.prop, state.Drift)
			}
		})
	}
}

func TestSystemObserveRejectsIdentityMismatchWithoutReading(t *testing.T) {
	now := time.Date(2026, 9, 8, 12, 0, 0, 0, time.UTC)
	spec, paths, owner := systemFixture("/Users/alice", 501)
	derived, err := DeriveSystemStorage("darwin", spec, paths, owner)
	if err != nil {
		t.Fatal(err)
	}
	trap := "/tmp/hostctl-arbitrary.plist"
	files := &recordingFiles{views: map[string]artifactView{trap: exactRootFile("hostile")}, errs: map[string]error{}}
	runner := &fakeRunner{replies: map[string]struct {
		out string
		err error
	}{"launchctl print system/dev.hostctl.storage-auto.501": {out: "state = running\nactive count = 1\n"}}}
	adapter := systemAdapterFor(t, "darwin", runner, owner, files)

	wrongHome := paths
	wrongHome.Home = "/Users/bob"
	homeState := ObserveAt(adapter, spec, wrongHome, derived, now)
	if homeState.Available || homeState.Installed || homeState.Loaded || len(files.paths) != 0 || len(runner.calls) != 0 {
		t.Fatalf("home mismatch observed caller artifacts: state=%+v files=%v calls=%v", homeState, files.paths, runner.calls)
	}

	foreign := []Artifact{{Name: "dev.hostctl.storage-auto.502", Path: trap, Content: derived[0].Content}}
	idState := ObserveAt(adapter, spec, paths, foreign, now)
	if idState.Available || idState.Installed || idState.Loaded || len(files.paths) != 0 || len(runner.calls) != 0 {
		t.Fatalf("uid mismatch observed caller artifacts: state=%+v files=%v calls=%v", idState, files.paths, runner.calls)
	}

	userPath := []Artifact{{Name: derived[0].Name, Path: "/Users/alice/Library/LaunchAgents/dev.hostctl.storage-auto.501.plist", Content: derived[0].Content}}
	pathState := ObserveAt(adapter, spec, paths, userPath, now)
	if pathState.Available || pathState.Installed || len(files.paths) != 0 {
		t.Fatalf("user-path artifacts were read: state=%+v files=%v", pathState, files.paths)
	}
}

func TestSystemObserveAcceptsConfigSourceRederivation(t *testing.T) {
	now := time.Date(2026, 9, 8, 12, 0, 0, 0, time.UTC)
	spec, paths, owner := systemFixture("/Users/alice", 501)
	artifacts, err := DeriveSystemConfigSource("darwin", paths, owner)
	if err != nil {
		t.Fatal(err)
	}
	runner := &fakeRunner{replies: map[string]struct {
		out string
		err error
	}{"launchctl print system/dev.hostctl.config-source-update.501": {err: launchdProbeExit(113)}}}
	state := ObserveAt(systemAdapterFor(t, "darwin", runner, owner, installedFiles(artifacts)), spec, paths, artifacts, now)
	if !state.Available || !state.Installed || state.Loaded {
		t.Fatalf("state=%+v", state)
	}
	if state.Run.Unit != artifacts[0].Name {
		t.Fatalf("run unit=%q", state.Run.Unit)
	}
	if len(runner.calls) != 1 || runner.calls[0] != "launchctl print system/dev.hostctl.config-source-update.501" {
		t.Fatalf("calls=%v", runner.calls)
	}

	linuxOwner := SystemOwner{Name: "alice", UID: 501, GID: 20, Home: "/home/alice"}
	linuxPaths := Paths{Home: linuxOwner.Home, Binary: paths.Binary, Config: paths.Config}
	linuxArtifacts, err := DeriveSystemConfigSource("linux", linuxPaths, linuxOwner)
	if err != nil {
		t.Fatal(err)
	}
	linuxRunner := linuxShowReplies(linuxArtifacts, linuxShow("not-found", "inactive", "", ""), linuxShow("not-found", "inactive", "", ""), nil, nil)
	linuxState := ObserveAt(systemAdapterFor(t, "linux", linuxRunner, linuxOwner, installedFiles(linuxArtifacts)), spec, linuxPaths, linuxArtifacts, now)
	if !linuxState.Available || !linuxState.Installed || linuxState.Loaded || linuxState.Run.Unit != "hostctl-config-source-update-501.service" {
		t.Fatalf("linux config-source state=%+v", linuxState)
	}
	assertSystemNativeTargets(t, linuxRunner.calls)
	if !strings.Contains(strings.Join(linuxRunner.calls, "\n"), "hostctl-config-source-update-501.timer") {
		t.Fatalf("linux config-source calls=%v", linuxRunner.calls)
	}
}

func TestSystemObserveTimerDisabledOrInactiveDoesNotUseReceipt(t *testing.T) {
	now := time.Date(2026, 9, 8, 12, 0, 0, 0, time.UTC)
	spec, _, _ := systemFixture("/home/alice", 501)
	owner := SystemOwner{Name: "alice", UID: 501, GID: 20, Home: "/home/alice"}
	paths := Paths{Home: owner.Home, Binary: "/opt/hostctl/bin/hostctl", Config: "/etc/hostctl/prescription", ReceiptPath: filepath.Join(t.TempDir(), "runtime", "receipt.json")}
	writeMaintenanceReceipt(t, paths.ReceiptPath, "succeeded", now.Add(-time.Hour), now.Add(-30*time.Minute), 0)
	artifacts, err := DeriveSystemStorage("linux", spec, paths, owner)
	if err != nil {
		t.Fatal(err)
	}
	service := linuxShow("loaded", "inactive", "disabled", "success")
	cases := []struct {
		name  string
		timer string
	}{
		{"disabled", linuxShow("loaded", "inactive", "disabled", "success")},
		{"inactive", linuxShow("loaded", "inactive", "enabled", "success")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner := linuxShowReplies(artifacts, tc.timer, service, nil, nil)
			state := ObserveAt(systemAdapterFor(t, "linux", runner, owner, installedFiles(artifacts)), spec, paths, artifacts, now)
			if !state.Available || state.Loaded || state.Active || state.WillSurviveReboot {
				t.Fatalf("state=%+v", state)
			}
			if state.Run.Status != "healthy" {
				t.Fatalf("run=%+v", state.Run)
			}
			found := false
			for _, line := range state.Run.Constraints {
				if strings.Contains(line, "does not establish current system scheduling") {
					found = true
				}
			}
			if !found {
				t.Fatalf("constraints=%v evidence=%q", state.Run.Constraints, state.Evidence)
			}
			assertSystemNativeTargets(t, runner.calls)
		})
	}
}

func TestSystemObserveLinuxQueryFailureIsUnavailableNotAbsent(t *testing.T) {
	now := time.Date(2026, 9, 8, 12, 0, 0, 0, time.UTC)
	spec, _, _ := systemFixture("/home/alice", 501)
	owner := SystemOwner{Name: "alice", UID: 501, GID: 20, Home: "/home/alice"}
	paths := Paths{Home: owner.Home, Binary: "/opt/hostctl/bin/hostctl", Config: "/etc/hostctl/prescription"}
	artifacts, err := DeriveSystemStorage("linux", spec, paths, owner)
	if err != nil {
		t.Fatal(err)
	}
	runner := linuxShowReplies(artifacts, "", linuxShow("not-found", "inactive", "", "success"), errors.New("Failed to connect to bus"), nil)
	state := ObserveAt(systemAdapterFor(t, "linux", runner, owner, installedFiles(artifacts)), spec, paths, artifacts, now)
	if state.Available || state.Loaded || !strings.Contains(state.Evidence, "failed") {
		t.Fatalf("state=%+v", state)
	}

	absent := linuxShowReplies(artifacts, linuxShow("not-found", "inactive", "", ""), linuxShow("not-found", "inactive", "", ""), nil, nil)
	absentState := ObserveAt(systemAdapterFor(t, "linux", absent, owner, installedFiles(artifacts)), spec, paths, artifacts, now)
	if !absentState.Available || absentState.Loaded {
		t.Fatalf("absent=%+v", absentState)
	}
}

func TestSystemApplyRefusesWithoutWrites(t *testing.T) {
	spec, paths, owner := systemFixture("/Users/alice", 501)
	dir := t.TempDir()
	sentinel := filepath.Join(dir, "unit.plist")
	if err := os.WriteFile(sentinel, []byte("untouched"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(sentinel)
	if err != nil {
		t.Fatal(err)
	}
	artifacts := []Artifact{{Name: "dev.hostctl.storage-auto.501", Path: sentinel, Content: "new"}}
	runner := &fakeRunner{replies: map[string]struct {
		out string
		err error
	}{}}
	files := &recordingFiles{views: map[string]artifactView{}, errs: map[string]error{}}
	adapter := systemAdapterFor(t, "darwin", runner, owner, files)
	for _, op := range []string{"install", "enable", "disable", "remove", "cutover", "reverse", "unknown"} {
		err := adapter.Apply(op, spec, paths, artifacts)
		if err == nil || !strings.Contains(err.Error(), "administrative installation is unavailable") {
			t.Fatalf("%s err=%v", op, err)
		}
	}
	after, err := os.ReadFile(sentinel)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatal("Apply wrote the sentinel")
	}
	if len(runner.calls) != 0 {
		t.Fatalf("Apply ran supervisor commands: %v", runner.calls)
	}
	if len(files.paths) != 0 {
		t.Fatalf("Apply inspected files: %v", files.paths)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("Apply created paths: %v", entries)
	}
}

func TestSystemObserveDoesNotClaimRebootFromInstalledFile(t *testing.T) {
	now := time.Date(2026, 9, 8, 12, 0, 0, 0, time.UTC)
	spec, paths, owner := systemFixture("/Users/alice", 501)
	artifacts, err := DeriveSystemStorage("darwin", spec, paths, owner)
	if err != nil {
		t.Fatal(err)
	}
	runner := &fakeRunner{replies: map[string]struct {
		out string
		err error
	}{"launchctl print system/dev.hostctl.storage-auto.501": {out: "state = running\nactive count = 1\n"}}}
	state := ObserveAt(systemAdapterFor(t, "darwin", runner, owner, installedFiles(artifacts)), spec, paths, artifacts, now)
	if !state.Installed || !state.Loaded || state.WillSurviveReboot {
		t.Fatalf("state=%+v", state)
	}
}

func TestSystemUnsupportedGOOSObservation(t *testing.T) {
	spec, paths, owner := systemFixture("/Users/alice", 501)
	artifacts, err := DeriveSystemStorage("darwin", spec, paths, owner)
	if err != nil {
		t.Fatal(err)
	}
	files := installedFiles(artifacts)
	runner := &fakeRunner{replies: map[string]struct {
		out string
		err error
	}{}}
	state := NewSystem("windows", runner, owner).(*systemAdapter)
	state.files = files
	got := state.Observe(spec, paths, artifacts)
	if got.Available || got.Adapter != "unavailable" {
		t.Fatalf("state=%+v", got)
	}
	if len(runner.calls) != 0 || len(files.paths) != 0 {
		t.Fatalf("unsupported goos probed host: calls=%v files=%v", runner.calls, files.paths)
	}
}

func assertSystemNativeTargets(t *testing.T, calls []string) {
	t.Helper()
	for _, call := range calls {
		if strings.Contains(call, "--user") || strings.Contains(call, " gui/") || strings.HasPrefix(call, "launchctl print gui/") {
			t.Fatalf("user-domain target: %q", call)
		}
	}
}

func TestSystemArtifactObservationIsBounded(t *testing.T) {
	p := filepath.Join(t.TempDir(), "large.plist")
	if err := os.WriteFile(p, []byte(strings.Repeat("x", maxSystemArtifactBytes+1)), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := (osArtifactInspector{}).inspect(p); err == nil {
		t.Fatal("oversized artifact was accepted")
	}
}
func TestSystemShowRejectsAmbiguousAndMissingFields(t *testing.T) {
	full := linuxShow("loaded", "active", "enabled", "success")
	for _, data := range []string{"LoadState=loaded\n", full + "LoadState=not-found\n"} {
		if _, err := parseSystemctlShow([]byte(data)); err == nil {
			t.Fatal("incomplete or duplicate native state accepted")
		}
	}
}
func TestSystemTimerCannotHideFailedService(t *testing.T) {
	spec, paths, owner := systemFixture("/home/alice", 501)
	artifacts, err := DeriveSystemStorage("linux", spec, paths, owner)
	if err != nil {
		t.Fatal(err)
	}
	runner := linuxShowReplies(artifacts, linuxShow("loaded", "active", "enabled", "success"), linuxShow("loaded", "failed", "disabled", "exit-code"), nil, nil)
	state := ObserveAt(systemAdapterFor(t, "linux", runner, owner, installedFiles(artifacts)), spec, paths, artifacts, time.Now())
	if !state.Available || !state.Loaded || len(state.Drift) == 0 || !strings.Contains(state.Evidence, "failed") {
		t.Fatalf("failed service hidden: %+v", state)
	}
}

func TestSystemArtifactIdentityRejectsDuplicateSubstitution(t *testing.T) {
	spec, paths, owner := systemFixture("/home/alice", 501)
	artifacts, err := DeriveSystemStorage("linux", spec, paths, owner)
	if err != nil {
		t.Fatal(err)
	}
	if artifactsIdentityEqual([]Artifact{artifacts[0], artifacts[0]}, artifacts) {
		t.Fatal("duplicate service replaced the required timer")
	}
}

func TestSystemDarwinFailureRemainsLoadedButRaisesDrift(t *testing.T) {
	spec, paths, owner := systemFixture("/Users/alice", 501)
	artifacts, err := DeriveSystemStorage("darwin", spec, paths, owner)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, exit string }{
		{"bare", "78"},
		{"named", "78: EX_CONFIG"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner := &fakeRunner{replies: map[string]struct {
				out string
				err error
			}{"launchctl print system/dev.hostctl.storage-auto.501": {out: "state = not running\nlast exit code = " + tc.exit + "\n"}}}
			state := ObserveAt(systemAdapterFor(t, "darwin", runner, owner, installedFiles(artifacts)), spec, paths, artifacts, time.Now())
			if !state.Available || !state.Loaded || !state.Installed || len(state.Drift) != 1 ||
				state.Drift[0].Property != "last_exit_code" || state.Drift[0].Actual != "78" {
				t.Fatalf("native failure not distinguished: %+v", state)
			}
		})
	}
}

func TestSystemDarwinNeverExitedIsHealthyWithoutDrift(t *testing.T) {
	spec, paths, owner := systemFixture("/Users/alice", 501)
	artifacts, err := DeriveSystemStorage("darwin", spec, paths, owner)
	if err != nil {
		t.Fatal(err)
	}
	runner := &fakeRunner{replies: map[string]struct {
		out string
		err error
	}{"launchctl print system/dev.hostctl.storage-auto.501": {out: "state = not running\nlast exit code = (never exited)\n"}}}
	state := ObserveAt(systemAdapterFor(t, "darwin", runner, owner, installedFiles(artifacts)), spec, paths, artifacts, time.Now())
	if !state.Available || !state.Loaded || !state.Installed || len(state.Drift) != 0 {
		t.Fatalf("(never exited) misclassified as failure or drift: %+v", state)
	}
}

func TestSystemEmptyDriftRemainsJSONArray(t *testing.T) {
	spec, paths, owner := systemFixture("/Users/alice", 501)
	artifacts, err := DeriveSystemStorage("darwin", spec, paths, owner)
	if err != nil {
		t.Fatal(err)
	}
	runner := &fakeRunner{replies: map[string]struct {
		out string
		err error
	}{"launchctl print system/dev.hostctl.storage-auto.501": {out: "state = not running\n"}}}
	state := ObserveAt(systemAdapterFor(t, "darwin", runner, owner, installedFiles(artifacts)), spec, paths, artifacts, time.Now())
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err = json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if _, ok := decoded["drift"].([]any); !ok {
		t.Fatalf("drift must be an array: %s", data)
	}
}

func TestSystemDarwinNestedCalendarStateIsTheJobState(t *testing.T) {
	now := time.Date(2026, 9, 8, 12, 0, 0, 0, time.UTC)
	spec, paths, owner := systemFixture("/Users/alice", 501)
	paths.ReceiptPath = filepath.Join(t.TempDir(), "runtime", "storage-auto.json")
	writeMaintenanceReceipt(t, paths.ReceiptPath, "succeeded", now.Add(-time.Hour), now.Add(-30*time.Minute), 0)
	artifacts, err := DeriveSystemStorage("darwin", spec, paths, owner)
	if err != nil {
		t.Fatal(err)
	}
	out := "\tstate = not running\n\truns = 109\n\tlast exit code = 0\n\tevent triggers = {\n\t\tstate = active\n\t}\n"
	runner := &fakeRunner{replies: map[string]struct {
		out string
		err error
	}{"launchctl print system/dev.hostctl.storage-auto.501": {out: out}}}
	state := ObserveAt(systemAdapterFor(t, "darwin", runner, owner, installedFiles(artifacts)), spec, paths, artifacts, now)
	if !state.Available || !state.Loaded || state.Active {
		t.Fatalf("nested calendar state treated as ambiguous: %+v", state)
	}
	if strings.Contains(state.Evidence, "ambiguous native execution state") {
		t.Fatalf("evidence=%q", state.Evidence)
	}
}

func TestSystemDarwinUnknownNativeStateIsUnavailable(t *testing.T) {
	spec, paths, owner := systemFixture("/Users/alice", 501)
	artifacts, err := DeriveSystemStorage("darwin", spec, paths, owner)
	if err != nil {
		t.Fatal(err)
	}
	for _, output := range []string{"state = mysterious\n", "state = running\nstate = waiting\n"} {
		runner := &fakeRunner{replies: map[string]struct {
			out string
			err error
		}{
			"launchctl print system/dev.hostctl.storage-auto.501": {out: output},
		}}
		got := systemAdapterFor(t, "darwin", runner, owner, installedFiles(artifacts)).Observe(spec, paths, artifacts)
		if got.Available || got.Active {
			t.Fatalf("ambiguous native state accepted: %+v", got)
		}
	}
}

func TestSystemLinuxUnknownActiveStateIsUnavailable(t *testing.T) {
	spec, paths, owner := systemFixture("/home/alice", 501)
	artifacts, err := DeriveSystemStorage("linux", spec, paths, owner)
	if err != nil {
		t.Fatal(err)
	}
	runner := linuxShowReplies(artifacts, linuxShow("loaded", "active", "enabled", "success"), linuxShow("loaded", "unknown-state", "static", "success"), nil, nil)
	state := systemAdapterFor(t, "linux", runner, owner, installedFiles(artifacts)).Observe(spec, paths, artifacts)
	if state.Available || state.Loaded || state.Active {
		t.Fatalf("unknown native state accepted: %+v", state)
	}
}
