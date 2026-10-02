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
	// Carried counts earlier verdicts present in the written document.
	Carried int `json:"carried"`
	// DeferredYoung counts candidates skipped because no verdict issued now
	// would outlive the time they need to pass the age gate.
	DeferredYoung int `json:"deferred_young"`
	// HostDecided counts verdicts decided from host evidence without the model.
	HostDecided int `json:"host_decided"`
	// ModelJudged counts candidates submitted to the publisher phase this run.
	ModelJudged int `json:"model_judged"`
	// ModelDeferred counts candidates that needed the model beyond max_items.
	ModelDeferred int `json:"model_deferred"`
}

// judgeHostPassMax bounds how many candidates one judge run collects host
// evidence for. Collection runs bounded git status and containment probes, so
// the window rotates across runs rather than sweeping every tree each tick.
const judgeHostPassMax = 150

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
	// The publisher is needed only for candidates host evidence cannot decide;
	// its absence is reported after host verdicts are published.
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Minute)
	defer cancel()
	collector := judgment.NewCollector()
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
		previous := storageeval.JudgmentProbe(cl, a.Now())
		carry, held := carriedVerdicts(previous)
		horizon := judgmentAgeHorizon(cl, report, a.Now())
		paths := []string{}
		seen := map[string]bool{}
		deferred := 0
		all := append(append(append([]storageeval.Candidate{}, report.Candidates...), report.Retained...), report.Withheld...)
		for _, c := range all {
			if !seen[c.Path] && (c.Reason == "" || strings.HasPrefix(c.Reason, "needs_judgment:") || strings.HasPrefix(c.Reason, "judgment_state_changed:") || c.Reason == "eligible") {
				seen[c.Path] = true
				// A fresh reclaim verdict is carried, not re-judged: re-judging
				// spends a slot and can only replace an admission with another.
				if held[c.Path] && !strings.HasPrefix(c.Reason, "judgment_state_changed:") {
					continue
				}
				// A verdict expires before a tree this young can pass the age
				// gate, so judging it now spends a slot on an admission that
				// can never be used.
				if !c.AgeTime.IsZero() && c.AgeTime.After(horizon) {
					deferred++
					continue
				}
				paths = append(paths, c.Path)
			}
		}
		sort.Strings(paths)
		// Rotate past the previous batch even after TTL expiry: this is scheduling
		// evidence only, never admission. A fresh readable batch supplies the cursor.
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
		// Host evidence decides most candidates without the model: no origin
		// citation (retain), incomplete evidence (uncertain), or clean and
		// contained in origin (reclaim). One pass collects a bounded rotating
		// window; only candidates with origin evidence and local changes need
		// the model, and max_items bounds that set alone.
		total := len(paths)
		pass := paths
		if len(pass) > judgeHostPassMax {
			pass = pass[:judgeHostPassMax]
		}
		host := []judgment.Verdict{}
		evidence := []judgment.Evidence{}
		modelDeferred := 0
		// The cursor stops before the first candidate deferred for want of a
		// model slot, so the next run starts there instead of rotating past it.
		firstDeferred := -1
		visited := 0
		for i, p := range pass {
			if ctx.Err() != nil {
				break
			}
			visited = i + 1
			remote := "origin"
			if cl.VcsSynced != nil {
				remote = cl.VcsSynced.Remote
			}
			e := collector.CollectRemote(ctx, p, remote)
			if v, decided := judgment.HostVerdict(e); decided {
				host = append(host, v)
				continue
			}
			if len(evidence) >= max {
				modelDeferred++
				if firstDeferred < 0 {
					firstDeferred = i
				}
				continue
			}
			evidence = append(evidence, e)
		}
		limited := visited < total || modelDeferred > 0
		if limited {
			reason := "judgment host pass or max_items capped this run; remaining candidates await the next tick"
			envelope.Limits.Limited = true
			envelope.Limits.Reason = &reason
		}
		switch {
		case firstDeferred > 0:
			last = pass[firstDeferred-1]
		case firstDeferred == 0:
			// Keep the previous cursor; the first candidate waits for a slot.
		case visited > 0:
			last = pass[visited-1]
		}
		live := map[string]bool{}
		for _, c := range all {
			live[c.Path] = !strings.HasPrefix(c.Reason, "judgment_state_changed:")
		}
		kept := carry[:0]
		for _, v := range carry {
			if live[v.Path] {
				kept = append(kept, v)
			}
		}
		published, code, err := judgment.Publish(ctx, j.Document, j.AuthorityID, policy, evidence, host, kept, previous.Document.Publisher, last, a.Now(), nil)
		classResult := judgeClassResult{Class: name, Document: j.Document, Candidates: total, Limited: limited, DeferredYoung: deferred, HostDecided: len(host), ModelJudged: len(evidence), ModelDeferred: modelDeferred}
		hostPaths, modelPaths := map[string]bool{}, map[string]bool{}
		for _, v := range host {
			hostPaths[v.Path] = true
		}
		for _, e := range evidence {
			modelPaths[e.Path] = true
		}
		for _, v := range published.Verdicts {
			if hostPaths[v.Path] || (modelPaths[v.Path] && v.Source == judgment.SourceModel && published.ModelFailure == "") {
				classResult.Published++
			} else {
				classResult.Carried++
			}
		}
		if err != nil {
			details := map[string]any{"class": name, "reason": err.Error(), "host_decided": len(host), "model_judged": classResult.ModelJudged, "published": classResult.Published, "carried": classResult.Carried, "document_written": true}
			message := "the model run failed closed; host verdicts were published"
			var publication *judgment.PublicationFailure
			if errors.As(err, &publication) {
				if publication.Stage == "checkpoint" {
					classResult.ModelJudged = 0
					details["model_judged"] = 0
				}
				details["document_written"] = publication.DocumentWritten
				details["document_durability_confirmed"] = publication.DurabilityConfirmed
				details["publication_stage"] = publication.Stage
				message = "judgment document publication failed"
			}
			var failure *judgment.PublisherFailure
			if errors.As(err, &failure) {
				details["publisher_failure"] = failure
			}
			result.Classes = append(result.Classes, classResult)
			envelope.Result = result
			return envelope, envelope.Fail(contract.ExitRefusal, code, message, details)
		}
		result.Classes = append(result.Classes, classResult)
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

