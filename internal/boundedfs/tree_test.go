package boundedfs

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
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

func TestWalkReportsEntryLimitAndDoesNotReturnPartialSuccess(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "one"), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "two"), []byte("2"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Walk(context.Background(), root, 1, MaxDepth, func(string, fs.DirEntry, error) error { return nil }); !errors.Is(err, ErrLimit) {
		t.Fatalf("walk error=%v", err)
	}
}

func TestWalkReportsHardDepthLimit(t *testing.T) {
	root := t.TempDir()
	current := root
	for i := 0; i <= MaxDepth; i++ {
		current = filepath.Join(current, "x")
		if err := os.Mkdir(current, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := Walk(context.Background(), root, MaxEntries, MaxDepth, func(string, fs.DirEntry, error) error { return nil }); !errors.Is(err, ErrLimit) {
		t.Fatalf("walk error=%v", err)
	}
}

func TestEntryLimitDistinguishesCountFromDepth(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "one"), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "two"), []byte("2"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Measure(context.Background(), root, 1)
	if !EntryLimit(err) {
		t.Fatalf("entry overflow error=%v", err)
	}
	current := root
	for i := 0; i <= MaxDepth; i++ {
		current = filepath.Join(current, "x")
		if err := os.Mkdir(current, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	_, err = Measure(context.Background(), root, MaxEntries)
	if err == nil || EntryLimit(err) || !errors.Is(err, ErrLimit) {
		t.Fatalf("depth overflow error=%v", err)
	}
}

func TestImmediateEmpty(t *testing.T) {
	empty := t.TempDir()
	ok, err := ImmediateEmpty(empty)
	if err != nil || !ok {
		t.Fatalf("empty=%v err=%v", ok, err)
	}
	if err := os.WriteFile(filepath.Join(empty, "leaf"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	ok, err = ImmediateEmpty(empty)
	if err != nil || ok {
		t.Fatalf("non-empty=%v err=%v", ok, err)
	}
}

func TestWalkCancellationIsNeverComplete(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := Walk(ctx, t.TempDir(), MaxEntries, MaxDepth, func(string, fs.DirEntry, error) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("walk error=%v", err)
	}
}

func TestEntryBudgetNamesCumulativeUnit(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"one", "two", "three"} {
		if err := os.WriteFile(filepath.Join(root, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	err := Walk(context.Background(), root, 2, MaxDepth, func(string, fs.DirEntry, error) error { return nil })
	var limit *LimitError
	if !errors.As(err, &limit) || !EntryLimit(err) {
		t.Fatalf("missing typed error: %v", err)
	}
	if limit.Limit != 2 || limit.Consumed != 3 || limit.TraversalUnit != root || filepath.Dir(limit.StoppedPath) != root || limit.Complete {
		t.Fatalf("%+v", limit)
	}
}

func TestWalkVisitsChildrenInNameOrder(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"charlie", "alpha", "bravo"} {
		if err := os.WriteFile(filepath.Join(root, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	var visited []string
	err := Walk(context.Background(), root, MaxEntries, MaxDepth, func(p string, _ fs.DirEntry, _ error) error {
		visited = append(visited, filepath.Base(p))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Base(root), "alpha", "bravo", "charlie"}
	if strings.Join(visited, ",") != strings.Join(want, ",") {
		t.Fatalf("visit order=%v want %v", visited, want)
	}
}

func TestEntryBudgetStopsAtSameNameRegardlessOfCreationOrder(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"charlie", "alpha", "bravo"} {
		if err := os.WriteFile(filepath.Join(root, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	err := Walk(context.Background(), root, 2, MaxDepth, func(string, fs.DirEntry, error) error { return nil })
	var limit *LimitError
	if !errors.As(err, &limit) {
		t.Fatalf("missing limit error: %v", err)
	}
	if got := filepath.Base(limit.StoppedPath); got != "charlie" {
		t.Fatalf("stopped at %q, want the name-ordered third entry charlie", got)
	}
}

func TestWalkClosesDirectoryFDsBeforeRecursing(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("FD count probe uses /proc/self/fd on Linux")
	}
	root := t.TempDir()
	cur := root
	const depth = 40
	for i := 0; i < depth; i++ {
		cur = filepath.Join(cur, "d")
		if err := os.Mkdir(cur, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(cur, "leaf"), []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	countFDs := func() int {
		entries, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			t.Fatal(err)
		}
		return len(entries)
	}
	baseline := countFDs()
	peakDelta := 0
	if err := Walk(context.Background(), root, MaxEntries, MaxDepth, func(string, fs.DirEntry, error) error {
		if delta := countFDs() - baseline; delta > peakDelta {
			peakDelta = delta
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if peakDelta > 8 {
		t.Fatalf("Walk held %d extra FDs for depth %d; directories must close before recursing", peakDelta, depth)
	}
}

func TestWalkAndRemoveTreeAcceptNilContext(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "leaf")
	if err := os.WriteFile(file, []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	var nilCtx context.Context
	visited := 0
	if err := Walk(nilCtx, root, MaxEntries, MaxDepth, func(string, fs.DirEntry, error) error {
		visited++
		return nil
	}); err != nil || visited != 2 {
		t.Fatalf("Walk(nil) visited=%d err=%v", visited, err)
	}
	info, err := os.Lstat(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := RemoveTree(nilCtx, file, info); err != nil {
		t.Fatalf("RemoveTree(nil) err=%v", err)
	}
	if _, err := os.Lstat(file); !os.IsNotExist(err) {
		t.Fatalf("file still exists after RemoveTree(nil): %v", err)
	}
}
