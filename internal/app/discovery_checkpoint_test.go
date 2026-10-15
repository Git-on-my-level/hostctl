package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hostctl/internal/localstate"
	storageeval "hostctl/internal/storage/eval"
)

func TestWideDiscoveryCheckpointExceedingFourMiBResumes(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "cursor.json")
	q := &storageeval.DiscoveryQueue{}
	for n := 0; n < 100000; n++ {
		q.Pending = append(q.Pending, fmt.Sprintf("/root/%s/%06d", strings.Repeat("wide", 32), n))
	}
	cursor := evaluationCursor{ConfigDigest: "one", Discovery: map[string]*storageeval.DiscoveryQueue{"wide": q}}
	if err := localstate.Write(path, cursor); err == nil {
		t.Fatal("fixture did not exceed the single-file cap")
	}
	if err := writeEvaluationCursor(path, cursor); err != nil {
		t.Fatal(err)
	}
	var next evaluationCursor
	if err := localstate.Read(path, &next); err != nil {
		t.Fatal(err)
	}
	if len(next.DiscoveryParts) < 2 {
		t.Fatal("queue was not sharded")
	}
	for _, name := range next.DiscoveryParts {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || info.Size() > localstate.MaxBytes {
			t.Fatal(info, err)
		}
	}
	if err := readDiscoveryParts(path, &next); err != nil {
		t.Fatal(err)
	}
	restored := next.Discovery["wide"]
	if len(restored.Pending) != 100000 || restored.Pending[99999] != q.Pending[99999] {
		t.Fatal("checkpoint lost scheduling names")
	}
	restored.Pending = restored.Pending[50000:]
	restored.Found = []string{"/finished"}
	if err := writeEvaluationCursor(path, next); err != nil {
		t.Fatal(err)
	}
	var resumed evaluationCursor
	if err := localstate.Read(path, &resumed); err != nil {
		t.Fatal(err)
	}
	if err := readDiscoveryParts(path, &resumed); err != nil {
		t.Fatal(err)
	}
	if len(resumed.Discovery["wide"].Pending) != 50000 || resumed.Discovery["wide"].Found[0] != "/finished" {
		t.Fatal("did not persist forward progress")
	}
	parts, _ := filepath.Glob(path + ".discovery-*.json")
	if len(parts) != len(resumed.DiscoveryParts) {
		t.Fatal("obsolete checkpoint parts remain")
	}
	// Missing parts fail closed and never silently restart the same root.
	os.Remove(parts[0])
	if err := readDiscoveryParts(path, &resumed); err == nil {
		t.Fatal("missing part ignored")
	}
}
