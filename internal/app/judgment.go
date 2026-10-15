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
	"sync"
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
	ModelDeferred      int    `json:"model_deferred"`
	SkippedRateLimited int    `json:"skipped_rate_limited"`
	ResetAt            string `json:"reset_at,omitempty"`
}

// judgeHostPassMax is the floor of how many candidates one judge run collects
// host evidence for. Collection runs bounded git status and containment
// probes, so a small window rotates across runs rather than sweeping every
// tree each tick. When the backlog exceeds the floor, the pass scales up to
// judgeHostPassCeiling so mechanically-decidable candidates do not queue for
// days behind a fixed window: host decisions never consume model slots, and
// the run deadline still bounds the sweep.
const (
	judgeHostPassMax     = 150
	judgeHostPassCeiling = 600
)

// judgeHostPass scales the evidence window with the backlog: the floor while
// the backlog is small, the whole backlog up to the ceiling once it is not.
func judgeHostPass(backlog int) int {
	if backlog <= judgeHostPassMax {
		return backlog
	}
	if backlog > judgeHostPassCeiling {
		return judgeHostPassCeiling
	}
	return backlog
}

// judgeCollectWorkers bounds parallel evidence collection. Probes are
// subprocess- and network-bound, not CPU-bound; a small pool keeps a scaled
// host pass inside the run deadline without loading a busy host.
const judgeCollectWorkers = 4

