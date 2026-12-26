package workspace

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/localstate"
	"github.com/Git-on-my-level/hostctl/internal/lock"
)

func fixture(t *testing.T) (Store, Policy, *lock.Exclusive, time.Time) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	os.Chmod(dir, 0700)
	lp := filepath.Join(dir, "storage.lock")
	os.WriteFile(lp, nil, 0600)
	held, err := lock.AcquireExclusiveAt(lp)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { held.Close() })
	root := filepath.Join(dir, "work")
	os.Mkdir(root, 0700)
	p := Policy{Root: root, MinFreeBytes: 100, MaxReservedBytes: 700, MaxWorkspaceBytes: 600, MaxWorkspaces: 4, LeaseSeconds: 60, RetentionSeconds: 30}
	return Store{Path: filepath.Join(dir, "state.json"), LockPath: lp, Available: func(string) (int64, error) { return 1000, nil }}, p, held, time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC)
}
func TestLifecycleAndExpiredOwnership(t *testing.T) {
	s, p, h, now := fixture(t)
	r, err := s.Acquire(h, p, "job", "exec-a", 400, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Acquire(h, p, "job", "exec-a", 400, now); err != nil {
		t.Fatal("retry:", err)
	}
	if _, err := s.Acquire(h, p, "job", "exec-b", 400, now); err == nil {
		t.Fatal("owner collision accepted")
	}
	if _, err := s.Acquire(h, p, "job2", "exec-b", 400, now); err == nil {
		t.Fatal("oversubscribed reservation")
	}
	for _, path := range []string{r.Path, p.Root, filepath.Join(r.Path, "child")} {
		if blocked, _ := s.Protection(h, path, now.Add(2*time.Hour), true); !blocked {
			t.Fatal("expired ownership was reclaimed", path)
		}
	}
	if _, err := s.Renew(h, p, "job", "exec-b", now); err == nil {
		t.Fatal("wrong owner renewed")
	}
	if _, err := s.Renew(h, p, "job", "exec-a", now.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Release(h, "job", "exec-a", now); err != nil {
		t.Fatal(err)
	}
	if blocked, _ := s.Protection(h, r.Path, now.Add(29*time.Second), true); !blocked {
		t.Fatal("retention bypass")
	}
	if blocked, why := s.Protection(h, r.Path, now.Add(30*time.Second), true); blocked {
		t.Fatal(why)
	}
	if _, err := os.Stat(r.Path); err != nil {
		t.Fatal("release deleted data")
	}
}
func TestStateAndLockFailuresClose(t *testing.T) {
	s, p, h, now := fixture(t)
	if _, err := s.Acquire(nil, p, "a", "x", 10, now); err == nil {
		t.Fatal("no-lock acquisition")
	}
	other, err := lock.AcquireExclusiveAt(s.LockPath)
	if err == nil {
		other.Close()
		t.Fatal("claim-start lock did not exclude cleanup")
	}
	if !errors.Is(err, lock.ErrLockHeld) {
		t.Fatal(err)
	}
	if b, _ := s.Protection(h, p.Root, now, true); !b {
		t.Fatal("missing enrolled ledger accepted")
	}
	os.WriteFile(s.Path, []byte("{}"), 0600)
	if b, _ := s.Protection(h, p.Root, now, false); !b {
		t.Fatal("corrupt ledger accepted")
	}
}
func TestPathIdentityAndAdmission(t *testing.T) {
	s, p, h, now := fixture(t)
	for _, id := range []string{"../escape", "/absolute", ".", ""} {
		if _, err := s.Acquire(h, p, id, "x", 1, now); err == nil {
			t.Fatal(id)
		}
	}
	s.Available = func(string) (int64, error) { return 150, nil }
	if _, err := s.Acquire(h, p, "a", "x", 100, now); err == nil {
		t.Fatal("protected floor oversold")
	}
	s.Available = func(string) (int64, error) { return 1000, nil }
	r, err := s.Acquire(h, p, "a", "x", 100, now)
	if err != nil {
		t.Fatal(err)
	}
	os.Rename(r.Path, r.Path+"-old")
	os.Mkdir(r.Path, 0700)
	if _, err := s.Renew(h, p, "a", "x", now); err == nil {
		t.Fatal("replaced inode was renewed")
	}
	state, _ := s.Read()
	state.Records["bad"] = Record{ID: "bad", Path: "/", State: "released"}
	localstate.Write(s.Path, state)
	if _, err := s.Read(); err == nil {
		t.Fatal("malformed record accepted")
	}
}
func TestReadOnlyStatusDoesNotCreateState(t *testing.T) {
	s, _, _, _ := fixture(t)
	if _, err := s.Read(); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if _, err := os.Lstat(s.Path); !os.IsNotExist(err) {
		t.Fatal("read created state")
	}
}

func TestLostLedgerAndSafeTombstonePruning(t *testing.T) {
	s, p, h, now := fixture(t)
	record, err := s.Acquire(h, p, "old", "o", 100, now)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(s.Path)
	os.Remove(s.Path)
	if _, err := s.Acquire(h, p, "new", "o", 100, now); err == nil {
		t.Fatal("lost ledger recreated on occupied root")
	}
	os.WriteFile(s.Path, data, 0600)
	s.Release(h, "old", "o", now)
	os.Remove(record.Path)
	if _, err := s.Acquire(h, p, "new", "o", 100, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	state, err := s.Read()
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := state.Records["old"]; exists {
		t.Fatal("absent released tombstone not pruned")
	}
}

func TestProtectionMatchesAcrossSymlinkedAncestorAndRootOverlap(t *testing.T) {
	if !overlap("/", "/foo") || !overlap("/foo", "/") || !overlap("/", "/") {
		t.Fatal("root overlap failed")
	}
	s, p, h, now := fixture(t)
	r, err := s.Acquire(h, p, "job-sym", "exec-a", 100, now)
	if err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "root-link")
	if err := os.Symlink(p.Root, alias); err != nil {
		t.Fatal(err)
	}
	// Candidate addressed via symlinked ancestor must still be protected.
	if blocked, _ := s.Protection(h, filepath.Join(alias, "job-sym"), now, true); !blocked {
		t.Fatal("active workspace was not protected when candidate used symlinked ancestor")
	}
	if blocked, _ := s.Protection(h, filepath.Join(alias, "job-sym", "nested"), now, true); !blocked {
		t.Fatal("active workspace child was not protected via symlinked ancestor")
	}
	// Symlinked ancestor itself overlaps the active workspace beneath it.
	if blocked, _ := s.Protection(h, alias, now, true); !blocked {
		t.Fatal("symlinked ancestor of active workspace was not protected")
	}
	// Non-existent descendant beneath symlinked ancestor must also be protected via longest existing prefix.
	if blocked, _ := s.Protection(h, filepath.Join(alias, "job-sym", "missing", "leaf"), now, true); !blocked {
		t.Fatal("non-existent child via symlinked ancestor was not protected")
	}
	// Acquire refuses non-canonical symlinked roots.
	pSym := p
	pSym.Root = alias
	if _, err := s.Acquire(h, pSym, "job-sym2", "exec-a", 100, now); err == nil {
		t.Fatal("Acquire accepted symlinked workspace root")
	}
	_ = r
}
