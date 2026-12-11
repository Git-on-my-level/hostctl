package eval

import (
	"context"
	"github.com/Git-on-my-level/hostctl/internal/config"
	"os"
	"path/filepath"
	"testing"
)

func TestCensusCountsAreBoundedAndExclusionsAreVisible(t *testing.T) {
	root := t.TempDir()
	for _, p := range []string{"one/a", "excluded/hidden/deep"} {
		if err := os.MkdirAll(filepath.Join(root, p), 0700); err != nil {
			t.Fatal(err)
		}
	}
	scope := config.Root{Path: root, MaxDepth: 5, ExcludeNames: []string{"excluded"}}
	got := CensusRootEntries(context.Background(), scope, 100)
	if !got.Complete || got.VisitedEntries != 3 || got.ExcludedEntries != 1 || len(got.Buckets) != 2 {
		t.Fatalf("%+v", got)
	}
	got = CensusRootEntries(context.Background(), scope, 1)
	if got.Complete || got.VisitedEntries != 1 || got.Budget == nil || got.Budget.Consumed != 2 || got.Budget.Phase != "census" {
		t.Fatalf("%+v", got)
	}
}
