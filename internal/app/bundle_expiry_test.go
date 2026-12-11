package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	storageplan "github.com/Git-on-my-level/hostctl/internal/storage/plan"
	"github.com/Git-on-my-level/hostctl/internal/vcs"
)

func TestBundleExpiryActionRequiresAgeFloorAndDirectChildOfARoot(t *testing.T) {
	salvage := "/salvage/worktrees"
	bundle := filepath.Join(salvage, "lane-abc-20260101T000000Z-1234")
	critical := 6.0
	zero := 0.0
	expiry := config.Class{Handler: "bounded_tree", Roots: []config.Root{{Path: salvage, MaxDepth: 1}}, Age: config.AgePolicy{Source: "self", MinAgeHours: 2160}}
	action := storageplan.Action{Class: "bundles", Path: bundle, CandidateRoot: bundle}
	if !bundleExpiryAction(expiry, action) {
		t.Fatal("an age-expiry class over its salvage root cannot expire a bundle")
	}
	withCritical := expiry
	withCritical.Age.CriticalMinAgeHours = &critical
	if !bundleExpiryAction(withCritical, action) {
		t.Fatal("a positive critical age floor refused bundle expiry")
	}
	for name, tc := range map[string]struct {
		class  func(config.Class) config.Class
		action func(storageplan.Action) storageplan.Action
	}{
		"other handler": {class: func(c config.Class) config.Class { c.Handler = "worktree_artifacts"; return c }},
		"no age floor":  {class: func(c config.Class) config.Class { c.Age.MinAgeHours = 0; return c }},
		"zero critical floor": {class: func(c config.Class) config.Class {
			c.Age.CriticalMinAgeHours = &zero
			return c
		}},
		"zero retention floor": {class: func(c config.Class) config.Class {
			c.Retention = &config.RetentionPolicy{KeepMostRecent: 1}
			return c
		}},
		"root is an ancestor": {class: func(c config.Class) config.Class {
			c.Roots = []config.Root{{Path: "/salvage", MaxDepth: 2}}
			return c
		}},
		"root is the bundle": {class: func(c config.Class) config.Class {
			c.Roots = []config.Root{{Path: bundle, MaxDepth: 1}}
			return c
		}},
		"entry inside the candidate": {action: func(a storageplan.Action) storageplan.Action {
			a.Path = filepath.Join(bundle, "tracked.patch")
			return a
		}},
		"recovery scope":       {action: func(a storageplan.Action) storageplan.Action { a.Scope = storageplan.ScopeRecovery; return a }},
		"administrative scope": {action: func(a storageplan.Action) storageplan.Action { a.Scope = storageplan.ScopeAdministrative; return a }},
	} {
		t.Run(name, func(t *testing.T) {
			class, act := expiry, action
			if tc.class != nil {
				class = tc.class(class)
			}
			if tc.action != nil {
				act = tc.action(act)
			}
			if bundleExpiryAction(class, act) {
				t.Fatal("bundle expiry admitted outside an age-expiry class over a salvage root")
			}
		})
	}
}

