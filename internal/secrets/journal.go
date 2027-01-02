package secrets

import (
	"bufio"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/lock"
)

type journalRecord struct {
	SchemaVersion string                         `json:"schema_version"`
	Kind          string                         `json:"kind"`
	Timestamp     string                         `json:"timestamp"`
	Reference     string                         `json:"reference"`
	Capability    string                         `json:"capability,omitempty"`
	Outcome       string                         `json:"outcome,omitempty"`
	Command       string                         `json:"command,omitempty"`
	RequestID     string                         `json:"request_id,omitempty"`
	Receipt       string                         `json:"receipt,omitempty"`
	Length        *int                           `json:"length,omitempty"`
	Salt          string                         `json:"salt,omitempty"`
	Digest        string                         `json:"digest,omitempty"`
	Overwrite     *bool                          `json:"overwrite,omitempty"`
	Assurance     map[string]contract.Constraint `json:"assurance,omitempty"`
}

type Receipt struct {
	Mode      string
	Length    int
	Salt      []byte
	Digest    []byte
	Overwrite bool
	Assurance map[string]contract.Constraint
}

type Journal struct {
	Path string
	Now  func() time.Time
}

func DefaultJournal() (Journal, error) {
	dir, err := lock.JournalDir()
	if err != nil {
		return Journal{}, err
	}
	return Journal{Path: filepath.Join(dir, "secrets.access.jsonl"), Now: time.Now}, nil
}

func (j Journal) RecordAccess(reference, capability, outcome, command, requestID string) error {
	return j.append(journalRecord{SchemaVersion: "1.0", Kind: "access", Timestamp: j.now().UTC().Format(time.RFC3339Nano), Reference: reference, Capability: capability, Outcome: outcome, Command: command, RequestID: requestID})
}

func (j Journal) RecordReceipt(reference, mode string, value *Value, overwrite bool, assurance map[string]contract.Constraint) error {
	record := journalRecord{SchemaVersion: "1.0", Kind: "receipt", Timestamp: j.now().UTC().Format(time.RFC3339Nano), Reference: reference, Receipt: mode, Overwrite: &overwrite, Assurance: assurance}
	length := value.Len()
	record.Length = &length
	switch mode {
	case "none":
	case "length_only":
	case "salted_digest":
		salt := make([]byte, 32)
		if _, err := rand.Read(salt); err != nil {
			return fmt.Errorf("create receipt salt: %w", err)
		}
		digest := digestValue(salt, value.Bytes())
		record.Salt = hex.EncodeToString(salt)
		record.Digest = hex.EncodeToString(digest)
	default:
		return fmt.Errorf("unknown receipt mode")
	}
	return j.append(record)
}

const maxJournalBytes = 64 * 1024 * 1024

