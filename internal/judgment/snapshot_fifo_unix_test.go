//go:build darwin || linux

package judgment

import "syscall"

func makeSnapshotFIFO(path string) error { return syscall.Mkfifo(path, 0600) }
