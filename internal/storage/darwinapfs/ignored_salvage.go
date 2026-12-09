package darwinapfs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"hostctl/internal/removalrefusal"
	"hostctl/internal/storage/model"
	vcsgit "hostctl/internal/vcs/git"
	"io"
	"io/fs"
	"math"
	"syscall"
	"time"
)

// CaptureNativeIgnoredSalvage uses precisely the admission policy, pruning
// generated stores and excluding credential markers before reading payloads.
func CaptureNativeIgnoredSalvage(ctx context.Context, path string, copies bool) (map[string][]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	a := &Adapter{ApplyRunner: ExecApplyProbeRunner{}}
	reg, answer := vcsgit.RegisteredContext(ctx, path)
	if answer.Verdict != vcsgit.Yes {
		return nil, removalrefusal.New("authority_unavailable", "ignored salvage registration unavailable")
	}
	files := map[string][]byte{}
	verdict := a.probeWorktreeIgnoredContentCollect(ctx, path, reg, copies, files)
	if !verdict.Safe {
		return nil, removalrefusal.New(verdict.Code, verdict.Code+": "+verdict.Detail)
	}
	return files, nil
}

func salvageAllowance(ctx context.Context, path string, primary ignoredCopyAllowance, files map[string][]byte, failure *model.ApplySafety) ignoredCopyAllowance {
	policy := model.IgnoredSalvage(ctx)
	if !policy.Enabled {
		return primary
	}
	var total int64
	return func(rel string) bool {
		// Primary-copy credentials retain their original proof; credentials never
		// enter the archive, including ones that happen to be byte-identical.
		if ignoredCredentialMarker(rel) != "" {
			f, ok, err := openIgnoredCopy(ctx, path, rel)
			if err != nil {
				*failure = unsafeApply("credential_probe_partial", "ignored salvage entry could not be bound to a stable change time")
				return false
			}
			if !ok {
				return false
			}
			defer f.close()
			if _, ok := ignoredSalvageAllocatedBytes(f.before); !ok {
				return false
			}
			return primary.covers(rel) && f.stable()
		}
		f, ok, err := openIgnoredCopyBounded(ctx, path, rel, policy.MaxBytes-total)
		if err != nil {
			*failure = unsafeApply("credential_probe_partial", "ignored salvage entry could not be bound to a stable change time")
			return false
		}
		if !ok {
			*failure = unsafeApply("ignored_content_not_allowlisted", "ignored salvage byte cap exceeded or entry is not an inspectable regular file with no symlink components")
			return false
		}
		defer f.close()
		allocated, ok := ignoredSalvageAllocatedBytes(f.before)
		if !ok || allocated > policy.MaxBytes-total {
			*failure = unsafeApply("ignored_content_not_allowlisted", "ignored salvage allocated-byte cap exceeded or entry is sparse, multiply linked, or lacks native allocation metadata")
			return false
		}
		data, err := io.ReadAll(io.LimitReader(&ignoredCopyContextReader{ctx, f.file}, f.before.Size()+1))
		if err != nil || int64(len(data)) != f.before.Size() || !f.stable() || ctx.Err() != nil {
			*failure = unsafeApply("credential_probe_partial", "ignored salvage read did not complete with stable file and parent identities")
			return false
		}
		digest := sha256.Sum256(data)
		if policy.Archived != nil && policy.Archived[rel] != hex.EncodeToString(digest[:]) {
			*failure = unsafeApply("ignored_content_not_allowlisted", "ignored content is new or changed since verified archival")
			return false
		}
		total += allocated
		if files != nil {
			files[rel] = data
		}
		return true
	}
}

// Both supported native platforms report st_blocks in 512-byte units. Unknown
// metadata and overflow cannot prove a safe, bounded payload. Sparse files and
// hardlinks need preservation semantics this snapshot format does not provide.
func ignoredSalvageAllocatedBytes(info fs.FileInfo) (int64, bool) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || info.Size() < 0 || stat.Nlink != 1 || stat.Blocks < 0 || stat.Blocks > math.MaxInt64/512 {
		return 0, false
	}
	allocated := stat.Blocks * 512
	if allocated < info.Size() {
		return 0, false
	}
	return allocated, true
}