func (j Journal) LatestReceipt(reference string) (*Receipt, error) {
	fd, err := syscall.Open(j.Path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("open secrets journal: %w", err)
	}
	file := os.NewFile(uintptr(fd), j.Path)
	defer file.Close()
	if err := secureJournal(file); err != nil {
		return nil, err
	}
	reader := bufio.NewReader(io.LimitReader(file, maxJournalBytes+1))
	var total int64
	var latest *Receipt
	for {
		line, readErr := reader.ReadBytes('\n')
		total += int64(len(line))
		if total > maxJournalBytes {
			return nil, fmt.Errorf("secrets journal exceeds %d byte bound", maxJournalBytes)
		}
		if len(line) != 0 {
			var record journalRecord
			if err := json.Unmarshal(line, &record); err != nil {
				return nil, fmt.Errorf("decode secrets journal: %w", err)
			}
			if record.SchemaVersion != "1.0" {
				return nil, fmt.Errorf("unsupported secrets journal schema")
			}
			if record.Kind == "receipt" && record.Reference == reference {
				if record.Length == nil {
					return nil, fmt.Errorf("receipt length missing")
				}
				receipt := &Receipt{Mode: record.Receipt, Length: *record.Length, Assurance: record.Assurance}
				if record.Overwrite != nil {
					receipt.Overwrite = *record.Overwrite
				}
				if record.Receipt == "salted_digest" {
					receipt.Salt, err = hex.DecodeString(record.Salt)
					if err != nil {
						return nil, fmt.Errorf("decode receipt salt")
					}
					receipt.Digest, err = hex.DecodeString(record.Digest)
					if err != nil {
						return nil, fmt.Errorf("decode receipt digest")
					}
				}
				latest = receipt
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return nil, fmt.Errorf("read secrets journal: %w", readErr)
		}
	}
	return latest, nil
}

func VerifyReceipt(receipt *Receipt, value *Value) bool {
	if receipt == nil || value == nil {
		return false
	}
	if receipt.Mode == "none" {
		return true
	}
	if receipt.Length != value.Len() {
		return false
	}
	if receipt.Mode == "length_only" {
		return true
	}
	if receipt.Mode != "salted_digest" {
		return false
	}
	actual := digestValue(receipt.Salt, value.Bytes())
	return subtle.ConstantTimeCompare(actual, receipt.Digest) == 1
}

func digestValue(salt, value []byte) []byte {
	h := sha256.New()
	_, _ = h.Write(salt)
	_, _ = h.Write(value)
	return h.Sum(nil)
}

func (j Journal) append(record journalRecord) error {
	dir := filepath.Dir(j.Path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create secrets journal directory: %w", err)
	}
	dirFD, err := syscall.Open(dir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENOTDIR) {
			return fmt.Errorf("secrets journal directory is not a real directory: %w", ErrInsecureStore)
		}
		return fmt.Errorf("open secrets journal directory: %w", err)
	}
	directory := os.NewFile(uintptr(dirFD), dir)
	defer directory.Close()
	dirInfo, err := directory.Stat()
	if err != nil {
		return fmt.Errorf("stat secrets journal directory: %w", err)
	}
	dirStat, ok := dirInfo.Sys().(*syscall.Stat_t)
	if !ok || int(dirStat.Uid) != os.Geteuid() {
		return fmt.Errorf("secrets journal directory owner differs from current user: %w", ErrInsecureStore)
	}
	if err := directory.Chmod(0o700); err != nil {
		return fmt.Errorf("secure secrets journal directory: %w", err)
	}
	fd, err := syscall.Open(j.Path, syscall.O_CREAT|syscall.O_APPEND|syscall.O_WRONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return fmt.Errorf("secrets journal is a symlink: %w", ErrInsecureStore)
		}
		return fmt.Errorf("open secrets journal: %w", err)
	}
	file := os.NewFile(uintptr(fd), j.Path)
	closed := false
	defer func() {
		if !closed {
			_ = file.Close()
		}
	}()
	if err := secureJournal(file); err != nil {
		return err
	}
	data, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("encode secrets journal record: %w", err)
	}
	data = append(data, '\n')
	if _, err := file.Write(data); err != nil {
		return fmt.Errorf("append secrets journal: %w", err)
	}
	if err := file.Sync(); err != nil {
		return fmt.Errorf("sync secrets journal: %w", err)
	}
	closed = true
	if err := file.Close(); err != nil {
		return fmt.Errorf("close secrets journal: %w", err)
	}
	return nil
}

func (j Journal) now() time.Time {
	if j.Now == nil {
		return time.Now()
	}
	return j.Now()
}

func secureJournal(file *os.File) error {
	info, err := file.Stat()
	if err != nil {
		return fmt.Errorf("stat secrets journal: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		return fmt.Errorf("secrets journal is not an owner-only regular file: %w", ErrInsecureStore)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Geteuid() {
		return fmt.Errorf("secrets journal owner differs from current user: %w", ErrInsecureStore)
	}
	return nil
}
