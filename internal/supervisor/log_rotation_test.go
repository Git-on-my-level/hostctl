package supervisor

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRotateOwnLogsOnlyTheInodeThisProcessWrites(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "Library/Logs/hostctl")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	own := filepath.Join(dir, "storage-auto.log")
	other := filepath.Join(dir, "storage-judge.log")
	for _, p := range []string{own, other} {
		if err := os.WriteFile(p, make([]byte, 2048), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(own+".1", []byte("older generation"), 0o600); err != nil {
		t.Fatal(err)
	}
	stream, err := os.OpenFile(own, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	saved := os.Stdout
	os.Stdout = stream
	defer func() { os.Stdout = saved }()

	rotated := RotateOwnLogs(home, 1024)
	if len(rotated) != 1 || rotated[0] != own {
		t.Fatalf("rotated = %v", rotated)
	}
	if _, err := os.Lstat(own); !os.IsNotExist(err) {
		t.Fatal("owned over-limit log not rotated")
	}
	// This run keeps writing to the renamed inode; nothing is lost.
	if _, err := stream.Write([]byte("tail")); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(own + ".1"); info == nil || info.Size() != 2048+4 {
		t.Fatalf("rotated generation = %+v", info)
	}
	// A large log this process is not writing is left alone.
	if info, err := os.Stat(other); err != nil || info.Size() != 2048 {
		t.Fatalf("unowned log touched: %v", err)
	}
	if got := RotateOwnLogs(home, 1<<30); len(got) != 0 {
		t.Fatalf("under-limit rotation = %v", got)
	}
}
