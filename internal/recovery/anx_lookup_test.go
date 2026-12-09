package recovery

import (
	"os"
	"path/filepath"
	"testing"
)

// The anx reader looks on PATH, then in the per-user install directory a
// native supervisor's small PATH misses. Hosts already depend on both.
func TestANXBinaryLookup(t *testing.T) {
	for _, tc := range []struct {
		name    string
		install func(home, bin string)
		want    func(home, bin string) string
	}{
		{"absent", func(string, string) {}, func(string, string) string { return "" }},
		{"path", func(home, bin string) { writeTool(t, bin, 0o755) }, func(home, bin string) string { return filepath.Join(bin, "anx") }},
		{"local", func(home, bin string) { writeTool(t, filepath.Join(home, ".local", "bin"), 0o755) }, func(home, bin string) string { return filepath.Join(home, ".local", "bin", "anx") }},
		{"local_not_executable", func(home, bin string) { writeTool(t, filepath.Join(home, ".local", "bin"), 0o644) }, func(string, string) string { return "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, bin := t.TempDir(), t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("PATH", bin)
			tc.install(home, bin)
			got, err := ANX{Workspace: "ops"}.binary()
			want := tc.want(home, bin)
			if want == "" {
				if err == nil {
					t.Fatalf("found %q, want unavailable", got)
				}
				return
			}
			if err != nil || got != want {
				t.Fatalf("binary() = %q, %v; want %q", got, err, want)
			}
		})
	}
}

func writeTool(t *testing.T, dir string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "anx"), []byte("#!/bin/sh\nexit 0\n"), mode); err != nil {
		t.Fatal(err)
	}
}
