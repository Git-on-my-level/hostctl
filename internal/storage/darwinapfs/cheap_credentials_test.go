package darwinapfs

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"hostctl/internal/boundedfs"
)

func TestCheapGeneratedCredentialProbe(t *testing.T) {
	for _, tc := range []struct {
		name, path, target string
		safe               bool
	}{
		{"SDK plural directory", "backend/.venv/lib/python3.13/site-packages/anthropic/types/beta/organization/service_accounts/__init__.py", "backend/.venv", true},
		{"root dotenv", ".venv/.env", ".venv", false},
		{"direct child dotenv", ".venv/config/.env", ".venv", false},
		{"root npm credentials", "node_modules/.npmrc", "node_modules", false},
		{"packaged dotenv", "desktop/build/Omi Dev.app/Contents/Resources/.env", "desktop/build", true},
		{"packaged npm credentials", "desktop/build/Omi Dev.app/Contents/Resources/.npmrc", "desktop/build", true},
		{"unpackaged build secret", "desktop/build/config/.env", "desktop/build", false},
		{"source secret", "desktop/source/.env", "desktop/source/.env", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := t.TempDir()
			full := filepath.Join(repo, tc.path)
			if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte("fixture"), 0600); err != nil {
				t.Fatal(err)
			}
			if v := probeIgnoredEntry(repo, tc.target); v.Safe != tc.safe {
				t.Fatalf("verdict=%+v", v)
			}
		})
	}
}

func TestCredentialProbeSkipsDeepGeneratedStore(t *testing.T) {
	repo := t.TempDir()
	root := filepath.Join(repo, ".venv")
	// Exceed the walk's hard depth budget. A recursive scan must fail here;
	// shallow inspection completes without reading the package store.
	deep := filepath.Join(root, "lib", "site-packages")
	for i := 0; i < boundedfs.MaxDepth+1; i++ {
		deep = filepath.Join(deep, "sdk")
	}
	if err := os.MkdirAll(deep, 0700); err != nil {
		t.Fatal(err)
	}
	if v := probeIgnoredDirectory(repo, root); !v.Safe {
		t.Fatalf("dependency store was walked: %+v", v)
	}
	if err := os.WriteFile(filepath.Join(root, "lib", ".env"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if v := probeIgnoredDirectory(repo, root); v.Safe || v.Code != "ignored_credential_marker" {
		t.Fatalf("shallow marker was missed: %+v", v)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if v := probeIgnoredDirectoryContext(ctx, repo, root); v.Safe || v.Code != "credential_probe_partial" {
		t.Fatalf("incomplete probe accepted: %+v", v)
	}
}

func TestServiceAccountPluralIsNotACredentialBasename(t *testing.T) {
	for _, path := range []string{".venv/lib/site-packages/organization/service_accounts", "node_modules/sdk/service_accounts/index.js", "source/service_accounts"} {
		if marker := ignoredCredentialMarker(path); marker != "" {
			t.Fatalf("%s matched %q", path, marker)
		}
	}
}
