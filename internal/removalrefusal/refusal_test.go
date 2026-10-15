package removalrefusal

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestWrappingAndPathsCannotChangePolicy(t *testing.T) {
	for _, code := range []string{"ignored_credential_marker", "ignored_content_not_allowlisted", "ignored_secret_pattern", "credential_probe_partial", "salvage_index_flags", "git_worktree_remove_refused", "future_unknown", ""} {
		original := New(code, strings.Repeat("/timeout/open file/measurement/unavailable/", 30))
		wrapped := Wrap("authority_unavailable", fmt.Errorf("salvage before removal failed: %w", fmt.Errorf("final worktree gates refused: %w", original)))
		want := code
		if want == "" {
			want = Unknown
		}
		if Code(wrapped) != want || Transient(Code(wrapped)) || !errors.Is(wrapped, original) {
			t.Fatalf("lost code %q: %s", code, Code(wrapped))
		}
	}
	for _, err := range []error{context.DeadlineExceeded, context.Canceled} {
		wrapped := Wrap("git_worktree_remove_refused", fmt.Errorf("native error: %w", err))
		var coded *Error
		if !errors.As(wrapped, &coded) || !Transient(Code(wrapped)) || !errors.Is(wrapped, err) {
			t.Fatalf("lost cancellation: %v", wrapped)
		}
	}
	if Transient(Code(errors.New("active_claim:claimed:owner"))) {
		t.Fatal("uncoded text classified as transient")
	}
}
