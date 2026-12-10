package lock

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// ErrAdmissionLockHeld means the bounded receipt-write wait expired. It is
// separate from storage-lock contention: admission evidence must never turn a
// short writer serialization into an unbounded unattended wait.
var ErrAdmissionLockHeld = errors.New("admission receipt lock remained held")

// AdmissionLockPath returns the lazily-created lock used only to serialize the
// bounded storage-auto admission receipt. It is deliberately a different
// inode from the storage lock: an admission refusal must still be recordable
// while that storage lock is held by another process.
func AdmissionLockPath() (string, error) {
	dir, err := LockDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "storage-admission.lock"), nil
}

// AcquireAdmission takes the short-lived lock for the admission receipt. The
// inode may be created on first use, but the storage lock is never created or
// replaced here. A read-only caller must not use this function.
func AcquireAdmission() (*Exclusive, error) {
	path, err := AdmissionLockPath()
	if err != nil {
		return nil, err
	}
	held, err := acquireLazy(path)
	if errors.Is(err, ErrLockHeld) {
		return nil, ErrAdmissionLockHeld
	}
	return held, err
}

// ClaimsPublisherLockPath returns the lazily-created lock that serializes
// built-in claims publications, so an older process observation can never
// replace a newer document. It is deliberately not the storage lock: storage
// auto holds that across a whole apply, and a publisher queued behind it
// would let its own document expire while apply waits for it to refresh.
func ClaimsPublisherLockPath() (string, error) {
	dir, err := LockDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "claims-publisher.lock"), nil
}

// AcquireClaimsPublisher takes the claims publisher lock, waiting at most two
// seconds. Contention returns ErrLockHeld.
func AcquireClaimsPublisher() (*Exclusive, error) {
	path, err := ClaimsPublisherLockPath()
	if err != nil {
		return nil, err
	}
	return acquireLazy(path)
}

// acquireLazy creates an owner-only lock inode on first use and takes it with
// a two-second bounded wait. It must never be used for the storage lock.
func acquireLazy(path string) (*Exclusive, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || info.Mode().Perm() != 0700 || !ok || int(st.Uid) != os.Geteuid() {
		return nil, errors.New("lock directory must be an owner-only directory")
	}
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_CREAT|syscall.O_EXCL|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0600)
	if err == nil {
		// AcquireExclusiveAt performs the same ownership and regular-file checks
		// on the path we just created and takes the actual advisory lock.
		if closeErr := syscall.Close(fd); closeErr != nil {
			return nil, closeErr
		}
	} else if !errors.Is(err, fs.ErrExist) {
		return nil, err
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		held, acquireErr := AcquireExclusiveAt(path)
		if acquireErr == nil {
			return held, nil
		}
		if !errors.Is(acquireErr, ErrLockHeld) || !time.Now().Before(deadline) {
			return nil, acquireErr
		}
		time.Sleep(10 * time.Millisecond)
	}
}
