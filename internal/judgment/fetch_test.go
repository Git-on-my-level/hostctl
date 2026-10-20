package judgment

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// Git maintenance must not run inside a fetch hostctl may kill: a killed
// repack leaves its temp packs in the object store.
func TestFetchArgsDisableMaintenanceInsideTheBoundedProcess(t *testing.T) {
	args := strings.Join(fetchArgs("/w", "origin"), " ")
	for _, want := range []string{"gc.auto=0", "maintenance.auto=false", "fetch.writeCommitGraph=false", "--no-auto-gc", "--no-auto-maintenance", "core.hooksPath=/dev/null", "--no-tags", "+refs/heads/*:refs/remotes/origin/*"} {
		if !strings.Contains(args, want) {
			t.Errorf("fetch args lack %q: %s", want, args)
		}
	}
}

// A shared fetch runs under the pass context, not the first candidate's
// budget: the candidate that started it may give up, and the fetch still
// finishes for every later candidate of that repository.
func TestSharedFetchOutlivesTheCandidateThatStartedIt(t *testing.T) {
	saved := fetchRemote
	defer func() { fetchRemote = saved }()
	started := make(chan struct{})
	fetchRemote = func(ctx context.Context, path, remote string) error {
		close(started)
		select {
		case <-time.After(200 * time.Millisecond):
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	pass, stopPass := context.WithTimeout(context.Background(), 5*time.Second)
	defer stopPass()
	c := NewCollector().WithFetchContext(pass)
	first, stopFirst := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer stopFirst()
	if err := c.fetchOnce(first, "/w", "origin", "repo"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("first candidate should stop waiting at its own deadline, got %v", err)
	}
	<-started
	if err := c.fetchOnce(context.Background(), "/w", "origin", "repo"); err != nil {
		t.Fatalf("the shared fetch was cancelled with its first caller: %v", err)
	}
}
