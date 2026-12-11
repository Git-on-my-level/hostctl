package app

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/recovery"
	storageeval "github.com/Git-on-my-level/hostctl/internal/storage/eval"
	storageplan "github.com/Git-on-my-level/hostctl/internal/storage/plan"
)

// recoveryTargets lists what a plan may do to retained recoveries now.
//
// Three authorities exist. The prescription authorises removing regenerable
// artifacts (a prescribed basename that Git ignores and that holds no tracked
// path), because they are not unique work. A recorded decider authorises
// removing a whole recovery, and only while that answer is attributable,
// bound to the live state and fresh. With compact_after_hours, the
// prescription also authorises removing a whole recovery once its salvage is
// that old and the bundle provably holds everything the tree would lose. A
// recovery_compaction class has only the first and last authorities: no
// decider, no document, nothing asked.
// Everything is re-read here and re-checked
// again at apply; the review document is evidence, never a standing order.
// plannedCompaction reports whether action is a planned prescription
// compaction and returns the current policy that licenses it. Apply's
// verdict has already re-derived it; this only selects the removal.
func plannedCompaction(current config.Source, artifact storageplan.Artifact, action storageplan.Action) (config.RecoveryPolicy, bool) {
	if current.Storage == nil || action.Scope != storageplan.ScopeRecovery {
		return config.RecoveryPolicy{}, false
	}
	class, ok := current.Storage.Classes[action.Class]
	if !ok {
		return config.RecoveryPolicy{}, false
	}
	policy, ok := class.Destroy.RecoveryPolicy()
	if !ok || policy.CompactAfterHours <= 0 {
		return config.RecoveryPolicy{}, false
	}
	for _, auth := range artifact.RecoveryAuthorizations {
		if auth.Class == action.Class && auth.Recovery == action.Path && auth.Decision == recovery.DecisionCompact && auth.DecidedBy == recovery.CompactDecider {
			return policy, true
		}
	}
	return config.RecoveryPolicy{}, false
}

