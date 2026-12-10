package config

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hostctl/internal/schema"
)

// The committed examples under docs/examples/storage-unattended are the
// starter after its owner opts in to unattended cleanup. They are derived from
// RenderStarter by unattendedFromStarter, so a change to the starter that is
// not mirrored here fails TestUnattendedExamplesMatchStarterOptIn, and the
// opt-in itself is pinned by TestUnattendedExampleOptIn.

func unattendedExamplePath(goos string) string {
	return filepath.Join("..", "..", "docs", "examples", "storage-unattended", goos, "storage", "ephemeral.json")
}

// unattendedClaimsDocument is where the example publishes the built-in
// observer's claims: a per-account state directory outside every class root.
func unattendedClaimsDocument(params StarterParams) string {
	if params.GOOS == "darwin" {
		return filepath.Join(params.Home, "Library", "Application Support", "hostctl", "claims", "hostctl-claims.json")
	}
	return filepath.Join(params.Home, ".local", "state", "hostctl", "claims", "hostctl-claims.json")
}

// unattendedAuto is the closed set of starter classes the example moves to
// auto. The README in docs/examples/storage-unattended gives the reason for
// each; a class added to the starter stays on review until someone decides.
// Whole linked worktrees stay on review: the built-in observer is the only
// claims authority the example has, and it cannot see a paused session.
var unattendedAuto = map[string]bool{
	"worktree-build-output": true,
	"tool-caches":           true,
	"xcode-derived-data":    true,
}

// unattendedClaimed are the classes whose candidates live in worktrees an
// agent may be using, and so read the built-in publisher's claims.
var unattendedClaimed = map[string]bool{
	"worktree-build-output": true,
	"linked-worktrees":      true,
}

