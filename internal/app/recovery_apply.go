package app

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"hostctl/internal/config"
	"hostctl/internal/recovery"
	storageplan "hostctl/internal/storage/plan"
	"hostctl/internal/vcs"
)

// recoveryApplyVerdict re-derives, immediately before acting, every fact that
// authorised a recovery action. Nothing the plan recorded is trusted on its
// own: the decision is re-read and re-bound to live state, the artifact is
// re-proved regenerable, and open handles are probed. Any unknown is unsafe.
func (a *App) recoveryApplyVerdict(ctx context.Context, current config.Source, artifact storageplan.Artifact, action storageplan.Action) applySafetyVerdict {
	unsafe := func(reason string) applySafetyVerdict {
		return applySafetyVerdict{reason: "recovery_recheck: " + reason}
	}
	if current.Storage == nil {
		return unsafe("the current prescription has no storage classes")
	}
	class, ok := current.Storage.Classes[action.Class]
	if !ok || class.Destroy == nil || class.Destroy.RecoveryReview == nil || class.Destroy.SalvageRoot == "" {
		return unsafe("the class no longer prescribes recovery review")
	}
	review := *class.Destroy.RecoveryReview
	root, ok := recovery.RecoveryRoot(action.Path)
	if !ok || filepath.Dir(filepath.Dir(root)) != class.Destroy.SalvageRoot {
		return unsafe("the target is not a retained recovery directly under the class salvage root")
	}
	var planned *storageplan.RecoveryAuthorization
	for i, auth := range artifact.RecoveryAuthorizations {
		if auth.Class == action.Class && auth.Recovery == root {
			planned = &artifact.RecoveryAuthorizations[i]
			break
		}
	}
	if planned == nil {
		return unsafe("the plan records no authorization for this recovery")
	}
	switch action.Scope {
	case storageplan.ScopeRecovery:
		if action.Path != root || planned.Decision != recovery.DecisionReclaim {
			return unsafe("a whole-recovery removal needs a reclaim decision for that recovery")
		}
		doc, err := recovery.Read(review.Document)
		if err != nil {
			return unsafe("the review document could not be read: " + err.Error())
		}
		var item *recovery.Item
		for i := range doc.Items {
			if doc.Items[i].Recovery == root {
				item = &doc.Items[i]
				break
			}
		}
		if item == nil {
			return unsafe("the review document no longer records this recovery")
		}
		if item.DecidedBy != planned.DecidedBy || item.DecidedAt != planned.DecidedAt || item.StateDigest != planned.StateDigest || item.AskID != planned.AskID {
			return unsafe("the recorded decision is not the one this plan was built from")
		}
		live, err := recovery.Bind(ctx, root)
		maxAge := time.Duration(review.EffectiveDecisionMaxAgeHours()) * time.Hour
		if _, reason := recovery.Authorize(*item, live, err, a.Now(), maxAge); reason != "" {
			return unsafe(reason)
		}
		admin, err := vcs.AdminDirContext(ctx, root)
		if err != nil {
			return unsafe("the recovery's registration could not be read: " + err.Error())
		}
		for _, path := range []string{root, admin} {
			if verdict := a.recoveryOpenHandles(ctx, path); !verdict.safe {
				return verdict
			}
		}
		return applySafetyVerdict{safe: true, reason: "recovery_authorized: " + item.DecidedBy + " decided reclaim at " + item.DecidedAt + " for the unchanged recovery"}
	case storageplan.ScopeRecoveryArtifact:
		if planned.Decision != recovery.DecisionStrip && planned.Decision != recovery.DecisionReclaim {
			return unsafe("an artifact removal needs a strip or reclaim authorization")
		}
		if !slices.Contains(review.RegenerableNames, filepath.Base(action.Path)) {
			return unsafe("the target's name is no longer a prescribed regenerable name")
		}
		// Re-prove this target alone. Re-listing the whole recovery for each
		// of its artifacts made one recovery's strip cost hours of apply time.
		regenerable, err := recovery.IsRegenerable(ctx, root, action.Path, review.RegenerableNames)
		if err != nil {
			return unsafe("regenerable artifacts could not be re-proved: " + err.Error())
		}
		if !regenerable {
			return unsafe("the target is no longer an ignored, untracked regenerable artifact")
		}
		if verdict := a.recoveryOpenHandles(ctx, action.Path); !verdict.safe {
			return verdict
		}
		return applySafetyVerdict{safe: true, reason: "recovery_artifact: ignored, untracked " + filepath.Base(action.Path) + " inside " + strings.TrimSuffix(root, "/worktree")}
	}
	return unsafe("unknown recovery scope " + action.Scope)
}

func (a *App) recoveryOpenHandles(ctx context.Context, path string) applySafetyVerdict {
	prober, ok := a.Storage.(StorageOpenHandleProber)
	if !ok {
		return applySafetyVerdict{reason: "recovery_recheck: the adapter cannot probe open handles"}
	}
	safety := prober.ProbeOpenHandles(ctx, path, true)
	if !safety.Safe {
		return applySafetyVerdict{reason: safety.Code + ": " + safety.Detail}
	}
	return applySafetyVerdict{safe: true}
}