func recoveryTargets(storage *config.Storage, now time.Time) (map[string][]storageplan.RecoveryTarget, []contract.Message) {
	if storage == nil {
		return nil, nil
	}
	targets := map[string][]storageplan.RecoveryTarget{}
	var warnings []contract.Message
	for name, class := range storage.Classes {
		policy, ok := class.Destroy.RecoveryPolicy()
		if !ok {
			continue
		}
		// A review-free class has no judge to surface what it keeps, so its
		// planning gaps carry their own code, and so does every recovery its
		// proof refuses: otherwise such a recovery would be kept silently.
		code := "recovery_review_incomplete"
		if policy.Review == nil {
			code = "recovery_compaction_incomplete"
		}
		warn := func(reason string) {
			warnings = append(warnings, contract.Warn(code, "retained recoveries could not be fully planned; nothing unverified was planned", map[string]any{"class": name, "reason": reason}))
		}
		var unproven []map[string]string
		unprovenCount, tooNew := 0, 0
		protectedRecoveries, protectedArtifacts, compactionWithheld := 0, 0, 0
		protectedMarkers := map[string]bool{}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		recoveries, malformed, err := recovery.Enumerate(ctx, class.Destroy.SalvageRoot)
		if err != nil {
			cancel()
			warn("salvage root could not be enumerated: " + err.Error())
			continue
		}
		if malformed > 0 && policy.Review == nil {
			warn(fmt.Sprintf("%d malformed salvage bundles were kept unplanned", malformed))
		}
		decisions := map[string]recovery.Item{}
		var maxAge time.Duration
		if review := policy.Review; review != nil {
			if doc, err := recovery.Read(review.Document); err != nil {
				// Artifact strips need no answer; whole removals do.
				warn("review document unreadable; no whole recovery was planned: " + err.Error())
			} else if doc.RecordedBy(review.AuthorityID) {
				// Answers recorded under another authority are not this
				// prescription's answers, so they authorise no removal.
				for _, item := range doc.Items {
					decisions[item.Recovery] = item
				}
			}
			maxAge = time.Duration(review.EffectiveDecisionMaxAgeHours()) * time.Hour
		}
		for _, rec := range recoveries {
			// A failed probe did not look, so it is reported as incomplete
			// planning; a marker it found is an intentional keep.
			marker, err := storageeval.ProtectionMarkerWithin(ctx, rec.Path, class.Destroy.SalvageRoot, class)
			if err != nil {
				warn("recovery protection could not be checked for " + rec.Path + ": " + err.Error())
				continue
			}
			if marker != "" {
				protectedRecoveries++
				protectedMarkers[marker] = true
				continue
			}
			live, err := recovery.Bind(ctx, rec.Path)
			if err != nil {
				if policy.Review == nil {
					unprovenCount++
					if len(unproven) < maxUnprovenSamples {
						unproven = append(unproven, map[string]string{"recovery": rec.Path, "reason": "could not be bound: " + err.Error()})
					}
				}
				continue
			}
			if item, ok := decisions[rec.Path]; ok {
				if auth, reason := recovery.Authorize(item, live, nil, now, maxAge); reason == "" {
					targets[name] = append(targets[name], storageplan.RecoveryTarget{Path: rec.Path, Scope: storageplan.ScopeRecovery, Authorization: storageplan.RecoveryAuthorization{
						Class: name, Recovery: rec.Path, Decision: auth.Decision, DecidedBy: auth.DecidedBy, DecidedAt: auth.DecidedAt, AskID: auth.AskID, StateDigest: auth.StateDigest,
					}})
					continue
				}
			}
			// Every regenerable artifact is probed before compaction is
			// considered: compaction deletes them with the tree, so a pin on
			// any one withholds it, exactly as the pin withholds that strip.
			regenerable, err := recovery.Regenerable(ctx, rec.Path, policy.RegenerableNames)
			if err != nil {
				warn("regenerable artifacts could not be listed for " + rec.Path + ": " + err.Error())
				continue
			}
			pins := make([]string, len(regenerable))
			probeFailed, pinned := false, false
			for i, path := range regenerable {
				marker, err := storageeval.ProtectionMarkerWithin(ctx, path, class.Destroy.SalvageRoot, class)
				if err != nil {
					warn("recovery artifact protection could not be checked for " + path + ": " + err.Error())
					probeFailed = true
					pins[i] = probeFailedPin
					continue
				}
				pins[i] = marker
				if marker != "" {
					// Recorded now, so a sibling's failed probe below cannot
					// hide a pin that was found.
					pinned = true
					protectedArtifacts++
					protectedMarkers[marker] = true
				}
			}
			if pinned && policy.CompactAfterHours > 0 {
				compactionWithheld++
			}
			if probeFailed && policy.CompactAfterHours > 0 {
				// Neither pinned nor clear: nothing is planned for it.
				continue
			}
			if policy.CompactAfterHours > 0 && !pinned {
				// The prescription releases a recovery its bundle provably
				// covers; regenerable artifacts go with the tree, so no strip
				// is planned beside it. A recovery the proof refuses falls
				// through to the strip-then-ask path unchanged (strip only
				// when no review is prescribed).
				minAge := time.Duration(policy.CompactAfterHours) * time.Hour
				proof := recovery.ProveCompaction(ctx, rec, policy.RegenerableNames, now, minAge, policy.DisposableIgnored)
				if proof == nil {
					targets[name] = append(targets[name], storageplan.RecoveryTarget{Path: rec.Path, Scope: storageplan.ScopeRecovery, Authorization: storageplan.RecoveryAuthorization{
						Class: name, Recovery: rec.Path, Decision: recovery.DecisionCompact, DecidedBy: recovery.CompactDecider, DecidedAt: now.UTC().Format(time.RFC3339), StateDigest: live.StateDigest,
					}})
					continue
				}
				switch {
				case policy.Review != nil:
				case errors.Is(proof, recovery.ErrTooNew):
					tooNew++
				default:
					unprovenCount++
					if len(unproven) < maxUnprovenSamples {
						unproven = append(unproven, map[string]string{"recovery": rec.Path, "reason": proof.Error()})
					}
				}
			}
			for i, path := range regenerable {
				if pins[i] != "" { // pinned (counted above) or unprobed
					continue
				}
				targets[name] = append(targets[name], storageplan.RecoveryTarget{Path: path, Scope: storageplan.ScopeRecoveryArtifact, Authorization: storageplan.RecoveryAuthorization{
					Class: name, Recovery: rec.Path, Decision: recovery.DecisionStrip, DecidedBy: recovery.PrescriptionDecider, DecidedAt: now.UTC().Format(time.RFC3339), StateDigest: live.StateDigest,
				}})
			}
		}
		cancel()
		if protectedRecoveries+protectedArtifacts > 0 {
			warnings = append(warnings, contract.Warn("recovery_protected", "keep markers excluded retained recoveries or their artifacts from planning", map[string]any{"class": name, "recoveries": protectedRecoveries, "artifacts": protectedArtifacts, "compaction_withheld": compactionWithheld, "markers": slices.Sorted(maps.Keys(protectedMarkers))}))
		}
		if unprovenCount > 0 {
			warnings = append(warnings, contract.Warn("recovery_compaction_incomplete", "retained recoveries were kept: the compaction proof refused them (their regenerable artifacts are still planned) or they could not be bound (nothing is planned for them)", map[string]any{"class": name, "unproven": unprovenCount, "too_new": tooNew, "samples": unproven}))
		}
	}
	return targets, warnings
}

// maxUnprovenSamples bounds the recoveries a recovery_compaction_incomplete
// warning names; its count is always complete.
const maxUnprovenSamples = 5

// probeFailedPin stands for an artifact whose keep-marker probe failed; no
// marker name can contain a NUL.
const probeFailedPin = "\x00"