// unattendedFromStarter applies the owner's opt-in to a rendered starter: the
// built-in claims publisher over the worktree roots, active_claim on the
// worktree classes, auto eligibility for the classes in unattendedAuto, and a
// daily schedule on a host with no previous scheduler. It changes nothing else.
func unattendedFromStarter(t *testing.T, params StarterParams) []byte {
	t.Helper()
	rendered, err := RenderStarter(params)
	if err != nil {
		t.Fatalf("render starter: %v", err)
	}
	storage, diagnostics := decodeStorage(rendered)
	if len(diagnostics) != 0 {
		t.Fatalf("decode starter: %+v", diagnostics)
	}
	document := unattendedClaimsDocument(params)
	storage.ClaimsPublisher = &ClaimsPublisher{Document: document, CoverageRoots: append([]string(nil), params.WorktreeRoots...)}
	storage.Supervisor = &Supervisor{Schedule: Schedule{Hour: 4, Minute: 15}}
	for name, class := range storage.Classes {
		if unattendedClaimed[name] {
			class.ActiveClaim = &ActiveClaim{AuthorityID: ProcessClaimsAuthorityID, Document: document}
		}
		if unattendedAuto[name] {
			class.Eligibility = "auto"
			suffix := " Reclaimed unattended."
			if unattendedClaimed[name] {
				suffix = " Reclaimed unattended while no observed process works inside it."
			}
			class.Description = strings.TrimSuffix(class.Description, " Review only.") + suffix
		}
		storage.Classes[name] = class
	}
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(storage); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

// TestUnattendedExamplesMatchStarterOptIn binds the committed examples to the
// starter plus the opt-in, byte for byte. Regenerate them with
// HOSTCTL_UPDATE_STARTER_EXAMPLES=1 go test ./internal/config -run 'Test(Starter|Unattended)ExamplesMatch'
// and review the diff.
func TestUnattendedExamplesMatchStarterOptIn(t *testing.T) {
	for _, goos := range []string{"darwin", "linux"} {
		t.Run(goos, func(t *testing.T) {
			want := unattendedFromStarter(t, starterExampleParams(goos))
			path := unattendedExamplePath(goos)
			if os.Getenv("HOSTCTL_UPDATE_STARTER_EXAMPLES") == "1" {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, want, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			committed, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read committed example: %v", err)
			}
			if !bytes.Equal(committed, want) {
				t.Fatalf("%s differs from the starter with the unattended opt-in applied; regenerate with HOSTCTL_UPDATE_STARTER_EXAMPLES=1 and review the diff", path)
			}
		})
	}
}

// TestUnattendedExamplesLintClean runs config lint's reader over each committed
// example root and holds it to the bundled schema, so the example is a valid
// host root that both validators accept.
func TestUnattendedExamplesLintClean(t *testing.T) {
	validator, err := schema.NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	for _, goos := range []string{"darwin", "linux"} {
		path := unattendedExamplePath(goos)
		report := Lint(filepath.Dir(filepath.Dir(path)), now)
		if len(report.Diagnostics) != 0 {
			t.Fatalf("%s: lint diagnostics: %+v", goos, report.Diagnostics)
		}
		if report.Expired || len(report.Warnings) != 0 {
			t.Fatalf("%s: unexpected lint warnings: %+v", goos, report.Warnings)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if violations := validator.ValidateJSON(storageConfigSchemaID, data); len(violations) != 0 {
			t.Fatalf("%s: schema violations: %v", goos, violations)
		}
	}
}

// TestUnattendedExampleOptIn pins what the opt-in is: a schedule with no
// previous scheduler, the built-in publisher covering exactly the worktree
// roots, every worktree class reading it, and the protect marker, coverage
// exceptions and narrowed-veto absence of the starter kept unchanged.
func TestUnattendedExampleOptIn(t *testing.T) {
	for _, goos := range []string{"darwin", "linux"} {
		params := starterExampleParams(goos)
		data, err := os.ReadFile(unattendedExamplePath(goos))
		if err != nil {
			t.Fatal(err)
		}
		storage, diagnostics := decodeStorage(data)
		if len(diagnostics) != 0 {
			t.Fatalf("%s: decode: %+v", goos, diagnostics)
		}
		if storage.Supervisor == nil || storage.Supervisor.PreviousAuthority != (PreviousAuthority{}) {
			t.Fatalf("%s: supervisor=%+v; the example schedules a host with no previous scheduler", goos, storage.Supervisor)
		}
		publisher := storage.ClaimsPublisher
		if publisher == nil || strings.Join(publisher.CoverageRoots, "\n") != strings.Join(params.WorktreeRoots, "\n") {
			t.Fatalf("%s: claims publisher=%+v; it must cover exactly the worktree roots", goos, publisher)
		}
		for name, class := range storage.Classes {
			wantEligibility := "review"
			if unattendedAuto[name] {
				wantEligibility = "auto"
			}
			if class.Eligibility != wantEligibility {
				t.Errorf("%s: class %s eligibility=%s, want %s", goos, name, class.Eligibility, wantEligibility)
			}
			worktreeClass := class.Handler == "worktree_reclaim" || class.Handler == "worktree_artifacts"
			if worktreeClass != unattendedClaimed[name] {
				t.Errorf("%s: class %s handler %s disagrees with the claimed set", goos, name, class.Handler)
			}
			if worktreeClass && (class.ActiveClaim == nil || class.ActiveClaim.AuthorityID != ProcessClaimsAuthorityID || class.ActiveClaim.Document != publisher.Document) {
				t.Errorf("%s: worktree class %s must read the built-in publisher: %+v", goos, name, class.ActiveClaim)
			}
			if len(class.ProtectMarkers) != 1 || class.ProtectMarkers[0] != StarterProtectMarker {
				t.Errorf("%s: class %s protect markers=%v", goos, name, class.ProtectMarkers)
			}
			if class.Judgment != nil || len(class.DisposableMarkers) != 0 {
				t.Errorf("%s: class %s widens admission beyond the starter's gates", goos, name)
			}
			if strings.Contains(class.Description, "Review only") != (class.Eligibility == "review") {
				t.Errorf("%s: class %s description disagrees with its eligibility: %q", goos, name, class.Description)
			}
		}
	}
}
