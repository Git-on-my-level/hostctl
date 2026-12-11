package app

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	storageplan "github.com/Git-on-my-level/hostctl/internal/storage/plan"
	"github.com/Git-on-my-level/hostctl/internal/storage/review"
	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
)

// signedWorktreePlan builds two pushed, idle linked worktrees in a review class
// that names a claims document, signs a sheet for one of them, and plans with
// that sheet.
type signedWorktreePlan struct {
	fixture                   *applyFixture
	app                       *App
	main, approved, sibling   string
	trees, document, planPath string
}

func newSignedWorktreePlan(t *testing.T) signedWorktreePlan {
	t.Helper()
	f := newApplyFixture(t)
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command(gittool.Path, append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	origin := filepath.Join(f.root, "origin.git")
	main := filepath.Join(f.root, "main")
	trees := filepath.Join(f.root, "trees")
	if err := os.Mkdir(trees, 0o700); err != nil {
		t.Fatal(err)
	}
	run(f.root, "init", "--bare", "-q", "-b", "main", origin)
	run(f.root, "clone", "-q", origin, main)
	run(main, "commit", "--allow-empty", "-qm", "initial")
	run(main, "push", "-q", "origin", "main")
	approved, sibling := filepath.Join(trees, "approved"), filepath.Join(trees, "sibling")
	old := f.now.Add(-48 * time.Hour)
	for name, tree := range map[string]string{"approved": approved, "sibling": sibling} {
		run(main, "worktree", "add", "-q", "-b", name, tree)
		run(tree, "push", "-q", "-u", "origin", name)
		if err := os.Chtimes(tree, old, old); err != nil {
			t.Fatal(err)
		}
	}
	p := signedWorktreePlan{fixture: f, main: main, approved: approved, sibling: sibling, trees: trees, document: filepath.Join(f.root, "claims.json")}
	p.publishClaims(t, "")
	file := filepath.Join(f.configDir, "storage", "ephemeral.yaml")
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	class := cfg["classes"].(map[string]any)["targets"].(map[string]any)
	class["eligibility"] = "review"
	class["handler"] = "worktree_reclaim"
	class["handler_parameters"] = map[string]any{"discovery": map[string]any{"mode": "linked_worktrees", "worktree_max_depth": 1}, "sub_actions": []any{}}
	class["roots"] = []any{map[string]any{"path": trees, "max_depth": 1, "all_children": true, "exclude_names": []any{}}}
	class["destroy"] = map[string]any{"scope": "worktree"}
	class["vcs_synced"] = map[string]any{"remote": "origin"}
	class["active_claim"] = map[string]any{"authority_id": "process-cwd", "document": p.document}
	class["age"].(map[string]any)["min_age_hours"] = 24
	class["coverage"] = map[string]any{"min_discovered_items": 2, "min_matched_items": 2}
	if _, judged := class["judgment"]; judged {
		t.Fatal("the fixture class must declare no judgment policy")
	}
	raw, err = json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	appInitGit(t, f.configDir)
	p.app = f.mutatingApp()
	p.app.Storage = &autoReclaimStorage{}
	provisionApplyLock(t)

	issued, exit := p.app.Run(Request{Command: "storage.review", ConfigPath: f.configDir, Class: "targets"})
	if exit != contract.ExitOK {
		t.Fatalf("review exit=%d errors=%+v", exit, issued.Errors)
	}
	sheet := issued.Result.(map[string]any)["acknowledgement"].(review.Document)
	if len(sheet.Candidates) != 2 {
		t.Fatalf("the sheet should offer both worktrees: %+v", sheet.Candidates)
	}
	sheet.AcknowledgedBy = "fixture reviewer"
	for i := range sheet.Candidates {
		sheet.Candidates[i].Acknowledged = sheet.Candidates[i].Path == approved
	}
	signed, err := json.Marshal(sheet)
	if err != nil {
		t.Fatal(err)
	}
	sheetPath := filepath.Join(f.root, "sheet.json")
	if err := os.WriteFile(sheetPath, signed, 0o600); err != nil {
		t.Fatal(err)
	}
	planned, exit := p.app.Run(Request{Command: "storage.plan", ConfigPath: f.configDir, Acknowledgements: []string{sheetPath}})
	if exit != contract.ExitOK {
		t.Fatalf("plan exit=%d errors=%+v", exit, planned.Errors)
	}
	artifact := planned.Result.(storageplan.Artifact)
	administrative := 0
	for _, action := range artifact.Actions {
		if action.CandidateRoot != approved {
			t.Fatalf("the plan holds an action for a worktree nobody signed for: %+v", action)
		}
		if action.Scope == storageplan.ScopeAdministrative {
			administrative++
		}
	}
	if administrative == 0 {
		t.Fatal("the plan carries no administrative removal, so it does not exercise the authorisation")
	}
	p.planPath = writePlanFile(t, artifact)
	return p
}

// publishClaims rewrites the claims document as fresh and covering, holding
// claimed when it is not empty.
func (p signedWorktreePlan) publishClaims(t *testing.T, claimed string) {
	t.Helper()
	claims := "[]"
	if claimed != "" {
		claims = fmt.Sprintf(`[{"path":%q,"holder":"busy","state":"running"}]`, claimed)
	}
	body := fmt.Sprintf(`{"protocol":"claims-v1","authority_id":"process-cwd","generated_at":%q,"ttl_seconds":300,"coverage_roots":[%q],"claims":%s}`, p.fixture.now.Format(time.RFC3339), p.trees, claims)
	if err := os.WriteFile(p.document, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (p signedWorktreePlan) registered(name string) string {
	return filepath.Join(p.main, ".git", "worktrees", name)
}

// A person reviews a class of whole worktrees, signs for one of two, and
// storage apply removes that one through native git worktree removal and
// leaves the other. Before this the plan was refused and an approved worktree
// could never be removed.
func TestExplicitApplyRemovesOnlyTheWorktreeASignedSheetAdmits(t *testing.T) {
	p := newSignedWorktreePlan(t)
	config := p.fixture.configDir
	dry, exit := p.app.Run(Request{Command: "storage.apply", ConfigPath: config, PlanPath: p.planPath, DryRun: true})
	if exit != contract.ExitOK {
		t.Fatalf("dry run exit=%d errors=%+v", exit, dry.Errors)
	}
	if report := applyResultOf(t, dry); !report.Validation.Passed || !report.WouldProceed {
		t.Fatalf("dry run refused the signed plan: validation=%+v blockers=%v", report.Validation, report.Blockers)
	}
	applied, exit := p.app.Run(Request{Command: "storage.apply", ConfigPath: config, PlanPath: p.planPath})
	if exit != contract.ExitOK {
		t.Fatalf("apply exit=%d errors=%+v result=%+v", exit, applied.Errors, applied.Result)
	}
	for _, gone := range []string{p.approved, p.registered("approved")} {
		if _, err := os.Lstat(gone); !os.IsNotExist(err) {
			t.Fatalf("the approved worktree was not fully removed: %s: %v", gone, err)
		}
	}
	for _, kept := range []string{p.sibling, p.registered("sibling")} {
		if _, err := os.Lstat(kept); err != nil {
			t.Fatalf("the worktree nobody signed for was touched: %v", err)
		}
	}
}

// The signature is not the last word. A session that starts in the approved
// worktree after the sheet was signed and the plan written holds it, exactly
// as it would hold it from storage auto.
func TestExplicitApplyKeepsAnApprovedWorktreeClaimedSinceItWasSigned(t *testing.T) {
	p := newSignedWorktreePlan(t)
	p.publishClaims(t, p.approved)
	applied, exit := p.app.Run(Request{Command: "storage.apply", ConfigPath: p.fixture.configDir, PlanPath: p.planPath})
	if exit == contract.ExitOK {
		t.Fatalf("apply reported success over a live claim: %+v", applied.Result)
	}
	for _, kept := range []string{p.approved, p.registered("approved"), p.sibling, p.registered("sibling")} {
		if _, err := os.Lstat(kept); err != nil {
			t.Fatalf("a claimed worktree was touched: %v", err)
		}
	}
	raw, err := json.Marshal(applied)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "apply_time_active_claim_claimed") {
		t.Fatalf("the result does not name the claim as the reason: %s", raw)
	}
}

// The sheet's authority is narrow. Each case is a prescription, a moment or a
// plan for which the same acknowledgement authorises nothing, and says why.
func TestAcknowledgedWorktreeCandidatesHoldsTheLivePrescriptionToAutosConditions(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	plan := func(planned storageplan.Identity, identities ...storageplan.AcknowledgedIdentity) storageplan.Artifact {
		return storageplan.Artifact{
			Actions: []storageplan.Action{{Class: "trees", CandidateRoot: "/w/approved", Path: "/w/approved", TargetIdentity: planned}},
			ReviewAcknowledgements: []storageplan.ReviewAcknowledgement{{
				Class: "trees", AcknowledgedBy: "reviewer", IssuedAt: now.Add(-time.Hour).Format(time.RFC3339),
				Candidates: []string{"/w/approved"}, Identities: identities,
			}},
		}
	}
	approved := storageplan.AcknowledgedIdentity{Path: "/w/approved", Device: "1", Inode: "10"}
	artifact := plan(storageplan.Identity{Device: "1", Inode: "10"}, approved)
	base := func() config.Class {
		return config.Class{
			Handler: "worktree_reclaim", Eligibility: "review",
			Destroy:     &config.Destroy{Scope: "worktree"},
			ActiveClaim: &config.ActiveClaim{AuthorityID: "process-cwd", Document: "/state/claims.json"},
		}
	}
	verdict := func(artifact storageplan.Artifact, class config.Class, automatic bool, at time.Time) (bool, string) {
		storage := &config.Storage{Classes: map[string]config.Class{"trees": class}}
		admitted, refused := acknowledgedWorktreeCandidates(artifact, storage, automatic, at)
		return admitted["trees"]["/w/approved"], refused["trees"]["/w/approved"]
	}
	if admitted, why := verdict(artifact, base(), false, now); !admitted || why != "" {
		t.Fatalf("a current sheet for a review class with a claims document was not admitted: %q", why)
	}
	change := func(edit func(*config.Class)) config.Class {
		class := base()
		edit(&class)
		return class
	}
	type refusal struct {
		artifact  storageplan.Artifact
		class     config.Class
		automatic bool
		at        time.Time
		// why is what the refusal must say. Empty means the candidate is left
		// to the class's own refusal, which names something other than the sheet.
		why string
	}
	for name, tc := range map[string]refusal{
		"storage auto takes no sheet":                   {artifact, base(), true, now, ""},
		"the class is now auto":                         {artifact, change(func(c *config.Class) { c.Eligibility = "auto" }), false, now, ""},
		"the class no longer destroys":                  {artifact, change(func(c *config.Class) { c.Destroy = nil }), false, now, ""},
		"the class is another handler":                  {artifact, change(func(c *config.Class) { c.Handler = "bounded_tree" }), false, now, ""},
		"the class reclaims by ephemeral TTL":           {artifact, change(func(c *config.Class) { c.Destroy.EphemeralTTLReclaim = true; c.Destroy.Salvage = "patch" }), false, now, ""},
		"the class names no claims document":            {artifact, change(func(c *config.Class) { c.ActiveClaim = nil }), false, now, "names no active_claim document"},
		"the sheet was issued over a day ago":           {artifact, base(), false, now.Add(review.Lifetime), "run storage review again"},
		"the sheet is dated in the future":              {artifact, base(), false, now.Add(-2 * time.Hour), "in the future"},
		"the path named another directory when planned": {plan(storageplan.Identity{Device: "1", Inode: "11"}, approved), base(), false, now, "named a different directory"},
		"the plan predates recorded identities":         {plan(storageplan.Identity{Device: "1", Inode: "10"}), base(), false, now, "records no approved identity"},
	} {
		admitted, why := verdict(tc.artifact, tc.class, tc.automatic, tc.at)
		if admitted {
			t.Errorf("admitted although %s", name)
		}
		if (tc.why == "") != (why == "") || !strings.Contains(why, tc.why) {
			t.Errorf("%s: refusal says %q, want %q", name, why, tc.why)
		}
	}
}
