package darwinapfs

import (
	"context"
	"io/fs"
	"time"

	"hostctl/internal/removalrefusal"
	"hostctl/internal/storage/model"
	vcsgit "hostctl/internal/vcs/git"
)

// Disposal is tried before either archival or primary-copy comparison: neither
// may read credential payloads under this policy. The metadata-only handle pins
// parents and the leaf without opening a symlink target or credential file.
func disposalAllowance(ctx context.Context, path string, next ignoredCopyAllowance, failure *model.ApplySafety, counts *model.IgnoredDiscardCounts, disposable *[]string) ignoredCopyAllowance {
	if !model.IgnoredSalvage(ctx).DiscardDisposable {
		return next
	}
	seen := map[string]bool{}
	return func(rel string) bool {
		f, ok, err := openIgnoredDisposalMetadata(ctx, path, rel)
		if err != nil {
			*failure = unsafeApply("credential_probe_partial", "ignored disposal entry could not be bound to a stable change time")
			return false
		}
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
			if disposable != nil {
				*disposable = append(*disposable, rel)
			}
		}
		return true
	}
}

// DiscardNativeIgnoredDisposable unlinks, in place, exactly the ignored
// credential files and symlinks the disposal policy admits, so a whole-tree
// recovery transfer carries none of them into salvage. It runs the complete
// ignored-content admission first: any entry that policy would refuse refuses
// the discard, and nothing is unlinked. Each leaf is re-opened through pinned
// parents and must keep its admitted identity and kind until it is unlinked.
// A second admission must then find nothing disposable left; otherwise the
// caller keeps the tree where it is.
func DiscardNativeIgnoredDisposable(ctx context.Context, path string, copies bool) (model.IgnoredDiscardCounts, error) {
	var counts model.IgnoredDiscardCounts
	policy := model.IgnoredSalvage(ctx)
	if !policy.DiscardDisposable {
		return counts, removalrefusal.New("ignored_content_not_allowlisted", "the prescription does not make ignored credentials and symlinks disposable")
	}
	// Counts here describe what was unlinked, not what a probe inspected.
	policy.Discarded = nil
	ctx = model.WithIgnoredSalvage(ctx, policy)
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	a := &Adapter{ApplyRunner: ExecApplyProbeRunner{}}
	reg, answer := vcsgit.RegisteredContext(ctx, path)
	if answer.Verdict != vcsgit.Yes {
		return counts, removalrefusal.New("authority_unavailable", "ignored disposal registration unavailable")
	}
	var disposable []string
	if verdict := a.probeWorktreeIgnoredContentDisposable(ctx, path, reg, copies, nil, &disposable); !verdict.Safe {
		return counts, removalrefusal.New(verdict.Code, verdict.Code+": "+verdict.Detail)
	}
	for _, rel := range disposable {
		if err := ctx.Err(); err != nil {
			return counts, err
		}
		f, ok, err := openIgnoredDisposalMetadata(ctx, path, rel)
		if err != nil || !ok {
			return counts, removalrefusal.New("credential_probe_partial", "an admitted disposable ignored entry could not be re-opened before discard")
		}
		link := f.before.Mode()&fs.ModeSymlink != 0
		if (!link && !(f.before.Mode().IsRegular() && ignoredCredentialMarker(rel) != "")) || !f.stable() {
			f.close()
			return counts, removalrefusal.New("credential_probe_partial", "an admitted disposable ignored entry changed before discard")
		}
		err = f.parent.Remove(f.name)
		f.close()
		if err != nil {
			return counts, removalrefusal.New("credential_probe_partial", "an admitted disposable ignored entry could not be discarded: "+err.Error())
		}
		if link {
			counts.Symlinks++
		} else {
			counts.Credentials++
		}
	}
	var remaining []string
	if verdict := a.probeWorktreeIgnoredContentDisposable(ctx, path, reg, copies, nil, &remaining); !verdict.Safe {
		return counts, removalrefusal.New(verdict.Code, verdict.Code+": "+verdict.Detail)
	}
	if len(remaining) != 0 {
		return counts, removalrefusal.New("credential_probe_partial", "disposable ignored entries remained after discard")
	}
	return counts, nil
}
