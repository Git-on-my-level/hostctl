package launchd

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/services"
)

type recordingRunner struct {
	args    [][]string
	results []Result
}

func TestObserveKeysAbsentUnitsByExactLaunchdDomain(t *testing.T) {
	runner := &recordingRunner{results: []Result{
		{Err: errors.New("not loaded"), ExitCode: 113},
		{Err: errors.New("not loaded"), ExitCode: 113},
	}}
	adapter := &Adapter{Runner: runner, UID: "501", Now: func() time.Time { return time.Unix(0, 0).UTC() }}
	targets := []services.Target{{Name: "com.example.shared", Domain: "gui"}, {Name: "com.example.shared", Domain: "user"}}
	snapshot, err := adapter.Observe(targets)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Services) != 2 {
		t.Fatalf("snapshot=%#v", snapshot)
	}
	for _, target := range targets {
		observation, ok := snapshot.Services[target.Key()]
		if !ok || observation.State != "absent" || observation.Activity != "not_loaded" {
			t.Fatalf("target=%#v snapshot=%#v", target, snapshot)
		}
	}
}

func (r *recordingRunner) Run(_ context.Context, _ string, args []string) Result {
	r.args = append(r.args, append([]string(nil), args...))
	result := r.results[0]
	r.results = r.results[1:]
	return result
}

func TestObserveUsesEachExactLaunchdDomain(t *testing.T) {
	runner := &recordingRunner{results: []Result{
		{Output: []byte("gui/501/com.example.agent = {\n\tstate = not running\n\tlast exit code = 0\n}\n")},
		{Output: []byte("user/501/ai.example.gateway = {\n\tstate = running\n}\n")},
	}}
	adapter := &Adapter{Runner: runner, UID: "501", Now: func() time.Time { return time.Unix(0, 0).UTC() }}
	snapshot, err := adapter.Observe([]services.Target{{Name: "com.example.agent", Domain: "gui"}, {Name: "ai.example.gateway", Domain: "user"}})
	if err != nil {
		t.Fatal(err)
	}
	want := [][]string{{"print", "gui/501/com.example.agent"}, {"print", "user/501/ai.example.gateway"}}
	if !reflect.DeepEqual(runner.args, want) {
		t.Fatalf("args=%#v want=%#v", runner.args, want)
	}
	if snapshot.Services[(services.Target{Name: "com.example.agent", Domain: "gui"}).Key()].Activity != "waiting" || snapshot.Services[(services.Target{Name: "ai.example.gateway", Domain: "user"}).Key()].Activity != "running" {
		t.Fatalf("snapshot=%#v", snapshot)
	}
}

func TestObserveRefusesUnknownLaunchdDomain(t *testing.T) {
	adapter := &Adapter{Runner: &recordingRunner{}, UID: "501"}
	if _, err := adapter.Observe([]services.Target{{Name: "com.example.agent", Domain: "login"}}); err == nil {
		t.Fatal("expected invalid domain to make the snapshot indeterminate")
	}
}

func TestParseLoadedStates(t *testing.T) {
	code := 0
	got, _, err := parse("gui/501/example", "example", []byte("gui/501/example = {\n\tstate = not running\n\tlast exit code = 0\n}\n"))
	if err != nil || got.State != "loaded" || got.Activity != "waiting" || got.LastExitCode == nil || *got.LastExitCode != code {
		t.Fatalf("got %#v err %v", got, err)
	}
	got, _, err = parse("gui/501/example", "example", []byte("gui/501/example = {\n\tstate = running\n}\n"))
	if err != nil || got.Activity != "running" {
		t.Fatalf("got %#v err %v", got, err)
	}
}

func TestParseProjectsPlistPathAndLoadedSpawnType(t *testing.T) {
	got, _, err := parse("gui/501/example", "example", []byte("gui/501/example = {\n\tpath = /Users/test/Library/LaunchAgents/com.example.plist\n\tstate = running\n\tspawn type = background (5)\n}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got.PlistPath != "/Users/test/Library/LaunchAgents/com.example.plist" || got.SpawnType != "background (5)" {
		t.Fatalf("observation=%#v", got)
	}
}

func TestParseRefusesMissingState(t *testing.T) {
	if _, _, err := parse("gui/501/example", "example", []byte("gui/501/example = {}")); err == nil {
		t.Fatal("expected error")
	}
}

func TestParseWaitingNonzeroExitIsFailed(t *testing.T) {
	got, _, err := parse("gui/501/example", "example", []byte("gui/501/example = {\n\tstate = not running\n\tlast exit code = 7\n}\n"))
	if err != nil || got.Activity != "failed" {
		t.Fatalf("got %#v err %v", got, err)
	}
}

func TestParseNamedLastExitCode(t *testing.T) {
	const target = "gui/501/com.example.gateway"
	for _, tc := range []struct {
		name     string
		fields   string
		code     int
		activity string
	}{
		{"running", "\tstate = running\n\tpid = 21430\n\tlast exit code = 75: EX_TEMPFAIL\n", 75, "running"},
		{"waiting", "\tstate = not running\n\tlast exit code = 78: EX_CONFIG\n", 78, "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, _, err := parse(target, "com.example.gateway", []byte(target+" = {\n"+tc.fields+"}\n"))
			if err != nil {
				t.Fatal(err)
			}
			if got.LastExitCode == nil || *got.LastExitCode != tc.code || got.Activity != tc.activity {
				t.Fatalf("exit code = %v, activity = %q; want exit code %d and activity %q", got.LastExitCode, got.Activity, tc.code, tc.activity)
			}
		})
	}
}

func TestParseRefusesUnknownOuterState(t *testing.T) {
	if _, _, err := parse("gui/501/example", "example", []byte("gui/501/example = {\n\tstate = surprising\n}\n")); err == nil {
		t.Fatal("expected error")
	}
}

func TestObserveContextCancellationWinsOverExit113(t *testing.T) {
	runner := &recordingRunner{results: []Result{
		{Err: context.Canceled, ExitCode: 113},
	}}
	adapter := &Adapter{Runner: runner, UID: "501", Now: func() time.Time { return time.Unix(0, 0).UTC() }}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := adapter.ObserveContext(ctx, []services.Target{{Name: "com.example.cancelled", Domain: "gui"}})
	if !errors.Is(err, services.ErrObservationIncomplete) || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled observe with exit 113 returned %v, want ErrObservationIncomplete+Canceled", err)
	}
}
