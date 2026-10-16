package model

import "context"

// IgnoredSalvagePolicy is scoped to one candidate operation. Archived is nil
// during admission; a non-nil map binds final probes to verified bundle bytes.
type IgnoredSalvagePolicy struct {
	DiscardDisposable bool
	Discarded         *IgnoredDiscardCounts
	Enabled           bool
	MaxBytes          int64
	Archived          map[string]string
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

// IgnoredDiscardCounts counts inspected disposable entries, never their contents.
// A completed probe replaces these counts; repeated gates do not accumulate them.
type IgnoredDiscardCounts struct {
	Credentials int `json:"discarded_ignored_credentials,omitempty"`
	Symlinks    int `json:"discarded_ignored_symlinks,omitempty"`
}
