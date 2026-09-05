package configsource

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func TestIndependentClassesDiscoverOneHostAndRejectConflicts(t *testing.T) {
	root := t.TempDir()
	host := filepath.Join(root, "hosts", "agent")
	put := func(relative, id string) {
		t.Helper()
		p := filepath.Join(host, relative)
		os.MkdirAll(filepath.Dir(p), 0700)
		os.WriteFile(p, []byte(`{"host_id":"`+id+`"}`), 0600)
	}
	put("secrets/secrets.json", "linux:TEST")
	matches, err := PrescriptionMatches(root, "linux:TEST")
	if err != nil || len(matches) != 1 || HostRoot(matches[0]) != host {
		t.Fatal(matches, err)
	}
	put("workspace/workspace.json", "linux:TEST")
	put("host.json", "linux:TEST")
	matches, err = PrescriptionMatches(root, "linux:TEST")
	if err != nil || len(matches) != 1 || filepath.Base(matches[0]) != "host.json" {
		t.Fatal(matches, err)
	}
	put("workspace/workspace.json", "linux:OTHER")
	if _, err := PrescriptionMatches(root, "linux:TEST"); err == nil {
		t.Fatal("conflicting identities accepted")
	}
}

func TestPrescriptionMatchesDiscoversServicesPackagesAndStorageOnlyHosts(t *testing.T) {
	tests := []struct {
		name     string
		relative string
	}{
		{name: "services-only", relative: "services/services.json"},
		{name: "packages-only", relative: "packages/packages.json"},
		{name: "storage-only", relative: "storage/ephemeral.yaml"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			host := filepath.Join(root, "hosts", test.name)
			path := filepath.Join(host, test.relative)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(fmt.Sprintf("host_id: %s\n", "linux:CLASS-MATRIX")), 0o600); err != nil {
				t.Fatal(err)
			}
			before := discoverySnapshot(t, root)
			matches, err := PrescriptionMatches(root, "linux:CLASS-MATRIX")
			if err != nil || len(matches) != 1 || matches[0] != path {
				t.Fatalf("matches=%v err=%v want %s", matches, err, path)
			}
			if after := discoverySnapshot(t, root); before != after {
				t.Fatalf("read-only discovery mutated checkout\nbefore=%s\nafter=%s", before, after)
			}
		})
	}
}

func discoverySnapshot(t *testing.T, root string) string {
	t.Helper()
	var records []string
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		contents := ""
		if info.Mode().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			contents = string(data)
		}
		records = append(records, fmt.Sprintf("%s|%d|%o|%d|%s", relative, info.Size(), info.Mode(), info.ModTime().UnixNano(), contents))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(records)
	return strings.Join(records, "\n")
}
