package procclaims

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"path/filepath"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/boundedfs"
)

// Process is one row of a process-table snapshot.
type Process struct {
	PID int
	// UID is the effective user the kernel reports for the process.
	UID uint32
	// Start identifies one lifetime of PID. A different value for the same
	// PID is a different process: the PID was reused.
	Start int64
	// Command is the kernel's short command name.
	Command string
	System  bool
	Exiting bool
	Zombie  bool
}

// Table is the process source a claim scan reads. The live Darwin table is the
// kernel's. A caller whose subject is not the live process table can supply a
// fixed one; the scan logic is the same either way.
type Table interface {
	// List returns a snapshot of every process.
	List() ([]Process, error)
	// Lookup re-reads one PID now. found is false only when the kernel
	// answered that no process has this PID.
	Lookup(pid int) (proc Process, found bool, err error)
	// Cwd returns the absolute working directory of PID.
	Cwd(pid int) (string, error)
	// Args returns PID's argument block in the KERN_PROCARGS2 layout.
	Args(pid int) ([]byte, error)
	// EffectiveUID is the effective user of the scanning process.
	EffectiveUID() uint32
	// Self is the PID of the scanning process.
	Self() int
}

// DefaultRetryWindow bounds how long one scan re-reads live processes whose
// metadata is in transition; all of them share the window. Across exec the kernel briefly answers EIO or EINVAL
// for the argument block of a process that exists and keeps its start time;
// on a loaded host that window has been measured at several hundred
// milliseconds.
const DefaultRetryWindow = 2 * time.Second

// Scanner checks a process table for a process whose working directory or
// explicit build destination is at or below a target.
type Scanner struct {
	Table       Table
	RetryWindow time.Duration
	Now         func() time.Time
	Sleep       func(context.Context, time.Duration) error
}

func sleepContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Scan reports whether any process inspected through the table claims target.
//
// A non-empty target must be absolute and is compared in each of its
// Spellings. Every own-user process is inspected;
// processes of other effective users are lsof's to judge, except a known build
// tool, which refuses because its build destinations cannot be read. A process
// whose metadata cannot be read is skipped only when a fresh lookup proves it
// can no longer hold the target: it is gone, exiting, a zombie, a different
// process under a reused PID, or now runs as another user (where the listing
// rule above applies). Otherwise its metadata is re-read within RetryWindow and
// a persistent failure refuses. A verified claim anywhere in the table wins
// over another process's failure or a caller deadline expiring during that
// completed metadata read, since both refuse and the verified holder is the
// more specific answer.
//
// An empty target verifies the mechanism instead: the table can be listed,
// lists this process, and this process's working directory and arguments are
// readable. It says nothing about any other process; the per-target scan
// refuses for those.
func (s Scanner) Scan(ctx context.Context, target string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if s.Table == nil {
		return false, errors.New("process table is unavailable")
	}
	if target == "" {
		return false, s.verifyMechanism(ctx)
	}
	targets, err := Spellings(target)
	if err != nil {
		return false, err
	}
	procs, err := s.Table.List()
	if err != nil {
		return false, err
	}
	if len(procs) > boundedfs.MaxEntries {
		return false, errors.New("process list exceeds the read limit")
	}
	uid := s.Table.EffectiveUID()
	var failure error
	// First pass: read every listed process once. A verified claim returns at
	// once, so a real holder is never hidden behind another process's retry.
	// A process whose metadata could not be read and that the fresh lookup
	// does not clear is kept for the retry pass.
	var pending []pendingProcess
	for _, proc := range procs {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if proc.PID <= 0 || proc.System || proc.Exiting || proc.Zombie {
			continue
		}
		if uid != 0 && proc.UID != uid {
			if err := otherUserProcess(proc); err != nil && failure == nil {
				failure = metadataError(proc.PID, err)
			}
			continue
		}
		claimed, settled, err := s.inspect(proc, uid, targets)
		if claimed {
			return true, nil
		}
		if !settled {
			pending = append(pending, pendingProcess{proc: proc, err: err})
			continue
		}
		if err != nil && failure == nil {
			failure = metadataError(proc.PID, err)
		}
	}
	// Retry pass: the processes still in transition share one RetryWindow, so
	// the whole scan waits at most that long however many there are.
	now := s.Now
	if now == nil {
		now = time.Now
	}
	sleep := s.Sleep
	if sleep == nil {
		sleep = sleepContext
	}
	window := s.RetryWindow
	if window <= 0 {
		window = DefaultRetryWindow
	}
	deadline := now().Add(window)
	backoff := 5 * time.Millisecond
	for len(pending) > 0 {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		remaining := deadline.Sub(now())
		if remaining <= 0 {
			// Still alive as the same lifetime and user, still unreadable.
			if failure == nil {
				failure = metadataError(pending[0].proc.PID, pending[0].err)
			}
			break
		}
		if backoff > remaining {
			backoff = remaining
		}
		if err := sleep(ctx, backoff); err != nil {
			return false, err
		}
		if backoff < 100*time.Millisecond {
			backoff *= 2
		}
		still := pending[:0]
		for _, item := range pending {
			if err := ctx.Err(); err != nil {
				return false, err
			}
			claimed, settled, err := s.inspect(item.proc, uid, targets)
			if claimed {
				return true, nil
			}
			if !settled {
				still = append(still, pendingProcess{proc: item.proc, err: err})
				continue
			}
			if err != nil && failure == nil {
				failure = metadataError(item.proc.PID, err)
			}
		}
		pending = still
	}
	if failure != nil {
		return false, failure
	}
	return false, ctx.Err()
}

