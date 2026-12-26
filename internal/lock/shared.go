package lock

import (
	"fmt"
	"os"
	"syscall"
)

type Shared struct {
	file *os.File
}

func AcquireShared() (*Shared, error) {
	path, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("resolve executable lock inode: %w", err)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open executable lock inode: %w", err)
	}
	// M0 has no mutator, so all class commands take a shared advisory lock on
	// the already-existing executable inode. This gives process-death release
	// and creates no path. Before apply exists, a fixed per-class runtime inode
	// must be pre-provisioned and substituted so exclusive locking spans builds.
	if err := flockEINTR(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("shared lock unavailable: %w", err)
	}
	return &Shared{file: f}, nil
}

func (s *Shared) Close() error {
	if s == nil || s.file == nil {
		return nil
	}
	unlockErr := flockEINTR(int(s.file.Fd()), syscall.LOCK_UN)
	closeErr := s.file.Close()
	s.file = nil
	if unlockErr != nil {
		return unlockErr
	}
	return closeErr
}
