package configsource

import (
	"os"
	"path/filepath"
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
