package plan

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/storage/eval"
)

// End to end from a fixture worktree to a plan artifact: an ignored build
// directory whose only sibling proof is a project-bundle directory is planned
// only by a prescription that names parent_has_dir, and only while every other
// gate still passes. A manifest-file prescription for the same name keeps it.
func TestParentHasDirPlansIgnoredBuildBesideProjectBundleOnly(t *testing.T) {
	root := t.TempDir()
	worktree := filepath.Join(root, "wt")
	if err := os.MkdirAll(filepath.Join(worktree, "proj", "App.xcodeproj"), 0o755); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		t.Helper()
		binary := "git"
		if _, err := os.Stat("/usr/bin/git"); err == nil {
			binary = "/usr/bin/git"
		}
		cmd := exec.Command(binary, args...)
		cmd.Dir = worktree
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=hostctl", "GIT_AUTHOR_EMAIL=hostctl@example.invalid", "GIT_COMMITTER_NAME=hostctl", "GIT_COMMITTER_EMAIL=hostctl@example.invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q", "-b", "main")
	for name, body := range map[string]string{".gitignore": "build/\n", "proj/App.xcodeproj/project.pbxproj": "//\n"} {
		if err := os.WriteFile(filepath.Join(worktree, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git("add", ".gitignore", "proj")
	git("commit", "-qm", "project")
	build := filepath.Join(worktree, "proj", "build")
	product := filepath.Join(build, "Release", "App.app", "Contents")
	if err := os.MkdirAll(product, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(product, "Info.plist"), []byte("plist"), 0o600); err != nil {
		t.Fatal(err)
	}

	classWith := func(sentinel config.Sentinel) config.Class {
		return config.Class{
			Eligibility: "auto", Handler: "worktree_artifacts",
			HandlerParameters: config.HandlerParameters{Discovery: config.Discovery{
				Mode: "staged_worktrees", WorktreeMarker: ".git", WorktreeMaxDepth: 1,
				ArtifactNames: []string{"build"}, ArtifactMaxDepth: 4, PruneAtArtifactMatch: true,
			}, SubActions: []config.SubAction{}},
			Roots:     []config.Root{{Path: root, MaxDepth: 2}},
			NameGlobs: []string{}, ProtectMarkers: []string{"DISK_SPACE_KEEP"}, DisposableMarkers: []string{},
			Sentinels: map[string]config.Sentinel{
				"ignored":   {Type: "git_ignored"},
				"untracked": {Type: "git_tracked_empty"},
				"proof":     sentinel,
			},
			RequireSentinels: []string{"ignored", "untracked", "proof"},
			Age:              config.AgePolicy{Source: "self", MinAgeHours: 0, ExcludeGlobs: []string{}},
			ExactPins:        []string{},
			Coverage:         config.Coverage{MinDiscoveredItems: 1, MinMatchedItems: 1},
		}
	}
	projectDir := config.Sentinel{Type: "parent_has_dir", ParentDirsByCandidate: map[string]config.ParentDirs{"build": {AnyOf: []string{"*.xcodeproj", "*.xcworkspace"}}}}
	manifestFile := config.Sentinel{Type: "parent_has_file", ParentFilesByCandidate: map[string]config.ParentFiles{"build": {AllOf: []string{"Package.swift"}}}}

	var report eval.Report
	plan := func(class config.Class) Artifact {
		t.Helper()
		report = eval.Evaluate("xcode-products", class, time.Now().Add(time.Second))
		storage := &config.Storage{Classes: map[string]config.Class{"xcode-products": class}}
		storage.Plans.MaxAgeMinutes = 30
		storage.Automatic.MaxItems = 10
		storage.Automatic.MaxBytesGiB = 1
		sourcePath, sourceDigest := "/config", "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		artifact, err := Build(BuildInput{
			HostID: "darwin:LIVE", AdapterID: "storage/darwin-apfs", AdapterVersion: "2.1.0",
			HostctlVersion: "0.5.0", Now: time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC),
			Source:  contract.Config{Source: &sourcePath, Digest: &sourceDigest},
			Storage: storage, Capabilities: contract.CapabilitySet{},
			Reports: map[string]eval.Report{"xcode-products": report},
		})
		if err != nil {
			t.Fatal(err)
		}
		return artifact
	}

	if artifact := plan(classWith(manifestFile)); len(artifact.Actions) != 0 || len(report.Withheld) != 1 || report.Withheld[0].Reason != "sentinel_failed:proof:missing Package.swift" {
		t.Fatalf("a manifest-file prescription did not keep a build with no manifest: actions=%+v withheld=%+v", artifact.Actions, report.Withheld)
	}

	artifact := plan(classWith(projectDir))
	if len(artifact.Actions) != 1 {
		t.Fatalf("parent_has_dir did not plan exactly the build directory: %+v", artifact.Actions)
	}
	if action := artifact.Actions[0]; action.Operation != "remove_directory" || action.Path != build || action.CandidateRoot != build {
		t.Fatalf("planned target is not the inspected build directory: %+v", action)
	}

	aged := classWith(projectDir)
	aged.Age.MinAgeHours = 24
	if artifact := plan(aged); len(artifact.Actions) != 0 || report.EligibleCandidates != 0 {
		t.Fatalf("age gate did not still hold under parent_has_dir: %+v", artifact.Actions)
	}

	if err := os.WriteFile(filepath.Join(build, "DISK_SPACE_KEEP"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if artifact := plan(classWith(projectDir)); len(artifact.Actions) != 0 || len(report.Withheld) != 1 || report.Withheld[0].Reason != "protect_marker:DISK_SPACE_KEEP" {
		t.Fatalf("protect marker did not still hold under parent_has_dir: %+v", artifact.Actions)
	}
}
