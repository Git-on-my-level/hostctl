package localstate

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAtomicRoundTripAndRefusals(t *testing.T) {
	dir := t.TempDir()
	os.Chmod(dir, 0700)
	path := filepath.Join(dir, "s.json")
	v := map[string]string{"state": "ok"}
	if err := Write(path, v); err != nil {
		t.Fatal(err)
	}
	var got map[string]string
	if err := Read(path, &got); err != nil || got["state"] != "ok" {
		t.Fatal(err, got)
	}
	os.Chmod(path, 0644)
	if err := Read(path, &got); err == nil {
		t.Fatal("insecure state read")
	}
	os.Remove(path)
	os.Symlink(filepath.Join(dir, "other"), path)
	if err := Write(path, v); err == nil {
		t.Fatal("state symlink followed")
	}
}
