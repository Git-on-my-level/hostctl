package homebrew

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/packages"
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
	key := strings.Join(args, " ")
	output, ok := runner.outputs[key]
	if !ok {
		return nil, errors.New("unexpected brew invocation: " + key)
	}
	return output, nil
}

func TestSnapshotReconcilesRenamedAndTappedFormulae(t *testing.T) {
	original := executableCandidates
	executableCandidates = []string{"/bin/sh"}
	t.Cleanup(func() { executableCandidates = original })

	runner := &fakeRunner{outputs: map[string][]byte{
		"list --formula --versions": []byte("sdl2 2.32.10\nxcodebuildmcp 2.6.2\nca-certificates 2026-08-13\n"),
		"list --cask --versions":    []byte(""),
		"info --json=v2 --installed --formula": []byte(`{
			"formulae":[
				{"name":"sdl2-compat","full_name":"sdl2-compat","aliases":["sdl2"],"oldnames":[],"installed":[{"version":"2.32.10"}]},
				{"name":"xcodebuildmcp","full_name":"getsentry/xcodebuildmcp/xcodebuildmcp","aliases":[],"oldnames":[],"installed":[{"version":"2.6.2"}]},
				{"name":"ca-certificates","full_name":"ca-certificates","aliases":[],"oldnames":[],"installed":[{"version":"2026-08-13"}]}
			],
			"casks":[]
		}`),
		"outdated --formula --json=v2":      []byte(`{"formulae":[{"name":"sdl2-compat","installed_versions":["2.32.10"],"current_version":"2.33.0"},{"name":"getsentry/xcodebuildmcp/xcodebuildmcp","installed_versions":["2.6.2"],"current_version":"2.7.0"}],"casks":[]}`),
		"info --json=v2 --installed --cask": []byte(`{"formulae":[],"casks":[]}`),
		"outdated --cask --json=v2":         []byte(`{"formulae":[],"casks":[]}`),
	}}

	now := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	adapter := &Adapter{Runner: runner, Now: func() time.Time { return now }}
	snapshot, err := adapter.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if len(runner.args) != 6 {
		t.Fatalf("authority calls=%d want=6", len(runner.args))
	}

	sdl2 := packages.Identity{Kind: "formula", Name: "sdl2"}
	if got := snapshot.Packages[sdl2].CatalogState; got != "outdated" {
		t.Fatalf("alias rack sdl2 catalog state=%q", got)
	}
	canonical := packages.Identity{Kind: "formula", Name: "sdl2-compat"}
	if got := snapshot.Packages[canonical].CatalogState; got != "outdated" {
		t.Fatalf("canonical renamed prescription identity catalog state=%q", got)
	}

	tapped := packages.Identity{Kind: "formula", Name: "getsentry/xcodebuildmcp/xcodebuildmcp"}
	short := packages.Identity{Kind: "formula", Name: "xcodebuildmcp"}
	if got := snapshot.Packages[tapped].CatalogState; got != "outdated" {
		t.Fatalf("tap-qualified prescription identity catalog state=%q", got)
	}
	if got := snapshot.Packages[short].CatalogState; got != "outdated" {
		t.Fatalf("rack name catalog state=%q", got)
	}
	if !reflect.DeepEqual(snapshot.Packages[tapped].Versions, snapshot.Packages[short].Versions) {
		t.Fatalf("tap projection versions differ: %v vs %v", snapshot.Packages[tapped].Versions, snapshot.Packages[short].Versions)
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

func TestSnapshotLeavesOrphanRackEntriesPresentWithUnavailableCatalog(t *testing.T) {
	original := executableCandidates
	executableCandidates = []string{"/bin/sh"}
	t.Cleanup(func() { executableCandidates = original })

	runner := &fakeRunner{outputs: map[string][]byte{
		"list --formula --versions":            []byte("agent-swift 1.0.0\nmutagen 0.20.0\n"),
		"list --cask --versions":               []byte(""),
		"info --json=v2 --installed --formula": []byte(`{"formulae":[],"casks":[]}`),
		"outdated --formula --json=v2":         []byte(`{"formulae":[],"casks":[]}`),
		"info --json=v2 --installed --cask":    []byte(`{"formulae":[],"casks":[]}`),
		"outdated --cask --json=v2":            []byte(`{"formulae":[],"casks":[]}`),
	}}

	adapter := &Adapter{Runner: runner}
	snapshot, err := adapter.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"agent-swift", "mutagen"} {
		identity := packages.Identity{Kind: "formula", Name: name}
		item, ok := snapshot.Packages[identity]
		if !ok {
			t.Fatalf("%s missing from snapshot", name)
		}
		if item.CatalogState != "unavailable" {
			t.Fatalf("%s catalog state=%q want unavailable", name, item.CatalogState)
		}
	}
}

func TestReconcileCatalogIdentityRejectsAliasCollision(t *testing.T) {
	observed := map[packages.Identity]packages.Observed{
		{Kind: "formula", Name: "foo"}: {Identity: packages.Identity{Kind: "formula", Name: "foo"}, Versions: []string{"1.0.0"}, CatalogState: "unavailable"},
	}
	output := []byte(`{
		"formulae":[
			{"name":"one","full_name":"one","aliases":["foo"],"oldnames":[],"installed":[{"version":"1.0.0"}]},
			{"name":"two","full_name":"two","aliases":["foo"],"oldnames":[],"installed":[{"version":"1.0.0"}]}
		],
		"casks":[]
	}`)
	if _, _, err := reconcileCatalogIdentity(output, "formula", observed); err == nil {
		t.Fatal("accepted ambiguous alias collision")
	}
}

func TestApplyOutdatedRejectsUnknownOrDuplicateIdentity(t *testing.T) {
	listIdentity := packages.Identity{Kind: "formula", Name: "git"}
	observed := map[packages.Identity]packages.Observed{
		listIdentity: {Identity: listIdentity, Versions: []string{"2.55.0"}, CatalogState: "unavailable"},
	}
	canonicalToList := map[string]packages.Identity{"git": listIdentity}
	for _, output := range [][]byte{
		[]byte(`{"formulae":[{"name":"missing"}],"casks":[]}`),
		[]byte(`{"formulae":[{"name":"git"},{"name":"git"}],"casks":[]}`),
		[]byte(`not-json`),
	} {
		copyObserved := map[packages.Identity]packages.Observed{}
		for identity, item := range observed {
			copyObserved[identity] = item
		}
		if err := applyOutdated(output, "formula", copyObserved, canonicalToList, nil); err == nil {
			t.Fatalf("accepted malformed outdated output %q", output)
		}
	}
}

func TestParseInfoInstalledRejectsNullMissingOrCrossKindArrays(t *testing.T) {
	for _, output := range [][]byte{
		[]byte(`{"formulae":null,"casks":[]}`),
		[]byte(`{"casks":[]}`),
		[]byte(`{"formulae":[],"casks":[{"token":"iterm2","full_token":"iterm2","old_tokens":[],"installed":"3.6.11"}]}`),
		[]byte(`{"formulae":[{"name":"git","full_name":"git","aliases":[],"oldnames":[],"installed":[{"version":"2.55.0"}]}],"casks":[]}{"trailing":true}`),
	} {
		if _, err := parseInfoInstalled(output, "formula"); err == nil {
			t.Fatalf("accepted malformed info output %q", output)
		}
	}
}

func TestSnapshotRejectsInconsistentInstalledVersions(t *testing.T) {
	original := executableCandidates
	executableCandidates = []string{"/bin/sh"}
	t.Cleanup(func() { executableCandidates = original })

	runner := &fakeRunner{outputs: map[string][]byte{
		"list --formula --versions": []byte("sdl2 9.9.9\n"),
		"list --cask --versions":    []byte(""),
		"info --json=v2 --installed --formula": []byte(`{
			"formulae":[{"name":"sdl2-compat","full_name":"sdl2-compat","aliases":["sdl2"],"oldnames":[],"installed":[{"version":"2.32.10"}]}],
			"casks":[]
		}`),
	}}
	adapter := &Adapter{Runner: runner}
	if _, err := adapter.Snapshot(); err == nil {
		t.Fatal("accepted inconsistent list and catalog versions")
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
