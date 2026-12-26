package app

import (
	"bytes"
	"compress/gzip"
	"crypto/sha512"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/Git-on-my-level/hostctl/internal/localstate"
	storageeval "github.com/Git-on-my-level/hostctl/internal/storage/eval"
)

func TestWideDiscoveryCheckpointExceedingFourMiBResumes(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "cursor.json")
	q := &storageeval.DiscoveryQueue{}
	for n := 0; n < 100000; n++ {
		q.Pending = append(q.Pending, fmt.Sprintf("/root/%s/%06d", fmt.Sprintf("%x%x", sha512.Sum512([]byte(fmt.Sprint(n))), sha512.Sum512([]byte(fmt.Sprint(-n)))), n))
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
	var missing evaluationCursor
	if err := localstate.Read(path, &missing); err != nil {
		t.Fatal(err)
	}
	if err := readDiscoveryParts(path, &missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing part not probed/refused: %v", err)
	}
}

func TestLegacyDiscoveryCheckpointValidatedThenDiscarded(t *testing.T) {
	for _, multipart := range []bool{false, true} {
		t.Run(fmt.Sprint(multipart), func(t *testing.T) {
			dir := t.TempDir()
			os.Chmod(dir, 0700)
			path := filepath.Join(dir, "cursor.json")
			legacy := evaluationCursor{ConfigDigest: "same", Last: map[string]string{"cache": "/last"}, Discovery: map[string]*storageeval.DiscoveryQueue{"legacy": {Pending: []string{"/file"}, Found: []string{"/old-found"}}}}
			if multipart {
				data, err := json.Marshal(legacy.Discovery)
				if err != nil {
					t.Fatal(err)
				}
				name := "cursor.json.discovery-legacy-0.json"
				if err := localstate.Write(filepath.Join(dir, name), data); err != nil {
					t.Fatal(err)
				}
				legacy.Discovery = nil
				legacy.DiscoveryParts = []string{name}
			}
			if err := localstate.Write(path, legacy); err != nil {
				t.Fatal(err)
			}
			var loaded evaluationCursor
			if err := localstate.Read(path, &loaded); err != nil {
				t.Fatal(err)
			}
			if err := readDiscoveryParts(path, &loaded); err != nil {
				t.Fatal(err)
			}
			if len(loaded.Discovery) != 0 || !loaded.DiscoveryStats.DiscardedLegacy || loaded.Last["cache"] != "/last" {
				t.Fatalf("legacy scheduling evidence promoted or rotation lost: %+v", loaded)
			}
			if err := writeEvaluationCursor(path, loaded); err != nil {
				t.Fatal(err)
			}
			var next evaluationCursor
			localstate.Read(path, &next)
			if err := readDiscoveryParts(path, &next); err != nil || next.DiscoveryFormat != discoveryFormat || next.DiscoveryStats.DiscardedLegacy {
				t.Fatal(next, err)
			}
		})
	}
}

func TestDiscoveryCheckpointBoundsAndCorruption(t *testing.T) {
	queues := map[string]*storageeval.DiscoveryQueue{"class": {Pending: []string{"/directory"}, Found: []string{}}}
	data, raw, err := compressDiscoveryCheckpoint(queues, discoveryMaxJSONBytes, discoveryMaxStoredBytes)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := compressDiscoveryCheckpoint(queues, raw-1, discoveryMaxStoredBytes); err == nil {
		t.Fatal("expanded limit silently capped")
	}
	if _, _, err := compressDiscoveryCheckpoint(queues, discoveryMaxJSONBytes, len(data)-1); err == nil {
		t.Fatal("stored limit silently capped")
	}
	if _, err := expandDiscoveryCheckpoint(data, int64(raw-1)); err == nil {
		t.Fatal("decompression limit silently capped")
	}
	if expanded, err := expandDiscoveryCheckpoint(data, int64(raw)); err != nil || len(expanded) != raw {
		t.Fatal(len(expanded), err)
	}
	for _, mutate := range []func(*evaluationCursor){
		func(c *evaluationCursor) { c.DiscoveryFormat++ },
		func(c *evaluationCursor) { c.DiscoveryParts = append(c.DiscoveryParts, c.DiscoveryParts[0]) },
		func(c *evaluationCursor) { c.DiscoveryStats.JSONBytes++ },
		func(c *evaluationCursor) { c.DiscoveryStats.StoredBytes++ },
		func(c *evaluationCursor) { c.DiscoveryStats.MaxStoredBytes++ },
		func(c *evaluationCursor) { c.Discovery = queues },
		func(c *evaluationCursor) { c.DiscoveryParts[0] = "../escape" },
	} {
		dir := t.TempDir()
		os.Chmod(dir, 0700)
		path := filepath.Join(dir, "cursor.json")
		if err := writeEvaluationCursor(path, evaluationCursor{Discovery: queues}); err != nil {
			t.Fatal(err)
		}
		var c evaluationCursor
		localstate.Read(path, &c)
		mutate(&c)
		if err := readDiscoveryParts(path, &c); err == nil {
			t.Fatal("corrupt manifest accepted")
		}
	}
	for _, document := range []string{`{"x":{},"x":{}}`, `{"x":{"unknown":true}}`, `{} {}`} {
		var compressed bytes.Buffer
		g := gzip.NewWriter(&compressed)
		g.Write([]byte(document))
		g.Close()
		dir := t.TempDir()
		os.Chmod(dir, 0700)
		path := filepath.Join(dir, "cursor.json")
		name := "cursor.json.discovery-malformed-0.json"
		localstate.Write(filepath.Join(dir, name), compressed.Bytes())
		c := evaluationCursor{DiscoveryFormat: discoveryFormat, DiscoveryParts: []string{name}, DiscoveryStats: discoveryCheckpointStats{Format: discoveryFormat, JSONBytes: len(document), StoredBytes: compressed.Len(), MaxJSONBytes: discoveryMaxJSONBytes, MaxStoredBytes: discoveryMaxStoredBytes}}
		if err := readDiscoveryParts(path, &c); err == nil {
			t.Fatal("invalid expanded JSON accepted")
		}
	}
	data[len(data)-1] ^= 0xff
	if _, err := expandDiscoveryCheckpoint(data, discoveryMaxJSONBytes); err == nil {
		t.Fatal("corrupt gzip checksum accepted")
	}
}

