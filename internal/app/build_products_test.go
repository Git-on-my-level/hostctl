package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/storage/model"
)

// An ignored build directory inside a worktree, through the real commands: a
// review class only reports it, and an auto class still leaves it alone while a
// process holds it open.
func TestStorageAutoKeepsReviewAndOpenBuildProducts(t *testing.T) {
	setup := func(t *testing.T, eligibility string) (*applyFixture, *App, string) {
		t.Helper()
		fixture := newApplyFixture(t)
		worktree := filepath.Join(fixture.targets, "keep")
		if err := os.WriteFile(filepath.Join(worktree, ".gitignore"), []byte("DerivedData/\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(worktree, "App.xcodeproj"), 0o700); err != nil {
			t.Fatal(err)
		}
		appInitGit(t, worktree)
		product := filepath.Join(worktree, "DerivedData")
		if err := os.Mkdir(product, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(product, "App.o"), []byte("object"), 0o600); err != nil {
			t.Fatal(err)
		}
		class := strings.NewReplacer("%ROOT%", fixture.targets, "%ELIGIBILITY%", eligibility).Replace(`"products":{"eligibility":"%ELIGIBILITY%","handler":"worktree_artifacts","handler_parameters":{"discovery":{"mode":"staged_worktrees","worktree_marker":".git","worktree_max_depth":1,"artifact_names":["DerivedData"],"artifact_max_depth":2,"prune_at_artifact_match":true},"sub_actions":[]},"roots":[{"path":"%ROOT%","max_depth":1,"all_children":false,"exclude_names":[]}],"name_globs":[],"disposable_markers":[],"sentinels":{"ignored":{"type":"git_ignored"},"untracked":{"type":"git_tracked_empty"},"project":{"type":"parent_has_dir","parent_dirs_by_candidate":{"DerivedData":{"all_of":[],"any_of":["*.xcodeproj"]}}}},"require_sentinels":["ignored","untracked","project"],"exact_pins":[],"age":{"source":"self","min_age_hours":0,"exclude_globs":[]},"protect_markers":[],"coverage":{"min_discovered_items":1,"min_matched_items":1},"description":"build product fixture"}`)
		writeCommittedStorageConfig(t, fixture, 10, class)
		path := filepath.Join(fixture.configDir, "storage", "ephemeral.yaml")
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(strings.Replace(string(data), `"schema_version":"2.0"`, `"schema_version":"2.5"`, 1)), 0o600); err != nil {
			t.Fatal(err)
		}
		commitFixtureConfig(t, fixture.configDir)
		app := fixture.mutatingApp()
		app.ApplyRemoveDirectory = func(_ context.Context, path string) error {
			t.Errorf("removal attempted: %s", path)
			return nil
		}
		provisionApplyLock(t)
		return fixture, app, product
	}

	t.Run("review only reports", func(t *testing.T) {
		fixture, app, product := setup(t, "review")
		source := config.Resolve(fixture.configDir, &fixture.hostID, fixture.now)
		report := evaluateClasses(source.Storage, fixture.now)["products"]
		if report.MatchedCandidates != 1 || report.EligibleCandidates != 0 || len(report.Retained) != 1 || report.Retained[0].Path != product {
			t.Fatalf("review class did not report the product: %+v", report)
		}
		envelope, exit := app.Run(Request{Command: "storage.auto", ConfigPath: fixture.configDir})
		if exit != contract.ExitRefusal || envelope.Errors[0].Code != "auto_no_eligible_classes" {
			t.Fatalf("exit=%d errors=%+v", exit, envelope.Errors)
		}
	})
	t.Run("open handle", func(t *testing.T) {
		fixture, app, product := setup(t, "auto")
		app.Storage.(*supportedApplyStorage).safety = func(path string) model.ApplySafety {
			return model.ApplySafety{Code: "open_handle_present", Detail: "a build holds " + path}
		}
		envelope, _ := app.Run(Request{Command: "storage.auto", ConfigPath: fixture.configDir})
		result := autoResultOf(t, envelope)
		if len(result.Actions) != 1 || result.Actions[0].Path != product || result.Summary.Applied != 0 || !strings.HasPrefix(result.Actions[0].Reason, "open_handle_present") {
			t.Fatalf("actions=%+v errors=%+v", result.Actions, envelope.Errors)
		}
		if _, err := os.Stat(filepath.Join(product, "App.o")); err != nil {
			t.Fatal(err)
		}
	})
}
