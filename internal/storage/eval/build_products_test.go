package eval

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
)

type buildProduct struct {
	name, artifact, proof string
	proofIsDir            bool
	sentinel              config.Sentinel
}

func buildProducts() []buildProduct {
	bundle := func(name string) config.Sentinel {
		return config.Sentinel{Type: "parent_has_dir", ParentDirsByCandidate: map[string]config.ParentDirs{name: {AnyOf: []string{"*.xcodeproj", "*.xcworkspace"}}}}
	}
	manifest := func(name, file string) config.Sentinel {
		return config.Sentinel{Type: "parent_has_file", ParentFilesByCandidate: map[string]config.ParentFiles{name: {AllOf: []string{file}}}}
	}
	return []buildProduct{
		{"xcode symroot", "build", "App.xcodeproj", true, bundle("build")},
		{"derived data", "DerivedData", "App.xcodeproj", true, bundle("DerivedData")},
		{"swiftpm", ".build", "Package.swift", false, manifest(".build", "Package.swift")},
		{"go build cache", ".gocache", "go.mod", false, manifest(".gocache", "go.mod")},
	}
}

func buildProductFixture(t *testing.T, product buildProduct) (config.Class, string, string, time.Time) {
	t.Helper()
	root := t.TempDir()
	worktree := filepath.Join(root, "worktree")
	initGitWorktree(t, worktree, product.artifact+"/\n")
	parent := filepath.Join(worktree, "project")
	target := filepath.Join(parent, product.artifact)
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "product"), []byte("built"), 0o600); err != nil {
		t.Fatal(err)
	}
	proof := filepath.Join(parent, product.proof)
	if product.proofIsDir {
		if err := os.Mkdir(proof, 0o755); err != nil {
			t.Fatal(err)
		}
		proof = filepath.Join(proof, "project.pbxproj")
	}
	if err := os.WriteFile(proof, []byte("//\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(t, worktree, "add", "project")
	runGit(t, worktree, "commit", "-qm", "project")
	now := time.Now().Add(time.Second)
	class := xcodeProductClass(root)
	class.HandlerParameters.Discovery.ArtifactNames = []string{product.artifact}
	class.Sentinels["project"] = product.sentinel
	class.ActiveClaim = &config.ActiveClaim{AuthorityID: "claims", Document: filepath.Join(t.TempDir(), "claims.json")}
	writeJudgmentClaims(t, class.ActiveClaim.Document, root, now, "")
	return class, worktree, target, now
}

// Every product shape is admitted only while nothing says it is in use, unique,
// or unproved. Each refusal is checked at planning and again at the apply-time
// recheck, on the same path, with nothing else changed.
func TestBuildProductsInsideWorktreesAreKeptUnlessEveryGateHolds(t *testing.T) {
	refusals := []struct {
		name, reason string
		change       func(t *testing.T, product buildProduct, class *config.Class, worktree, target string, now time.Time)
	}{
		{"claimed worktree", "active_claim:", func(t *testing.T, _ buildProduct, class *config.Class, worktree, _ string, now time.Time) {
			writeJudgmentClaims(t, class.ActiveClaim.Document, filepath.Dir(worktree), now, worktree)
		}},
		{"claims authority absent", "active_claim:", func(t *testing.T, _ buildProduct, class *config.Class, _, _ string, _ time.Time) {
			if err := os.Remove(class.ActiveClaim.Document); err != nil {
				t.Fatal(err)
			}
		}},
		{"tracked source inside", "tracked paths present", func(t *testing.T, _ buildProduct, class *config.Class, worktree, target string, _ time.Time) {
			// Git stops calling the directory ignored once it tracks a file in
			// it, so put the tracked gate first to see its own refusal.
			class.RequireSentinels = []string{"untracked", "ignored", "project"}
			source := filepath.Join(target, "keep.txt")
			if err := os.WriteFile(source, []byte("source"), 0o600); err != nil {
				t.Fatal(err)
			}
			runGit(t, worktree, "add", "-f", source)
		}},
		{"untracked source re-included", "not ignored", func(t *testing.T, product buildProduct, _ *config.Class, worktree, target string, _ time.Time) {
			rules := product.artifact + "/*\n!" + product.artifact + "/keep.txt\n"
			if err := os.WriteFile(filepath.Join(worktree, ".gitignore"), []byte("project/"+strings.ReplaceAll(rules, "\n!", "\n!project/")), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(target, "keep.txt"), []byte("unsaved source"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"project proof missing", "sentinel_failed:project", func(t *testing.T, product buildProduct, _ *config.Class, _, target string, _ time.Time) {
			if err := os.RemoveAll(filepath.Join(filepath.Dir(target), product.proof)); err != nil {
				t.Fatal(err)
			}
		}},
		{"recently built", "age_below_minimum", func(_ *testing.T, _ buildProduct, class *config.Class, _, _ string, _ time.Time) {
			class.Age.MinAgeHours = 24
		}},
		{"protected", "protect_marker:DISK_SPACE_KEEP", func(t *testing.T, _ buildProduct, class *config.Class, _, target string, _ time.Time) {
			class.ProtectMarkers = []string{"DISK_SPACE_KEEP"}
			if err := os.WriteFile(filepath.Join(target, "DISK_SPACE_KEEP"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, product := range buildProducts() {
		t.Run(product.name, func(t *testing.T) {
			class, _, target, now := buildProductFixture(t, product)
			if report := Evaluate("products", class, now); report.EligibleCandidates != 1 || report.Candidates[0].Path != target {
				t.Fatalf("proved product was not found: %+v", report.Withheld)
			}
			if recheck := RecheckCandidate(target, class, now); !recheck.Passed {
				t.Fatalf("recheck refused a proved product: %+v", recheck)
			}
			for _, refusal := range refusals {
				t.Run(refusal.name, func(t *testing.T) {
					class, worktree, target, now := buildProductFixture(t, product)
					refusal.change(t, product, &class, worktree, target, now)
					report := Evaluate("products", class, now)
					var reasons []string
					for _, held := range append(append([]Candidate{}, report.Withheld...), report.Retained...) {
						reasons = append(reasons, held.Reason)
					}
					if report.EligibleCandidates != 0 || !hasReasonContaining(reasons, refusal.reason) {
						t.Fatalf("eligible=%d reasons=%v want %q", report.EligibleCandidates, reasons, refusal.reason)
					}
					if recheck := RecheckCandidate(target, class, now); recheck.Passed || !strings.Contains(recheck.Reason, refusal.reason) {
						t.Fatalf("recheck=%+v want %q", recheck, refusal.reason)
					}
				})
			}
		})
	}
}
