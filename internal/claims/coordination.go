package claims

import (
	"errors"
	"os"
	"syscall"

	"github.com/Git-on-my-level/hostctl/internal/localstate"
	"github.com/Git-on-my-level/hostctl/internal/lock"
)

const CoordinationProtocol = "hostctl-storage-lock-v1"

// Coordination attests to a cooperative start-before-use protocol, not to an
// authenticated author. EVERY start and release must use this exact lock inode.
// A periodic process/cwd poller cannot make this assertion truthfully.
type Coordination struct {
	Protocol   string `json:"protocol"`
	LockPath   string `json:"lock_path"`
	LockDevice uint64 `json:"lock_device"`
	LockInode  uint64 `json:"lock_inode"`
}

func CoordinationFor(held *lock.Exclusive) (*Coordination, error) {
	expected, err := lock.LockPath("storage")
	if err != nil {
		return nil, err
	}
	if held == nil || held.Path() != expected {
		return nil, errors.New("coordinated claims require the storage class lock")
	}
	if err := held.Verify(); err != nil {
		return nil, err
	}
	info, err := os.Lstat(held.Path())
	if err != nil {
		return nil, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nil, errors.New("lock identity unavailable")
	}
	return &Coordination{CoordinationProtocol, held.Path(), uint64(st.Dev), uint64(st.Ino)}, nil
}
func VerifyCoordination(probe Probe, held *lock.Exclusive) error {
	if !probe.Answering {
		return errors.New("claim authority is not answering")
	}
	expected, err := CoordinationFor(held)
	if err != nil {
		return err
	}
	if probe.Document.Coordination == nil || *probe.Document.Coordination != *expected {
		return errors.New("active claim authority has not attested to start/release coordination on the held storage lock inode")
	}
	return nil
}

// PublishCoordinated is a writer primitive, not an execution supervisor. The
// caller must derive the ENTIRE document from current state while holding held,
// publish before starting work, and remove claims only after the execution and
// its descendants stop using the paths. Heartbeat expiry never drops claims.
// A stale whole-document snapshot must not replace newly admitted claims.
func PublishCoordinated(held *lock.Exclusive, path string, document Document) error {
	coordination, err := CoordinationFor(held)
	if err != nil {
		return err
	}
	document.Coordination = coordination
	if document.Protocol != Protocol || document.AuthorityID == "" || document.Claims == nil || document.CoverageRoots == nil || document.TTLSeconds < 1 || document.TTLSeconds > MaxTTLSeconds {
		return errors.New("invalid claim publication")
	}
	return localstate.Write(path, document)
}
