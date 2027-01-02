package lock

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
)

// Exclusive locking for mutators, per SPEC section 6.
//
// The lock is a flock on a fixed, pre-provisioned, owner-only runtime inode. Two
// properties make that the right primitive rather than a lockfile-with-pid:
// the kernel releases the lock when the holder dies, so a killed apply does not
// wedge the class forever; and no lock state has to be interpreted, so there is
// no stale-lock heuristic to get wrong.
//
// The inode is provisioned by the installer, never by hostctl. A read-only
// command must not create anything (M0's snapshot gate proves it), and a
// mutator that would create its own lock inode cannot detect the case where it
// is running against a broken installation -- it would simply make a fresh
// inode, take a lock on it, and mutate the host while another process holds a
// lock on the real one. So an absent inode is an installation defect, reported
// as such, and never repaired in passing.

// ErrLockInodeAbsent reports that the per-class lock inode does not exist. This
// is an installation defect, not contention: run the installer. It is
// deliberately distinct from ErrLockHeld because the remediations are opposites
// -- one means "fix this host", the other means "wait and retry".
var ErrLockInodeAbsent = errors.New("class lock inode is absent; hostctl is not fully installed")

// ErrLockHeld reports that another process holds the exclusive lock. By default
// there is no waiting: SPEC section 6 makes contention a reported refusal,
// because a mutator silently blocking behind an unbounded operation is
// indistinguishable from a hang. The one exception, storage auto, waits a
// bounded, reported time through AcquireExclusiveWait on this same inode.
var ErrLockHeld = errors.New("class lock is held by another process")

// ErrLockInodeInsecure reports a lock inode that is not an owner-only regular
// file. A lock anyone can replace is not a lock.
var ErrLockInodeInsecure = errors.New("class lock inode is not an owner-only regular file")

// RuntimeDir returns the hostctl runtime directory: the parent of every
// pre-provisioned runtime inode. One scheme per platform, chosen to match where
// each platform expects state that survives reboot but is not user data:
//
//	darwin: ~/Library/Application Support/hostctl/runtime
//	linux:  ${XDG_STATE_HOME:-~/.local/state}/hostctl/runtime
//
// The Darwin path follows internal/configsource's existing Application Support
// convention. Linux uses XDG_STATE_HOME rather than XDG_RUNTIME_DIR because the
// lock inode is pre-provisioned by the installer and must survive a reboot;
// XDG_RUNTIME_DIR is cleared on logout, which would turn every reboot into an
// installation defect. Both are per-user, which is what "owner-only" requires.
func RuntimeDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "", fmt.Errorf("resolve user home: %w", err)
	}
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "hostctl", "runtime"), nil
	case "linux":
		state := os.Getenv("XDG_STATE_HOME")
		if state == "" {
			state = filepath.Join(home, ".local", "state")
		} else if !filepath.IsAbs(state) {
			return "", fmt.Errorf("XDG_STATE_HOME must be absolute")
		}
		return filepath.Join(state, "hostctl", "runtime"), nil
	default:
		return "", fmt.Errorf("no hostctl runtime directory for %s", runtime.GOOS)
	}
}

// LockDir returns the directory holding the per-class lock inodes.
func LockDir() (string, error) {
	runtimeDir, err := RuntimeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(runtimeDir, "locks"), nil
}

// LockPath returns the deterministic lock inode path for a class. `context`
// reports it, so an operator can see exactly which inode is expected and whether
// it is there.
func LockPath(class string) (string, error) {
	if err := validClass(class); err != nil {
		return "", err
	}
	dir, err := LockDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, class+".lock"), nil
}

// JournalDir returns the directory holding the per-class apply journals. It is
// a sibling of the lock directory under the same runtime root, because both are
// owner-only operational state whose location has to be identical for every
// build of hostctl on a host.
func JournalDir() (string, error) {
	runtimeDir, err := RuntimeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(runtimeDir, "journal"), nil
}

// JournalPath returns the deterministic apply-journal path for a class. Unlike
// the lock inode, the journal is not pre-provisioned: a mutating apply creates
// it. A read-only command only ever reports whether it is there, and what a
// replay of it says.
func JournalPath(class string) (string, error) {
	if err := validClass(class); err != nil {
		return "", err
	}
	dir, err := JournalDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, class+".journal"), nil
}