type pendingProcess struct {
	proc Process
	err  error
}

// otherUserProcess applies the listing rule to a process of another effective
// user: lsof judges its handles, but a known build tool's destinations are
// invisible here, so it cannot be cleared.
func otherUserProcess(proc Process) error {
	tool := buildTool(proc.Command)
	if pathOptions[tool] != nil || cargoTool(tool) {
		return errors.New("known build process belongs to another effective user")
	}
	return nil
}

// OtherUserCommand applies the same rule to a process of another user that is
// known only by the kernel's short command name.
func OtherUserCommand(command string) error {
	return otherUserProcess(Process{Command: command})
}

func (s Scanner) verifyMechanism(ctx context.Context) error {
	procs, err := s.Table.List()
	if err != nil {
		return err
	}
	if len(procs) > boundedfs.MaxEntries {
		return errors.New("process list exceeds the read limit")
	}
	self := s.Table.Self()
	listed := false
	for _, proc := range procs {
		if proc.PID == self {
			listed = true
			break
		}
	}
	if !listed {
		return errors.New("the process table does not list this process")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	cwd, err := s.Table.Cwd(self)
	if err == nil {
		_, err = s.args(self)
	}
	if err != nil {
		return metadataError(self, err)
	}
	if !filepath.IsAbs(cwd) {
		return metadataError(self, errors.New("process working directory is not absolute"))
	}
	return ctx.Err()
}

// inspect reads one listed own-user process once. settled is false only when
// the read failed and the process is still alive as the same lifetime and the
// same user, so the caller may read it again. Skipping requires positive proof
// from a fresh lookup taken after the failed read; a lookup error never
// permits a skip.
func (s Scanner) inspect(proc Process, uid uint32, targets []string) (claimed, settled bool, err error) {
	// A judgement over metadata that was read is final; only a failed read is
	// retried. A working directory at or below the target claims it before the
	// argument block is needed.
	cwd, err := s.Table.Cwd(proc.PID)
	if err == nil {
		if Covers(targets, cwd) {
			return true, true, nil
		}
		var p process
		if p, err = s.args(proc.PID); err == nil {
			p.cwd = cwd
			claimed, err = p.claims(targets)
			return claimed, true, err
		}
	}
	// The fresh lookup is taken after the failed read. Anything it proves held
	// at that instant: a process that is gone, exiting or a zombie has released
	// its working directory and descriptors; a new start time means the listed
	// process is gone and an unrelated one reused the PID, which a snapshot
	// taken now would have listed as a new process; and a process that now
	// runs as another user falls under the listing rule for other users.
	live, found, lookupErr := s.Table.Lookup(proc.PID)
	if lookupErr == nil {
		if !found || live.Exiting || live.Zombie || live.Start != proc.Start {
			return false, true, nil
		}
		if uid != 0 && live.UID != uid {
			return false, true, otherUserProcess(live)
		}
	}
	return false, false, err
}

func (s Scanner) args(pid int) (process, error) {
	raw, err := s.Table.Args(pid)
	if err != nil {
		return process{}, err
	}
	return parseDarwinArgs(raw)
}

func parseDarwinArgs(data []byte) (process, error) {
	if len(data) < 4 {
		return process{}, errors.New("process argument count is missing")
	}
	count := int(binary.NativeEndian.Uint32(data[:4]))
	_, rest, ok := bytes.Cut(data[4:], []byte{0})
	if !ok || count == 0 || count > len(rest) {
		return process{}, errors.New("process arguments are incomplete")
	}
	rest = bytes.TrimLeft(rest, "\x00") // padding after the executable path
	var p process
	for range count {
		var arg []byte
		arg, rest, ok = bytes.Cut(rest, []byte{0})
		if !ok {
			return process{}, errors.New("process argument list is truncated")
		}
		p.argv = append(p.argv, string(arg))
	}
	env, err := cargoEnv(rest)
	p.env = env
	p.envRedacted = len(bytes.Trim(rest, "\x00")) == 0
	return p, err
}
