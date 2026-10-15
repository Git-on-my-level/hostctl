package model

import "context"

// IgnoredSalvagePolicy is scoped to one candidate operation. Archived is nil
// during admission; a non-nil map binds final probes to verified bundle bytes.
type IgnoredSalvagePolicy struct {
	Enabled  bool
	MaxBytes int64
	Archived map[string]string
}
type ignoredSalvageKey struct{}

func WithIgnoredSalvage(ctx context.Context, policy IgnoredSalvagePolicy) context.Context {
	return context.WithValue(ctx, ignoredSalvageKey{}, policy)
}
func IgnoredSalvage(ctx context.Context) IgnoredSalvagePolicy {
	policy, _ := ctx.Value(ignoredSalvageKey{}).(IgnoredSalvagePolicy)
	if policy.MaxBytes == 0 {
		policy.MaxBytes = 256 << 20
	}
	return policy
}
