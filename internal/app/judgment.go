package app

import (
	"context"
	"errors"
	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/judgment"
	"github.com/Git-on-my-level/hostctl/internal/recovery"
	storageeval "github.com/Git-on-my-level/hostctl/internal/storage/eval"
	"github.com/Git-on-my-level/hostctl/internal/supervisor"
	"sort"
	"strings"
	"sync"
	"time"
)

func hasAutoJudgment(s *config.Storage) bool {
	if s != nil {
		for _, c := range s.Classes {
			if c.Eligibility == "auto" && c.Judgment != nil && !c.EphemeralReclaim() {
				return true
			}
		}
	}
	return false
}

type judgeResult struct {
	Classes         []judgeClassResult     `json:"classes"`
	RecoveryReviews []recoveryReviewResult `json:"recovery_reviews,omitempty"`
	Limited         bool                   `json:"limited"`
}

// recoveryReviewResult reports one class's retained-recovery review pass.
type recoveryReviewResult struct {
	Class    string `json:"class"`
	Document string `json:"document"`
	// AuthorityID and AuthorityAssurance say who answers and how strongly
	// the responder is attributed.
	AuthorityID        string `json:"authority_id,omitempty"`
	AuthorityAssurance string `json:"authority_assurance,omitempty"`
	recovery.ReviewStats
	Written bool   `json:"written"`
	Limited bool   `json:"limited"`
	Error   string `json:"error,omitempty"`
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
	ModelDeferred              int    `json:"model_deferred"`
	SkippedRateLimited         int    `json:"skipped_rate_limited"`
	ResetAt                    string `json:"reset_at,omitempty"`
	Matched                    int    `json:"matched"`
	CoverageKnown              bool   `json:"coverage_known"`
	UnevaluatedRemaining       int    `json:"unevaluated_remaining"`
	TransientRemaining         int    `json:"transient_remaining"`
	TransientRetries           int    `json:"transient_retries"`
	TransientDeferred          int    `json:"transient_deferred"`
	UnchangedCarried           int    `json:"unchanged_carried"`
	SizeMeasurementsIncomplete int    `json:"size_measurements_incomplete"`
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

// judgeDefaultRun is the whole judge run's deadline when no judged class
// prescribes run_timeout_seconds. Seven tenths of the run is the host
// evidence window; the rest is left for the model and publication.
const judgeDefaultRun = 10 * time.Minute

// judgeRunTimeout is the largest run_timeout_seconds among the judged classes,
// never below the default. Discovery, evidence collection and the model share
// one run deadline, so a host whose discovery alone takes most of the default
// prescribes a longer run rather than publishing almost nothing.
func judgeRunTimeout(storage *config.Storage, names []string) time.Duration {
	run := judgeDefaultRun
	for _, name := range names {
		if j := storage.Classes[name].Judgment; j != nil {
			if d := time.Duration(j.RunTimeoutSeconds) * time.Second; d > run {
				run = d
			}
		}
	}
	return run
}

// judgeCollectWindow scales the host evidence window with the run deadline.
func judgeCollectWindow(run time.Duration) time.Duration { return run * 7 / 10 }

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
		if c.Judgment != nil && !c.EphemeralReclaim() {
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
	schedule.Window = -1
	result := judgeResult{Classes: []judgeClassResult{}}
	envelope.Result = result
	// The publisher is needed only for candidates host evidence cannot decide;
	// its absence is reported after host verdicts are published.
	run := judgeRunTimeout(storage, names)
	ctx, cancel := context.WithTimeout(context.Background(), run)
	defer cancel()
	ctx = scheduledContext(ctx, schedule)
	names = storageeval.ScheduledClasses(ctx, names)
	judgedClasses := map[string]config.Class{}
	for _, name := range names {
		judgedClasses[name] = storage.Classes[name]
	}
	// Discover through the same dependency-aware class pool as automatic
	// evaluation. Publication stays sequential, after every group has joined, so
	// saving the checkpoint cannot race a still-running discovery transaction.
	judgedStorage := *storage
	judgedStorage.Classes = judgedClasses
	reports := evaluateClassesContext(storageeval.WithDiscoveryOnly(ctx), &judgedStorage, a.Now(), nil)
	if err := saveCursor(); err != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "maintenance_state_unavailable", "judgment cursor could not be saved", nil)
	}
	publisherExit := contract.ExitOK
	collector := judgment.NewCollector()
	for _, name := range names {
		cl := storage.Classes[name]
		j := cl.Judgment
		policy, err := judgment.Policy(j.PolicyRoot, j.Policy)
		if err != nil {
			return envelope, envelope.Fail(contract.ExitRefusal, "judgment_document_invalid", "the policy could not be read within the config checkout", nil)
		}
		report := reports[name]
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
		// Discovery gates and evidence binding remain bounded. Size ranking below
		// is scheduling evidence only, separate from admission and model input.
		previous := storageeval.JudgmentProbe(cl, a.Now())
		carry := carriedVerdicts(previous)
		// Recollect reclaim evidence before it can expire during the next
		// judge/plan/apply window. Local equality alone cannot renew it.
		refreshWithin := run + time.Duration(storage.Plans.MaxAgeMinutes)*time.Minute
		prior := reusableJudgeVerdicts(previous, carry, refreshWithin)
		horizon := judgmentAgeHorizon(cl, report, a.Now())
		paths := []string{}
		seen := map[string]bool{}
		deferred := 0
		all := append(append(append([]storageeval.Candidate{}, report.Candidates...), report.Retained...), report.Withheld...)
		for _, c := range all {
			if !seen[c.Path] && (c.Reason == "" || strings.HasPrefix(c.Reason, "needs_judgment:") || strings.HasPrefix(c.Reason, "judgment_state_changed:") || c.Reason == "eligible") {
				seen[c.Path] = true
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
		orderJudgePaths(paths, previous, nil, refreshWithin)
		sizes, sizeIncomplete := judgeSizes(ctx, paths)
		orderJudgePaths(paths, previous, sizes, refreshWithin)
		ready := paths[:0]
		transientDeferred := 0
		for _, path := range paths {
			if v, ok := prior[path]; ok && judgment.TransientVerdict(v) && !judgment.RetryDue(v, a.Now()) {
				transientDeferred++
				continue
			}
			ready = append(ready, path)
		}
		paths = ready
		last := previous.Document.LastPath
		max := j.MaxItems
		if max == 0 {
			max = 20
		}
		// Host evidence decides most candidates without the model: no origin
		// citation (retain), incomplete evidence (uncertain), clean and
		// contained in origin (reclaim), or — under the class prescription —
		// a clean tree whose only untracked content is configured known
		// artifacts, or past the salvage age with undelivered unique work.
		// One pass collects a scaled priority window; only candidates whose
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
		collectCtx, stopCollect := context.WithTimeout(ctx, judgeCollectWindow(run))
		collected := collectPassEvidenceWithPrevious(collectCtx, collector, pass, remote, prior)
		stopCollect()
		publisherContract := storageeval.PublisherContract(j)
		windowMax := max
		if publisherContract.HostOnly() {
			// max_items bounds model calls; with no model every collected
			// candidate gets its host verdict this run.
			windowMax = len(collected) + 1
		}
		window := judgeEvidenceWindow(ctx, collected, hostRules, windowMax)
		// Re-read after collection: a refusal must suppress both new answers
		// and carried rows, even when the candidate changed during discovery.
		refusals := storageeval.JudgmentProbe(cl, a.Now())
		host, evidence := withoutRemovalRefusals(refusals, window.Host, window.Model)
		if publisherContract.HostOnly() {
			// No model is prescribed: what the host cannot decide is kept by
			// an explicit host verdict, and no publisher quota is touched.
			host, evidence = append(host, judgment.UndecidedByHost(evidence)...), nil
		}
		modelDeferred, firstDeferred, visited := window.ModelDeferred, window.FirstDeferred, window.Visited
		transientRetries := 0
		unchanged := 0
		for _, e := range collected {
			if e.Unchanged {
				unchanged++
				continue
			}
			if v, ok := prior[e.Path]; ok && judgment.TransientVerdict(v) {
				transientRetries++
			}
		}
		for i, v := range host {
			host[i] = judgment.StampTransientRetry(v, prior[v.Path], a.Now())
		}
		limited := schedule.Deferred || visited < total || modelDeferred > 0 || window.Missing > 0 || transientDeferred > 0 || sizeIncomplete > 0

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
		carriedByPath := verdictsByPath(carry)
		for _, e := range collected {
			if e.Path != "" {
				// An intentional remote refresh is not a local state change.
				// Preserve the still-valid carry until a new answer supersedes
				// it; composePublication gives fresh host/model rows precedence.
				live[e.Path] = judgeCarryMatches(e, carriedByPath)
			}
		}
		kept := carry[:0]
		for _, v := range carry {
			if live[v.Path] && refusals.RefusalsUnreadable == "" && !refusals.RefusalActive(v.Path, v.StateDigest) {
				kept = append(kept, v)
			}
		}
		// A host-only contract has no publisher: it never reads, repairs or
		// fails on the shared publisher backoff state.
		var backoff judgment.RateLimitState
		var backoffErr error
		if !publisherContract.HostOnly() {
			backoff, backoffErr = judgment.PublisherBackoff(a.Now(), nil)
		}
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
		options := judgment.PublishOptions{Contract: publisherContract, OnRateLimit: func(provider *judgment.ProviderError) error {
			backoff, backoffErr = judgment.PublisherBackoff(a.Now(), provider)
			provider.ResetAt = backoff.ResetAt
			return backoffErr
		}}
		// Our own pre-armed fallback permits this attempt; any other active
		// deadline (including a failed state transaction) defers model work.
		if attemptID == "" && backoff.Active(a.Now()) {
			options.RateLimitResetAt = backoff.ResetAt
		}
		publishCtx, stopPublish := context.WithTimeout(context.Background(), publishBudget(ctx))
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
		classResult.TransientRetries, classResult.TransientDeferred = transientRetries, transientDeferred
		classResult.UnchangedCarried, classResult.SizeMeasurementsIncomplete = unchanged, sizeIncomplete
		judgeCoverage(&classResult, report.MatchedPaths, storageeval.JudgmentProbe(cl, a.Now()))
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
			// The recovery review answers to its own authority, not the model
			// publisher, so a publisher outage must not stall it.
			a.runRecoveryReviews(storage, names, &result, &envelope)
			return envelope, envelope.Fail(exit, failureCode, message, details)
		}
		result.Classes = append(result.Classes, classResult)
		result.Limited = result.Limited || limited
	}
	a.runRecoveryReviews(storage, names, &result, &envelope)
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
	return collectPassEvidenceWithPrevious(ctx, collector, pass, remote, nil)
}