// hostPolicyForClass derives the host-verdict prescription from the class.
func hostPolicyForClass(cl config.Class, now time.Time) judgment.HostPolicy {
	p := judgment.HostPolicy{Now: now}
	if cl.Destroy != nil {
		p.IgnorableUntracked = append([]string{}, cl.Destroy.IgnorableUntracked...)
		if cl.Destroy.Salvage == "patch" && cl.Destroy.SalvageRoot != "" && cl.Destroy.UniqueWorkSalvageAfterHours > 0 {
			p.SalvageUniqueAfter = time.Duration(cl.Destroy.UniqueWorkSalvageAfterHours) * time.Hour
			p.SalvageConfigured = true
		}
	}
	return p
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
	schedule, saveCursor, err := evaluationSchedule(nil, "judge:"+request.Class, pointerValue(source.Identity.Digest))
	if err != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "maintenance_state_unavailable", "judgment cursor could not be read", nil)
	}
	schedule.Window = judgeHostPassCeiling
	result := judgeResult{Classes: []judgeClassResult{}}
	envelope.Result = result
	// The publisher is needed only for candidates host evidence cannot decide;
	// its absence is reported after host verdicts are published.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	ctx = scheduledContext(ctx, schedule)
	names = storageeval.ScheduledClasses(ctx, names)
	publisherExit := contract.ExitOK
	collector := judgment.NewCollector()
	for _, name := range names {
		storageeval.BeginScheduledClass(ctx, name)
		cl := storage.Classes[name]
		j := cl.Judgment
		policy, err := judgment.Policy(j.PolicyRoot, j.Policy)
		if err != nil {
			return envelope, envelope.Fail(contract.ExitRefusal, "judgment_document_invalid", "the policy could not be read within the config checkout", nil)
		}
		report := storageeval.EvaluateContext(storageeval.WithDiscoveryOnly(ctx), name, cl, a.Now())
		if err := saveCursor(); err != nil {
			return envelope, envelope.Fail(contract.ExitOperational, "maintenance_state_unavailable", "judgment cursor could not be saved", nil)
		}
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
		// citation (retain), incomplete evidence (uncertain), clean and
		// contained in origin (reclaim), or — under the class prescription —
		// a clean tree whose only untracked content is configured known
		// artifacts, or past the salvage age with undelivered unique work.
		// One pass collects a scaled rotating window; only candidates whose
		// work is genuinely ambiguous need the model, and max_items bounds
		// that set alone.
		total := len(paths)
		pass := paths
		if len(pass) > judgeHostPass(total) {
			pass = pass[:judgeHostPass(total)]
		}
		hostRules := hostPolicyForClass(cl, a.Now())
		remote := "origin"
		if cl.VcsSynced != nil {
			remote = cl.VcsSynced.Remote
		}
		// Evidence collection is subprocess-bound: a small worker pool keeps a
		// scaled window inside the run deadline. Verdicts and model-slot
		// accounting stay sequential in pass order, so publication is
		// deterministic and the cursor is stable.
		collectCtx, stopCollect := context.WithTimeout(ctx, 7*time.Minute)
		collected := collectPassEvidence(collectCtx, collector, pass, remote)
		stopCollect()
		window := judgeEvidenceWindow(ctx, collected, hostRules, max)
		host, evidence := window.Host, window.Model
		modelDeferred, firstDeferred, visited := window.ModelDeferred, window.FirstDeferred, window.Visited
		limited := schedule.Deferred || visited < total || modelDeferred > 0 || window.Missing > 0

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
		backoff, backoffErr := judgment.PublisherBackoff(a.Now(), nil)
		recovered := backoff.Recovered
		attemptID := ""
		if backoffErr == nil && !backoff.Active(a.Now()) && len(evidence) > 0 {
			var allowed bool
			backoff, allowed, backoffErr = judgment.BeginPublisherAttempt(a.Now())
			recovered = recovered || backoff.Recovered
			if allowed {
				attemptID = backoff.AttemptID
			}
		}
		if recovered && backoffErr == nil {
			envelope.Warnings = append(envelope.Warnings, contract.Warn("judgment_publisher_state_recovered", "invalid or excessive publisher backoff was bounded and atomically rewritten", map[string]any{"class": name, "reset_at": backoff.ResetAt}))
		}
		options := judgment.PublishOptions{OnRateLimit: func(provider *judgment.ProviderError) error {
			backoff, backoffErr = judgment.PublisherBackoff(a.Now(), provider)
			provider.ResetAt = backoff.ResetAt
			return backoffErr
		}}
		// Our own pre-armed fallback permits this attempt; any other active
		// deadline (including a failed state transaction) defers model work.
		if attemptID == "" && backoff.Active(a.Now()) {
			options.RateLimitResetAt = backoff.ResetAt
		}
		publishCtx, stopPublish := context.WithTimeout(context.Background(), 2*time.Minute)
		published, code, err := judgment.Publish(publishCtx, j.Document, j.AuthorityID, policy, evidence, host, kept, previous.Document.Publisher, last, a.Now(), nil, options)
		stopPublish()
		failureCode := code
		var provider *judgment.ProviderError
		_ = errors.As(err, &provider)
		if attemptID != "" && backoffErr == nil {
			backoffErr = judgment.FinishPublisherAttempt(a.Now(), attemptID)
		}
		if backoffErr != nil {
			failureCode = "maintenance_state_unavailable"
			err = errors.Join(err, &judgment.BackoffPersistenceFailure{Err: backoffErr})
		}
		classResult := judgeClassResult{Class: name, Document: j.Document, Candidates: total, Limited: limited, DeferredYoung: deferred, HostDecided: len(host), ModelJudged: len(evidence) - published.SkippedRateLimited, ModelDeferred: modelDeferred}
		classResult.SkippedRateLimited = published.SkippedRateLimited
		if backoff.Active(a.Now()) && (attemptID == "" || (provider != nil && provider.RateLimited) || backoffErr != nil) {
			classResult.ResetAt = backoff.ResetAt
		}

		hostPaths, modelPaths := map[string]bool{}, map[string]bool{}
		for _, v := range host {
			hostPaths[v.Path] = true
		}
		for _, e := range evidence {
			modelPaths[e.Path] = true
		}
		for _, v := range published.Verdicts {
			if hostPaths[v.Path] || (modelPaths[v.Path] && v.Source == judgment.SourceModel && v.JudgedAt == published.GeneratedAt) {
				classResult.Published++
			} else {
				classResult.Carried++
			}
		}
		if err != nil {
			details := map[string]any{"class": name, "reason": err.Error(), "host_decided": len(host), "model_judged": classResult.ModelJudged, "published": classResult.Published, "carried": classResult.Carried, "document_written": true}
			message := "the model run stopped; verified host and completed model sub-batches were published"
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
			if provider != nil {
				details["provider_error"] = provider
			}
			if classResult.ResetAt != "" {
				details["reset_at"] = classResult.ResetAt
			}
			details["skipped_rate_limited"] = classResult.SkippedRateLimited
			classResult.Limited = true
			result.Limited = true
			result.Classes = append(result.Classes, classResult)
			envelope.Result = result
			exit := contract.ExitRefusal
			// A transport/output failure in a later sub-batch does not undo
			// verified model verdicts already written in this run.
			for _, v := range published.Verdicts {
				if modelPaths[v.Path] && v.Source == judgment.SourceModel && v.JudgedAt == published.GeneratedAt {
					exit = contract.ExitPartial
					break
				}
			}
			if failureCode == "judgment_publisher_rate_limited" || backoffErr != nil {
				if backoffErr != nil {
					exit = contract.ExitOperational
					message = "publisher backoff state failed; model work stopped"
				}
				reportedExit := envelope.Fail(exit, failureCode, message, details)
				if reportedExit > publisherExit {
					publisherExit = reportedExit
				}
				continue
			}
			return envelope, envelope.Fail(exit, failureCode, message, details)
		}
		result.Classes = append(result.Classes, classResult)
		result.Limited = result.Limited || limited
	}
	envelope.Result = result
	if result.Limited {
		reason := "judgment host pass or max_items capped this run; remaining candidates await the next tick"
		if publisherExit != contract.ExitOK {
			reason = "judgment model pass deferred by quota or state failure; host verdicts published and remaining model candidates await reset_at"
		}
		envelope.Limits.Limited = true
		envelope.Limits.Reason = &reason
	}
	return envelope, publisherExit
}

