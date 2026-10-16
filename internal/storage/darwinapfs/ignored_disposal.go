package darwinapfs

import (
	"context"
	"io/fs"

	"hostctl/internal/storage/model"
)

// Disposal is tried before either archival or primary-copy comparison: neither
// may read credential payloads under this policy. The metadata-only handle pins
// parents and the leaf without opening a symlink target or credential file.
func disposalAllowance(ctx context.Context, path string, next ignoredCopyAllowance, failure *model.ApplySafety, counts *model.IgnoredDiscardCounts) ignoredCopyAllowance {
	if !model.IgnoredSalvage(ctx).DiscardDisposable {
		return next
	}
	seen := map[string]bool{}
	return func(rel string) bool {
		f, ok := openIgnoredDisposalMetadata(path, rel)
		if !ok {
			if ignoredCredentialMarker(rel) != "" {
				*failure = unsafeApply("credential_probe_partial", "ignored disposable credential metadata could not be inspected")
			}
			return false
		}
		defer f.close()
		link := f.before.Mode()&fs.ModeSymlink != 0
		credential := ignoredCredentialMarker(rel) != ""
		if !link && !credential {
			return next.covers(rel)
		}
		if !f.stable() || ctx.Err() != nil {
			*failure = unsafeApply("credential_probe_partial", "ignored disposal metadata did not remain stable")
			return false
		}
		if !seen[rel] {
			seen[rel] = true
			if link {
				counts.Symlinks++
			} else {
				counts.Credentials++
			}
		}
		return true
	}
}
