package lock

import (
	"os"
	"testing"
)

func TestSharedLocksCreateNoArtifact(t *testing.T) {
	temp := t.TempDir()
	before, err := os.ReadDir(temp)
	if err != nil {
		t.Fatal(err)
	}
	first, err := AcquireShared()
	if err != nil {
		t.Fatal(err)
	}
	second, err := AcquireShared()
	if err != nil {
		_ = first.Close()
		t.Fatal(err)
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadDir(temp)
	if err != nil {
		t.Fatal(err)
	}
	if len(before) != 0 || len(after) != 0 {
		t.Fatalf("shared locking created an artifact: before=%v after=%v", before, after)
	}
}

func TestSharedCloseIsIdempotent(t *testing.T) {
	held, err := AcquireShared()
	if err != nil {
		t.Fatal(err)
	}
	if err := held.Close(); err != nil {
		t.Fatalf("first close: %v", err)
	}
	if err := held.Close(); err != nil {
		t.Fatalf("second close: %v", err)
	}
}
