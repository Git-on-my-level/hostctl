package darwinapfs

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/storage/model"
)

// ProbeGitObjectGarbageApplySafety is the apply gate for a file whose class
// requires a git_object_garbage sentinel. The caller runs it only after that
// sentinel has asked Git again, at apply time, and Git still reports this exact
// file as object-store garbage. Such a file lives inside a Git administrative
// directory, where work-tree discovery always exits 128, so the generic
// tracked-content probe can never pass and the class could never apply. Git's
// garbage answer is the content authority here; this probe keeps the
// open-handle gate and re-checks that the exact target is still a regular file
// directly inside an objects/pack directory.
func (a *Adapter) ProbeGitObjectGarbageApplySafety(parent context.Context, path string) model.ApplySafety {
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return unsafeApply("apply_probe_timeout", "apply safety evaluation did not start before its deadline")
	}
	pack := filepath.Dir(path)
	objects := filepath.Dir(pack)
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || filepath.Base(pack) != "pack" || filepath.Base(objects) != "objects" || filepath.Dir(objects) == objects {
		return unsafeApply("git_target_scope_ambiguous", "git object garbage must be directly inside an objects/pack directory")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return unsafeApply("apply_probe_lstat_failed", fmt.Sprintf("exact target could not be examined: %v", err))
	}
	if !info.Mode().IsRegular() {
		return unsafeApply("git_target_scope_ambiguous", "git object garbage must be a regular file")
	}
	if verdict := a.probeOpenHandlesContext(ctx, path, false); !verdict.Safe {
		return verdict
	}
	return model.ApplySafety{Safe: true, Code: "apply_safety_git_object_garbage", Detail: "Git re-reported the exact file as object-store garbage at apply time and the open-handle probe found no handle"}
}
