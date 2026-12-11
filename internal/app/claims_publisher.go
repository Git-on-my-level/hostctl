package app

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/claims"
	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/lock"
	"github.com/Git-on-my-level/hostctl/internal/storage/procclaims"
	"github.com/Git-on-my-level/hostctl/internal/supervisor"
)

// claimsObservationTimeout bounds one pass over the process table. A pass that
// does not finish in time fails, leaving the previous document to expire.
const claimsObservationTimeout = 30 * time.Second

type publishClaimsResult struct {
	Document      string                   `json:"document"`
	AuthorityID   string                   `json:"authority_id"`
	Published     bool                     `json:"published"`
	GeneratedAt   string                   `json:"generated_at,omitempty"`
	TTLSeconds    int64                    `json:"ttl_seconds"`
	LingerSeconds int64                    `json:"linger_seconds"`
	CoverageRoots []string                 `json:"coverage_roots"`
	Claims        []claims.Claim           `json:"claims"`
	Running       int                      `json:"running"`
	Lingering     int                      `json:"lingering"`
	Observation   publishClaimsObservation `json:"observation"`
	Coordination  string                   `json:"coordination"`
}

type publishClaimsObservation struct {
	Listed     int `json:"listed"`
	Inspected  int `json:"inspected"`
	Exited     int `json:"exited"`
	NotVisible int `json:"not_visible"`
}

func (a *App) observeProcesses(ctx context.Context) (procclaims.Observation, error) {
	if a.ObserveProcesses != nil {
		return a.ObserveProcesses(ctx)
	}
	return procclaims.Observe(ctx)
}

// runStoragePublishClaims is the built-in claims publisher: one complete
// process observation, published atomically as claims-v1 under the fixed
// authority hostctl-processes. Every failure leaves the previous document
// untouched, so its TTL expires and the claim gate fails closed. It never
// takes the storage lock and never attests coordination (see SPEC §11.3).
func (a *App) runStoragePublishClaims(request Request, source config.Source, envelope contract.Envelope) (contract.Envelope, int) {
	envelope.SideEffectClass = "local_operational_write"
	if source.Identity.State != "ready" {
		return envelope, envelope.Fail(contract.ExitConfig, "config_not_ready", "claims publication requires a ready config source", contract.ConfigStateDetails(source.Identity))
	}
	if source.Storage == nil || source.Storage.ClaimsPublisher == nil {
		return envelope, envelope.Fail(contract.ExitRefusal, "claims_publisher_not_prescribed", "the storage prescription declares no claims_publisher", nil)
	}
	prescribed := *source.Storage.ClaimsPublisher
	publication := claims.ProcessPublication{
		Document:      prescribed.Document,
		CoverageRoots: prescribed.CoverageRoots,
		AliasRoots:    publisherClassRoots(source.Storage, prescribed.Document),
		TTL:           time.Duration(prescribed.TTL()) * time.Second,
		Linger:        time.Duration(prescribed.Linger()) * time.Second,
	}
	result := publishClaimsResult{
		Document: publication.Document, AuthorityID: claims.ProcessAuthorityID,
		TTLSeconds: int64(prescribed.TTL()), LingerSeconds: int64(prescribed.Linger()),
		CoverageRoots: append([]string{}, prescribed.CoverageRoots...), Claims: []claims.Claim{},
		Coordination: "not_attested",
	}
	failDetails := func(err error) map[string]any {
		return map[string]any{"error": err.Error(), "document": publication.Document, "previous_document": "untouched"}
	}

	held, err := lock.AcquireClaimsPublisher()
	if err != nil {
		if errors.Is(err, lock.ErrLockHeld) {
			return envelope, envelope.Fail(contract.ExitRefusal, "claims_publish_busy", "another claims publication holds the publisher lock", failDetails(err))
		}
		return envelope, envelope.Fail(contract.ExitOperational, "claims_publish_failed", "the claims publisher lock could not be taken", failDetails(err))
	}
	defer held.Close()

	// Read linger memory before observing: a corrupt memory must not be
	// discovered after an observation that would otherwise drop its claims.
	prior, err := claims.ReadObservedState(publication.Document)
	if err != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "claims_publish_failed", "the publisher's linger state could not be read", failDetails(err))
	}
	// Freshness is dated from before the observation began.
	generated := a.Now()
	ctx, cancel := context.WithTimeout(context.Background(), claimsObservationTimeout)
	defer cancel()
	observation, err := a.observeProcesses(ctx)
	result.Observation = publishClaimsObservation{observation.Listed, observation.Inspected, observation.Exited, observation.NotVisible}
	if err != nil {
		details := failDetails(err)
		details["observation"] = result.Observation
		return envelope, envelope.Fail(contract.ExitOperational, "claims_observation_failed", "the process observation was incomplete, so no claims were published", details)
	}
	document, state, built, err := claims.BuildProcessDocument(publication, observation, prior, generated)
	if err != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "claims_publish_failed", "the claims document could not be derived", failDetails(err))
	}
	if err := claims.WriteProcessPublication(publication.Document, document, state); err != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "claims_publish_failed", "the claims document could not be written", failDetails(err))
	}
	result.Published = true
	result.GeneratedAt = document.GeneratedAt
	result.CoverageRoots = document.CoverageRoots
	result.Claims = document.Claims
	result.Running, result.Lingering = built.Running, built.Lingering
	envelope.Result = result
	if observation.NotVisible > 0 {
		envelope.Warnings = append(envelope.Warnings, contract.Warn("claims_processes_not_visible", "some processes belong to another user or are not readable by this user and could not be claimed", map[string]any{"not_visible": observation.NotVisible}))
	}
	return envelope, contract.ExitOK
}

