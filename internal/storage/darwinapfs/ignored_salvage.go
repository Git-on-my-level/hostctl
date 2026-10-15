package darwinapfs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hostctl/internal/storage/model"
	vcsgit "hostctl/internal/vcs/git"
	"io"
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
		return nil, fmt.Errorf("ignored salvage registration unavailable")
	}
	files := map[string][]byte{}
	verdict := a.probeWorktreeIgnoredContentCollect(ctx, path, reg, copies, files)
	if !verdict.Safe {
		return nil, fmt.Errorf("%s: %s", verdict.Code, verdict.Detail)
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
			f, ok := openIgnoredCopy(path, rel)
			if !ok {
				return false
			}
			defer f.close()
			if !f.before.Mode().IsRegular() {
				return false
			}
			return primary.covers(rel) && f.stable()
		}
		f, ok := openIgnoredCopyBounded(path, rel, policy.MaxBytes-total)
		if !ok {
			*failure = unsafeApply("ignored_content_not_allowlisted", "ignored salvage byte cap exceeded or entry is not an inspectable regular file with no symlink components")
			return false
		}
		defer f.close()
		if !f.before.Mode().IsRegular() || f.before.Size() > policy.MaxBytes-total {
			*failure = unsafeApply("ignored_content_not_allowlisted", "ignored salvage byte cap exceeded or entry is not regular")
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
		total += int64(len(data))
		if files != nil {
			files[rel] = data
		}
		return true
	}
}