func TestDiscoveryCheckpointFailedPublicationPreservesPrevious(t *testing.T) {
	dir := t.TempDir()
	os.Chmod(dir, 0700)
	path := filepath.Join(dir, "cursor.json")
	original := evaluationCursor{Discovery: map[string]*storageeval.DiscoveryQueue{"before": {Pending: []string{"/before"}}}}
	if err := writeEvaluationCursor(path, original); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// Parts are written, then publication fails at the actual localstate security
	// check. The previous manifest and all parts it references must survive.
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if err := writeEvaluationCursor(path, evaluationCursor{Discovery: map[string]*storageeval.DiscoveryQueue{"after": {Pending: []string{"/after"}}}}); err == nil {
		t.Fatal("insecure manifest overwritten")
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(before, after) {
		t.Fatal("failed publication changed manifest")
	}
	os.Chmod(path, 0600)
	var resumed evaluationCursor
	if err := localstate.Read(path, &resumed); err != nil {
		t.Fatal(err)
	}
	if err := readDiscoveryParts(path, &resumed); err != nil {
		t.Fatal(err)
	}
	if resumed.Discovery["before"].Pending[0] != "/before" {
		t.Fatal("previous frontier lost")
	}
	if err := writeEvaluationCursor(path, resumed); err != nil {
		t.Fatal(err)
	}
	var published evaluationCursor
	localstate.Read(path, &published)
	parts, _ := filepath.Glob(path + ".discovery-*.json")
	if len(parts) != len(published.DiscoveryParts) {
		t.Fatal("orphan parts survived successful retry")
	}
}

func TestDiscoveryCheckpointInDirectoryWithGlobMetacharacters(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "dir[0] *? space")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "cursor.json")
	first := evaluationCursor{Discovery: map[string]*storageeval.DiscoveryQueue{"a": {Pending: []string{"/one"}}}}
	if err := writeEvaluationCursor(path, first); err != nil {
		t.Fatal(err)
	}
	second := evaluationCursor{Discovery: map[string]*storageeval.DiscoveryQueue{"a": {Pending: []string{"/two"}}}}
	if err := writeEvaluationCursor(path, second); err != nil {
		t.Fatal(err)
	}
	var loaded evaluationCursor
	if err := localstate.Read(path, &loaded); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	partCount := 0
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".json" && e.Name() != "cursor.json" {
			partCount++
		}
	}
	if partCount != len(loaded.DiscoveryParts) {
		t.Fatalf("obsolete part files left in glob-meta dir: found=%d want=%d", partCount, len(loaded.DiscoveryParts))
	}
}

func TestCursorMayReferencePartsPreservesPublishedParts(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "cursor.json")
	staged := []string{"cursor.json.discovery-abc-0.json"}

	if cursorMayReferenceParts(path, staged) {
		t.Fatal("missing cursor should allow staged part cleanup")
	}
	if err := localstate.Write(path, evaluationCursor{DiscoveryParts: []string{"cursor.json.discovery-old-0.json"}}); err != nil {
		t.Fatal(err)
	}
	if cursorMayReferenceParts(path, staged) {
		t.Fatal("previous cursor referencing old parts should allow staged part cleanup")
	}
	if err := localstate.Write(path, evaluationCursor{DiscoveryParts: staged}); err != nil {
		t.Fatal(err)
	}
	if !cursorMayReferenceParts(path, staged) {
		t.Fatal("published cursor referencing staged parts must preserve staged parts")
	}
	if err := os.WriteFile(path, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !cursorMayReferenceParts(path, staged) {
		t.Fatal("unreadable cursor must conservatively preserve staged parts")
	}
}
