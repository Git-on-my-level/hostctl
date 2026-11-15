package app

import (
	"context"
	"time"

	"hostctl/internal/config"
	"hostctl/internal/contract"
	"hostctl/internal/recovery"
	storageplan "hostctl/internal/storage/plan"
)

// recoveryTargets lists what a plan may do to retained recoveries now.
//
// Three authorities exist. The prescription authorises removing regenerable
// artifacts (a prescribed basename that Git ignores and that holds no tracked
// path), because they are not unique work. A recorded decider authorises
// removing a whole recovery, and only while that answer is attributable,
// bound to the live state and fresh. With compact_after_hours, the
// prescription also authorises removing a whole recovery once its salvage is
// that old and the bundle provably holds everything the tree would lose.
// Everything is re-read here and re-checked
// again at apply; the review document is evidence, never a standing order.
// plannedCompaction reports whether action is a planned prescription
// compaction and returns the current review that licenses it. Apply's
// verdict has already re-derived it; this only selects the removal.
func plannedCompaction(current config.Source, artifact storageplan.Artifact, action storageplan.Action) (config.RecoveryReview, bool) {
	if current.Storage == nil || action.Scope != storageplan.ScopeRecovery {
		return config.RecoveryReview{}, false
	}
	class, ok := current.Storage.Classes[action.Class]
	if !ok || class.Destroy == nil || class.Destroy.RecoveryReview == nil || class.Destroy.RecoveryReview.CompactAfterHours <= 0 {
		return config.RecoveryReview{}, false
	}
	for _, auth := range artifact.RecoveryAuthorizations {
		if auth.Class == action.Class && auth.Recovery == action.Path && auth.Decision == recovery.DecisionCompact && auth.DecidedBy == recovery.CompactDecider {
			return *class.Destroy.RecoveryReview, true
		}
	}
	return config.RecoveryReview{}, false
}

func recoveryTargets(storage *config.Storage, now time.Time) (map[string][]storageplan.RecoveryTarget, []contract.Message) {
	if storage == nil {
		return nil, nil
	}
	targets := map[string][]storageplan.RecoveryTarget{}
	var warnings []contract.Message
	for name, class := range storage.Classes {
		if class.Destroy == nil || class.Destroy.RecoveryReview == nil {
			continue
		}
		review := *class.Destroy.RecoveryReview
		warn := func(reason string) {
			warnings = append(warnings, contract.Warn("recovery_review_incomplete", "retained recoveries could not be fully planned; nothing unverified was planned", map[string]any{"class": name, "reason": reason}))
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		recoveries, _, err := recovery.Enumerate(ctx, class.Destroy.SalvageRoot)
		if err != nil {
			cancel()
			warn("salvage root could not be enumerated: " + err.Error())
			continue
		}
		decisions := map[string]recovery.Item{}
		if doc, err := recovery.Read(review.Document); err != nil {
			// Artifact strips need no answer; whole removals do.
			warn("review document unreadable; no whole recovery was planned: " + err.Error())
		} else {
			for _, item := range doc.Items {
				decisions[item.Recovery] = item
			}
		}
		maxAge := time.Duration(review.EffectiveDecisionMaxAgeHours()) * time.Hour
		for _, rec := range recoveries {
			live, err := recovery.Bind(ctx, rec.Path)
			if err != nil {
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
			if review.CompactAfterHours > 0 {
				// The prescription releases a recovery its bundle provably
				// covers; regenerable artifacts go with the tree, so no strip
				// is planned beside it. A recovery the proof refuses falls
				// through to the strip-then-ask path unchanged.
				minAge := time.Duration(review.CompactAfterHours) * time.Hour
				if recovery.ProveLossless(ctx, rec, review.RegenerableNames, now, minAge) == nil {
					targets[name] = append(targets[name], storageplan.RecoveryTarget{Path: rec.Path, Scope: storageplan.ScopeRecovery, Authorization: storageplan.RecoveryAuthorization{
						Class: name, Recovery: rec.Path, Decision: recovery.DecisionCompact, DecidedBy: recovery.CompactDecider, DecidedAt: now.UTC().Format(time.RFC3339), StateDigest: live.StateDigest,
					}})
					continue
				}
			}
			regenerable, err := recovery.Regenerable(ctx, rec.Path, review.RegenerableNames)
			if err != nil {
				warn("regenerable artifacts could not be listed for " + rec.Path + ": " + err.Error())
				continue
			}
			for _, path := range regenerable {
				targets[name] = append(targets[name], storageplan.RecoveryTarget{Path: path, Scope: storageplan.ScopeRecoveryArtifact, Authorization: storageplan.RecoveryAuthorization{
					Class: name, Recovery: rec.Path, Decision: recovery.DecisionStrip, DecidedBy: recovery.PrescriptionDecider, DecidedAt: now.UTC().Format(time.RFC3339), StateDigest: live.StateDigest,
				}})
			}
		}
		cancel()
	}
	return targets, warnings
}
