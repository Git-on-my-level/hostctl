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
	"github.com/Git-on-my-level/hostctl/internal/removalrefusal"
	"github.com/Git-on-my-level/hostctl/internal/storage/apply"
	"github.com/Git-on-my-level/hostctl/internal/vcs"
)

func TestRemovalFailurePreservesRecoveryAndMutationEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, bundle       string
		err                error
		mutated, uncertain bool
	}{
		{name: "preflight", err: errors.New("preservation refused")},
		{name: "directory timeout", err: directoryRemovalFailure(context.DeadlineExceeded), uncertain: true},
		{name: "directory helper partial error", err: directoryRemovalFailure(&os.PathError{Op: "unlink", Path: "/target/source", Err: os.ErrPermission}), uncertain: true},
		{name: "native timeout", err: &vcs.NativeRemovalError{Err: fmt.Errorf("native timeout: %w", context.DeadlineExceeded)}, uncertain: true},
		{name: "native failure with salvage", err: &vcs.NativeRemovalError{Err: errors.New("native failure")}, bundle: "/salvage/recovery", mutated: true, uncertain: true},
		{name: "publication sync failed", err: errors.New("publication sync failed; source kept"), bundle: "/salvage/recovery", mutated: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var result mutatingApplyResult
			var report mutatingActionReport
			reportRemovalFailure(&result, &report, tc.err, tc.bundle)
			addMutatingSummary(&result.Summary, report)
			if result.Mutated != tc.mutated || result.MutationUncertain != tc.uncertain || report.Result != string(apply.ResultFailed) {
				t.Fatalf("result=%+v report=%+v", result, report)
			}
			if strings.Contains(report.Reason, "may have partially changed") != tc.uncertain {
				t.Fatalf("partial mutation evidence=%q", report.Reason)
			}
			if tc.bundle != "" && !strings.Contains(report.Reason, tc.bundle) {
				t.Fatalf("recovery path lost: %q", report.Reason)
			}
			if result.Summary.Applied != 0 || result.Summary.MeasuredBytes != 0 || result.Summary.Failed != 1 {
				t.Fatalf("failed native removal claimed reclaim: %+v", result.Summary)
			}
			if isApplyTimeout(tc.err) {
				code, _ := splitActionReason(report.Reason)
				if code != applyOperationTimeoutCode {
					t.Fatalf("wrapped timeout classification lost: %q", report.Reason)
				}
			}
		})
	}
}

func TestApplyAndAutoReportPartiallyChangedNativeRemoval(t *testing.T) {
	for _, command := range []string{"storage.apply", "storage.auto"} {
		for _, native := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/native=%v", command, native), func(t *testing.T) {
				fixture := newDirectoryUnitApplyFixture(t)
				a := fixture.mutatingApp()
				artifact := fixture.planWithApp(t, a)
				provisionApplyLock(t)
				a.ApplyRemoveDirectory = func(_ context.Context, path string) error {
					// Reproduce an incremental native deletion that stops before the
					// root disappears. An error cannot establish no target mutation.
					if err := os.Remove(filepath.Join(path, "lib", "mod.py")); err != nil {
						t.Fatal(err)
					}
					if native {
						return &vcs.NativeRemovalError{Err: fmt.Errorf("native removal interrupted: %w", context.DeadlineExceeded)}
					}
					return context.DeadlineExceeded
				}
				request := Request{Command: command, ConfigPath: fixture.configDir}
				if command == "storage.apply" {
					request.PlanPath = writePlanFile(t, artifact)
				}
				envelope, exit := a.Run(request)
				if exit != contract.ExitPartial || envelope.OK {
					t.Fatalf("exit=%d envelope=%+v", exit, envelope)
				}
				var journalPath string
				var actions []mutatingActionReport
				var mutated, uncertain bool
				if command == "storage.apply" {
					result := mutatingResultOf(t, envelope)
					assertMutatingResultMatchesSchema(t, result)
					mutated, uncertain, journalPath, actions = result.Mutated, result.MutationUncertain, result.Journal.Path, result.Actions
				} else {
					result := autoResultOf(t, envelope)
					assertAutoResultMatchesSchema(t, result)
					mutated, uncertain, journalPath, actions = result.Mutated, result.MutationUncertain, result.Journal.Path, result.Actions
					if result.Maintenance == nil || result.Maintenance.Last.Outcome != "partial" || result.Maintenance.Last.Details == nil || result.Maintenance.Last.Details.Failed != 1 {
						t.Fatalf("native failure became harmless automatic receipt: %+v", result.Maintenance)
					}
				}
				if mutated || !uncertain || len(actions) != 1 || actions[0].Result != string(apply.ResultFailed) || actions[0].MeasuredBytes != 0 || !strings.Contains(actions[0].Reason, "may have partially changed") {
					t.Fatalf("mutation evidence: confirmed=%v uncertain=%v actions=%+v", mutated, uncertain, actions)
				}
				if _, err := os.Stat(filepath.Join(artifact.Actions[0].Path, "lib", "mod.py")); !os.IsNotExist(err) {
					t.Fatalf("fixture did not partially delete: %v", err)
				}
				replay, err := apply.ReplayJournal(journalPath)
				if err != nil || len(replay.Records) != 2 || !strings.Contains(replay.Records[1].Detail, "may have partially changed") {
					t.Fatalf("durable journal lost partial-mutation reason: %+v %v", replay, err)
				}
			})
		}
	}
}

func TestOutcomeJournalFailurePreservesSalvageRecoveryPath(t *testing.T) {
	for _, outcome := range []apply.Result{apply.ResultApplied, apply.ResultFailed} {
		report := mutatingActionReport{Result: string(outcome), Reason: "unique local content salvaged to /salvage/recovery"}
		reportOutcomeJournalFailure(&report, errors.New("journal sync failed"))
		if !strings.Contains(report.Reason, "/salvage/recovery") {
			t.Fatalf("journal failure erased recovery path: %+v", report)
		}
		if outcome == apply.ResultApplied && (report.Result != string(apply.ResultUncertain) || !strings.Contains(report.Reason, "outcome was not durable")) {
			t.Fatalf("failed outcome publication claimed confirmed removal: %+v", report)
		}
	}
}

func TestTransientPreMutationRemovalRefusalsAreDeferred(t *testing.T) {
	for _, code := range []string{"active_claim_claimed", "measurement_limit", "authority_unavailable", "needs_judgment", "removal_deadline", "in_use"} {
		t.Run(code, func(t *testing.T) {
			var result mutatingApplyResult
			var report mutatingActionReport
			err := fmt.Errorf("final worktree gates refused; worktree kept: %w", removalrefusal.New(code, "diagnostic includes contains modified files"))
			reportRemovalFailure(&result, &report, err, "")
			if report.Result != string(apply.ResultSkippedGate) && report.Result != string(apply.ResultSkippedInUse) {
				t.Fatalf("typed transient failed: %+v", report)
			}
			if result.Mutated || result.MutationUncertain || report.Reason != err.Error() {
				t.Fatalf("lost evidence: %+v %+v", result, report)
			}
		})
	}
	// Uncoded text never earns a transient policy, even if it resembles a code.
	var result mutatingApplyResult
	var report mutatingActionReport
	reportRemovalFailure(&result, &report, errors.New("active_claim:claimed:timeout"), "")
	if report.Result != string(apply.ResultFailed) {
		t.Fatal("uncoded error was classified from text", report)
	}
}
