package vcs

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestUntrackedMatcherPatterns(t *testing.T) {
	m := CompileUntrackedMatcher([]string{".agent-brief/", "agent-brief.md", "*.marker", "build/scratch-note"})
	cases := []struct {
		path      string
		ignorable bool
	}{
		{".agent-brief", false},        // same-named file is not the artifact directory
		{".agent-brief/", true},        // collapsed dir form porcelain prints
		{".agent-brief/task.md", true}, // file inside the artifact directory
		{"agent-brief.md", true},       // exact file
		{"notes.md", false},            // unrelated file
		{"dir/agent-brief.md", false},  // globs never cross a separator
		{"foo.marker", true},           // glob match
		{"deep/foo.marker", false},     // glob is root-anchored by segment rules
		{"build/scratch-note", true},   // nested file explicitly listed
		{"build/output.o", false},      // sibling inside the dir is not covered
	}
	for _, tc := range cases {
		if got := m.Ignorable(tc.path); got != tc.ignorable {
			t.Errorf("Ignorable(%q)=%v want %v", tc.path, got, tc.ignorable)
		}
	}
	if m.AllIgnorable([]string{".agent-brief/task.md", "agent-brief.md"}) != true {
		t.Fatal("all-artifact set must be ignorable")
	}
	if m.AllIgnorable([]string{".agent-brief", "real-notes.md"}) != false {
		t.Fatal("one real file must break the allowlist")
	}
	if !(CompileUntrackedMatcher(nil)).AllIgnorable(nil) {
		t.Fatal("empty path list is trivially ignorable")
	}
	if empty := CompileUntrackedMatcher(nil); !empty.Empty() || empty.Ignorable("anything") {
		t.Fatal("empty matcher ignores nothing")
	}
}

func TestUntrackedPathsContextExpandsDirectories(t *testing.T) {
	clone, _ := syncedFixture(t)
	if err := os.MkdirAll(filepath.Join(clone, ".agent-brief"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(clone, ".agent-brief", "task.md"), []byte("brief"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(clone, "scratch.txt"), []byte("private"), 0o600); err != nil {
		t.Fatal(err)
	}
	paths, err := UntrackedPathsContext(context.Background(), clone)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{".agent-brief/task.md": true, "scratch.txt": true}
	if len(paths) != len(want) {
		t.Fatalf("untracked paths %v want keys of %v", paths, want)
	}
	for _, p := range paths {
		if !want[p] {
			t.Fatalf("unexpected untracked path %q", p)
		}
	}
}

func TestUntrackedPathsContextFailsClosed(t *testing.T) {
	if _, err := UntrackedPathsContext(context.Background(), filepath.Join(t.TempDir(), "absent")); err == nil {
		t.Fatal("a probe outside any repository must fail, not report empty")
	}
}

func TestArtifactFilePatternNeverHidesCollapsedSourceDirectory(t *testing.T) {
	clone, _ := syncedFixture(t)
	if err := os.Mkdir(filepath.Join(clone, "build"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(clone, "build", "main.go"), []byte("unique source"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(clone, ".agent-brief"), []byte("unique same-named file"), 0600); err != nil {
		t.Fatal(err)
	}
	paths, err := UntrackedPathsContext(context.Background(), clone)
	if err != nil {
		t.Fatal(err)
	}
	m := CompileUntrackedMatcher([]string{"build", ".agent-brief/"})
	if len(paths) != 2 || m.AllIgnorable(paths) {
		t.Fatalf("source hidden by artifact patterns: %v", paths)
	}
	for _, path := range paths {
		if m.Ignorable(path) {
			t.Fatalf("unique path %q ignored", path)
		}
	}
	if CompileUntrackedMatcher([]string{"build"}).Ignorable("build/") {
		t.Fatal("file pattern matched directory")
	}
}
