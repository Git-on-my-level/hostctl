package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/schema"
)

// starterExampleParams are the fixed host facts the committed examples under
// docs/examples/storage-starter are rendered from. storage init renders the
// same document from this host's facts, so a change to the starter that is
// not mirrored in the examples fails TestStarterExamplesMatchRenderer.
func starterExampleParams(goos string) StarterParams {
	reviewed := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	if goos == "darwin" {
		return StarterParams{
			GOOS:           "darwin",
			HostID:         "darwin:00000000-0000-0000-0000-000000000000",
			Home:           "/Users/example",
			CacheHome:      "/Users/example/Library/Caches",
			DerivedData:    "/Users/example/Library/Developer/Xcode/DerivedData",
			NPMHome:        "/Users/example/.npm",
			WorktreeRoots:  []string{"/Users/example/code"},
			ClaimsDocument: "/Users/example/Library/Application Support/hostctl/claims/hostctl-claims.json",
			ReviewedAt:     reviewed,
		}
	}
	return StarterParams{
		GOOS:           "linux",
		HostID:         "linux:00000000000000000000000000000000",
		Home:           "/home/example",
		CacheHome:      "/home/example/.cache",
		NPMHome:        "/home/example/.npm",
		WorktreeRoots:  []string{"/home/example/code"},
		ClaimsDocument: "/home/example/.local/state/hostctl/claims/hostctl-claims.json",
		ReviewedAt:     reviewed,
	}
}

func starterExamplePath(goos string) string {
	return filepath.Join("..", "..", "docs", "examples", "storage-starter", goos, "storage", "ephemeral.json")
}

// TestStarterExamplesMatchRenderer binds the committed examples to the
// renderer byte for byte. Regenerate them with
// HOSTCTL_UPDATE_STARTER_EXAMPLES=1 go test ./internal/config -run TestStarterExamplesMatchRenderer
// and review the diff: it is a change to what every new host starts with.
func TestStarterExamplesMatchRenderer(t *testing.T) {
	for _, goos := range []string{"darwin", "linux"} {
		t.Run(goos, func(t *testing.T) {
			rendered, err := RenderStarter(starterExampleParams(goos))
			if err != nil {
				t.Fatalf("render: %v", err)
			}
			path := starterExamplePath(goos)
			if os.Getenv("HOSTCTL_UPDATE_STARTER_EXAMPLES") == "1" {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, rendered, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			committed, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read committed example: %v", err)
			}
			if !bytes.Equal(committed, rendered) {
				t.Fatalf("%s differs from what storage init renders; regenerate with HOSTCTL_UPDATE_STARTER_EXAMPLES=1 and review the diff", path)
			}
		})
	}
}

// TestStarterExamplesLintClean runs config lint's own reader over each
// committed example root, so the published example is a valid host root and
// not merely a valid JSON object.
func TestStarterExamplesLintClean(t *testing.T) {
	now := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	for _, goos := range []string{"darwin", "linux"} {
		root := filepath.Dir(filepath.Dir(starterExamplePath(goos)))
		report := Lint(root, now)
		if len(report.Diagnostics) != 0 {
			t.Fatalf("%s: lint diagnostics: %+v", goos, report.Diagnostics)
		}
		if report.Expired || len(report.Warnings) != 0 {
			t.Fatalf("%s: unexpected lint warnings: %+v", goos, report.Warnings)
		}
	}
}

