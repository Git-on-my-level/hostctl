package boundedfs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestMeasureBoundsAndDoesNotFollowSymlinks(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "a"), []byte("abcd"), 0600)
	os.Symlink("/", filepath.Join(root, "external"))
	n, err := Measure(context.Background(), root, 10)
	if err != nil || n != 4 {
		t.Fatalf("%d %v", n, err)
	}
	if _, err := Measure(context.Background(), root, 1); !errors.Is(err, ErrLimit) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Measure(ctx, root, 10); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
