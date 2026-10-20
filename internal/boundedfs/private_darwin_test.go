//go:build darwin

package boundedfs

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestMeasureDetailSeparatesCloneSharedBytes(t *testing.T) {
	dir := t.TempDir()
	original := filepath.Join(dir, "original")
	payload := bytes.Repeat([]byte("hostctl-private-size-"), 1<<16) // ~1.3 MiB
	if err := os.WriteFile(original, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := PrivateSize(original); err != nil || !ok {
		t.Skipf("volume does not answer private size (ok=%v err=%v)", ok, err)
	}
	clones := filepath.Join(dir, "clones")
	if err := os.Mkdir(clones, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := unix.Clonefile(original, filepath.Join(clones, "copy"), 0); err != nil {
		t.Skipf("clonefile unavailable: %v", err)
	}
	m, err := MeasureDetail(context.Background(), clones, MaxEntries)
	if err != nil {
		t.Fatal(err)
	}
	if m.Apparent != int64(len(payload)) {
		t.Fatalf("apparent = %d, want %d", m.Apparent, len(payload))
	}
	if !m.PrivateKnown {
		t.Fatal("private size unknown on a volume that answered it")
	}
	if m.Private >= m.Apparent/4 {
		t.Fatalf("clone private = %d of %d apparent; deleting it cannot free that much", m.Private, m.Apparent)
	}

	fresh := filepath.Join(dir, "fresh")
	if err := os.Mkdir(fresh, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fresh, "data"), payload, 0o600); err != nil {
		t.Fatal(err)
	}
	m, err = MeasureDetail(context.Background(), fresh, MaxEntries)
	if err != nil || !m.PrivateKnown || m.Private < m.Apparent {
		t.Fatalf("fresh file measurement = %+v err=%v; an unshared file is wholly private", m, err)
	}
}

func TestMeasureDetailIncompleteWalkHasNoPrivateTotal(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"a", "b", "c"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	m, err := MeasureDetail(context.Background(), dir, 2)
	if !EntryLimit(err) {
		t.Fatalf("err = %v, want entry limit", err)
	}
	if m.PrivateKnown || m.Private != 0 {
		t.Fatalf("incomplete walk reported a private total: %+v", m)
	}
}
