// Package workspace owns cooperative workspace admission and durable ownership.
// Reservations are accounting limits, NOT filesystem quotas. An expired lease
// remains protective until its owner explicitly releases it.
package workspace

import (
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/localstate"
	"github.com/Git-on-my-level/hostctl/internal/lock"
	"github.com/Git-on-my-level/hostctl/internal/strictjson"
)

const SchemaVersion = "1.0"
const MaxRecords = 4096

type Policy struct {
	SchemaVersion     string `json:"schema_version"`
	HostID            string `json:"host_id"`
	ReviewedAt        string `json:"reviewed_at"`
	ValidUntil        string `json:"valid_until"`
	Root              string `json:"root"`
	MinFreeBytes      int64  `json:"min_free_bytes"`
	MaxReservedBytes  int64  `json:"max_reserved_bytes"`
	MaxWorkspaceBytes int64  `json:"max_workspace_bytes"`
	MaxWorkspaces     int    `json:"max_workspaces"`
	LeaseSeconds      int64  `json:"lease_seconds"`
	RetentionSeconds  int64  `json:"retention_seconds"`
}

func LoadPolicy(root string, hostID *string, now time.Time) (Policy, error) {
	var p Policy
	file, err := os.Open(filepath.Join(root, "workspace", "workspace.json"))
	if err != nil {
		return p, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, (64<<10)+1))
	if err != nil {
		return p, err
	}
	if len(data) > 64<<10 {
		return p, errors.New("workspace prescription exceeds 64 KiB")
	}
	p, err = DecodePolicy(data)
	if err != nil {
		return p, err
	}
	valid, _ := time.Parse(time.RFC3339, p.ValidUntil)
	if hostID == nil || p.HostID != *hostID || !now.Before(valid) {
		return p, errors.New("workspace identity or validity window is invalid")
	}
	return p, nil
}

// DecodePolicy validates document bytes without inspecting a host or workspace.
func DecodePolicy(data []byte) (Policy, error) {
	var p Policy
	if len(data) > 64<<10 {
		return p, errors.New("workspace prescription exceeds 64 KiB")
	}
	if err := strictjson.Decode(data, &p); err != nil {
		return p, err
	}
	reviewed, e1 := time.Parse(time.RFC3339, p.ReviewedAt)
	valid, e2 := time.Parse(time.RFC3339, p.ValidUntil)
	if p.SchemaVersion != SchemaVersion || p.HostID == "" || e1 != nil || e2 != nil || !valid.After(reviewed) || !strings.HasSuffix(p.ReviewedAt, "Z") || !strings.HasSuffix(p.ValidUntil, "Z") {
		return p, errors.New("workspace identity or validity window is invalid")
	}
	if !filepath.IsAbs(p.Root) || filepath.Clean(p.Root) != p.Root || p.Root == "/" || p.MinFreeBytes < 0 || p.MaxWorkspaceBytes < 1 || p.MaxReservedBytes < p.MaxWorkspaceBytes || p.MaxReservedBytes > 1<<60 || p.MaxWorkspaces < 1 || p.MaxWorkspaces > MaxRecords || p.LeaseSeconds < 30 || p.LeaseSeconds > 3600 || p.RetentionSeconds < 0 || p.RetentionSeconds > 365*24*3600 {
		return p, errors.New("workspace policy bounds are invalid")
	}
	return p, nil
}

type Record struct {
	ID               string `json:"id"`
	Owner            string `json:"owner"`
	Path             string `json:"path"`
	Root             string `json:"root"`
	Device           uint64 `json:"device"`
	Inode            uint64 `json:"inode"`
	ReservedBytes    int64  `json:"reserved_bytes"`
	State            string `json:"state"`
	AcquiredAt       string `json:"acquired_at"`
	ExpiresAt        string `json:"expires_at"`
	ReleasedAt       string `json:"released_at,omitempty"`
	ProtectUntil     string `json:"protect_until,omitempty"`
	RetentionSeconds int64  `json:"retention_seconds"`
}
type State struct {
	SchemaVersion string            `json:"schema_version"`
	Records       map[string]Record `json:"records"`
}
type Store struct {
	Path      string
	LockPath  string
	Available func(string) (int64, error)
}

