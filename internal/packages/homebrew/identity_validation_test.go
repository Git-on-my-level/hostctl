package homebrew

import (
	"strings"
	"testing"

	"github.com/Git-on-my-level/hostctl/internal/packages"
)

func TestNativeCaskOutdatedUsesNameAndKeepsOneAuthorityIdentity(t *testing.T) {
	original := executableCandidates
	executableCandidates = []string{"/bin/sh"}
	t.Cleanup(func() { executableCandidates = original })
	runner := &fakeRunner{outputs: map[string][]byte{
		"list --formula --versions":            {},
		"list --cask --versions":               []byte("example-app 1.2,345\n"),
		"info --json=v2 --installed --formula": []byte("{\"formulae\":[],\"casks\":[ \n ]}"),
		"outdated --formula --json=v2":         []byte(`{"formulae":[],"casks":[]}`),
		"info --json=v2 --installed --cask":    []byte(`{"formulae":[],"casks":[{"token":"example-app","full_token":"owner/apps/example-app","old_tokens":[],"installed":"1.2,345"}]}`),
		"outdated --cask --json=v2":            []byte(`{"formulae":[],"casks":[{"name":"example-app","installed_versions":["1.2,345"],"current_version":"1.3,400"}]}`),
	}}
	snapshot, err := (&Adapter{Runner: runner}).Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"example-app", "owner/apps/example-app"} {
		if got := snapshot.Packages[packages.Identity{Kind: "cask", Name: name}].CatalogState; got != "outdated" {
			t.Fatalf("%s state=%s", name, got)
		}
	}
	if got := snapshot.AuthorityCount(); got != 1 {
		t.Fatalf("lookup alias inflated native population: %d", got)
	}
}

func TestIncompleteOutdatedCannotPromoteCatalogCurrency(t *testing.T) {
	for _, kind := range []string{"formula", "cask", "unknown"} {
		for _, input := range []string{
			`{}`, `null`, `{"formulae":[]}`, `{"casks":[]}`,
			`{"formulae":null,"casks":[]}`, `{"formulae":[],"casks":null}`,
			`{"formulae":[],"casks":{}}`, `{"formulae":[],"casks":[]} {}`,
		} {
			if err := applyOutdated([]byte(input), kind, nil, nil, nil); err == nil {
				t.Fatalf("accepted kind=%s input=%s", kind, input)
			}
		}
	}
	if err := applyOutdated([]byte(`{"formulae":[],"casks":[]}`), "unknown", nil, nil, nil); err == nil {
		t.Fatal("unknown kind accepted")
	}
}

func TestCatalogVersionAndPopulationChangesRefuse(t *testing.T) {
	identity := packages.Identity{Kind: "formula", Name: "tool"}
	for _, input := range []string{
		`{"formulae":[{"name":"tool","full_name":"tool","installed":[{"version":"1"},{"version":""}]}],"casks":[]}`,
		`{"formulae":[{"name":"tool","full_name":"tool","installed":[{"version":"1"},{"version":"1"}]}],"casks":[]}`,
		`{"formulae":[{"name":"tool","installed":[{"version":"1"}]}],"casks":[]}`,
		`{"formulae":[{"name":"new-install","full_name":"new-install","installed":[{"version":"1"}]}],"casks":[]}`,
	} {
		observed := map[packages.Identity]packages.Observed{
			identity: {Identity: identity, Versions: []string{"1"}, CatalogState: "unavailable"},
		}
		if _, _, err := reconcileCatalogIdentity([]byte(input), "formula", observed); err == nil {
			t.Fatalf("accepted inconsistent catalog: %s", input)
		}
	}
}

func TestCatalogInfoOutputBoundRefuses(t *testing.T) {
	original := executableCandidates
	executableCandidates = []string{"/bin/sh"}
	t.Cleanup(func() { executableCandidates = original })
	runner := &fakeRunner{outputs: map[string][]byte{
		"list --formula --versions":            {},
		"list --cask --versions":               {},
		"info --json=v2 --installed --formula": []byte(strings.Repeat(" ", packages.MaxOutputBytes+1)),
	}}
	if _, err := (&Adapter{Runner: runner}).Snapshot(); err == nil {
		t.Fatal("accepted oversized catalog identity document")
	}
}
