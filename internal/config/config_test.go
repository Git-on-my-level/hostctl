package config

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/configsource"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	packageconfig "github.com/Git-on-my-level/hostctl/internal/packages/config"
	serviceconfig "github.com/Git-on-my-level/hostctl/internal/services/config"
	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
)

func TestResolveWithManagedSelectsHostAndPreservesExplicitOverride(t *testing.T) {
	now := time.Date(2026, 8, 19, 12, 0, 0, 0, time.UTC)
	live := "darwin:LIVE"
	base := t.TempDir()
	paths := configsource.Paths{Base: filepath.Join(base, "source"), Checkout: filepath.Join(base, "source", "checkout"), State: filepath.Join(base, "source", "state.json")}
	hostRoot := filepath.Join(paths.Checkout, "hosts", "named-host")
	writeConfig(t, hostRoot, configJSON(live, now.Add(-time.Hour), now.Add(time.Hour), ""))
	initGit(t, paths.Checkout)
	gitRun(t, paths.Checkout, "remote", "add", "origin", "example.invalid/repo")
	commit := gitValue(t, paths.Checkout, "rev-parse", "HEAD")
	gitRun(t, paths.Checkout, "update-ref", "refs/remotes/origin/hostctl-reviewed", commit)
	if err := configsource.WriteState(paths, configsource.State{SchemaVersion: configsource.StateSchemaVersion, Remote: "example.invalid/repo", Ref: "main", AppliedCommit: commit, AppliedAt: now.Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	source, status := ResolveWithManagedClass("", &live, now, paths, "storage")
	if source.Identity.State != "ready" || source.Identity.Commit == nil || *source.Identity.Commit != commit || source.Identity.Clean == nil || !*source.Identity.Clean || status.PrescriptionPath == nil {
		t.Fatalf("managed source=%+v status=%+v", source.Identity, status)
	}

	missing := "darwin:MISSING"
	source, _ = ResolveWithManagedClass("", &missing, now, paths, "storage")
	if source.Identity.State != "host_mismatch" || len(source.Identity.Diagnostics) != 1 || source.Identity.Diagnostics[0].Code != "config_host_not_enrolled" || !strings.Contains(source.Identity.Diagnostics[0].Message, missing) {
		t.Fatalf("missing source=%+v", source.Identity)
	}

	explicit := filepath.Join(base, "explicit")
	writeConfig(t, explicit, configJSON(live, now.Add(-time.Hour), now.Add(time.Hour), ""))
	initGit(t, explicit)
	want, err := filepath.EvalSymlinks(explicit)
	if err != nil {
		t.Fatal(err)
	}
	source, _ = ResolveWithManagedClass(explicit, &live, now, paths, "storage")
	if source.Identity.Source == nil || *source.Identity.Source != want || source.Identity.State != "ready" {
		t.Fatalf("explicit did not win: %+v want %s", source.Identity, want)
	}
}

func TestResolveWithManagedRejectsCleanUnappliedCommit(t *testing.T) {
	now := time.Date(2026, 8, 19, 12, 0, 0, 0, time.UTC)
	live := "linux:LIVE"
	base := t.TempDir()
	paths := configsource.Paths{Base: filepath.Join(base, "source"), Checkout: filepath.Join(base, "source", "checkout"), State: filepath.Join(base, "source", "state.json")}
	hostRoot := filepath.Join(paths.Checkout, "hosts", "linux")
	writeConfig(t, hostRoot, configJSON(live, now.Add(-time.Hour), now.Add(time.Hour), ""))
	initGit(t, paths.Checkout)
	gitRun(t, paths.Checkout, "remote", "add", "origin", "example.invalid/repo")
	applied := gitValue(t, paths.Checkout, "rev-parse", "HEAD")
	gitRun(t, paths.Checkout, "update-ref", "refs/remotes/origin/hostctl-reviewed", applied)
	if err := configsource.WriteState(paths, configsource.State{SchemaVersion: configsource.StateSchemaVersion, Remote: "example.invalid/repo", Ref: "main", AppliedCommit: applied, AppliedAt: now.Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(paths.Checkout, "README.md"), []byte("clean local commit"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, paths.Checkout, "add", ".")
	gitRun(t, paths.Checkout, "-c", "user.name=hostctl-test", "-c", "user.email=hostctl@example.invalid", "commit", "-qm", "unapplied")
	source, status := ResolveWithManagedClass("", &live, now, paths, "storage")
	if status.CheckoutClean == nil || !*status.CheckoutClean || status.State != "unapplied_checkout" || source.Identity.State != "malformed" || source.Identity.Diagnostics[0].Code != "config_source_unapplied_checkout" {
		t.Fatalf("source=%+v status=%+v", source.Identity, status)
	}
}

func TestResolveWithManagedTreatsMalformedStateAsConfigured(t *testing.T) {
	base := t.TempDir()
	paths := configsource.Paths{Base: filepath.Join(base, "source"), Checkout: filepath.Join(base, "source", "checkout"), State: filepath.Join(base, "source", "state.json")}
	if err := os.MkdirAll(paths.Base, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.State, []byte(`{"schema_version":"broken"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	live := "darwin:LIVE"
	source, status := ResolveWithManagedClass("", &live, time.Now(), paths, "storage")
	if !status.Configured || status.State != "malformed" || source.Identity.State != "malformed" || source.Identity.Diagnostics[0].Code != "config_source_state_invalid" {
		t.Fatalf("source=%+v status=%+v", source.Identity, status)
	}
}

func TestManagedClassResolutionUsesOnlyItsClassDocument(t *testing.T) {
	now := time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC)
	live := "linux:CLASS-MATRIX"
	tests := []struct {
		name     string
		class    string
		relative string
		content  string
	}{
		{name: "services-only", class: "services", relative: "services/services.json", content: servicesIdentityJSON(live, now)},
		{name: "packages-only", class: "packages", relative: "packages/packages.json", content: packagesIdentityJSON(live, now)},
		{name: "storage-only", class: "storage", relative: "storage/ephemeral.json", content: configJSON(live, now.Add(-time.Hour), now.Add(time.Hour), "")},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			paths, hostRoot := managedClassSource(t, test.relative, test.content, now)
			canonicalHostRoot, err := filepath.EvalSymlinks(hostRoot)
			if err != nil {
				t.Fatal(err)
			}
			before := snapshot(t, paths.Checkout)

			source, status := ResolveWithManagedClass("", &live, now, paths, test.class)
			if status.State != "ready" || status.PrescriptionPath == nil || *status.PrescriptionPath != filepath.Join(hostRoot, test.relative) {
				t.Fatalf("status=%+v want selected %s", status, filepath.Join(hostRoot, test.relative))
			}
			if source.Identity.State != "ready" || source.Identity.Source == nil || *source.Identity.Source != canonicalHostRoot {
				t.Fatalf("source=%+v want ready host root %s", source.Identity, canonicalHostRoot)
			}
			if test.class == "storage" {
				if source.Storage == nil {
					t.Fatalf("storage source omitted typed storage document: %+v", source)
				}
			} else if source.Storage != nil {
				t.Fatalf("non-storage source borrowed storage document: %+v", source)
			}
			switch test.class {
			case "services":
				_, path, err := serviceconfig.Load(*source.Identity.Source, &live, now)
				if err != nil || path != filepath.Join(canonicalHostRoot, test.relative) {
					t.Fatalf("services loader path=%s err=%v", path, err)
				}
			case "packages":
				_, path, err := packageconfig.Load(*source.Identity.Source, &live, now)
				if err != nil || path != filepath.Join(canonicalHostRoot, test.relative) {
					t.Fatalf("packages loader path=%s err=%v", path, err)
				}
			}

			for _, missingClass := range []string{"services", "packages"} {
				if missingClass == test.class {
					continue
				}
				missing, _ := ResolveWithManagedClass("", &live, now, paths, missingClass)
				if missing.Identity.State != "ready" || missing.Identity.Source == nil || *missing.Identity.Source != canonicalHostRoot || missing.Storage != nil {
					t.Fatalf("missing %s borrowed or failed source: %+v", missingClass, missing)
				}
				switch missingClass {
				case "services":
					_, _, err := serviceconfig.Load(*missing.Identity.Source, &live, now)
					var configErr *serviceconfig.Error
					if !errors.As(err, &configErr) || configErr.Code != "services_config_missing" {
						t.Fatalf("missing services loader error=%v", err)
					}
				case "packages":
					_, _, err := packageconfig.Load(*missing.Identity.Source, &live, now)
					var configErr *packageconfig.Error
					if !errors.As(err, &configErr) || configErr.Code != "packages_config_missing" {
						t.Fatalf("missing packages loader error=%v", err)
					}
				}
			}

			if after := snapshot(t, paths.Checkout); before != after {
				t.Fatalf("managed class source check mutated checkout\nbefore=%s\nafter=%s", before, after)
			}
		})
	}
}

func TestConfigSourceStatesAndAllowedFields(t *testing.T) {
	now := time.Date(2026, 8, 18, 12, 0, 0, 0, time.UTC)
	live := "darwin:LIVE"
	tests := []struct {
		name, state string
		prepare     func(*testing.T, string) string
	}{
		{"ready", "ready", func(t *testing.T, root string) string {
			writeConfig(t, root, configJSON(live, now.Add(-time.Hour), now.Add(time.Hour), ""))
			initGit(t, root)
			return root
		}},
		{"absent", "absent", func(t *testing.T, root string) string { return filepath.Join(root, "missing") }},
		{"malformed", "malformed", func(t *testing.T, root string) string {
			writeConfig(t, root, configJSON(live, now.Add(-time.Hour), now.Add(time.Hour), `,"unknown":true`))
			return root
		}},
		{"host_mismatch", "host_mismatch", func(t *testing.T, root string) string {
			writeConfig(t, root, configJSON("darwin:OTHER", now.Add(-time.Hour), now.Add(time.Hour), ""))
			initGit(t, root)
			return root
		}},
		{"dirty", "dirty", func(t *testing.T, root string) string {
			writeConfig(t, root, configJSON(live, now.Add(-time.Hour), now.Add(time.Hour), ""))
			initGit(t, root)
			if err := os.WriteFile(filepath.Join(root, "dirty"), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			return root
		}},
		{"stale", "stale", func(t *testing.T, root string) string {
			writeConfig(t, root, configJSON(live, now.Add(-2*time.Hour), now.Add(-time.Hour), ""))
			initGit(t, root)
			return root
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			path := test.prepare(t, root)
			before := snapshot(t, root)
			source := Resolve(path, &live, now)
			if source.Identity.State != test.state {
				t.Fatalf("state=%s want=%s", source.Identity.State, test.state)
			}
			if after := snapshot(t, root); before != after {
				t.Fatalf("config probe mutated source\nbefore=%s\nafter=%s", before, after)
			}
			assertAllowedFields(t, source.Identity, test.state)
		})
	}
}

func TestYAMLConfigAndDuplicateKeys(t *testing.T) {
	now := time.Date(2026, 8, 18, 12, 0, 0, 0, time.UTC)
	live := "darwin:LIVE"
	root := t.TempDir()
	yaml := fmt.Sprintf(`schema_version: "2.0"
host_id: %s
reviewed_at: %s
valid_until: %s
headroom:
  warn_free_gib: 300
  critical_free_gib: 150
  protected_reserve_gib: 150
  growth_warn_gib_per_hour: 100
plans:
  max_age_minutes: 30
automatic:
  max_items: 500
  max_bytes_gib: 200
classes:
  cache:
    eligibility: auto
    handler: bounded_tree
    handler_parameters:
      discovery:
        mode: bounded
      sub_actions: []
    roots:
      - path: /tmp/cache
        max_depth: 5
        all_children: false
        exclude_names: []
    name_globs: []
    protect_markers: []
    disposable_markers: []
    sentinels: {}
    require_sentinels: []
    age:
      source: self
      min_age_hours: 24
      exclude_globs: []
    exact_pins: []
    coverage:
      min_discovered_items: 1
      min_matched_items: 1
    description: cache
`, live, now.Add(-time.Hour).Format(time.RFC3339), now.Add(time.Hour).Format(time.RFC3339))
	writeConfig(t, root, yaml)
	if got := Resolve(root, &live, now).Identity.State; got != "ready" {
		t.Fatalf("YAML state=%s", got)
	}
	duplicate := strings.Replace(yaml, "  warn_free_gib: 300", "  warn_free_gib: 300\n  warn_free_gib: 301", 1)
	writeConfig(t, root, duplicate)
	if got := Resolve(root, &live, now).Identity.State; got != "malformed" {
		t.Fatalf("duplicate-key state=%s", got)
	}
	v1 := strings.Replace(yaml, "schema_version: \"2.0\"\n", "", 1)
	writeConfig(t, root, v1)
	if got := Resolve(root, &live, now).Identity.State; got != "malformed" {
		t.Fatalf("unversioned v1-shaped state=%s", got)
	}
}

func TestHostAMalformedFixtureReportsEveryMatchedFloor(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "host-a-malformed.json"))
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	writeConfig(t, root, string(data))
	live := "darwin:584C39C3-B791-5F16-BA64-6DA142294194"
	source := Resolve(root, &live, time.Date(2026, 8, 19, 12, 0, 0, 0, time.UTC))
	if source.Identity.State != "malformed" {
		t.Fatalf("state=%s diagnostics=%+v", source.Identity.State, source.Identity.Diagnostics)
	}
	wantPaths := []string{
		"/classes/dev-bundles/coverage/min_matched_items",
		"/classes/scratch-tmp/coverage/min_matched_items",
		"/classes/worktree-artifacts/coverage/min_matched_items",
	}
	seenFloor := map[string]bool{}
	for _, got := range source.Identity.Diagnostics {
		if got.Code == "config_matched_floor_invalid" {
			seenFloor[got.Path] = got.Value == 0
		}
	}
	for _, wantPath := range wantPaths {
		if !seenFloor[wantPath] {
			t.Fatalf("missing floor diagnostic at %s: %+v", wantPath, source.Identity.Diagnostics)
		}
	}
}

func TestUnmappedArtifactNamesAreRejected(t *testing.T) {
	s := Storage{SchemaVersion: "2.0", HostID: "darwin:LIVE"}
	s.Plans.MaxAgeMinutes = 1
	s.Automatic.MaxItems = 1
	s.Classes = map[string]Class{
		"artifacts": {
			Eligibility: "auto",
			Handler:     "worktree_artifacts",
			HandlerParameters: HandlerParameters{Discovery: Discovery{
				Mode: "staged_worktrees", WorktreeMarker: ".git", WorktreeMaxDepth: 1,
				ArtifactNames: []string{".build", "build", "Pods"}, ArtifactMaxDepth: 1, PruneAtArtifactMatch: true,
			}},
			Roots:            []Root{{Path: "/tmp/worktrees", MaxDepth: 1}},
			Age:              AgePolicy{Source: "self"},
			RequireSentinels: []string{"manifest"},
			Sentinels: map[string]Sentinel{
				"manifest": {Type: "parent_has_file", ParentFilesByCandidate: map[string]ParentFiles{
					".build": {AllOf: []string{"Package.swift"}},
				}},
			},
			Coverage: Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1},
		},
	}
	diagnostics := validateStorage(&s)
	want := map[string]any{
		"/classes/artifacts/handler_parameters/discovery/artifact_names/1": "build",
		"/classes/artifacts/handler_parameters/discovery/artifact_names/2": "Pods",
	}
	seen := map[string]contract.ConfigDiagnostic{}
	for _, item := range diagnostics {
		if item.Code == "config_artifact_sentinel_unmapped" {
			seen[item.Path] = item
		}
	}
	if len(seen) != len(want) {
		t.Fatalf("unmapped diagnostics=%+v", diagnostics)
	}
	for path, value := range want {
		item, ok := seen[path]
		if !ok {
			t.Fatalf("missing unmapped diagnostic at %s: %+v", path, diagnostics)
		}
		if item.Value != value {
			t.Fatalf("diagnostic at %s value=%v want=%v", path, item.Value, value)
		}
	}
}

func TestEnclosingUnmappedArtifactNamesAreRejected(t *testing.T) {
	s := Storage{SchemaVersion: StorageSchemaVersion, HostID: "darwin:LIVE"}
	s.Plans.MaxAgeMinutes = 1
	s.Automatic.MaxItems = 1
	s.Classes = map[string]Class{
		"compiler-output": {
			Eligibility: "auto",
			Handler:     "worktree_artifacts",
			HandlerParameters: HandlerParameters{Discovery: Discovery{
				Mode: "staged_worktrees", WorktreeMarker: ".git", WorktreeMaxDepth: 1,
				ArtifactNames: []string{"debug", "release"}, ArtifactMaxDepth: 8, PruneAtArtifactMatch: true,
			}},
			Roots:            []Root{{Path: "/tmp/worktrees", MaxDepth: 1}},
			Age:              AgePolicy{Source: "self"},
			RequireSentinels: []string{"enclosing"},
			Sentinels: map[string]Sentinel{
				"enclosing": {Type: "enclosing_container_has_file", ContainerNames: []string{".build"}, ParentFilesByCandidate: map[string]ParentFiles{
					"debug": {AllOf: []string{"Package.swift"}},
				}},
			},
			Coverage: Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1},
		},
	}
	diagnostics := validateStorage(&s)
	found := false
	for _, item := range diagnostics {
		if item.Code == "config_artifact_sentinel_unmapped" && item.Path == "/classes/compiler-output/handler_parameters/discovery/artifact_names/1" && item.Value == "release" {
			found = true
		}
	}
	if !found {
		t.Fatalf("unmapped enclosing artifact was accepted: %+v", diagnostics)
	}
}

func TestEnclosingContainerOverlapIsRejected(t *testing.T) {
	s := Storage{SchemaVersion: StorageSchemaVersion, HostID: "darwin:LIVE"}
	s.Plans.MaxAgeMinutes = 1
	s.Automatic.MaxItems = 1
	s.Classes = map[string]Class{
		"compiler-output": {
			Eligibility: "auto",
			Handler:     "worktree_artifacts",
			HandlerParameters: HandlerParameters{Discovery: Discovery{
				Mode: "staged_worktrees", WorktreeMarker: ".git", WorktreeMaxDepth: 1,
				ArtifactNames: []string{".build", "debug"}, ArtifactMaxDepth: 8, PruneAtArtifactMatch: true,
			}},
			Roots:            []Root{{Path: "/tmp/worktrees", MaxDepth: 1}},
			Age:              AgePolicy{Source: "self"},
			RequireSentinels: []string{"enclosing"},
			Sentinels: map[string]Sentinel{
				"enclosing": {Type: "enclosing_container_has_file", ContainerNames: []string{".build"}, ParentFilesByCandidate: map[string]ParentFiles{
					".build": {AllOf: []string{"Package.swift"}},
					"debug":  {AllOf: []string{"Package.swift"}},
				}},
			},
			Coverage: Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1},
		},
	}
	diagnostics := validateStorage(&s)
	found := false
	for _, item := range diagnostics {
		if item.Code == "config_artifact_container_overlap" && item.Value == ".build" {
			found = true
		}
	}
	if !found {
		t.Fatalf("container/artifact overlap was accepted: %+v", diagnostics)
	}
}

func TestParentHasFileRejectsContainerNames(t *testing.T) {
	s := Storage{SchemaVersion: StorageSchemaVersion, HostID: "darwin:LIVE"}
	s.Plans.MaxAgeMinutes = 1
	s.Automatic.MaxItems = 1
	s.Classes = map[string]Class{
		"artifacts": {
			Eligibility: "auto",
			Handler:     "worktree_artifacts",
			HandlerParameters: HandlerParameters{Discovery: Discovery{
				Mode: "staged_worktrees", WorktreeMarker: ".git", WorktreeMaxDepth: 1,
				ArtifactNames: []string{".build"}, ArtifactMaxDepth: 1, PruneAtArtifactMatch: true,
			}},
			Roots:            []Root{{Path: "/tmp/worktrees", MaxDepth: 1}},
			Age:              AgePolicy{Source: "self"},
			RequireSentinels: []string{"manifest"},
			Sentinels: map[string]Sentinel{
				"manifest": {Type: "parent_has_file", ContainerNames: []string{".build"}, ParentFilesByCandidate: map[string]ParentFiles{
					".build": {AllOf: []string{"Package.swift"}},
				}},
			},
			Coverage: Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1},
		},
	}
	diagnostics := validateStorage(&s)
	found := false
	for _, item := range diagnostics {
		if item.Code == "config_value_invalid" && strings.Contains(item.Message, "container_names") {
			found = true
		}
	}
	if !found {
		t.Fatalf("parent_has_file with container_names was accepted: %+v", diagnostics)
	}
}

func TestValidationReportsCompoundClassFailuresWithLocations(t *testing.T) {
	s := Storage{SchemaVersion: "2.0", HostID: "darwin:LIVE"}
	s.Plans.MaxAgeMinutes = 1
	s.Automatic.MaxItems = 1
	s.Classes = map[string]Class{
		"broken": {
			Eligibility: "sometimes",
			Handler:     "mystery",
			Roots:       []Root{{Path: "relative/../root", MaxDepth: -1}},
			Age:         AgePolicy{Source: "future", MinAgeHours: -1},
			Coverage:    Coverage{MinDiscoveredItems: -1, MinMatchedItems: -1},
		},
	}
	diagnostics := validateStorage(&s)
	want := map[string]any{
		"/classes/broken/eligibility":                   "sometimes",
		"/classes/broken/handler":                       "mystery",
		"/classes/broken/age/source":                    "future",
		"/classes/broken/age/min_age_hours":             float64(-1),
		"/classes/broken/coverage/min_discovered_items": -1,
		"/classes/broken/coverage/min_matched_items":    -1,
		"/classes/broken/roots/0/path":                  "relative/../root",
		"/classes/broken/roots/0/max_depth":             -1,
	}
	seen := map[string]contract.ConfigDiagnostic{}
	for _, item := range diagnostics {
		seen[item.Path] = item
	}
	for path, value := range want {
		item, ok := seen[path]
		if !ok {
			t.Errorf("missing diagnostic at %s: %+v", path, diagnostics)
			continue
		}
		if fmt.Sprint(item.Value) != fmt.Sprint(value) {
			t.Errorf("diagnostic at %s value=%v want=%v", path, item.Value, value)
		}
	}
}

func TestRootsProvablyOverlapUsesPathComponentsAndStatableReach(t *testing.T) {
	tests := []struct {
		name        string
		left, right Root
		leftClass   Class
		rightClass  Class
		want        bool
	}{
		{name: "identical", left: Root{Path: "/var/tmp", MaxDepth: 0}, right: Root{Path: "/var/tmp", MaxDepth: 0}, want: true},
		{name: "reachable ancestor", left: Root{Path: "/var/tmp", MaxDepth: 2, AllChildren: true}, right: Root{Path: "/var/tmp/hostctl/logs", MaxDepth: 1}, want: true},
		{name: "depth cannot reach", left: Root{Path: "/var/tmp", MaxDepth: 1, AllChildren: true}, right: Root{Path: "/var/tmp/hostctl/logs", MaxDepth: 1}},
		{name: "selection not statable", left: Root{Path: "/var/tmp", MaxDepth: 2}, right: Root{Path: "/var/tmp/hostctl/logs", MaxDepth: 1}},
		{name: "excluded component", left: Root{Path: "/var/tmp", MaxDepth: 2, AllChildren: true, ExcludeNames: []string{"hostctl"}}, right: Root{Path: "/var/tmp/hostctl/logs", MaxDepth: 1}},
		{name: "excluded glob component", left: Root{Path: "/var/tmp", MaxDepth: 2, AllChildren: true, ExcludeGlobs: []string{"hostctl*"}}, right: Root{Path: "/var/tmp/hostctl-x/logs", MaxDepth: 1}},
		{name: "string prefix siblings", left: Root{Path: "/var/tmp", MaxDepth: 5, AllChildren: true}, right: Root{Path: "/var/tmpfoo", MaxDepth: 5, AllChildren: true}},
		{
			name:       "exclude globs cover other name globs",
			left:       Root{Path: "/var/tmp/scratch", MaxDepth: 1, AllChildren: true, ExcludeGlobs: []string{"*-suffix"}},
			right:      Root{Path: "/var/tmp/scratch", MaxDepth: 5, AllChildren: false},
			rightClass: Class{NameGlobs: []string{"*-suffix"}},
		},
		{
			name:       "exclude globs do not cover a different name glob",
			left:       Root{Path: "/var/tmp/scratch", MaxDepth: 1, AllChildren: true, ExcludeGlobs: []string{"*-suffix"}},
			right:      Root{Path: "/var/tmp/scratch", MaxDepth: 5, AllChildren: false},
			rightClass: Class{NameGlobs: []string{"*-other"}},
			want:       true,
		},
		{
			name:  "unbounded other class is not covered by a narrow exclude glob",
			left:  Root{Path: "/var/tmp/scratch", MaxDepth: 1, AllChildren: true, ExcludeGlobs: []string{"*-suffix"}},
			right: Root{Path: "/var/tmp/scratch", MaxDepth: 1, AllChildren: true},
			want:  true,
		},
		{
			name:  "star exclude glob covers unbounded selection",
			left:  Root{Path: "/var/tmp/scratch", MaxDepth: 1, AllChildren: true, ExcludeGlobs: []string{"*"}},
			right: Root{Path: "/var/tmp/scratch", MaxDepth: 1, AllChildren: true},
		},
		{
			name:       "disposable markers make selection unprovable",
			left:       Root{Path: "/var/tmp/scratch", MaxDepth: 1, AllChildren: true, ExcludeGlobs: []string{"*-suffix"}},
			right:      Root{Path: "/var/tmp/scratch", MaxDepth: 5, AllChildren: false},
			rightClass: Class{NameGlobs: []string{"*-suffix"}, DisposableMarkers: []string{".trash"}},
			want:       true,
		},
		{
			name:       "exclude globs and markers together cover glob-or-marker selection",
			left:       Root{Path: "/var/tmp/scratch", MaxDepth: 1, AllChildren: true, ExcludeGlobs: []string{"*-suffix"}, ExcludeMarkers: []string{".trash"}},
			right:      Root{Path: "/var/tmp/scratch", MaxDepth: 5, AllChildren: false},
			rightClass: Class{NameGlobs: []string{"*-suffix"}, DisposableMarkers: []string{".trash"}},
		},
		{
			name:       "exclude markers without covering name globs still overlap",
			left:       Root{Path: "/var/tmp/scratch", MaxDepth: 1, AllChildren: true, ExcludeMarkers: []string{".trash"}},
			right:      Root{Path: "/var/tmp/scratch", MaxDepth: 5, AllChildren: false},
			rightClass: Class{NameGlobs: []string{"*-suffix"}, DisposableMarkers: []string{".trash"}},
			want:       true,
		},
		{
			name:       "exclude markers cover marker-only selection",
			left:       Root{Path: "/var/tmp/scratch", MaxDepth: 1, AllChildren: true, ExcludeMarkers: []string{".trash"}},
			right:      Root{Path: "/var/tmp/scratch", MaxDepth: 5, AllChildren: false},
			rightClass: Class{DisposableMarkers: []string{".trash"}},
		},
		{
			name:       "exclude markers that miss a selected marker still overlap",
			left:       Root{Path: "/var/tmp/scratch", MaxDepth: 1, AllChildren: true, ExcludeGlobs: []string{"*-suffix"}, ExcludeMarkers: []string{".other"}},
			right:      Root{Path: "/var/tmp/scratch", MaxDepth: 5, AllChildren: false},
			rightClass: Class{NameGlobs: []string{"*-suffix"}, DisposableMarkers: []string{".trash"}},
			want:       true,
		},
		{
			name:       "complementary entry types still overlap",
			left:       Root{Path: "/var/tmp/scratch", MaxDepth: 1, AllChildren: true},
			right:      Root{Path: "/var/tmp/scratch", MaxDepth: 1, AllChildren: true},
			leftClass:  Class{EntryTypes: []string{"file"}},
			rightClass: Class{EntryTypes: []string{"directory"}},
			want:       true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := rootsProvablyOverlap(test.left, test.leftClass, test.right, test.rightClass); got != test.want {
				t.Fatalf("rootsProvablyOverlap(%+v, %+v)=%v want=%v", test.left, test.right, got, test.want)
			}
		})
	}
}

func TestExcludeGlobsResolveMotivatingCrossClassOverlap(t *testing.T) {
	labelled := Class{
		Eligibility: "auto", Handler: "bounded_tree",
		HandlerParameters: HandlerParameters{Discovery: Discovery{Mode: "bounded"}},
		Roots:             []Root{{Path: "/var/tmp/scratch", MaxDepth: 5, AllChildren: false, ExcludeNames: []string{}}},
		NameGlobs:         []string{"*-suffix"},
		Age:               AgePolicy{Source: "self"},
		Coverage:          Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1},
		Description:       "labelled",
	}
	unlabelled := Class{
		Eligibility: "review", Handler: "bounded_tree",
		HandlerParameters: HandlerParameters{Discovery: Discovery{Mode: "bounded"}},
		Roots:             []Root{{Path: "/var/tmp/scratch", MaxDepth: 1, AllChildren: true, ExcludeNames: []string{}}},
		Age:               AgePolicy{Source: "self"},
		Coverage:          Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1},
		Description:       "unlabelled",
	}
	s := Storage{SchemaVersion: StorageSchemaVersion, HostID: "darwin:LIVE"}
	s.Plans.MaxAgeMinutes = 1
	s.Automatic.MaxItems = 1
	s.Classes = map[string]Class{"labelled-trash": labelled, "scratch-unlabelled": unlabelled}
	diagnostics := validateStorage(&s)
	if !hasDiagnosticCode(diagnostics, "config_cross_class_root_overlap") {
		t.Fatalf("without exclude_globs want overlap, got %s", formatDiagnostics(diagnostics))
	}

	unlabelled.Roots[0].ExcludeGlobs = []string{"*-suffix"}
	s.Classes["scratch-unlabelled"] = unlabelled
	diagnostics = validateStorage(&s)
	if hasDiagnosticCode(diagnostics, "config_cross_class_root_overlap") {
		t.Fatalf("with covering exclude_globs still overlapping: %s", formatDiagnostics(diagnostics))
	}
}

func TestExcludeMarkersResolveMotivatingCrossClassOverlap(t *testing.T) {
	labelled := Class{
		Eligibility: "auto", Handler: "bounded_tree",
		HandlerParameters: HandlerParameters{Discovery: Discovery{Mode: "bounded"}},
		Roots:             []Root{{Path: "/var/tmp/scratch", MaxDepth: 5, AllChildren: false, ExcludeNames: []string{}}},
		NameGlobs:         []string{"*-suffix"},
		DisposableMarkers: []string{".trash"},
		Age:               AgePolicy{Source: "self"},
		Coverage:          Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1},
		Description:       "labelled",
	}
	unlabelled := Class{
		Eligibility: "review", Handler: "bounded_tree",
		HandlerParameters: HandlerParameters{Discovery: Discovery{Mode: "bounded"}},
		Roots:             []Root{{Path: "/var/tmp/scratch", MaxDepth: 1, AllChildren: true, ExcludeNames: []string{}}},
		Age:               AgePolicy{Source: "self"},
		Coverage:          Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1},
		Description:       "unlabelled",
	}
	s := Storage{SchemaVersion: StorageSchemaVersion, HostID: "darwin:LIVE"}
	s.Plans.MaxAgeMinutes = 1
	s.Automatic.MaxItems = 1
	s.Classes = map[string]Class{"labelled-trash": labelled, "scratch-unlabelled": unlabelled}
	diagnostics := validateStorage(&s)
	if !hasDiagnosticCode(diagnostics, "config_cross_class_root_overlap") {
		t.Fatalf("without exclusions want overlap, got %s", formatDiagnostics(diagnostics))
	}

	unlabelled.Roots[0].ExcludeGlobs = []string{"*-suffix"}
	s.Classes["scratch-unlabelled"] = unlabelled
	diagnostics = validateStorage(&s)
	if !hasDiagnosticCode(diagnostics, "config_cross_class_root_overlap") {
		t.Fatalf("exclude_globs alone want overlap (marker selection remains), got %s", formatDiagnostics(diagnostics))
	}

	unlabelled.Roots[0].ExcludeMarkers = []string{".trash"}
	s.Classes["scratch-unlabelled"] = unlabelled
	diagnostics = validateStorage(&s)
	if hasDiagnosticCode(diagnostics, "config_cross_class_root_overlap") {
		t.Fatalf("with covering exclude_globs and exclude_markers still overlapping: %s", formatDiagnostics(diagnostics))
	}
}

func TestInvalidExcludeMarkerFailsValidation(t *testing.T) {
	s := Storage{SchemaVersion: StorageSchemaVersion, HostID: "darwin:LIVE"}
	s.Plans.MaxAgeMinutes = 1
	s.Automatic.MaxItems = 1
	s.Classes = map[string]Class{
		"scratch": {
			Eligibility: "auto", Handler: "bounded_tree",
			HandlerParameters: HandlerParameters{Discovery: Discovery{Mode: "bounded"}},
			Roots:             []Root{{Path: "/var/tmp/scratch", MaxDepth: 1, AllChildren: true, ExcludeMarkers: []string{""}}},
			Age:               AgePolicy{Source: "self"},
			Coverage:          Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1},
			Description:       "scratch",
		},
	}
	diagnostics := validateStorage(&s)
	if !hasDiagnosticCode(diagnostics, "config_name_invalid") {
		t.Fatalf("diagnostics=%s", formatDiagnostics(diagnostics))
	}
	found := false
	for _, item := range diagnostics {
		if item.Code == "config_name_invalid" && item.Path == "/classes/scratch/roots/0/exclude_markers/0" {
			found = true
			if item.Value != "" {
				t.Fatalf("value=%v", item.Value)
			}
		}
	}
	if !found {
		t.Fatal("missing config_name_invalid diagnostic for empty exclude_marker")
	}
}

func TestInvalidMinSizeBytesFailsValidation(t *testing.T) {
	s := Storage{SchemaVersion: StorageSchemaVersion, HostID: "darwin:LIVE"}
	s.Plans.MaxAgeMinutes = 1
	s.Automatic.MaxItems = 1
	s.Classes = map[string]Class{
		"logs": {
			Eligibility: "auto", Handler: "bounded_tree",
			HandlerParameters: HandlerParameters{Discovery: Discovery{Mode: "bounded"}},
			Roots:             []Root{{Path: "/var/tmp/logs", MaxDepth: 1, AllChildren: true}},
			MinSizeBytes:      -1,
			Age:               AgePolicy{Source: "self"},
			Coverage:          Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1},
			Description:       "logs",
		},
	}
	diagnostics := validateStorage(&s)
	if !hasDiagnosticCode(diagnostics, "config_value_out_of_range") {
		t.Fatalf("diagnostics=%s", formatDiagnostics(diagnostics))
	}
	found := false
	for _, item := range diagnostics {
		if item.Code == "config_value_out_of_range" && item.Path == "/classes/logs/min_size_bytes" {
			found = true
			if fmt.Sprint(item.Value) != "-1" {
				t.Fatalf("value=%v", item.Value)
			}
		}
	}
	if !found {
		t.Fatal("missing config_value_out_of_range diagnostic for negative min_size_bytes")
	}
}

func TestInvalidEntryTypesFailValidation(t *testing.T) {
	s := Storage{SchemaVersion: StorageSchemaVersion, HostID: "darwin:LIVE"}
	s.Plans.MaxAgeMinutes = 1
	s.Automatic.MaxItems = 1
	base := Class{
		Eligibility: "auto", Handler: "bounded_tree",
		HandlerParameters: HandlerParameters{Discovery: Discovery{Mode: "bounded"}},
		Roots:             []Root{{Path: "/var/tmp/logs", MaxDepth: 1, AllChildren: true}},
		Age:               AgePolicy{Source: "self"},
		Coverage:          Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1},
		Description:       "logs",
	}

	s.Classes = map[string]Class{"logs": base}
	s.Classes["logs"] = func() Class { c := base; c.EntryTypes = []string{"socket"}; return c }()
	diagnostics := validateStorage(&s)
	if !hasDiagnosticCode(diagnostics, "config_entry_type_invalid") {
		t.Fatalf("unknown type diagnostics=%s", formatDiagnostics(diagnostics))
	}
	found := false
	for _, item := range diagnostics {
		if item.Code == "config_entry_type_invalid" && item.Path == "/classes/logs/entry_types/0" {
			found = true
			if item.Value != "socket" {
				t.Fatalf("value=%v", item.Value)
			}
		}
	}
	if !found {
		t.Fatal("missing config_entry_type_invalid diagnostic for unknown entry type")
	}

	s.Classes["logs"] = func() Class { c := base; c.EntryTypes = []string{}; return c }()
	diagnostics = validateStorage(&s)
	if !hasDiagnosticCode(diagnostics, "config_value_required") {
		t.Fatalf("empty list diagnostics=%s", formatDiagnostics(diagnostics))
	}
	found = false
	for _, item := range diagnostics {
		if item.Code == "config_value_required" && item.Path == "/classes/logs/entry_types" {
			found = true
		}
	}
	if !found {
		t.Fatal("missing config_value_required diagnostic for empty entry_types")
	}

	s.Classes["logs"] = func() Class { c := base; c.EntryTypes = []string{"file", "file"}; return c }()
	diagnostics = validateStorage(&s)
	if !hasDiagnosticCode(diagnostics, "config_value_invalid") {
		t.Fatalf("duplicate diagnostics=%s", formatDiagnostics(diagnostics))
	}
}

func TestInvalidExcludeGlobFailsValidation(t *testing.T) {
	s := Storage{SchemaVersion: StorageSchemaVersion, HostID: "darwin:LIVE"}
	s.Plans.MaxAgeMinutes = 1
	s.Automatic.MaxItems = 1
	s.Classes = map[string]Class{
		"scratch": {
			Eligibility: "auto", Handler: "bounded_tree",
			HandlerParameters: HandlerParameters{Discovery: Discovery{Mode: "bounded"}},
			Roots:             []Root{{Path: "/var/tmp/scratch", MaxDepth: 1, AllChildren: true, ExcludeGlobs: []string{"["}}},
			Age:               AgePolicy{Source: "self"},
			Coverage:          Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1},
			Description:       "scratch",
		},
	}
	diagnostics := validateStorage(&s)
	if !hasDiagnosticCode(diagnostics, "config_glob_invalid") {
		t.Fatalf("diagnostics=%s", formatDiagnostics(diagnostics))
	}
	found := false
	for _, item := range diagnostics {
		if item.Code == "config_glob_invalid" {
			found = true
			if item.Path != "/classes/scratch/roots/0/exclude_globs/0" {
				t.Fatalf("path=%q", item.Path)
			}
			if item.Value != "[" {
				t.Fatalf("value=%v", item.Value)
			}
		}
	}
	if !found {
		t.Fatal("missing config_glob_invalid diagnostic")
	}
}

func TestDecodeReportsAllTypeErrorsWithClassPaths(t *testing.T) {
	now := time.Date(2026, 8, 18, 12, 0, 0, 0, time.UTC)
	contents := configJSON("darwin:LIVE", now.Add(-time.Hour), now.Add(time.Hour), "")
	contents = strings.Replace(contents, `"eligibility":"auto"`, `"eligibility":7`, 1)
	contents = strings.Replace(contents, `"handler":"cache"`, `"handler":false`, 1)
	contents = strings.Replace(contents, `"path":"/tmp/cache"`, `"path":9`, 1)
	_, diagnostics := decodeStorage([]byte(contents))
	wantPaths := map[string]bool{
		"/classes/cache/eligibility":  false,
		"/classes/cache/handler":      false,
		"/classes/cache/roots/0/path": false,
	}
	for _, item := range diagnostics {
		if _, wanted := wantPaths[item.Path]; wanted {
			wantPaths[item.Path] = true
		}
	}
	for path, seen := range wantPaths {
		if !seen {
			t.Errorf("missing type diagnostic at %s: %+v", path, diagnostics)
		}
	}
}

func TestDuplicateJSONKeyReportsItsPointer(t *testing.T) {
	now := time.Date(2026, 8, 18, 12, 0, 0, 0, time.UTC)
	contents := configJSON("darwin:LIVE", now.Add(-time.Hour), now.Add(time.Hour), "")
	contents = strings.Replace(contents, `"min_discovered_items":1`, `"min_discovered_items":1,"min_discovered_items":2`, 1)
	_, diagnostics := decodeStorage([]byte(contents))
	if len(diagnostics) != 1 || diagnostics[0].Code != "config_json_invalid" || diagnostics[0].Path != "/classes/cache/coverage/min_discovered_items" {
		t.Fatalf("diagnostics=%+v", diagnostics)
	}
}

func TestValidationDiagnosticBoundIsExplicit(t *testing.T) {
	s := Storage{SchemaVersion: "2.0", HostID: "darwin:LIVE"}
	s.Plans.MaxAgeMinutes = 1
	s.Automatic.MaxItems = 1
	s.Classes = map[string]Class{}
	for i := 0; i < MaxDiagnostics+10; i++ {
		name := fmt.Sprintf("broken-%02d", i)
		s.Classes[name] = Class{Eligibility: "invalid", Handler: "invalid", Roots: []Root{{Path: "/tmp"}}, Age: AgePolicy{Source: "self"}, Coverage: Coverage{MinMatchedItems: 1}}
	}
	diagnostics := validateStorage(&s)
	if len(diagnostics) != MaxDiagnostics {
		t.Fatalf("diagnostic count=%d want=%d", len(diagnostics), MaxDiagnostics)
	}
	last := diagnostics[len(diagnostics)-1]
	if last.Code != "config_diagnostics_truncated" || !strings.Contains(last.Message, fmt.Sprint(MaxDiagnostics)) {
		t.Fatalf("truncation diagnostic=%+v", last)
	}
}

func assertAllowedFields(t *testing.T, c contract.Config, state string) {
	t.Helper()
	switch state {
	case "absent":
		if c.Digest != nil || c.HostID != nil || c.Commit != nil || c.Clean != nil || c.ReviewedAt != nil || c.ValidUntil != nil {
			t.Fatalf("absent leaked fields: %+v", c)
		}
	case "malformed":
		if c.HostID != nil || c.ReviewedAt != nil || c.ValidUntil != nil {
			t.Fatalf("malformed claimed parsed prescription: %+v", c)
		}
	default:
		if c.Source == nil || c.Digest == nil || c.HostID == nil || c.ReviewedAt == nil || c.ValidUntil == nil {
			t.Fatalf("%s omitted source identity: %+v", state, c)
		}
		if c.Clean == nil || c.Commit == nil {
			t.Fatalf("%s omitted Git identity: %+v", state, c)
		}
	}
	if c.RemoteFreshness != "unknown" {
		t.Fatalf("remote_freshness=%q", c.RemoteFreshness)
	}
	if c.Diagnostics == nil {
		t.Fatal("diagnostics must be an array, not null")
	}
	if state == "ready" || state == "absent" {
		if len(c.Diagnostics) != 0 {
			t.Fatalf("%s diagnostics=%+v", state, c.Diagnostics)
		}
	} else if len(c.Diagnostics) == 0 {
		t.Fatalf("%s omitted diagnostic", state)
	}
	for _, item := range c.Diagnostics {
		if item.Code == "" || item.Message == "" || item.Path == "" {
			t.Fatalf("%s emitted incomplete diagnostic: %+v", state, item)
		}
	}
}

func writeConfig(t *testing.T, root, contents string) {
	t.Helper()
	contents = strings.ReplaceAll(contents, `"handler":"cache"`, `"handler":"bounded_tree"`)
	if err := os.MkdirAll(filepath.Join(root, "storage"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "storage", "ephemeral.yaml"), []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
}

func managedClassSource(t *testing.T, relative, contents string, now time.Time) (configsource.Paths, string) {
	t.Helper()
	base := t.TempDir()
	paths := configsource.Paths{Base: filepath.Join(base, "source"), Checkout: filepath.Join(base, "source", "checkout"), State: filepath.Join(base, "source", "state.json")}
	hostRoot := filepath.Join(paths.Checkout, "hosts", "class-matrix")
	path := filepath.Join(hostRoot, relative)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	contents = strings.ReplaceAll(contents, `"handler":"cache"`, `"handler":"bounded_tree"`)
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
	initGit(t, paths.Checkout)
	gitRun(t, paths.Checkout, "remote", "add", "origin", "example.invalid/class-matrix")
	commit := gitValue(t, paths.Checkout, "rev-parse", "HEAD")
	gitRun(t, paths.Checkout, "update-ref", "refs/remotes/origin/hostctl-reviewed", commit)
	if err := configsource.WriteState(paths, configsource.State{SchemaVersion: configsource.StateSchemaVersion, Remote: "example.invalid/class-matrix", Ref: "main", AppliedCommit: commit, AppliedAt: now.Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	return paths, hostRoot
}

func servicesIdentityJSON(host string, now time.Time) string {
	return fmt.Sprintf(`{"schema_version":"1.0","host_id":%q,"reviewed_at":%q,"valid_until":%q,"manager":"launchd_user","references":{"fixture":{"authority":{"name":"com.example.fixture","kind":"agent"},"expect":"loaded","description":"fixture"}},"coverage":{"min_satisfied":1}}`, host, now.Add(-time.Hour).Format(time.RFC3339), now.Add(time.Hour).Format(time.RFC3339))
}

func packagesIdentityJSON(host string, now time.Time) string {
	return fmt.Sprintf(`{"schema_version":"1.0","host_id":%q,"reviewed_at":%q,"valid_until":%q,"manager":"homebrew","references":{"fixture":{"authority":{"name":"fixture","kind":"formula"},"expect":"present","description":"fixture"}},"coverage":{"min_present":1}}`, host, now.Add(-time.Hour).Format(time.RFC3339), now.Add(time.Hour).Format(time.RFC3339))
}

func configJSON(host string, reviewed, valid time.Time, extra string) string {
	return fmt.Sprintf(`{"schema_version":"2.0","host_id":%q,"reviewed_at":%q,"valid_until":%q,"headroom":{"warn_free_gib":300,"critical_free_gib":150,"protected_reserve_gib":150,"growth_warn_gib_per_hour":100},"plans":{"max_age_minutes":30},"automatic":{"max_items":500,"max_bytes_gib":200},"classes":{"cache":{"eligibility":"auto","handler":"cache","handler_parameters":{"discovery":{"mode":"bounded"},"sub_actions":[]},"roots":[{"path":"/tmp/cache","max_depth":5,"all_children":false,"exclude_names":[]}],"name_globs":[],"protect_markers":[],"disposable_markers":[],"sentinels":{},"require_sentinels":[],"age":{"source":"self","min_age_hours":24,"exclude_globs":[]},"exact_pins":[],"coverage":{"min_discovered_items":1,"min_matched_items":1},"description":"cache"}}%s}`, host, reviewed.Format(time.RFC3339), valid.Format(time.RFC3339), extra)
}
func initGit(t *testing.T, root string) {
	t.Helper()
	commands := [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=hostctl-test", "-c", "user.email=hostctl@example.invalid", "commit", "-qm", "fixture"}}
	for _, args := range commands {
		cmd := exec.Command(gittool.Path, append([]string{"-C", root, "-c", "gc.auto=0", "-c", "maintenance.auto=false"}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
}

func gitRun(t *testing.T, root string, args ...string) {
	t.Helper()
	cmd := exec.Command(gittool.Path, append([]string{"-C", root}, args...)...)
	// make test points HOME at an empty directory, so the global git identity is
	// absent. Commits made by these helpers need an identity from the environment.
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=hostctl test", "GIT_AUTHOR_EMAIL=test@invalid",
		"GIT_COMMITTER_NAME=hostctl test", "GIT_COMMITTER_EMAIL=test@invalid")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func gitValue(t *testing.T, root string, args ...string) string {
	t.Helper()
	cmd := exec.Command(gittool.Path, append([]string{"-C", root}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestAutoWorktreeReclaimRequiresActiveClaim(t *testing.T) {
	s := Storage{SchemaVersion: "2.3", HostID: "linux:LIVE"}
	s.Plans.MaxAgeMinutes = 1
	s.Automatic.MaxItems = 1
	s.Classes = map[string]Class{
		"trees": {
			Eligibility:       "auto",
			Handler:           "worktree_reclaim",
			HandlerParameters: HandlerParameters{Discovery: Discovery{Mode: "bounded"}, SubActions: []SubAction{}},
			Roots:             []Root{{Path: "/tmp/trees", MaxDepth: 1, AllChildren: true}},
			Age:               AgePolicy{Source: "self"},
			Coverage:          Coverage{MinDiscoveredItems: 0, AllowNoMatches: &NoMatchesException{Reason: "fixture", ExpiresAt: "2099-01-01T00:00:00Z"}},
		},
	}
	diagnostics := validateStorage(&s)
	found := false
	for _, item := range diagnostics {
		if item.Code == "config_auto_worktree_claim_required" && item.Path == "/classes/trees/active_claim" {
			found = true
		}
	}
	if !found {
		t.Fatalf("auto worktree_reclaim without claim was accepted: %+v", diagnostics)
	}
}

func TestWorktreeArtifactAndReclaimMayShareRoot(t *testing.T) {
	root := Root{Path: "/tmp/worktrees", MaxDepth: 2, AllChildren: false, ExcludeNames: []string{}}
	artifacts := Class{
		Eligibility: "auto", Handler: "worktree_artifacts",
		HandlerParameters: HandlerParameters{Discovery: Discovery{
			Mode: "staged_worktrees", WorktreeMarker: ".git", WorktreeMaxDepth: 2,
			ArtifactNames: []string{".build"}, ArtifactMaxDepth: 6, PruneAtArtifactMatch: true,
		}, SubActions: []SubAction{}},
		Roots:            []Root{root},
		Age:              AgePolicy{Source: "self"},
		Coverage:         Coverage{MinDiscoveredItems: 0, AllowNoMatches: &NoMatchesException{Reason: "fixture", ExpiresAt: "2099-01-01T00:00:00Z"}},
		Description:      "artifacts",
		ProtectMarkers:   []string{"DISK_SPACE_KEEP"},
		RequireSentinels: []string{},
	}
	reclaim := Class{
		Eligibility: "auto", Handler: "worktree_reclaim",
		Destroy:           &Destroy{Scope: "worktree"},
		VcsSynced:         &VcsSynced{Remote: "origin"},
		ActiveClaim:       &ActiveClaim{AuthorityID: "process-cwd", Document: "/tmp/claims.json"},
		HandlerParameters: HandlerParameters{Discovery: Discovery{Mode: "linked_worktrees", WorktreeMaxDepth: 2}, SubActions: []SubAction{}},
		Roots:             []Root{root},
		Age:               AgePolicy{Source: "self"},
		Coverage:          Coverage{MinDiscoveredItems: 0, AllowNoMatches: &NoMatchesException{Reason: "fixture", ExpiresAt: "2099-01-01T00:00:00Z"}},
		Description:       "reclaim",
		ProtectMarkers:    []string{"DISK_SPACE_KEEP"},
	}
	s := Storage{SchemaVersion: StorageSchemaVersion, HostID: "darwin:LIVE"}
	s.Plans.MaxAgeMinutes = 1
	s.Automatic.MaxItems = 1
	s.Classes = map[string]Class{"worktree-artifacts": artifacts, "worktrees": reclaim}
	diagnostics := validateStorage(&s)
	if hasDiagnosticCode(diagnostics, "config_cross_class_root_overlap") {
		t.Fatalf("complementary phases still overlap: %s", formatDiagnostics(diagnostics))
	}
	if len(diagnostics) != 0 {
		t.Fatalf("unexpected diagnostics: %s", formatDiagnostics(diagnostics))
	}
}

func TestStagedWorktreeArtifactPartitionResolvesOverlap(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(outer, inner *Class)
		overlap bool
	}{
		{name: "mutual exclude_names and required enclosing"},
		{
			name: "nested root bypasses ancestor exclusions",
			mutate: func(outer, inner *Class) {
				inner.Roots[0].Path = outer.Roots[0].Path + "/nested"
				outer.Roots[0].AllChildren = true
			},
			overlap: true,
		},
		{
			name:    "no exclusions",
			mutate:  func(outer, inner *Class) { outer.Roots[0].ExcludeNames = nil; inner.Roots[0].ExcludeNames = nil },
			overlap: true,
		},
		{
			name:    "missing container exclusion",
			mutate:  func(outer, _ *Class) { outer.Roots[0].ExcludeNames = nil },
			overlap: true,
		},
		{
			name:    "missing artifact exclusion",
			mutate:  func(_, inner *Class) { inner.Roots[0].ExcludeNames = []string{"checkouts"} },
			overlap: true,
		},
		{
			name: "non-required enclosing sentinel",
			mutate: func(_, inner *Class) {
				inner.RequireSentinels = []string{"ignored"}
				inner.Sentinels["ignored"] = Sentinel{Type: "git_ignored"}
			},
			overlap: true,
		},
		{
			name: "additional container name",
			mutate: func(_, inner *Class) {
				sentinel := inner.Sentinels["enclosing"]
				sentinel.ContainerNames = []string{".build", "DerivedData"}
				inner.Sentinels["enclosing"] = sentinel
			},
			overlap: true,
		},
		{
			name: "additional ordinary artifact name",
			mutate: func(outer, _ *Class) {
				outer.HandlerParameters.Discovery.ArtifactNames = []string{"node_modules", "target", "dist"}
				outer.Sentinels["manifest"] = Sentinel{Type: "parent_has_file", ParentFilesByCandidate: mappedParentFiles("node_modules", "target", "dist")}
			},
			overlap: true,
		},
		{
			name: "exclude_globs are not container names",
			mutate: func(outer, _ *Class) {
				outer.Roots[0].ExcludeNames = nil
				outer.Roots[0].ExcludeGlobs = []string{".build"}
			},
			overlap: true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			outer, inner := partitionedStagedArtifactClasses()
			if test.mutate != nil {
				test.mutate(&outer, &inner)
			}
			if got := rootsProvablyOverlap(outer.Roots[0], outer, inner.Roots[0], inner); got != test.overlap {
				t.Fatalf("rootsProvablyOverlap=%v want overlap=%v", got, test.overlap)
			}
			s := Storage{SchemaVersion: StorageSchemaVersion, HostID: "darwin:LIVE"}
			s.Plans.MaxAgeMinutes = 1
			s.Automatic.MaxItems = 1
			s.Classes = map[string]Class{"worktree-artifacts": outer, "compiler-output": inner}
			diagnostics := validateStorage(&s)
			if test.overlap {
				if !hasDiagnosticCode(diagnostics, "config_cross_class_root_overlap") {
					t.Fatalf("want overlap, got %s", formatDiagnostics(diagnostics))
				}
				return
			}
			if hasDiagnosticCode(diagnostics, "config_cross_class_root_overlap") {
				t.Fatalf("partition still overlapping: %s", formatDiagnostics(diagnostics))
			}
			if len(diagnostics) != 0 {
				t.Fatalf("unexpected diagnostics: %s", formatDiagnostics(diagnostics))
			}
		})
	}
}

func TestExistingCrossClassAmbiguityFixturesRemainRefused(t *testing.T) {
	for _, fixture := range []string{"divergent-cross-class-identical-roots", "divergent-cross-class-reachable-root"} {
		diagnostics := goVerdict(readAgreementFixture(t, fixture))
		if !hasDiagnosticCode(diagnostics, "config_cross_class_root_overlap") {
			t.Fatalf("%s accepted: %s", fixture, formatDiagnostics(diagnostics))
		}
	}
}

func partitionedStagedArtifactClasses() (Class, Class) {
	outer := Class{
		Eligibility: "auto", Handler: "worktree_artifacts",
		HandlerParameters: HandlerParameters{Discovery: Discovery{
			Mode: "staged_worktrees", WorktreeMarker: ".git", WorktreeMaxDepth: 2,
			ArtifactNames: []string{"node_modules", "target"}, ArtifactMaxDepth: 6, PruneAtArtifactMatch: true,
		}},
		Roots:            []Root{{Path: "/tmp/worktrees", MaxDepth: 2, ExcludeNames: []string{".build"}}},
		Age:              AgePolicy{Source: "self"},
		RequireSentinels: []string{"manifest"},
		Sentinels:        map[string]Sentinel{"manifest": {Type: "parent_has_file", ParentFilesByCandidate: mappedParentFiles("node_modules", "target")}},
		Coverage:         Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1},
		Description:      "ordinary artifacts",
	}
	inner := Class{
		Eligibility: "auto", Handler: "worktree_artifacts",
		HandlerParameters: HandlerParameters{Discovery: Discovery{
			Mode: "staged_worktrees", WorktreeMarker: ".git", WorktreeMaxDepth: 2,
			ArtifactNames: []string{"debug", "release"}, ArtifactMaxDepth: 8, PruneAtArtifactMatch: true,
		}},
		Roots:            []Root{{Path: "/tmp/worktrees", MaxDepth: 2, ExcludeNames: []string{"node_modules", "target"}}},
		Age:              AgePolicy{Source: "self"},
		RequireSentinels: []string{"enclosing"},
		Sentinels: map[string]Sentinel{"enclosing": {
			Type: "enclosing_container_has_file", ContainerNames: []string{".build"},
			ParentFilesByCandidate: mappedParentFiles("debug", "release"),
		}},
		Coverage:    Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1},
		Description: "compiler outputs",
	}
	return outer, inner
}

func mappedParentFiles(names ...string) map[string]ParentFiles {
	files := make(map[string]ParentFiles, len(names))
	for _, name := range names {
		files[name] = ParentFiles{AllOf: []string{"Package.swift"}}
	}
	return files
}

func snapshot(t *testing.T, root string) string {

	t.Helper()
	var records []string
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		digest := ""
		if info.Mode().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(data)
			digest = hex.EncodeToString(sum[:])
		}
		records = append(records, fmt.Sprintf("%s|%d|%o|%d|%s", rel, info.Size(), info.Mode(), info.ModTime().UnixNano(), digest))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(records)
	return strings.Join(records, "\n")
}

func TestUnreadableSourceIsUnavailable(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o700) })
	if _, err := os.ReadDir(root); !errors.Is(err, os.ErrPermission) {
		t.Skip("host does not enforce mode read denial")
	}
	got := Resolve(root, nil, time.Now()).Identity
	if got.State != "unavailable" || got.Diagnostics[0].Code != "config_source_unreadable" {
		t.Fatalf("unreadable source=%+v", got)
	}
}

func TestManagedInspectionFailureDoesNotFallBack(t *testing.T) {
	base := t.TempDir()
	paths := configsource.Paths{Base: base, Checkout: filepath.Join(base, "checkout"), State: base}
	source, status := ResolveWithManagedClass("", nil, time.Now(), paths, "storage")
	if status.State != "unavailable" || source.Identity.State != "unavailable" || source.Identity.Diagnostics[0].Code != "config_source_inspection_unavailable" {
		t.Fatalf("source=%+v status=%+v", source.Identity, status)
	}
}

func TestLegacyReviewedRefMismatchRetainsConfigDiagnostic(t *testing.T) {
	now := time.Date(2026, 8, 19, 12, 0, 0, 0, time.UTC)
	live := "linux:LIVE"
	paths, _ := managedClassSource(t, "storage/ephemeral.json", configJSON(live, now.Add(-time.Hour), now.Add(time.Hour), ""), now)
	gitRun(t, paths.Checkout, "commit", "--allow-empty", "-m", "applied advance")
	applied := gitValue(t, paths.Checkout, "rev-parse", "HEAD")
	state, err := configsource.ReadState(paths)
	if err != nil {
		t.Fatal(err)
	}
	state.AppliedCommit = applied
	if err := configsource.WriteState(paths, state); err != nil {
		t.Fatal(err)
	}
	// The legacy ref now points to an older main commit, as after the incident.
	source, status := ResolveWithManagedClass("", &live, now, paths, "storage")
	if source.Identity.State != "malformed" || status.InSync || status.CheckoutRefRelation != "ahead_of_reviewed_ref" || len(source.Identity.Diagnostics) != 1 || source.Identity.Diagnostics[0].Code != "config_source_reviewed_ref_mismatch" {
		t.Fatalf("legacy mismatch hidden: source=%+v status=%+v", source.Identity, status)
	}
	// Once private provenance exists, the colliding tracking ref is only a warning.
	gitRun(t, paths.Checkout, "update-ref", "refs/hostctl/reviewed", applied)
	source, status = ResolveWithManagedClass("", &live, now, paths, "storage")
	if source.Identity.State != "ready" || !status.InSync {
		t.Fatalf("private provenance not authoritative: source=%+v status=%+v", source.Identity, status)
	}
}
