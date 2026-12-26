// Package localstate reads and atomically replaces bounded owner-only operational
// state. Callers must hold their class lock for read/modify/write transactions.
package localstate

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"github.com/Git-on-my-level/hostctl/internal/strictjson"
)

const MaxBytes = 4 << 20

// ErrUndecodable marks a state file that was read securely and completely but
// whose bytes do not decode into the caller's shape. It is distinct from every
// I/O, ownership, permission, and size failure, so a caller that owns only
// latest-wins evidence can choose to replace it while the rest stay fatal.
var ErrUndecodable = errors.New("operational state does not decode")

func secureDirectory(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || info.Mode().Perm() != 0700 || !ok || int(st.Uid) != os.Geteuid() {
		return fmt.Errorf("operational state directory must be owned by this user and mode 0700")
	}
	return nil
}

func Read(path string, into any) error {
	if err := secureDirectory(filepath.Dir(path)); err != nil {
		return err
	}
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || !ok || int(st.Uid) != os.Geteuid() {
		return errors.New("operational state must be an owner-only regular file")
	}
	if info.Size() > MaxBytes {
		return errors.New("operational state exceeds size limit")
	}
	data, err := io.ReadAll(io.LimitReader(file, MaxBytes+1))
	if err != nil {
		return err
	}
	if len(data) > MaxBytes {
		return errors.New("operational state exceeds size limit")
	}
	if err := strictjson.Decode(data, into); err != nil {
		return fmt.Errorf("%w: %w", ErrUndecodable, err)
	}
	return nil
}

func Write(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if len(data) > MaxBytes {
		return errors.New("operational state exceeds size limit")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if err := secureDirectory(dir); err != nil {
		return err
	}
	if info, err := os.Lstat(path); err == nil {
		st, ok := info.Sys().(*syscall.Stat_t)
		if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || !ok || int(st.Uid) != os.Geteuid() {
			return errors.New("refusing to replace insecure operational state")
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	f, err := os.CreateTemp(dir, ".hostctl-state-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err = f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err = f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(tmp, path); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
