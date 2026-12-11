package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/judgment"
	"github.com/Git-on-my-level/hostctl/internal/removalrefusal"
	storageeval "github.com/Git-on-my-level/hostctl/internal/storage/eval"
	"github.com/Git-on-my-level/hostctl/internal/storage/model"
)

func TestRemovalLedgerCodeSurvivesLongDiagnosticAndPath(t *testing.T) {
	f := newApplyFixture(t)
	path := filepath.Join(f.root, strings.Repeat("nested/", 80), "timeout open file measurement unavailable")
	if len(path) <= 512 {
		t.Fatal("fixture path is too short")
	}
	err := removalrefusal.New("git_worktree_remove_refused", fmt.Sprintf("non-force worktree removal refused: %s: contains modified or untracked files", path))
	if e := recordRemovalRefusal(path, "same", err, f.now); e != nil {
		t.Fatal(e)
	}
	ledger, e := judgment.ReadRefusals()
	if e != nil {
		t.Fatal(e)
	}
	r, ok := ledger.Refusals[path]
	if !ok || r.Code != "git_worktree_remove_refused" || len(r.Detail) != 512 || strings.Contains(r.Detail, "contains modified") {
		t.Fatalf("truncation affected classification: %+v", r)
	}
	// An uncoded error is sticky even when it looks exactly like a transient code.
	if e := recordRemovalRefusal("/unknown", "same", fmt.Errorf("active_claim:claimed: timeout"), f.now); e != nil {
		t.Fatal(e)
	}
	ledger, e = judgment.ReadRefusals()
	if e != nil || ledger.Refusals["/unknown"].Code != removalrefusal.Unknown {
		t.Fatalf("unknown was not sticky: %+v %v", ledger, e)
	}
}

type finalCredentialStorage struct {
	judgmentTestStorage
	calls  int
	arrive func()
}

func (s *finalCredentialStorage) ProbeWorktreeApplySafetyOptions(ctx context.Context, path string, opts model.WorktreeSafetyOptions) model.ApplySafety {
	s.calls++
	if s.calls >= 1 {
		s.arrive()
		return model.ApplySafety{Code: "ignored_credential_marker", Detail: "ignored path .env matches credential marker .env"}
	}
	return s.judgmentTestStorage.ProbeWorktreeApplySafetyOptions(ctx, path, opts)
}

func TestFinalCredentialAfterPatchSalvageIsSticky(t *testing.T) {
	f, a, path, cl, d := appJudgmentFixture(t)
	judgeFixtureOrigin(t, f.root)
	cl.Destroy.Salvage = "patch"
	cl.Destroy.SalvageRoot = filepath.Join(f.root, "salvage")
	writeReclaimClass(t, f, cl)
	if err := judgment.Write(cl.Judgment.Document, d); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, "main", ".git", "info", "exclude"), []byte(".env\n"), 0600); err != nil {
		t.Fatal(err)
	}
	before, err := judgment.Snapshot(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	storage := &finalCredentialStorage{arrive: func() {
		if err := os.WriteFile(filepath.Join(path, ".env"), []byte("fixture credential"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
			t.Fatal(err)
		}
	}}
	a.Storage = storage
	provisionApplyLock(t)
	artifact := f.planWithApp(t, a)
	storage.calls = 0
	env, exit := a.Run(Request{Command: "storage.apply", ConfigPath: f.configDir, PlanPath: writePlanFile(t, artifact)})
	result := mutatingResultOf(t, env)
	if exit != contract.ExitPartial || result.Summary.Failed != 1 || result.Summary.SkippedGate != 0 || !result.Mutated {
		t.Fatalf("credential became transient: %d %+v", exit, result)
	}
	after, err := judgment.Snapshot(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if after.StateDigest != before.StateDigest {
		t.Fatal("ignored credential changed the judgment digest")
	}
	ledger, err := judgment.ReadRefusals()
	if err != nil {
		t.Fatal(err)
	}
	r, ok := ledger.Refusals[path]
	if !ok || r.Code != "ignored_credential_marker" || r.StateDigest != before.StateDigest {
		t.Fatalf("final credential did not stay sticky: %+v", ledger)
	}
	gate := storageeval.RecheckCandidate(path, cl, f.now).Reason
	if !strings.HasPrefix(gate, "removal_refused:ignored_credential_marker:") {
		t.Fatalf("next recheck did not consume refusal: %s", gate)
	}
}

func TestActivityWrapperPreservesTypedCauseAndDoesNotReadDetail(t *testing.T) {
	credential := removalrefusal.New("ignored_credential_marker", "open_handle_present: misleading diagnostic")
	var result mutatingApplyResult
	var report mutatingActionReport
	reportRemovalFailure(&result, &report, activityRefusal(credential), "")
	if report.Result != "failed" {
		t.Fatalf("detail overrode credential code: %+v", report)
	}
	timeout := removalrefusal.Wrap("authority_unavailable", context.DeadlineExceeded)
	if !errors.Is(activityRefusal(timeout), context.DeadlineExceeded) {
		t.Fatal("gate wrapper lost cancellation sentinel")
	}
}
