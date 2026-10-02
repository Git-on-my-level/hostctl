package linuxfs

import (
	"context"

	"hostctl/internal/storage/darwinapfs"
	"hostctl/internal/storage/model"
)

// ProbeWorktreeIgnoredContent uses the portable read-only Git/filesystem
// policy reader. That reader's helpers historically live in darwinapfs, but
// its standalone entry point initializes no platform machinery or Darwin tools.
// Linux worktree mutation remains unsupported; this only reports admission.
func (*Adapter) ProbeWorktreeIgnoredContent(ctx context.Context, path string, copiesOfPrimary bool) model.ApplySafety {
	return darwinapfs.ProbeNativeWorktreeIgnoredContent(ctx, path, copiesOfPrimary)
}