// addClaimsPublisherHealth makes a silent publisher loud in storage doctor:
// its document is read exactly as the claim gate reads it, and its derived
// unit must be installed and loaded. The document, not a run receipt, is the
// freshness evidence, because only a fresh document lets the gate answer.
func (a *App) addClaimsPublisherHealth(result map[string]any, source config.Source, envelope *contract.Envelope) {
	if source.Storage == nil || source.Storage.ClaimsPublisher == nil {
		return
	}
	p := source.Storage.ClaimsPublisher
	findings := result["findings"].([]finding)
	details := map[string]any{"document": p.Document, "authority_id": claims.ProcessAuthorityID, "ttl_seconds": p.TTL(), "refresh_minutes": p.Refresh()}
	probe := claims.Ask(p.Document, claims.ProcessAuthorityID, a.Now())
	if !probe.Answering {
		evidence := map[string]any{"probe_code": probe.Code}
		for k, v := range details {
			evidence[k] = v
		}
		for k, v := range probe.Details {
			evidence[k] = v
		}
		findings = append(findings, finding{"claims_publisher_not_fresh", "critical", "the built-in claims publisher's document is not fresh: " + probe.Reason, evidence})
	}
	adapter, spec, paths, _, err := a.supervisorInputs(source)
	state := supervisor.State{}
	if observer, ok := adapter.(interface {
		ObserveClaimsPublisher(config.Supervisor, supervisor.Paths, time.Time) supervisor.State
	}); ok && err == nil {
		state = observer.ObserveClaimsPublisher(spec, paths, a.Now())
	}
	unitNeedsInstall := err != nil || !state.Installed || !state.Loaded || len(state.Drift) != 0
	if unitNeedsInstall {
		evidence := map[string]any{"installed": state.Installed, "loaded": state.Loaded, "drift": len(state.Drift), "evidence": state.Evidence}
		if err != nil {
			evidence["error"] = err.Error()
		}
		findings = append(findings, finding{"claims_publisher_unit_not_loaded", "critical", "the derived claims publisher unit is absent, unloaded, or drifted", evidence})
	}
	result["findings"] = findings
	// Drift leaves the unit loaded. The install follow-up uses the same
	// condition as the finding, including when the document is fresh.
	if !probe.Answering || unitNeedsInstall {
		envelope.NextActions = append(envelope.NextActions,
			contract.Message{Code: "next_storage_publish_claims", Message: "Run hostctl storage publish-claims to publish a fresh process-observation claims document", Details: map[string]any{"argv": []string{"hostctl", "storage", "publish-claims"}}},
			contract.Message{Code: "next_claims_publisher_supervisor", Message: "Use hostctl supervisor plan --operation install, then hostctl supervisor apply --plan PATH; repeat with enable", Details: map[string]any{"argv": []string{"hostctl", "supervisor", "plan", "--operation", "install"}}})
	}
}

// publisherClassRoots lists the roots of every class that reads the
// publisher's document, in sorted order. Candidates are asked in these
// spellings, so the publisher maps observed paths onto them.
func publisherClassRoots(storage *config.Storage, document string) []string {
	seen := map[string]bool{}
	roots := []string{}
	for _, class := range storage.Classes {
		if class.ActiveClaim == nil || class.ActiveClaim.Document != document {
			continue
		}
		for _, root := range class.Roots {
			if !seen[root.Path] {
				seen[root.Path] = true
				roots = append(roots, root.Path)
			}
		}
	}
	sort.Strings(roots)
	return roots
}
