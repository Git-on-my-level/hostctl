package app

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/judgment"
	storageeval "github.com/Git-on-my-level/hostctl/internal/storage/eval"
	"github.com/Git-on-my-level/hostctl/internal/vcs"
)

// previewBudget bounds one preview run: the evaluation pass plus the predicted
// host verdicts. It mirrors the judge's run budget so a preview on a large
// class cannot outlast the tick it is previewing.
const previewBudget = 2 * time.Minute

type previewCandidate struct {
	Path     string `json:"path"`
	AgeDays  int    `json:"age_days"`
	Decision string `json:"decision"`
	Reason   string `json:"reason"`
	// Predicted reports whether Decision came from the predicted host pass of
	// the next judge run rather than from this evaluation's gates.
	Predicted bool `json:"predicted,omitempty"`
}

type previewClassResult struct {
	Coverage   previewCoverage    `json:"coverage"`
	Class      string             `json:"class"`
	Judged     bool               `json:"judged"`
	Matched    int                `json:"matched_candidates"`
	Eligible   int                `json:"eligible_candidates"`
	Candidates []previewCandidate `json:"candidates"`
	Summary    map[string]int     `json:"summary"`
}

// runStoragePreview is the read-only reclaim preview: for every discovered
// worktree candidate it reports the decision the current prescription would
// take and why, including the decisions the next judge run would make
// mechanically from host evidence alone. It never fetches, never writes a
// judgment document, and never mutates a candidate; proofs that would need a
// fetch answer "keep" — the same fail-closed answer evaluation gives.
func (a *App) runStoragePreview(request Request, source config.Source, envelope contract.Envelope) (contract.Envelope, int) {
	envelope.SideEffectClass = "read_only"
	if source.Identity.State != "ready" || source.Storage == nil {
		return envelope, envelope.Fail(contract.ExitConfig, "config_not_ready", "preview requires a ready prescription", contract.ConfigStateDetails(source.Identity))
	}
	names := make([]string, 0, len(source.Storage.Classes))
	for name, class := range source.Storage.Classes {
		if class.Handler != "worktree_reclaim" {
			continue
		}
		if request.Class != "" && name != request.Class {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	if request.Class != "" && len(names) == 0 {
		if _, ok := source.Storage.Classes[request.Class]; !ok {
			return envelope, envelope.Fail(contract.ExitConfig, "storage_class_unknown", "preview requires a prescribed worktree class", map[string]any{"class": request.Class})
		}
		return envelope, envelope.Fail(contract.ExitConfig, "storage_class_unknown", "preview covers worktree_reclaim classes only", map[string]any{"class": request.Class})
	}
	if len(names) == 0 {
		return envelope, envelope.Fail(contract.ExitConfig, "storage_class_unknown", "no worktree_reclaim class is prescribed", nil)
	}
	ctx, cancel := context.WithTimeout(context.Background(), previewBudget)
	defer cancel()
	selected := *source.Storage
	selected.Classes = map[string]config.Class{}
	for _, name := range names {
		selected.Classes[name] = source.Storage.Classes[name]
	}
	if a.Progress != nil {
		fmt.Fprintln(a.Progress, "storage preview: discovering and evaluating (120s total deadline)")
	}
	evalCtx, stopEval := context.WithTimeout(ctx, previewBudget/2)
	var progressMu sync.Mutex
	evalCtx = storageeval.WithProgress(evalCtx, func(phase, path string) {
		if a.Progress != nil {
			progressMu.Lock()
			defer progressMu.Unlock()
			data, _ := json.Marshal(map[string]string{"phase": phase, "path": path})
			fmt.Fprintln(a.Progress, string(data))
		}
	})
	reports := evaluateClassesContext(evalCtx, &selected, a.Now(), nil, a.Storage)
	stopEval()
	if a.Progress != nil {
		fmt.Fprintln(a.Progress, "storage preview: evaluation returned; streaming candidate rows")
	}
	incomplete := false
	for name, report := range reports {
		if !previewCoverageFrom(report, len(selected.Classes[name].Roots)).EvaluationComplete {
			incomplete = true
		}
	}
	result := struct {
		Classes []previewClassResult `json:"classes"`
	}{Classes: []previewClassResult{}}
	for _, name := range names {
		class := source.Storage.Classes[name]
		report := reports[name]
		rows, summary := a.previewRows(ctx, class, report)
		result.Classes = append(result.Classes, previewClassResult{
			Coverage:   previewCoverageFrom(report, len(class.Roots)),
			Class:      name,
			Judged:     class.Judgment != nil,
			Matched:    report.MatchedCandidates,
			Eligible:   report.EligibleCandidates,
			Candidates: rows,
			Summary:    summary,
		})
	}
	envelope.Result = result
	if ctx.Err() != nil || incomplete {
		reason := "preview stopped at its run budget before every candidate was decided"
		envelope.Limits = contract.Limits{Limited: true, Reason: &reason}
	}
	return envelope, contract.ExitOK
}

func (a *App) previewRows(ctx context.Context, class config.Class, report storageeval.Report) ([]previewCandidate, map[string]int) {
	remote := "origin"
	if class.VcsSynced != nil {
		remote = class.VcsSynced.Remote
	}
	summary := map[string]int{}
	rows := make([]previewCandidate, 0, len(report.MatchedPaths))
	seen := map[string]bool{}
	appendRow := func(path, reason string, ageDays int, decision string, predicted bool) {
		if seen[path] {
			return
		}
		seen[path] = true
		summary[decision]++
		rows = append(rows, previewCandidate{Path: path, AgeDays: ageDays, Decision: decision, Reason: reason, Predicted: predicted})
		if a.Progress != nil {
			data, _ := json.Marshal(rows[len(rows)-1])
			fmt.Fprintln(a.Progress, string(data))
		}
	}
	eligible := map[string]bool{}
	for _, candidate := range report.Candidates {
		eligible[candidate.Path] = true
		appendRow(candidate.Path, "eligible now: every admission gate passed", ageDays(candidate.AgeTime, a.Now()), "reclaim", false)
	}
	if class.Judgment == nil {
		// A mechanical class needs no prediction: its withheld candidates are
		// exactly the keeps its gates already recorded.
		for _, candidate := range withheld(report) {
			if !eligible[candidate.Path] {
				appendRow(candidate.Path, candidate.Reason, ageDays(candidate.AgeTime, a.Now()), "keep", false)
			}
		}
		sort.Slice(rows, func(i, j int) bool { return rows[i].Path < rows[j].Path })
		return rows, summary
	}
	// Judged classes: predict the host pass of the next judge run from live
	// evidence — no fetch, no document write. Candidates the host pass cannot
	// decide would go to the model; preview reports them as needing it.
	rules := hostPolicyForClass(class, a.Now())
	collector := judgment.NewCollector()
	paths := make([]string, 0)
	for _, candidate := range withheld(report) {
		if !eligible[candidate.Path] {
			paths = append(paths, candidate.Path)
		}
	}
	sort.Strings(paths)
	for _, path := range paths {
		if ctx.Err() != nil {
			break
		}
		e := previewEvidence(ctx, collector, path, remote)
		if verdict, decided := judgment.HostVerdictForPolicy(e, rules); decided {
			decision := verdict.Decision
			if decision != "reclaim" {
				decision = "keep"
			}
			appendRow(path, "predicted host verdict: "+verdict.Reason, previewAgeDays(e), decision, true)
			continue
		}
		appendRow(path, "predicted host verdict: evidence is complete and ambiguous; the model judges this tree", previewAgeDays(e), "needs_model", true)
	}
	for _, path := range report.MatchedPaths {
		if !seen[path] {
			appendRow(path, "indeterminate: preview deadline exhausted before a decision", 0, "keep", false)
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Path < rows[j].Path })
	return rows, summary
}

func withheld(report storageeval.Report) []storageeval.Candidate {
	out := append([]storageeval.Candidate{}, report.Withheld...)
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

func ageDays(at time.Time, now time.Time) int {
	if at.IsZero() {
		return 0
	}
	return max(0, int(now.Sub(at).Hours()/24))
}

func previewAgeDays(e judgment.Evidence) int {
	mtime, err := time.Parse(time.RFC3339Nano, e.DirectoryMtime)
	if err != nil {
		return 0
	}
	return ageDays(mtime, time.Now())
}

// previewEvidence assembles the judgment evidence shape from read-only
// probes: the local snapshot, live remote preservation, and the completion
// verdict. It is the judge's collection minus the fetch, so proofs needing
// objects only a fetch would supply surface as problems and fail closed.
func previewEvidence(ctx context.Context, collector *judgment.Collector, path, remote string) judgment.Evidence {
	e, err := judgment.Snapshot(ctx, path)
	if err != nil {
		e.Problem = "local evidence unavailable"
		return e
	}
	if verdict := vcs.SyncedContext(ctx, path, remote); verdict.Status == vcs.SyncPassed {
		e.RemoteEvidence = append(e.RemoteEvidence, remote+" live advertisement preserves HEAD: "+verdict.Reason)
	}
	head, err := vcs.HeadCommitContext(ctx, path)
	if err != nil {
		e.Problem = "head unavailable"
		return e
	}
	completion := collector.Completion(ctx, path, remote, head, judgment.CompletionOptions{PatchEquivalence: true, GitHubPulls: true})
	e.Completion, e.CompletionReason, e.Problem = completion.State, completion.Reason, completion.Problem
	e.RemoteEvidence = append(e.RemoteEvidence, completion.Citations...)
	if strings.TrimSpace(e.Completion) == "" {
		e.Completion = "unresolved"
		e.CompletionReason = "completion was not established"
	}
	return e
}

// Preview must preserve a class timeout even when its longer parent is live.
type previewCoverage struct {
	State              string   `json:"state"`
	DiscoveryComplete  bool     `json:"discovery_complete"`
	EvaluationComplete bool     `json:"evaluation_complete"`
	Reasons            []string `json:"reasons"`
}

func previewCoverageFrom(report storageeval.Report, expectedRoots int) previewCoverage {
	c := previewCoverage{State: report.State, DiscoveryComplete: len(report.Roots) > 0 && len(report.Roots) == expectedRoots, EvaluationComplete: report.State == "healthy" && !report.Truncated, Reasons: []string{}}
	for _, root := range report.Roots {
		if !root.DiscoveryComplete {
			c.DiscoveryComplete = false
			c.Reasons = append(c.Reasons, root.Path+": "+root.Status+": "+root.Error)
		}
	}
	for _, assertion := range report.Assertions {
		if assertion.Status == "failed" {
			c.EvaluationComplete = false
			c.Reasons = append(c.Reasons, assertion.Name)
		}
	}
	if report.Truncated {
		c.Reasons = append(c.Reasons, "evaluation or discovery budget exhausted")
	}
	if !c.DiscoveryComplete {
		c.EvaluationComplete = false
	}
	return c
}
