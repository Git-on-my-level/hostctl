package eval

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/Git-on-my-level/hostctl/internal/config"
)

func TestDiscoveryModesStreamBeforeReturning(t *testing.T) {
	for _, mode := range []string{"bounded", "staged_worktrees", "linked_worktrees"} {
		for _, scheduled := range []bool{false, true} {
			// The existing linked preview integration covers the Git-backed reader.
			if mode == "linked_worktrees" && !scheduled {
				continue
			}
			t.Run(mode+map[bool]string{false: "/preview", true: "/scheduled"}[scheduled], func(t *testing.T) {
				root := t.TempDir()
				tree := filepath.Join(root, "tree")
				artifact := filepath.Join(tree, "artifact")
				if err := os.MkdirAll(artifact, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(tree, ".git"), []byte("gitdir: missing\n"), 0600); err != nil {
					t.Fatal(err)
				}
				class := config.Class{HandlerParameters: config.HandlerParameters{Discovery: config.Discovery{Mode: mode, WorktreeMarker: ".git", WorktreeMaxDepth: 2, ArtifactMaxDepth: 2, ArtifactNames: []string{"artifact"}, PruneAtArtifactMatch: true}}}
				r := config.Root{Path: root, MaxDepth: 2, AllChildren: true}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				var mu sync.Mutex
				events := map[string]string{}
				ctx = WithProgress(ctx, func(phase, path string) {
					mu.Lock()
					defer mu.Unlock()
					events[phase] = path
					if phase == "discovered" {
						cancel()
					} // proves emission during discovery
				})
				report := &Report{}
				var err error
				if scheduled {
					_, err = (&Schedule{}).discover(ctx, r, class, report)
				} else if mode == "bounded" {
					_, err = discoverBounded(ctx, r, class, report)
				} else {
					_, err = discoverStaged(ctx, r, class, report)
				}
				if ctx.Err() == nil || (err != nil && !errors.Is(err, context.Canceled)) {
					t.Fatalf("callback did not interrupt live discovery: %v %v", ctx.Err(), err)
				}
				if events["discovered"] == "" {
					t.Fatal("no discovered path was streamed")
				}
				if mode == "staged_worktrees" && (events["discovery_worktree"] != tree || events["discovered"] != artifact) {
					t.Fatal(events)
				}
			})
		}
	}
}
