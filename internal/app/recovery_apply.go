package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/recovery"
	storageeval "github.com/Git-on-my-level/hostctl/internal/storage/eval"
	storageplan "github.com/Git-on-my-level/hostctl/internal/storage/plan"
	"github.com/Git-on-my-level/hostctl/internal/vcs"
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
	if !ok || class.Destroy == nil || class.Destroy.SalvageRoot == "" {
		return unsafe("the class no longer prescribes recovery review or compaction")
	}
	policy, ok := class.Destroy.RecoveryPolicy()
	if !ok {
		return unsafe("the class no longer prescribes recovery review or compaction")
	}
	root, ok := recovery.RecoveryRoot(action.Path)
	if !ok || filepath.Dir(filepath.Dir(root)) != class.Destroy.SalvageRoot {
		return unsafe("the target is not a retained recovery directly under the class salvage root")
	}
	if err := checkRecoveryProtection(ctx, action.Path, class); err != nil {
		return unsafe(err.Error())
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
		if action.Path == root && planned.Decision == recovery.DecisionCompact {
			return a.recoveryCompactVerdict(ctx, class, policy, root, planned)
		}
		if action.Path != root || planned.Decision != recovery.DecisionReclaim {
			return unsafe("a whole-recovery removal needs a reclaim decision for that recovery")
		}
		review := policy.Review
		if review == nil {
			return unsafe("a reclaim decision needs a prescribed recovery review")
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
		if !doc.RecordedBy(review.AuthorityID) {
			return unsafe("the review document was recorded by a different authority than the prescription names")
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
		if !slices.Contains(policy.RegenerableNames, filepath.Base(action.Path)) {
			return unsafe("the target's name is no longer a prescribed regenerable name")
		}
		// Re-prove this target alone. Re-listing the whole recovery for each
		// of its artifacts made one recovery's strip cost hours of apply time.
		regenerable, err := recovery.IsRegenerable(ctx, root, action.Path, policy.RegenerableNames)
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

// recoveryCompactVerdict re-derives a prescription compaction: still
// prescribed, unchanged since the plan bound it, provably lossless now, and
// with no open handle on the tree or its registration. recovery.Compact proves
// losslessness once more immediately before removing.
func (a *App) recoveryCompactVerdict(ctx context.Context, class config.Class, policy config.RecoveryPolicy, root string, planned *storageplan.RecoveryAuthorization) applySafetyVerdict {
	unsafe := func(reason string) applySafetyVerdict {
		return applySafetyVerdict{reason: "recovery_recheck: " + reason}
	}
	if policy.CompactAfterHours <= 0 {
		return unsafe("the class no longer prescribes compact_after_hours")
	}
	if planned.DecidedBy != recovery.CompactDecider {
		return unsafe("a compaction must be authorised by the prescription")
	}
	live, err := recovery.Bind(ctx, root)
	if err != nil {
		return unsafe("the recovery could not be bound: " + err.Error())
	}
	if live.StateDigest != planned.StateDigest {
		return unsafe("the recovery changed since the plan was built")
	}
	rec, ok, err := recovery.ReadRecovery(root)
	if err != nil || !ok {
		return unsafe("the recovery bundle is not intact")
	}
	if err := recovery.ProveCompaction(ctx, rec, policy.RegenerableNames, a.Now(), time.Duration(policy.CompactAfterHours)*time.Hour, policy.DisposableIgnored); err != nil {
		return unsafe("compaction is not provably lossless: " + err.Error())
	}
	if err := checkRegenerableProtection(ctx, root, class, policy.RegenerableNames); err != nil {
		return unsafe(err.Error())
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
	return applySafetyVerdict{safe: true, reason: "recovery_compacted: bundle covers the retained content in " + strings.TrimSuffix(root, "/worktree")}
}

func checkRecoveryProtection(ctx context.Context, path string, class config.Class) error {
	marker, err := storageeval.ProtectionMarkerWithin(ctx, path, class.Destroy.SalvageRoot, class)
	if err != nil {
		return fmt.Errorf("recovery protection could not be checked: %w", err)
	}
	if marker != "" {
		return fmt.Errorf("protect_marker:%s", marker)
	}
	return nil
}

// checkRegenerableProtection refuses a compaction of tree when any regenerable
// artifact it would delete carries a keep marker, probed exactly as a strip of
// that artifact is. Artifacts that cannot be listed or probed refuse too.
func checkRegenerableProtection(ctx context.Context, tree string, class config.Class, names []string) error {
	paths, err := recovery.Regenerable(ctx, tree, names)
	if err != nil {
		return fmt.Errorf("recovery artifact protection could not be checked: %w", err)
	}
	for _, path := range paths {
		if err := checkRecoveryProtection(ctx, path, class); err != nil {
			return err
		}
	}
	return nil
}

// compactionQuiescent rechecks handles and protection on the quarantined tree
// immediately before removal. The bundle still encloses the tree after its
// move, and its regenerable artifacts are probed at their quarantined paths.
func (a *App) compactionQuiescent(ctx context.Context, class config.Class, regenerableNames []string) func(string) error {
	return func(path string) error {
		admin, err := vcs.AdminDirContext(ctx, path)
		if err != nil {
			return fmt.Errorf("registration could not be read: %w", err)
		}
		for _, probe := range []string{path, admin} {
			if verdict := a.recoveryOpenHandles(ctx, probe); !verdict.safe {
				return errors.New(verdict.reason)
			}
		}
		if err := checkRecoveryProtection(ctx, path, class); err != nil {
			return err
		}
		return checkRegenerableProtection(ctx, path, class, regenerableNames)
	}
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
