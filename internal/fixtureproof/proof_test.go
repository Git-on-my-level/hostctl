package fixtureproof

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestExactFixtureProofRetainsDistinctContentAndNonRegularPaths(t *testing.T) {
	public := []byte("PUBLIC_TEST_FIXTURE=example\n")
	proof := Proof{Path: "pkg/.local.env", SHA256: fmt.Sprintf("sha256:%x", sha256.Sum256(public))}
	for _, kind := range []string{"exact", "different", "oversized", "symlink", "ancestor_symlink", "directory", "fifo", "missing", "canceled", "store_root", "traversal"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			pkg := filepath.Join(root, "pkg")
			if err := os.Mkdir(pkg, 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(pkg, ".local.env")
			if err := os.WriteFile(path, public, 0600); err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			localProof := proof
			switch kind {
			case "different":
				os.WriteFile(path, []byte("PRIVATE_TOKEN=planted-private-value"), 0600)
			case "oversized":
				os.WriteFile(path, []byte(strings.Repeat("x", MaxBytes+1)), 0600)
			case "symlink":
				os.Rename(path, filepath.Join(pkg, "sample"))
				if err := os.Symlink("sample", path); err != nil {
					t.Fatal(err)
				}
			case "ancestor_symlink":
				os.Rename(pkg, filepath.Join(root, "real"))
				if err := os.Symlink("real", pkg); err != nil {
					t.Fatal(err)
				}
			case "directory":
				os.Remove(path)
				os.Mkdir(path, 0700)
			case "fifo":
				os.Remove(path)
				if err := syscall.Mkfifo(path, 0600); err != nil {
					t.Fatal(err)
				}
			case "missing":
				os.Remove(path)
			case "canceled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			case "store_root":
				localProof.Path = ".local.env"
			case "traversal":
				localProof.Path = "pkg/../pkg/.local.env"
			}
			if got := Matches(ctx, root, localProof); got != (kind == "exact") {
				t.Fatalf("matched=%v", got)
			}
		})
	}
}
