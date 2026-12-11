package launchd

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/services"
)

// systemPrint mirrors the unprivileged `launchctl print system/<label>` shape
// recorded on a headed macOS host: a top-level type, domain and state, then
// nested coalition blocks that also carry type and state lines.
func systemPrint(label, state, extra string) []byte {
	return []byte("system/" + label + " = {\n\tactive count = 1\n\tpath = /Library/LaunchDaemons/" + label + ".plist\n\ttype = LaunchDaemon\n\tstate = " + state + "\n\n\tdomain = system\n" + extra + "\tresource coalition = {\n\t\tID = 1\n\t\ttype = resource\n\t\tstate = active\n\t}\n}\n")
}

func TestObserveSystemDaemonAbsentLoadedAndRunning(t *testing.T) {
	label := "com.example.root-guard"
	target := services.Target{Name: label, Domain: "system"}
	for _, test := range []struct {
		name     string
		result   Result
		state    string
		activity string
		pid      *int
		exit     *int
	}{
		{name: "absent", result: Result{Err: errors.New("exit status 113"), ExitCode: 113, Output: []byte("Bad request.\nCould not find service \"" + label + "\" in domain for system\n")}, state: "absent", activity: "not_loaded"},
		{name: "loaded-not-running", result: Result{Output: systemPrint(label, "not running", "\tlast exit code = 0\n")}, state: "loaded", activity: "waiting", exit: intPointer(0)},
		{name: "loaded-exited-nonzero", result: Result{Output: systemPrint(label, "not running", "\tlast exit code = 78\n")}, state: "loaded", activity: "failed", exit: intPointer(78)},
		{name: "running", result: Result{Output: systemPrint(label, "running", "\tpid = 94549\n\tlast exit code = (never exited)\n")}, state: "loaded", activity: "running", pid: intPointer(94549)},
	} {
		t.Run(test.name, func(t *testing.T) {
			runner := &recordingRunner{results: []Result{test.result}}
			adapter := &Adapter{Runner: runner, UID: "501", Now: func() time.Time { return time.Unix(0, 0).UTC() }}
			snapshot, err := adapter.Observe([]services.Target{target})
			if err != nil {
				t.Fatal(err)
			}
			if want := [][]string{{"print", "system/" + label}}; !reflect.DeepEqual(runner.args, want) {
				t.Fatalf("args=%#v want=%#v", runner.args, want)
			}
			got := snapshot.Services[target.Key()]
			if got.State != test.state || got.Activity != test.activity || !reflect.DeepEqual(got.SupervisorPID, test.pid) || !reflect.DeepEqual(got.LastExitCode, test.exit) {
				t.Fatalf("observation=%#v", got)
			}
		})
	}
}

func TestObserveSystemDaemonRequiresSystemLaunchDaemonIdentity(t *testing.T) {
	label := "com.example.root-guard"
	for name, output := range map[string][]byte{
		"agent-type":     []byte("system/" + label + " = {\n\ttype = LaunchAgent\n\tstate = running\n\tdomain = system\n}\n"),
		"other-domain":   []byte("system/" + label + " = {\n\ttype = LaunchDaemon\n\tstate = running\n\tdomain = gui/501\n}\n"),
		"missing-type":   []byte("system/" + label + " = {\n\tstate = running\n\tdomain = system\n}\n"),
		"missing-domain": []byte("system/" + label + " = {\n\ttype = LaunchDaemon\n\tstate = running\n}\n"),
	} {
		t.Run(name, func(t *testing.T) {
			adapter := &Adapter{Runner: &recordingRunner{results: []Result{{Output: output}}}, UID: "501"}
			if _, err := adapter.Observe([]services.Target{{Name: label, Domain: "system"}}); !errors.Is(err, services.ErrObservationIncomplete) {
				t.Fatalf("err=%v", err)
			}
		})
	}
}

func TestObserveKeepsGuiAgentAndSystemDaemonOfSameLabelDistinct(t *testing.T) {
	label := "com.example.guard"
	runner := &recordingRunner{results: []Result{
		{Output: []byte("gui/501/" + label + " = {\n\tstate = running\n}\n")},
		{Err: errors.New("exit status 113"), ExitCode: 113},
	}}
	adapter := &Adapter{Runner: runner, UID: "501", Now: func() time.Time { return time.Unix(0, 0).UTC() }}
	gui, system := services.Target{Name: label, Domain: "gui"}, services.Target{Name: label, Domain: "system"}
	snapshot, err := adapter.Observe([]services.Target{gui, system})
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Services[gui.Key()].Activity != "running" || snapshot.Services[system.Key()].State != "absent" {
		t.Fatalf("snapshot=%#v", snapshot)
	}
}

func intPointer(value int) *int { return &value }