func DefaultStore() (Store, error) {
	dir, err := lock.RuntimeDir()
	if err != nil {
		return Store{}, err
	}
	lp, err := lock.LockPath("storage")
	return Store{Path: filepath.Join(dir, "workspaces.json"), LockPath: lp, Available: AvailableBytes}, err
}
func validID(s string) bool {
	if len(s) == 0 || len(s) > 128 || s == "." || s == ".." {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.') {
			return false
		}
	}
	return true
}
func (s Store) Read() (State, error) {
	state := State{}
	if err := localstate.Read(s.Path, &state); err != nil {
		return state, err
	}
	if state.SchemaVersion != SchemaVersion || state.Records == nil || len(state.Records) > MaxRecords {
		return state, errors.New("workspace state schema/count invalid")
	}
	var totalReserved int64
	for id, r := range state.Records {
		_, e1 := time.Parse(time.RFC3339Nano, r.AcquiredAt)
		_, e2 := time.Parse(time.RFC3339Nano, r.ExpiresAt)
		if !validID(id) || id != r.ID || r.Owner == "" || len(r.Owner) > 256 || !filepath.IsAbs(r.Root) || filepath.Clean(r.Root) != r.Root || r.Root == "/" || r.Path != filepath.Join(r.Root, id) || r.ReservedBytes <= 0 || r.ReservedBytes > 1<<60 || r.Inode == 0 || e1 != nil || e2 != nil || r.RetentionSeconds < 0 || r.RetentionSeconds > 365*24*3600 {
			return state, errors.New("workspace record invalid")
		}
		if r.State == "active" {
			if totalReserved > math.MaxInt64-r.ReservedBytes {
				return state, errors.New("reservation sum overflow")
			}
			totalReserved += r.ReservedBytes
		}
		if r.State != "active" && r.State != "released" {
			return state, errors.New("workspace state is not active or released")
		}
		if r.State == "released" {
			a, e1 := time.Parse(time.RFC3339Nano, r.ReleasedAt)
			b, e2 := time.Parse(time.RFC3339Nano, r.ProtectUntil)
			if e1 != nil || e2 != nil || b.Before(a) {
				return state, errors.New("workspace release window invalid")
			}
		}
	}
	return state, nil
}
func (s Store) guard(held *lock.Exclusive) error {
	if held == nil || held.Path() != s.LockPath {
		return errors.New("workspace transaction requires the storage class lock")
	}
	return held.Verify()
}
func verifyRoot(root string) error {
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	if resolved != root {
		return errors.New("workspace root must be canonical, without symlinks")
	}
	info, err := os.Lstat(root)
	if err != nil {
		return err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || info.Mode().Perm()&0022 != 0 || !ok || int(st.Uid) != os.Geteuid() {
		return errors.New("workspace root must be an owned, non-writable-by-others directory")
	}
	return nil
}

// CanInitialize is read-only. Missing state is an empty, not-yet-enrolled root
// only when the root is safe and actually empty; otherwise ownership is unknown.
func CanInitialize(root string) error {
	if err := verifyRoot(root); err != nil {
		return err
	}
	directory, err := os.Open(root)
	if err != nil {
		return err
	}
	defer directory.Close()
	entries, err := directory.ReadDir(1)
	if (err != nil && err != io.EOF) || len(entries) != 0 {
		return errors.New("missing workspace ledger on a nonempty or unreadable root; restore ownership state rather than recreate it")
	}
	return nil
}

func verifyRecord(r Record) error {
	if err := verifyRoot(r.Root); err != nil {
		return err
	}
	info, err := os.Lstat(r.Path)
	if err != nil {
		return err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || !ok || uint64(st.Dev) != r.Device || uint64(st.Ino) != r.Inode {
		return errors.New("workspace directory identity changed")
	}
	return nil
}
func timestamp(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }
func (s Store) Acquire(held *lock.Exclusive, p Policy, id, owner string, reserved int64, now time.Time) (Record, error) {
	if err := s.guard(held); err != nil {
		return Record{}, err
	}
	if !validID(id) || owner == "" || len(owner) > 256 || reserved <= 0 || reserved > p.MaxWorkspaceBytes {
		return Record{}, errors.New("workspace id, owner or requested capacity is invalid")
	}
	if err := verifyRoot(p.Root); err != nil {
		return Record{}, err
	}
	state, err := s.Read()
	if os.IsNotExist(err) {
		if err := CanInitialize(p.Root); err != nil {
			return Record{}, err
		}
		state = State{SchemaVersion: SchemaVersion, Records: map[string]Record{}}
	} else if err != nil {
		return Record{}, err
	}
	// Drop only released, retention-complete tombstones whose directories are
	// actually absent. Active/expired ownership and extant data never age out.
	for key, record := range state.Records {
		until, _ := time.Parse(time.RFC3339Nano, record.ProtectUntil)
		if record.State == "released" && !now.Before(until) {
			if _, err := os.Lstat(record.Path); os.IsNotExist(err) {
				delete(state.Records, key)
			}
		}
	}
	if previous, ok := state.Records[id]; ok {
		if previous.Owner != owner || previous.Root != p.Root || previous.ReservedBytes != reserved || previous.State != "active" {
			return Record{}, errors.New("workspace id already belongs to a different or released allocation")
		}
		if err := verifyRecord(previous); err != nil {
			return Record{}, err
		}
		return previous, nil
	}
	var total int64
	active := 0
	for _, r := range state.Records {
		if r.State == "active" {
			if total > math.MaxInt64-r.ReservedBytes {
				return Record{}, errors.New("reservation sum overflow")
			}
			total += r.ReservedBytes
			active++
		}
	}
	if len(state.Records) >= MaxRecords || active >= p.MaxWorkspaces || total > p.MaxReservedBytes-reserved {
		return Record{}, errors.New("workspace admission limit exceeded")
	}
	available := s.Available
	if available == nil {
		available = AvailableBytes
	}
	free, err := available(p.Root)
	if err != nil {
		return Record{}, err
	}
	if free < p.MinFreeBytes || total > free-p.MinFreeBytes || reserved > free-p.MinFreeBytes-total {
		return Record{}, errors.New("insufficient unreserved free space above the protected floor")
	}
	path := filepath.Join(p.Root, id)
	if err := os.Mkdir(path, 0700); err != nil {
		return Record{}, fmt.Errorf("create workspace without adopting an existing path: %w", err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		_ = os.Remove(path)
		return Record{}, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		_ = os.Remove(path)
		return Record{}, errors.New("workspace identity unavailable")
	}
	record := Record{ID: id, Owner: owner, Path: path, Root: p.Root, Device: uint64(st.Dev), Inode: uint64(st.Ino), ReservedBytes: reserved, State: "active", AcquiredAt: timestamp(now), ExpiresAt: timestamp(now.Add(time.Duration(p.LeaseSeconds) * time.Second)), RetentionSeconds: p.RetentionSeconds}
	state.Records[id] = record
	if err := localstate.Write(s.Path, state); err != nil {
		// Never recursively remove on rollback. Concurrently added content survives.
		_ = os.Remove(path)
		return Record{}, fmt.Errorf("record workspace ownership: %w", err)
	}
	return record, nil
}
func (s Store) Renew(held *lock.Exclusive, p Policy, id, owner string, now time.Time) (Record, error) {
	if err := s.guard(held); err != nil {
		return Record{}, err
	}
	state, err := s.Read()
	if err != nil {
		return Record{}, err
	}
	r, ok := state.Records[id]
	if !ok || r.Owner != owner || r.Root != p.Root || r.State != "active" {
		return Record{}, errors.New("workspace is not active for this owner and root")
	}
	if err := verifyRecord(r); err != nil {
		return Record{}, err
	}
	r.ExpiresAt = timestamp(now.Add(time.Duration(p.LeaseSeconds) * time.Second))
	state.Records[id] = r
	return r, localstate.Write(s.Path, state)
}
func (s Store) Release(held *lock.Exclusive, id, owner string, now time.Time) (Record, error) {
	if err := s.guard(held); err != nil {
		return Record{}, err
	}
	state, err := s.Read()
	if err != nil {
		return Record{}, err
	}
	r, ok := state.Records[id]
	if !ok || r.Owner != owner {
		return Record{}, errors.New("workspace is not owned by this execution")
	}
	if r.State == "released" {
		return r, nil
	}
	r.State = "released"
	r.ReleasedAt = timestamp(now)
	r.ProtectUntil = timestamp(now.Add(time.Duration(r.RetentionSeconds) * time.Second))
	state.Records[id] = r
	return r, localstate.Write(s.Path, state)
}
func overlap(a, b string) bool {
	a = filepath.Clean(a)
	b = filepath.Clean(b)
	sep := string(filepath.Separator)
	return a == b || strings.HasPrefix(a, strings.TrimSuffix(b, sep)+sep) || strings.HasPrefix(b, strings.TrimSuffix(a, sep)+sep)
}

func resolveCandidatePaths(candidate string) []string {
	clean := filepath.Clean(candidate)
	paths := []string{clean}
	if !filepath.IsAbs(clean) {
		return paths
	}
	if resolved, err := resolveExistingPrefix(clean); err == nil && resolved != clean {
		paths = append(paths, resolved)
	}
	return paths
}

func resolveExistingPrefix(path string) (string, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil {
		return filepath.Clean(resolved), nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	var suffix []string
	cur := path
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", err
		}
		suffix = append(suffix, filepath.Base(cur))
		cur = parent
		if base, evalErr := filepath.EvalSymlinks(cur); evalErr == nil {
			for i := len(suffix) - 1; i >= 0; i-- {
				base = filepath.Join(base, suffix[i])
			}
			return filepath.Clean(base), nil
		} else if !errors.Is(evalErr, os.ErrNotExist) {
			return "", evalErr
		}
	}
}

// Protection runs under the same storage lock as allocation. Missing state is
// acceptable only on a host that has never enrolled in workspace management.
func (s Store) Protection(held *lock.Exclusive, candidate string, now time.Time, enrolled bool) (bool, string) {
	if err := s.guard(held); err != nil {
		return true, err.Error()
	}
	state, err := s.Read()
	if os.IsNotExist(err) && !enrolled {
		return false, ""
	}
	if err != nil {
		return true, "workspace ownership state unavailable: " + err.Error()
	}
	candidates := resolveCandidatePaths(candidate)
	keys := make([]string, 0, len(state.Records))
	for id := range state.Records {
		keys = append(keys, id)
	}
	sort.Strings(keys)
	for _, id := range keys {
		r := state.Records[id]
		recordPaths := resolveCandidatePaths(r.Path)
		matched := false
		for _, c := range candidates {
			for _, rp := range recordPaths {
				if overlap(c, rp) {
					matched = true
					break
				}
			}
			if matched {
				break
			}
		}
		if !matched {
			continue
		}
		if r.State == "active" {
			return true, "workspace is owned by " + r.Owner + "; heartbeat expiry is not release"
		}
		until, _ := time.Parse(time.RFC3339Nano, r.ProtectUntil)
		if now.Before(until) {
			return true, "released workspace remains in its retention window"
		}
	}
	return false, ""
}
func AvailableBytes(path string) (int64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, err
	}
	if st.Bsize <= 0 || uint64(st.Bavail) > uint64(math.MaxInt64)/uint64(st.Bsize) {
		return 0, errors.New("filesystem capacity outside representable range")
	}
	return int64(st.Bavail) * int64(st.Bsize), nil
}
