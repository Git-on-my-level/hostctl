package posix

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	managedconfig "github.com/Git-on-my-level/hostctl/internal/managedfiles/config"
)

func TestInspectExactLinkAndTypedDrift(t *testing.T) {
	root := t.TempDir()
	sourceDir := filepath.Join(root, "docs", "shell")
	if err := os.MkdirAll(sourceDir, 0o700); err != nil {
		t.Fatal(err)
	}
	content := []byte("set -o nounset\n")
	source := filepath.Join(sourceDir, "rc")
	if err := os.WriteFile(source, content, 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "target")
	if err := os.Symlink(source, target); err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(content))
	config := &managedconfig.Config{Authorities: map[string]managedconfig.Authority{"docs": {Kind: "directory", Root: filepath.Join(root, "docs")}}}
	reference := managedconfig.Reference{Source: managedconfig.Source{Authority: "docs", Path: "shell/rc", Kind: "regular_file", SHA256: digest, MaxBytes: 1024}, Target: managedconfig.Target{Path: target, Kind: "symlink", LinkStyle: "absolute"}, Expect: "current"}
	adapter := New("test")
	if observed := adapter.Inspect(config, reference); observed.State != "current" || observed.ObservedDigest == nil || observed.ObservedLink == nil {
		t.Fatalf("current observation=%+v", observed)
	}
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if observed := adapter.Inspect(config, reference); observed.State != "absent" {
		t.Fatalf("absent observation=%+v", observed)
	}
	if err := os.WriteFile(target, []byte("collision"), 0o600); err != nil {
		t.Fatal(err)
	}
	if observed := adapter.Inspect(config, reference); observed.State != "collision" {
		t.Fatalf("collision observation=%+v", observed)
	}
	if err := os.WriteFile(source, []byte("changed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if observed := adapter.Inspect(config, reference); observed.State != "source_drift" {
		t.Fatalf("source drift observation=%+v", observed)
	}
}

func TestInspectRefusesSourceSymlinkComponent(t *testing.T) {
	root := t.TempDir()
	real := filepath.Join(root, "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(real, "rc"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	authority := filepath.Join(root, "authority")
	if err := os.Mkdir(authority, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(authority, "linked")); err != nil {
		t.Fatal(err)
	}
	config := &managedconfig.Config{Authorities: map[string]managedconfig.Authority{"docs": {Kind: "directory", Root: authority}}}
	reference := managedconfig.Reference{Source: managedconfig.Source{Authority: "docs", Path: "linked/rc", SHA256: "sha256:" + fmt.Sprintf("%064d", 0), MaxBytes: 8}, Target: managedconfig.Target{Path: filepath.Join(root, "target")}}
	observed := New("test").Inspect(config, reference)
	if observed.State != "indeterminate" || observed.IndeterminateBy == nil || *observed.IndeterminateBy != "source_component_not_real_directory" {
		t.Fatalf("observation=%+v", observed)
	}
}

func TestInspectMissingParentThroughSymlink(t *testing.T) {
	root := t.TempDir()
	content := []byte("document")
	if err := os.WriteFile(filepath.Join(root, "document"), content, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "directory"), 0o700); err != nil {
		t.Fatal(err)
	}
	config := &managedconfig.Config{Authorities: map[string]managedconfig.Authority{"docs": {Kind: "directory", Root: root}}}
	source := managedconfig.Source{Authority: "docs", Path: "document", Kind: "regular_file", SHA256: fmt.Sprintf("sha256:%x", sha256.Sum256(content)), MaxBytes: 1024}

	for _, tc := range []struct {
		name        string
		destination string
		want        string
	}{
		{"traversable", "directory", filepath.Join(root, "traversable", "nested")},
		{"dangling", "missing", filepath.Join(root, "dangling")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ancestor := filepath.Join(root, tc.name)
			if err := os.Symlink(tc.destination, ancestor); err != nil {
				t.Fatal(err)
			}
			reference := managedconfig.Reference{
				Source: source,
				Target: managedconfig.Target{Path: filepath.Join(ancestor, "nested", "link"), Kind: "symlink", LinkStyle: "absolute"},
			}
			observed := New("test").Inspect(config, reference)
			if observed.State != "absent" || observed.ParentPath != tc.want {
				t.Fatalf("observation state=%q parent_path=%q, want absent with parent_path=%q", observed.State, observed.ParentPath, tc.want)
			}
		})
	}
}
