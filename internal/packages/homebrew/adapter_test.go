package homebrew

import (
	"context"
	"reflect"
	"testing"
	"time"

	"hostctl/internal/packages"
)

type fakeRunner struct {
	outputs map[string][]byte
	args    [][]string
	envs    [][]string
	err     error
}

func (runner *fakeRunner) Run(_ context.Context, _ string, args, environment []string) ([]byte, error) {
	runner.args = append(runner.args, append([]string(nil), args...))
	runner.envs = append(runner.envs, append([]string(nil), environment...))
	if runner.err != nil {
		return nil, runner.err
	}
	return runner.outputs[args[1]], nil
}

func TestSnapshotParsesFormulaeAndCasksFromOneSnapshotEach(t *testing.T) {
	original := executableCandidates
	executableCandidates = []string{"/bin/sh"}
	t.Cleanup(func() { executableCandidates = original })
	runner := &fakeRunner{outputs: map[string][]byte{
		"--formula": []byte("git 2.55.0\nca-certificates 2026-08-13 2026-07-16\n"),
		"--cask":    []byte("iterm2 3.6.11\n"),
	}}
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	adapter := &Adapter{Runner: runner, Now: func() time.Time { return now }}
	snapshot, err := adapter.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if len(runner.args) != 2 {
		t.Fatalf("authority calls=%d want=2", len(runner.args))
	}
	identity := packages.Identity{Kind: "formula", Name: "ca-certificates"}
	if got := snapshot.Packages[identity].Versions; !reflect.DeepEqual(got, []string{"2026-07-16", "2026-08-13"}) {
		t.Fatalf("versions=%v", got)
	}
	if _, ok := snapshot.Packages[packages.Identity{Kind: "cask", Name: "iterm2"}]; !ok {
		t.Fatal("cask missing")
	}
	for _, environment := range runner.envs {
		found := false
		for _, entry := range environment {
			found = found || entry == "HOMEBREW_NO_AUTO_UPDATE=1"
		}
		if !found {
			t.Fatal("read query omitted no-auto-update environment")
		}
	}
}

func TestSnapshotRejectsMalformedOrDuplicateRecords(t *testing.T) {
	for _, output := range [][]byte{[]byte("git\n"), []byte("git 1\ngit 2\n"), []byte("git 1\x00bad\n")} {
		destination := map[packages.Identity]packages.Observed{}
		if err := parseList(output, "formula", destination); err == nil {
			t.Fatalf("accepted malformed output %q", output)
		}
	}
}