// collectPassEvidence gathers host evidence for pass with a bounded worker
// pool. Workers keep draining jobs after cancellation so the sender cannot
// block forever on an unbuffered channel once every receiver has exited.
func collectPassEvidence(ctx context.Context, collector *judgment.Collector, pass []string, remote string) []judgment.Evidence {
	collected := make([]judgment.Evidence, len(pass))
	collectJobs := make(chan int)
	var collectWG sync.WaitGroup
	collectWorkers := judgeCollectWorkers
	if collectWorkers > len(pass) {
		collectWorkers = len(pass)
	}
	for n := 0; n < collectWorkers; n++ {
		collectWG.Add(1)
		go func() {
			defer collectWG.Done()
			for i := range collectJobs {
				if ctx.Err() != nil {
					continue
				}
				candidateCtx, stopCandidate := context.WithTimeout(ctx, 45*time.Second)
				collected[i] = collector.CollectRemote(candidateCtx, pass[i], remote)
				stopCandidate()
			}
		}()
	}
	for i := range pass {
		collectJobs <- i
	}
	close(collectJobs)
	collectWG.Wait()
	return collected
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

type judgeCollectedWindow struct {
	Host                                           []judgment.Verdict
	Model                                          []judgment.Evidence
	ModelDeferred, FirstDeferred, Visited, Missing int
}

// Worker cancellation can leave holes: a receiver may be descheduled before
// its context check while later receivers finish. Preserve every completed
// observation, and keep the cursor before the earliest hole or model deferral.
func judgeEvidenceWindow(ctx context.Context, collected []judgment.Evidence, rules judgment.HostPolicy, maxItems int) judgeCollectedWindow {
	out := judgeCollectedWindow{Host: []judgment.Verdict{}, Model: []judgment.Evidence{}, FirstDeferred: -1}
	deferAt := func(i int) {
		if out.FirstDeferred < 0 {
			out.FirstDeferred = i
		}
	}
	for i, e := range collected {
		if e.Path == "" {
			out.Missing++
			deferAt(i)
			continue
		}
		out.Visited = i + 1
		if verdict, decided := judgment.HostVerdictForPolicy(e, rules); decided {
			out.Host = append(out.Host, verdict)
			continue
		}
		if len(out.Model) >= maxItems || ctx.Err() != nil {
			out.ModelDeferred++
			deferAt(i)
			continue
		}
		out.Model = append(out.Model, e)
	}
	return out
}
