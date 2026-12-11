package linuxfs

import (
	"context"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/storage/darwinapfs"
	"github.com/Git-on-my-level/hostctl/internal/storage/model"
)

// The destructive apply gates are shared with the Darwin adapter. Its
// tracked-content, ignored-content, credential, generated-fixture, Git object
// garbage, and linked-worktree gates are Git, filesystem, and claims logic with
// no platform dependency; only the open-handle probe differs. Linux supplies
// its /proc scanner as that probe and reuses every other gate unchanged, so the
// two platforms cannot drift apart on what a gate means. The package name is
// historical: the gates live where they were first written.
const (
	gatePointTimeout     = 30 * time.Second
	gateDirectoryTimeout = 60 * time.Second
)

func (a *Adapter) gates() *darwinapfs.Adapter {
	runner := a.ApplyRunner
	if runner == nil {
		runner = darwinapfs.ExecApplyProbeRunner{}
	}
	return &darwinapfs.Adapter{
		ApplyRunner:           runner,
		ApplyToolProbe:        a.applyToolProbe(),
		Timeout:               gatePointTimeout,
		DirectoryProbeTimeout: gateDirectoryTimeout,
		OpenHandleProbe:       a.openHandleGate,
	}
}

func (a *Adapter) applyToolProbe() func(context.Context, string) error {
	if a.ApplyToolProbe != nil {
		return a.ApplyToolProbe
	}
	return darwinapfs.ExecutableToolProbe
}

// openHandleGate is the Linux open-handle probe the shared gates call for
// every target they inspect: the candidate, a worktree's administrative
// directory, and the final recheck after salvage. A service PrivateTmp tree
// belongs to a live unit whatever its age, so it refuses here too. The /proc
// scan does not depend on the size of the subtree, so directory scope uses the
// same bounded scan as a single file.
func (a *Adapter) openHandleGate(ctx context.Context, path string, _ bool) model.ApplySafety {
	if ctx.Err() != nil {
		return unsafeApply("open_handle_probe_timeout", "open-handle probe did not start before its deadline")
	}
	if systemdPrivatePath(path) {
		return unsafeApply("service_private_tmp", "path is or is under a systemd PrivateTmp tree; age is not a liveness signal")
	}
	verdict := a.probeOpenHandles(path)
	if verdict.Safe {
		verdict.Code = "open_handle_probe_clear"
	}
	return verdict
}

// ProbeApplySafety runs the full tree-removal gate conjunction over the exact
// target: open handles, then Git repository discovery, tracked content,
// ignored-content allowlist and credential probes. A candidate inside a
// repository is admitted only when those gates prove it holds nothing Git
// tracks and nothing ignored outside the generated-artifact allowlist.
func (a *Adapter) ProbeApplySafety(path string) model.ApplySafety {
	return a.gates().ProbeApplySafety(path)
}

func (a *Adapter) ProbeApplySafetyContext(ctx context.Context, path string) model.ApplySafety {
	return a.gates().ProbeApplySafetyContext(ctx, path)
}

func (a *Adapter) ProbeGitObjectGarbageApplySafety(ctx context.Context, path string) model.ApplySafety {
	return a.gates().ProbeGitObjectGarbageApplySafety(ctx, path)
}

func (a *Adapter) ProbeGeneratedFixtureCredentials(ctx context.Context, path string, proofs []config.GeneratedFixtureProof) model.ApplySafety {
	return a.gates().ProbeGeneratedFixtureCredentials(ctx, path, proofs)
}

func (a *Adapter) ProbeApplySafetyWithGeneratedFixtures(ctx context.Context, path string, proofs []config.GeneratedFixtureProof) model.ApplySafety {
	return a.gates().ProbeApplySafetyWithGeneratedFixtures(ctx, path, proofs)
}

func (a *Adapter) ProbeLeftoverWorktreeApplySafety(path string) model.ApplySafety {
	return a.gates().ProbeLeftoverWorktreeApplySafety(path)
}

func (a *Adapter) ProbeWorktreeApplySafety(path, remote string) model.ApplySafety {
	return a.gates().ProbeWorktreeApplySafety(path, remote)
}

func (a *Adapter) ProbeJudgedWorktreeApplySafety(path string) model.ApplySafety {
	return a.gates().ProbeJudgedWorktreeApplySafety(path)
}

func (a *Adapter) ProbeWorktreeApplySafetyOptions(ctx context.Context, path string, options model.WorktreeSafetyOptions) model.ApplySafety {
	return a.gates().ProbeWorktreeApplySafetyOptions(ctx, path, options)
}

func (a *Adapter) ProbeWorktreeContentActivity(ctx context.Context, path string, options model.WorktreeSafetyOptions) model.ApplySafety {
	return a.gates().ProbeWorktreeContentActivity(ctx, path, options)
}

// ProbeWorktreeIgnoredContent is the read-only ignored-content admission
// probe; final removal repeats the whole conjunction.
func (a *Adapter) ProbeWorktreeIgnoredContent(ctx context.Context, path string, copiesOfPrimary bool) model.ApplySafety {
	return a.gates().ProbeWorktreeIgnoredContent(ctx, path, copiesOfPrimary)
}

// ProbeOpenHandles is the open-handle gate alone, for a target whose content
// safety another authority already established.
func (a *Adapter) ProbeOpenHandles(ctx context.Context, path string, directory bool) model.ApplySafety {
	return a.gates().ProbeOpenHandles(ctx, path, directory)
}
