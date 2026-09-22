package supervisor

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLaunchdObservationSpawnFailureFixture(t *testing.T) {
	spec, paths := fixture()
	paths.Home = t.TempDir()
	paths.ReceiptPath = filepath.Join(paths.Home, "runtime", "storage-auto.json")
	adapter := New("darwin", &fakeRunner{})
	artifacts, err := adapter.Derive(spec, paths)
	if err != nil {
		t.Fatal(err)
	}
	if err := install(artifacts); err != nil {
		t.Fatal(err)
	}
	unitKey := fmt.Sprintf("launchctl print gui/%d/dev.hostctl.storage-auto", os.Getuid())
	runner := &fakeRunner{replies: darwinLaunchdReplies(map[string]struct {
		out string
		err error
	}{unitKey: {out: "gui/501/dev.hostctl.storage-auto = {\n\tactive count = 0\n\tpath = /Users/USER/Library/LaunchAgents/dev.hostctl.storage-auto.plist\n\tstate = not running\n\truns = 104\n\tlast exit reason = OS_REASON_CODESIGNING\n\tevent triggers = {\n\t\tstate = active\n\t}\n\tjob state = spawn failed\n}\n"}})}
	state := ObserveAt(New("darwin", runner), spec, paths, artifacts, testNow())
	if state.Loaded != true || state.Available || state.Active {
		t.Fatalf("spawn failure was not surfaced safely: %+v", state)
	}
	if !strings.Contains(state.Evidence, "job state = spawn failed") || !strings.Contains(state.Evidence, "OS_REASON_CODESIGNING") {
		t.Fatalf("evidence=%q", state.Evidence)
	}
}

func TestLaunchdObservationUsesOnlyTopLevelRunningState(t *testing.T) {
	spec, paths := fixture()
	paths.Home = t.TempDir()
	paths.ReceiptPath = filepath.Join(paths.Home, "runtime", "storage-auto.json")
	adapter := New("darwin", &fakeRunner{})
	artifacts, err := adapter.Derive(spec, paths)
	if err != nil {
		t.Fatal(err)
	}
	if err := install(artifacts); err != nil {
		t.Fatal(err)
	}
	unitKey := fmt.Sprintf("launchctl print gui/%d/dev.hostctl.storage-auto", os.Getuid())
	tests := []struct {
		name   string
		output string
		active bool
	}{
		{
			name: "nested active does not count",
			output: `state = not running
event triggers = {
 state = active
}
`,
			active: false,
		},
		{
			name: "top-level running counts",
			output: `state = running
event triggers = {
 state = not running
}
`,
			active: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runner := &fakeRunner{replies: darwinLaunchdReplies(map[string]struct {
				out string
				err error
			}{unitKey: {out: tt.output}})}
			state := ObserveAt(New("darwin", runner), spec, paths, artifacts, testNow())
			if state.Active != tt.active || !state.Available {
				t.Fatalf("state=%+v", state)
			}
		})
	}
}

func testNow() (nowTime time.Time) {
	return time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC)
}