func collectPassEvidenceWithPrevious(ctx context.Context, collector *judgment.Collector, pass []string, remote string, previous map[string]judgment.Verdict) []judgment.Evidence {
	return collectPassEvidenceUsing(ctx, pass, remote, previous, collector.WithFetchContext(ctx).CollectRemote, judgment.Snapshot)
}

func collectPassEvidenceUsing(ctx context.Context, pass []string, remote string, previous map[string]judgment.Verdict, collect func(context.Context, string, string) judgment.Evidence, snapshot func(context.Context, string) (judgment.Evidence, error)) []judgment.Evidence {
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
				if v, ok := previous[pass[i]]; ok && !judgment.TransientVerdict(v) && len(v.StateDigest) == 64 {
					if current, err := snapshot(candidateCtx, pass[i]); err == nil && current.StateDigest == v.StateDigest {
						current.Unchanged = true
						collected[i] = current
						stopCandidate()
						continue
					}
				}
				collected[i] = collect(candidateCtx, pass[i], remote)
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

// carriedVerdicts preserves original verdict times, never renewing evidence.
// An unreadable, stale or shorter-lived document carries nothing.
func carriedVerdicts(previous judgment.Probe) []judgment.Verdict {
	// Publish always writes DefaultTTL. A verdict issued under a shorter TTL
	// would outlive it once carried, so such a document carries nothing.
	if !previous.Answering || previous.RefusalsUnreadable != "" || previous.Document.TTLSeconds < judgment.DefaultTTL {
		return nil
	}
	carry := []judgment.Verdict{}
	for _, v := range previous.Document.Verdicts {
		if previous.Expired(v) || previous.RefusalActive(v.Path, v.StateDigest) {
			continue
		}
		if v.JudgedAt == "" {
			v.JudgedAt = previous.Document.GeneratedAt
		}
		carry = append(carry, v)
	}
	return carry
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
		if c.Judgment != nil && !c.EphemeralReclaim() {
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
		publisher := storageeval.PublisherContract(cl.Judgment)
		switch {
		case publisher.HostOnly():
			// No publisher is prescribed, so none can be unavailable; a stale
			// or missing document is already its own finding above.
		case !publisher.Available():
			missing := map[string]any{"adapter": publisher.Name()}
			for k, v := range details {
				missing[k] = v
			}
			findings = append(findings, finding{"judgment_publisher_unavailable", "critical", publisher.MissingReason(), missing})
		case !p.Answering:
			findings = append(findings, finding{"judgment_publisher_unavailable", "critical", "publisher readiness needs a fresh verified judge run", details})
		case p.Document.ModelFailure != "":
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
		if e.Unchanged {
			continue
		}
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

// publishBudget is how long one class's model publication may run. It is the
// rest of the run's deadline, never less than two minutes: a delegated agent
// pays a cold start before its first verdict, so a fixed two minutes judged
// only a handful of candidates per run. Publication is detached from the run
// context so that verified verdicts can still be written at the deadline.
func publishBudget(run context.Context) time.Duration {
	budget := 2 * time.Minute
	if deadline, ok := run.Deadline(); ok {
		if remaining := time.Until(deadline); remaining > budget {
			budget = remaining
		}
	}
	return budget
}

// runRecoveryReviews asks the prescribed authority about retained recoveries
// and records the answers. It decides nothing and removes nothing: auto acts
// later, and only on answers that are still attributable, bound and fresh.
// A document it cannot read is never overwritten, so earlier answers survive.
func (a *App) runRecoveryReviews(storage *config.Storage, names []string, result *judgeResult, envelope *contract.Envelope) {
	for _, name := range names {
		cl := storage.Classes[name]
		if cl.Destroy == nil || cl.Destroy.RecoveryReview == nil {
			continue
		}
		review := *cl.Destroy.RecoveryReview
		out := recoveryReviewResult{Class: name, Document: review.Document, AuthorityID: review.AuthorityID, AuthorityAssurance: recovery.AuthorityAssurance(review.AuthorityID)}
		fail := func(reason string) {
			out.Error, out.Limited = reason, true
			result.RecoveryReviews = append(result.RecoveryReviews, out)
			result.Limited = true
			envelope.Warnings = append(envelope.Warnings, contract.Warn("recovery_review_incomplete", "the retained-recovery review did not complete; no answer was lost and nothing was removed", map[string]any{"class": name, "reason": reason}))
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		previous, err := recovery.Read(review.Document)
		if err != nil {
			cancel()
			fail("review document unreadable: " + err.Error())
			continue
		}
		recoveries, malformed, err := recovery.Enumerate(ctx, cl.Destroy.SalvageRoot)
		if err != nil {
			cancel()
			fail("salvage root could not be enumerated: " + err.Error())
			continue
		}
		authority, err := recovery.AuthorityFor(review.AuthorityID, review.Workspace, review.ExchangeDir, cl.Destroy.SalvageRoot, a.Now)
		if a.RecoveryAuthority != nil {
			authority, err = a.RecoveryAuthority(review), nil
		}
		if err != nil {
			cancel()
			fail(err.Error())
			continue
		}
		doc, stats := recovery.Review(ctx, previous, recoveries, malformed, recovery.ReviewOptions{
			Authority: authority, AuthorityID: review.AuthorityID, Workspace: review.Workspace, SubjectRef: review.SubjectRef,
			RegenerableNames: review.RegenerableNames, MaxItems: review.EffectiveMaxItems(),
			MaxAge: time.Duration(review.EffectiveDecisionMaxAgeHours()) * time.Hour, Now: a.Now(),
			Protection: func(ctx context.Context, path string) (string, error) {
				return storageeval.ProtectionMarkerWithin(ctx, path, cl.Destroy.SalvageRoot, cl)
			},
		})
		cancel()
		out.ReviewStats = stats
		if err := recovery.Write(review.Document, doc); err != nil {
			fail("review document could not be written: " + err.Error())
			continue
		}
		out.Written = true
		if stats.Limited() {
			out.Limited = true
			result.Limited = true
			details := map[string]any{"class": name, "deferred": stats.Deferred, "unbound": stats.Unbound, "protection_errors": stats.ProtectionErrors, "read_errors": stats.ReadErrors, "file_errors": stats.FileErrors}
			if probe, ok := authority.(interface{ Available() error }); ok && stats.ReadErrors+stats.FileErrors > 0 {
				if err := probe.Available(); err != nil {
					details["authority_unavailable"] = err.Error()
				}
			}
			envelope.Warnings = append(envelope.Warnings, contract.Warn("recovery_review_incomplete", "some retained recoveries were not asked about or their answers could not be read this run", details))
		}
		result.RecoveryReviews = append(result.RecoveryReviews, out)
	}
}

// Reclaim carries approaching expiry must collect fresh remote evidence and,
// when needed, a new model answer. Retain/uncertain carries keep their TTL.
func reusableJudgeVerdicts(previous judgment.Probe, carry []judgment.Verdict, window time.Duration) map[string]judgment.Verdict {
	out := verdictsByPath(carry)
	for path, v := range out {
		if v.Decision == "reclaim" && previous.ExpiresWithin(v, window) {
			delete(out, path)
		}
	}
	return out
}

func judgeCarryMatches(e judgment.Evidence, previous map[string]judgment.Verdict) bool {
	v, ok := previous[e.Path]
	return ok && v.StateDigest != "" && v.StateDigest == e.StateDigest
}

// withoutRemovalRefusals keeps a live refusal from immediately being replaced
// by another verdict on the same state. It also avoids spending a model call
// on that state. Unreadable refusal evidence cannot authorize publication.
func withoutRemovalRefusals(p judgment.Probe, host []judgment.Verdict, model []judgment.Evidence) ([]judgment.Verdict, []judgment.Evidence) {
	keptHost := host[:0]
	for _, v := range host {
		if p.RefusalsUnreadable == "" && !p.RefusalActive(v.Path, v.StateDigest) {
			keptHost = append(keptHost, v)
		}
	}
	keptModel := model[:0]
	for _, e := range model {
		if p.RefusalsUnreadable == "" && !p.RefusalActive(e.Path, e.StateDigest) {
			keptModel = append(keptModel, e)
		}
	}
	return keptHost, keptModel
}