// carriedVerdicts returns every previous unexpired decision, stamped with its
// original judgment time, and the set of reclaim paths to skip re-judging. An
// unreadable or stale document carries nothing.
func carriedVerdicts(previous judgment.Probe) ([]judgment.Verdict, map[string]bool) {
	held := map[string]bool{}
	// Publish always writes DefaultTTL. A verdict issued under a shorter TTL
	// would outlive it once carried, so such a document carries nothing.
	if !previous.Answering || previous.Document.TTLSeconds < judgment.DefaultTTL {
		return nil, held
	}
	carry := []judgment.Verdict{}
	for _, v := range previous.Document.Verdicts {
		if previous.Expired(v) {
			continue
		}
		if v.JudgedAt == "" {
			v.JudgedAt = previous.Document.GeneratedAt
		}
		carry = append(carry, v)
		held[v.Path] = v.Decision == "reclaim"
	}
	return carry, held
}

// judgmentAgeHorizon is the newest age a candidate may have and still pass
// the class's age gate before a verdict issued now expires.
func judgmentAgeHorizon(class config.Class, report storageeval.Report, now time.Time) time.Time {
	minAge := class.Age.MinAgeHours
	if report.AgeSelection != nil {
		minAge = report.AgeSelection.SelectedMinAgeHours
	}
	lifetime := time.Duration(judgment.DefaultTTL) * time.Second
	if class.Judgment != nil && class.Judgment.MaxAgeSeconds > 0 && time.Duration(class.Judgment.MaxAgeSeconds)*time.Second < lifetime {
		lifetime = time.Duration(class.Judgment.MaxAgeSeconds) * time.Second
	}
	return now.Add(lifetime).Add(-time.Duration(minAge * float64(time.Hour)))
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
		} else if p.Document.ModelFailure != "" {
			// Host verdicts kept flowing, so the document is fresh; candidates
			// that need the model are waiting on a failed publisher.
			failed := map[string]any{"model_failure": p.Document.ModelFailure}
			for k, v := range details {
				failed[k] = v
			}
			findings = append(findings, finding{"judgment_publisher_unavailable", "critical", "the latest judge run published host verdicts but its model run failed", failed})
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
