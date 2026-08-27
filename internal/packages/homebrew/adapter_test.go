package homebrew

import (
	"context"
	"reflect"
	"strings"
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
	return runner.outputs[strings.Join(args, " ")], nil
}

func TestSnapshotParsesFormulaeAndCasksFromOneSnapshotEach(t *testing.T) {
	original := executableCandidates
	executableCandidates = []string{"/bin/sh"}
	t.Cleanup(func() { executableCandidates = original })
	runner := &fakeRunner{outputs: map[string][]byte{
		"list --formula --versions":    []byte("git 2.55.0\nca-certificates 2026-08-13 2026-07-16\n"),
		"list --cask --versions":       []byte("iterm2 3.6.11\n"),
		"outdated --formula --json=v2": []byte(`{"formulae":[{"name":"git","installed_versions":["2.55.0"],"current_version":"2.56.0"}],"casks":[]}`),
		"outdated --cask --json=v2":    []byte(`{"formulae":[],"casks":[]}`),
	}}
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	adapter := &Adapter{Runner: runner, Now: func() time.Time { return now }}
	snapshot, err := adapter.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if len(runner.args) != 4 {
		t.Fatalf("authority calls=%d want=4", len(runner.args))
	}
	identity := packages.Identity{Kind: "formula", Name: "ca-certificates"}
	if got := snapshot.Packages[identity].Versions; !reflect.DeepEqual(got, []string{"2026-07-16", "2026-08-13"}) {
		t.Fatalf("versions=%v", got)
	}
	if _, ok := snapshot.Packages[packages.Identity{Kind: "cask", Name: "iterm2"}]; !ok {
		t.Fatal("cask missing")
	}
	if got := snapshot.Packages[packages.Identity{Kind: "formula", Name: "git"}].CatalogState; got != "outdated" {
		t.Fatalf("git catalog state=%q", got)
	}
	if got := snapshot.Packages[identity].CatalogState; got != "current" {
		t.Fatalf("ca-certificates catalog state=%q", got)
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

func TestParseOutdatedRejectsUnknownOrDuplicateIdentity(t *testing.T) {
	observed := map[packages.Identity]packages.Observed{{Kind: "formula", Name: "git"}: {Identity: packages.Identity{Kind: "formula", Name: "git"}, CatalogState: "current"}}
	for _, output := range [][]byte{
		[]byte(`{"formulae":[{"name":"missing"}],"casks":[]}`),
		[]byte(`{"formulae":[{"name":"git"},{"name":"git"}],"casks":[]}`),
		[]byte(`not-json`),
	} {
		copyObserved := map[packages.Identity]packages.Observed{}
		for identity, item := range observed {
			copyObserved[identity] = item
		}
		if err := parseOutdated(output, "formula", copyObserved); err == nil {
			t.Fatalf("accepted malformed outdated output %q", output)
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