// newBundleExpiryFixture lays out a salvage root with an old patch-only bundle
// and an old bundle holding a retained recovery, under a single class.
func newBundleExpiryFixture(t *testing.T, rootPath func(salvage string) string, minAgeHours float64) (*applyFixture, string, string) {
	t.Helper()
	root := t.TempDir()
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	root = resolved
	fixture := &applyFixture{root: root, targets: filepath.Join(root, "salvage", "worktrees"), configDir: filepath.Join(root, "config"), hostID: "darwin:LIVE", now: fixtureNow()}
	// Self age reads ctime, which a test cannot backdate: run the fixture 100
	// days after the bundles were written instead.
	fixture.now = fixture.now.Add(100 * 24 * time.Hour)
	marker := []byte("hostctl-retained-worktree/1\n")
	makeBundle := func(name string, recovery bool) string {
		bundle := filepath.Join(fixture.targets, name)
		if err := os.MkdirAll(filepath.Join(bundle, "untracked"), 0o700); err != nil {
			t.Fatal(err)
		}
		for rel, body := range map[string][]byte{vcs.RetainedRecoveryMarker: marker, "tracked.patch": []byte("diff\n"), "manifest.json": []byte("{}\n"), "untracked/notes.txt": []byte("unique")} {
			if err := os.WriteFile(filepath.Join(bundle, rel), body, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if recovery {
			if err := os.MkdirAll(filepath.Join(bundle, "worktree"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(bundle, "worktree", "unique.go"), []byte("package unique\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return bundle
	}
	patchOnly := makeBundle("lane-a-0123456789ab-20260701T000000Z-aaaaaaaa", false)
	retained := makeBundle("lane-b-0123456789ab-20260701T000000Z-bbbbbbbb", true)
	if err := os.MkdirAll(fixture.configDir, 0o755); err != nil {
		t.Fatal(err)
	}
	class := fmt.Sprintf(`{"eligibility":"auto","handler":"bounded_tree","handler_parameters":{"discovery":{"mode":"bounded"},"sub_actions":[]},`+
		`"roots":[{"path":%q,"max_depth":1,"all_children":true,"exclude_names":[]}],"name_globs":[],"protect_markers":["DISK_SPACE_KEEP"],"disposable_markers":[],`+
		`"sentinels":{},"require_sentinels":[],"age":{"source":"self","min_age_hours":%g,"exclude_globs":[]},"exact_pins":[],`+
		`"coverage":{"min_discovered_items":1,"min_matched_items":1},"description":"bundle expiry fixture","entry_types":["directory"]}`, rootPath(fixture.targets), minAgeHours)
	contents := fmt.Sprintf(`{"schema_version":"2.0","host_id":%q,"reviewed_at":%q,"valid_until":%q,`+
		`"headroom":{"warn_free_gib":300,"critical_free_gib":150,"protected_reserve_gib":150,"growth_warn_gib_per_hour":100},`+
		`"plans":{"max_age_minutes":30},"automatic":{"max_items":500,"max_bytes_gib":200},"classes":{"bundles":%s}}`,
		fixture.hostID, fixture.now.Add(-time.Hour).Format(time.RFC3339), fixture.now.Add(time.Hour).Format(time.RFC3339), class)
	appWriteConfig(t, fixture.configDir, contents)
	appInitGit(t, fixture.configDir)
	t.Setenv("HOME", filepath.Join(root, "home"))
	if err := os.MkdirAll(filepath.Join(root, "home"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "home", ".local", "state"))
	return fixture, patchOnly, retained
}

func runBundleExpiryApply(t *testing.T, fixture *applyFixture) (mutatingApplyResult, []string) {
	t.Helper()
	app := fixture.mutatingApp()
	artifact := fixture.planWithApp(t, app)
	planPath := writePlanFile(t, artifact)
	provisionApplyLock(t)
	var removed []string
	app.ApplyRemoveDirectory = func(_ context.Context, path string) error {
		removed = append(removed, path)
		return os.RemoveAll(path)
	}
	envelope, exit := app.Run(Request{Command: "storage.apply", ConfigPath: fixture.configDir, PlanPath: planPath})
	if exit != contract.ExitOK && exit != contract.ExitPartial {
		t.Fatalf("apply exit=%d envelope=%+v", exit, envelope)
	}
	return mutatingResultOf(t, envelope), removed
}

func TestAgeExpiryClassReclaimsPatchBundleButNeverARetainedRecovery(t *testing.T) {
	fixture, patchOnly, retained := newBundleExpiryFixture(t, func(s string) string { return s }, 2160)
	result, removed := runBundleExpiryApply(t, fixture)
	if len(removed) != 1 || removed[0] != patchOnly {
		t.Fatalf("removed=%v actions=%+v", removed, result.Actions)
	}
	if _, err := os.Lstat(patchOnly); !os.IsNotExist(err) {
		t.Fatalf("expired patch bundle kept: %v", err)
	}
	for _, kept := range []string{vcs.RetainedRecoveryMarker, "tracked.patch", filepath.Join("worktree", "unique.go")} {
		if _, err := os.Lstat(filepath.Join(retained, kept)); err != nil {
			t.Fatalf("retained recovery lost %s: %v", kept, err)
		}
	}
	refused := false
	for _, action := range result.Actions {
		if action.Path == retained {
			refused = action.Result == "skipped_gate" && strings.Contains(action.Reason, "retained recovery")
		}
	}
	if !refused {
		t.Fatalf("retained recovery was not refused by the recovery gate: %+v", result.Actions)
	}
}

func TestOnlyAnAgeExpiryClassOverTheSalvageRootMayReclaimPatchBundles(t *testing.T) {
	for name, tc := range map[string]struct {
		root   func(string) string
		minAge float64
	}{
		"no age floor":                     {root: func(s string) string { return s }, minAge: 0},
		"class over salvage root's parent": {root: filepath.Dir, minAge: 2160},
	} {
		t.Run(name, func(t *testing.T) {
			fixture, patchOnly, retained := newBundleExpiryFixture(t, tc.root, tc.minAge)
			result, removed := runBundleExpiryApply(t, fixture)
			if len(removed) != 0 {
				t.Fatalf("salvage removed by a class not prescribed to expire bundles: %v actions=%+v", removed, result.Actions)
			}
			for _, bundle := range []string{patchOnly, retained} {
				if _, err := os.Lstat(filepath.Join(bundle, "tracked.patch")); err != nil {
					t.Fatalf("patch lost from %s: %v", bundle, err)
				}
			}
		})
	}
}