// TestStarterIsReviewOnlyAndConservative pins the properties the starter is
// published for: nothing in it can be reclaimed without a person, nothing is
// scheduled, and every class honours the protect marker.
func TestStarterIsReviewOnlyAndConservative(t *testing.T) {
	for _, goos := range []string{"darwin", "linux"} {
		rendered, err := RenderStarter(starterExampleParams(goos))
		if err != nil {
			t.Fatalf("%s: render: %v", goos, err)
		}
		storage, diagnostics := decodeStorage(rendered)
		if len(diagnostics) != 0 {
			t.Fatalf("%s: decode: %+v", goos, diagnostics)
		}
		if storage.Supervisor != nil {
			t.Fatalf("%s: the starter must not schedule cleanup", goos)
		}
		params := starterExampleParams(goos)
		publisher := storage.ClaimsPublisher
		if publisher == nil || publisher.Document != params.ClaimsDocument || strings.Join(publisher.CoverageRoots, "\n") != strings.Join(params.WorktreeRoots, "\n") {
			t.Fatalf("%s: claims publisher=%+v; the starter publishes claims over exactly the worktree roots", goos, publisher)
		}
		want := map[string]bool{"worktree-build-output": true, "linked-worktrees": true, "tool-caches": true, "xcode-derived-data": goos == "darwin"}
		for name, class := range storage.Classes {
			if !want[name] {
				t.Errorf("%s: unexpected class %s", goos, name)
			}
			if class.Eligibility != "review" {
				t.Errorf("%s: class %s eligibility=%s; the starter never auto-reclaims", goos, name, class.Eligibility)
			}
			if class.Age.Source != "recursive" {
				t.Errorf("%s: class %s age source=%s; the starter's idleness claim walks content mtimes", goos, name, class.Age.Source)
			}
			if len(class.ProtectMarkers) != 1 || class.ProtectMarkers[0] != StarterProtectMarker {
				t.Errorf("%s: class %s protect markers=%v", goos, name, class.ProtectMarkers)
			}
			if class.Coverage.AllowNoMatches == nil || class.Coverage.AllowNoMatches.ExpiresAt != storage.ValidUntil {
				t.Errorf("%s: class %s no-match exception must expire with the prescription", goos, name)
			}
			if class.Judgment != nil || len(class.DisposableMarkers) != 0 {
				t.Errorf("%s: class %s widens admission beyond the shipped gates", goos, name)
			}
			worktreeClass := class.Handler == "worktree_reclaim" || class.Handler == "worktree_artifacts"
			claimed := class.ActiveClaim != nil && class.ActiveClaim.AuthorityID == ProcessClaimsAuthorityID && class.ActiveClaim.Document == publisher.Document
			if worktreeClass != claimed || (!worktreeClass && class.ActiveClaim != nil) {
				t.Errorf("%s: class %s active_claim=%+v; exactly the worktree classes read the built-in publisher", goos, name, class.ActiveClaim)
			}
			if class.Destroy != nil && (class.Destroy.Salvage != "" || class.Destroy.IgnoredDisposal != "" || class.Destroy.IgnoredCopiesOf != "" || len(class.Destroy.IgnorableUntracked) != 0) {
				t.Errorf("%s: class %s opts into a narrowed veto", goos, name)
			}
		}
		for name, required := range want {
			if _, ok := storage.Classes[name]; required && !ok {
				t.Errorf("%s: missing class %s", goos, name)
			}
		}
		if got := storage.Classes["linked-worktrees"]; got.VcsSynced == nil || got.VcsSynced.MergedWork != nil {
			t.Errorf("%s: linked worktrees must require plain containment in origin's refs", goos)
		}
		reviewed, _ := time.Parse(time.RFC3339, storage.ReviewedAt)
		valid, _ := time.Parse(time.RFC3339, storage.ValidUntil)
		if valid.Sub(reviewed) != StarterValidity {
			t.Errorf("%s: validity window %s", goos, valid.Sub(reviewed))
		}
	}
}

// TestStarterAgreesWithBundledSchema holds the starter to the bundled
// storage-config schema as well as to the Go validator.
func TestStarterAgreesWithBundledSchema(t *testing.T) {
	validator, err := schema.NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	for _, goos := range []string{"darwin", "linux"} {
		rendered, err := RenderStarter(starterExampleParams(goos))
		if err != nil {
			t.Fatalf("%s: render: %v", goos, err)
		}
		var generic any
		if err := json.Unmarshal(rendered, &generic); err != nil {
			t.Fatal(err)
		}
		if violations := validator.ValidateJSON(storageConfigSchemaID, rendered); len(violations) != 0 {
			t.Fatalf("%s: schema violations: %v", goos, violations)
		}
	}
}

func TestStarterRefusesOverlappingRoots(t *testing.T) {
	params := starterExampleParams("darwin")
	// A worktree root inside Xcode's DerivedData overlaps the all-children
	// DerivedData class; the validator refuses that and the starter must
	// surface it rather than return a document runtime loading rejects.
	params.WorktreeRoots = []string{"/Users/example/Library/Developer/Xcode/DerivedData/project"}
	_, err := RenderStarter(params)
	var invalid *StarterInvalidError
	if !errors.As(err, &invalid) || len(invalid.Diagnostics) == 0 || invalid.Diagnostics[0].Code != "config_cross_class_root_overlap" {
		t.Fatalf("overlapping roots: err=%v", err)
	}
}

func TestStarterRefusesIncompleteParams(t *testing.T) {
	for name, mutate := range map[string]func(*StarterParams){
		"no roots":      func(p *StarterParams) { p.WorktreeRoots = nil },
		"no host":       func(p *StarterParams) { p.HostID = "" },
		"relative root": func(p *StarterParams) { p.WorktreeRoots = []string{"code"} },
		"unclean root":  func(p *StarterParams) { p.WorktreeRoots = []string{"/home/example/code/"} },
		"unknown os":    func(p *StarterParams) { p.GOOS = "windows" },
	} {
		params := starterExampleParams("linux")
		mutate(&params)
		if _, err := RenderStarter(params); err == nil {
			t.Errorf("%s: rendered without error", name)
		}
	}
}
