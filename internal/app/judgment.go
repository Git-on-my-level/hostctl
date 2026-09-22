package app

import (
	"context"
	"errors"
	"hostctl/internal/config"
	"hostctl/internal/contract"
	"hostctl/internal/judgment"
	storageeval "hostctl/internal/storage/eval"
	"hostctl/internal/supervisor"
	"sort"
	"strings"
	"time"
)

func hasAutoJudgment(s *config.Storage) bool {
	if s != nil {
		for _, c := range s.Classes {
			if c.Eligibility == "auto" && c.Judgment != nil {
				return true
			}
		}
	}
	return false
}

type judgeResult struct {
	Classes []judgeClassResult `json:"classes"`
	Limited bool               `json:"limited"`
}
type judgeClassResult struct {
	Class      string `json:"class"`
	Document   string `json:"document"`
	Candidates int    `json:"candidates"`
	Published  int    `json:"published"`
	Limited    bool   `json:"limited"`
}

func (a *App) runStorageJudge(request Request, source config.Source, envelope contract.Envelope) (contract.Envelope, int) {
	envelope.SideEffectClass = "local_operational_write"
	if source.Identity.State != "ready" {
		return envelope, envelope.Fail(contract.ExitConfig, "config_not_ready", "judgment publication requires a ready config source", contract.ConfigStateDetails(source.Identity))
	}
	storage, err := autoEligibleStorage(source.Storage, request.Class)
	if err != nil {
		if errors.Is(err, errAutoClassUnknown) {
			return envelope, envelope.Fail(contract.ExitRefusal, "storage_class_unknown", err.Error(), nil)
		}
		if errors.Is(err, errAutoClassNotEligible) {
			return envelope, envelope.Fail(contract.ExitRefusal, "auto_class_not_eligible", err.Error(), nil)
		}
		return envelope, envelope.Fail(contract.ExitRefusal, "auto_no_eligible_classes", err.Error(), nil)
	}
	names := []string{}
	for n, c := range storage.Classes {
		if c.Judgment != nil {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	if len(names) == 0 {
		return envelope, envelope.Fail(contract.ExitRefusal, "judgment_not_configured", "no selected auto class declares judgment", nil)
	}
	result := judgeResult{Classes: []judgeClassResult{}}
	envelope.Result = result
	if !judgment.Available() {
		return envelope, envelope.Fail(contract.ExitRefusal, "judgment_publisher_unavailable", "the installed publisher omp must be on PATH or in ~/.bun/bin or ~/.local/bin", nil)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Minute)
	defer cancel()
	fetched := map[string]error{}
	for _, name := range names {
		cl := storage.Classes[name]
		j := cl.Judgment
		policy, err := judgment.Policy(j.PolicyRoot, j.Policy)
		if err != nil {
			return envelope, envelope.Fail(contract.ExitRefusal, "judgment_document_invalid", "the policy could not be read within the config checkout", nil)
		}
		report := storageeval.EvaluateContext(ctx, name, cl, a.Now())
		if report.Truncated || ctx.Err() != nil {
			reason := "judgment discovery did not complete within its bounds"
			envelope.Limits.Limited = true
			envelope.Limits.Reason = &reason
			return envelope, envelope.Fail(contract.ExitRefusal, "judgment_document_invalid", reason, nil)
		}
		for _, assertion := range report.Assertions {
			if assertion.Status == "failed" && assertion.Name != "min_eligible_items" {
				if assertion.Name == "evaluation_complete" {
					reason := "judgment evidence collection stopped before completion"
					envelope.Limits.Limited = true
					envelope.Limits.Reason = &reason
				}
				return envelope, envelope.Fail(contract.ExitRefusal, "judgment_document_invalid", "judgment discovery or scope coverage is incomplete", map[string]any{"class": name, "assertion": assertion.Name})
			}
		}
		// Discovery and gates are bounded; candidate evidence never recursively sizes trees.
		paths := []string{}
		seen := map[string]bool{}
		all := append(append(append([]storageeval.Candidate{}, report.Candidates...), report.Retained...), report.Withheld...)
		for _, c := range all {
			if !seen[c.Path] && (c.Reason == "" || strings.HasPrefix(c.Reason, "needs_judgment:") || strings.HasPrefix(c.Reason, "judgment_state_changed:") || c.Reason == "eligible") {
				seen[c.Path] = true
				paths = append(paths, c.Path)
			}
		}
		sort.Strings(paths)
		// Rotate past the previous batch even after TTL expiry: this is scheduling
		// evidence only, never admission. A fresh readable batch supplies the cursor.
		previous := storageeval.JudgmentProbe(cl, a.Now())
		last := previous.Document.LastPath
		if last != "" {
			i := sort.SearchStrings(paths, last)
			for i < len(paths) && paths[i] <= last {
				i++
			}
			paths = append(append([]string{}, paths[i:]...), paths[:i]...)
		}
		max := j.MaxItems
		if max == 0 {
			max = 20
		}
		limited := len(paths) > max
		if limited {
			reason := "judgment max_items capped this run; remaining candidates await the next tick"
			envelope.Limits.Limited = true
			envelope.Limits.Reason = &reason
		}
		total := len(paths)
		if limited {
			paths = paths[:max]
		}
		evidence := []judgment.Evidence{}
		for _, p := range paths {
			evidence = append(evidence, judgment.Collect(ctx, p, fetched))
		}
		if len(paths) > 0 {
			last = paths[len(paths)-1]
		}
		_, code, err := judgment.Publish(ctx, j.Document, j.AuthorityID, policy, evidence, last, a.Now(), nil)
		if err != nil {
			envelope.Result = result
			details := map[string]any{"class": name, "reason": err.Error()}
			var failure *judgment.PublisherFailure
			if errors.As(err, &failure) {
				details["publisher_failure"] = failure
			}
			return envelope, envelope.Fail(contract.ExitRefusal, code, "judgment publication failed closed", details)
		}
		result.Classes = append(result.Classes, judgeClassResult{name, j.Document, total, len(evidence), limited})
		result.Limited = result.Limited || limited
	}
	envelope.Result = result
	if result.Limited {
		reason := "judgment max_items capped this run; remaining candidates await the next tick"
		envelope.Limits.Limited = true
		envelope.Limits.Reason = &reason
	}
	return envelope, contract.ExitOK
}
func (a *App) addJudgmentHealth(result map[string]any, source config.Source, reports map[string]storageeval.Report, envelope *contract.Envelope) {
	findings := result["findings"].([]finding)
	has := false
	names := []string{}
	for n, c := range source.Storage.Classes {
		if c.Judgment != nil {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		cl := source.Storage.Classes[name]
		has = true
		p := storageeval.JudgmentProbe(cl, a.Now())
		maxAge := cl.Judgment.MaxAgeSeconds
		if maxAge == 0 {
			maxAge = judgment.DefaultTTL
		}
		details := map[string]any{"class": name, "document": cl.Judgment.Document, "max_age_seconds": maxAge}
		if !p.Answering {
			findings = append(findings, finding{p.Code, "critical", p.Reason, details})
		}
		waiting := 0
		for _, c := range reports[name].Withheld {
			if strings.HasPrefix(c.Reason, "needs_judgment:") || strings.HasPrefix(c.Reason, "judgment_state_changed:") {
				waiting++
			}
		}
		if waiting > 0 && (!p.Answering || len(p.Document.Verdicts) == 0) {
			findings = append(findings, finding{"needs_judgment_without_fresh_verdicts", "critical", "candidates await judgment without fresh verdicts", map[string]any{"class": name, "waiting": waiting}})
		}
		// PATH and environment are necessary but insufficient proof of usable model
		// access: require a fresh successful publisher document as runtime evidence.
		if !judgment.Available() || !p.Answering {
			findings = append(findings, finding{"judgment_publisher_unavailable", "critical", "publisher readiness needs omp on PATH and a fresh verified judge run", details})
		}
	}
	if !has {
		return
	}
	if hasAutoJudgment(source.Storage) {
		adapter, spec, paths, _, err := a.supervisorInputs(source)
		state := supervisor.State{}
		if observer, ok := adapter.(interface {
			ObserveJudgment(config.Supervisor, supervisor.Paths, time.Time) supervisor.State
		}); ok && err == nil {
			state = observer.ObserveJudgment(spec, paths, a.Now())
		}
		if err != nil || !state.Loaded || !state.Installed {
			findings = append(findings, finding{"judgment_unit_not_loaded", "critical", "the prescribed judgment supervisor unit is absent, unloaded, or drifted", map[string]any{}})
		}
	}
	result["findings"] = findings
	envelope.NextActions = append(envelope.NextActions, contract.Message{Code: "next_storage_judge", Message: "Run hostctl storage judge to publish fresh verified verdicts", Details: map[string]any{"argv": []string{"hostctl", "storage", "judge"}}}, contract.Message{Code: "next_judgment_supervisor", Message: "Use hostctl supervisor plan --operation install, then hostctl supervisor apply --plan PATH; repeat with enable", Details: map[string]any{"argv": []string{"hostctl", "supervisor", "plan", "--operation", "install"}}})
}