// validClass keeps a class name from ever becoming a path. A class is a
// contract-declared identifier, so anything with a separator or a dot segment in
// it is a caller bug, not user input to sanitize.
func validClass(class string) error {
	if class == "" {
		return fmt.Errorf("class name is empty")
	}
	if class == "." || class == ".." || strings.ContainsAny(class, `/\`) {
		return fmt.Errorf("class name %q is not a plain identifier", class)
	}
	for _, r := range class {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
			return fmt.Errorf("class name %q is not a plain identifier", class)
		}
	}
	return nil
}

// Exclusive is a held exclusive class lock.
type Exclusive struct {
	file *os.File
	path string
}

// SharedClass is a held shared lock on a pre-provisioned class inode. It is
// used by consistency-sensitive readers so a planner and an apply coordinate
// on the same authority.
type SharedClass struct {
	file *os.File
	path string
}

// AcquireSharedClass takes a non-blocking shared lock on the existing class
// inode. Like AcquireExclusive it never provisions or waits.
func AcquireSharedClass(class string) (*SharedClass, error) {
	path, err := LockPath(class)
	if err != nil {
		return nil, err
	}
	file, err := openLock(path, syscall.O_RDONLY)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("open class lock %s: %w", path, ErrLockInodeAbsent)
		}
		return nil, fmt.Errorf("open class lock %s: %w", path, err)
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("stat class lock %s: %w", path, err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&^fs.FileMode(0o600) != 0 {
		_ = file.Close()
		return nil, fmt.Errorf("class lock %s has mode %v: %w", path, info.Mode(), ErrLockInodeInsecure)
	}
	if err := flockEINTR(int(file.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("lock class inode %s: %w", path, ErrLockHeld)
		}
		return nil, fmt.Errorf("lock class inode %s: %w", path, err)
	}
	return &SharedClass{file: file, path: path}, nil
}

func (s *SharedClass) Close() error {
	if s == nil || s.file == nil {
		return nil
	}
	unlockErr := flockEINTR(int(s.file.Fd()), syscall.LOCK_UN)
	closeErr := s.file.Close()
	s.file = nil
	if unlockErr != nil {
		return fmt.Errorf("unlock class inode %s: %w", s.path, unlockErr)
	}
	return closeErr
}

// AcquireExclusive takes the exclusive lock for a class on the deterministic
// per-class runtime inode. It never creates the inode and never waits.
//
// Errors are distinguishable with errors.Is: ErrLockInodeAbsent (installation
// defect), ErrLockHeld (contention), ErrLockInodeInsecure (the inode exists but
// is not trustworthy).
func AcquireExclusive(class string) (*Exclusive, error) {
	path, err := LockPath(class)
	if err != nil {
		return nil, err
	}
	return AcquireExclusiveAt(path)
}

// AcquireExclusiveAt is AcquireExclusive against an explicit inode path, for
// callers that resolved the path themselves and for tests that must not touch a
// real host's runtime directory.
func AcquireExclusiveAt(path string) (*Exclusive, error) {
	// O_RDWR without O_CREATE: the absence of the inode is information, and
	// creating it would destroy that information.
	file, err := openLock(path, syscall.O_RDWR)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("open class lock %s: %w", path, ErrLockInodeAbsent)
		}
		return nil, fmt.Errorf("open class lock %s: %w", path, err)
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("stat class lock %s: %w", path, err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&^fs.FileMode(0o600) != 0 {
		_ = file.Close()
		return nil, fmt.Errorf("class lock %s has mode %v: %w", path, info.Mode(), ErrLockInodeInsecure)
	}
	// A parent others can write lets them swap the inode under the holder.
	parent, err := os.Lstat(filepath.Dir(path))
	if err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("stat class lock directory of %s: %w", path, err)
	}
	st, ok := parent.Sys().(*syscall.Stat_t)
	if !parent.IsDir() || !ok || int(st.Uid) != os.Geteuid() || parent.Mode().Perm()&0o022 != 0 {
		_ = file.Close()
		return nil, fmt.Errorf("class lock directory of %s has mode %v: %w", path, parent.Mode(), ErrLockInodeInsecure)
	}
	if err := flockEINTR(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("lock class inode %s: %w", path, ErrLockHeld)
		}
		return nil, fmt.Errorf("lock class inode %s: %w", path, err)
	}
	return &Exclusive{file: file, path: path}, nil
}

// Path returns the locked inode's path.
func (e *Exclusive) Path() string {
	if e == nil {
		return ""
	}
	return e.path
}

// Close releases the lock. The kernel would release it on process death anyway;
// this makes the release explicit for a process that keeps running.
func (e *Exclusive) Close() error {
	if e == nil || e.file == nil {
		return nil
	}
	unlockErr := flockEINTR(int(e.file.Fd()), syscall.LOCK_UN)
	closeErr := e.file.Close()
	e.file = nil
	if unlockErr != nil {
		return fmt.Errorf("unlock class inode %s: %w", e.path, unlockErr)
	}
	return closeErr
}

func flockEINTR(fd, how int) error {
	for {
		err := syscall.Flock(fd, how)
		if !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}

func openLock(path string, flags int) (*os.File, error) {
	fd, err := syscall.Open(path, flags|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || !ok || int(st.Uid) != os.Geteuid() {
		file.Close()
		return nil, ErrLockInodeInsecure
	}
	return file, nil
}

// Verify fails when the open lock has been closed or its pathname now names a
// different inode. Callers still must never replace a provisioned lock inode.
func (e *Exclusive) Verify() error {
	if e == nil || e.file == nil {
		return errors.New("exclusive lock is not held")
	}
	opened, err := e.file.Stat()
	if err != nil {
		return err
	}
	current, err := os.Lstat(e.path)
	if err != nil {
		return err
	}
	if !os.SameFile(opened, current) || !current.Mode().IsRegular() {
		return ErrLockInodeInsecure
	}
	return nil
}
